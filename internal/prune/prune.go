// Package prune deletes the images a node no longer needs, so its disk does
// not fill up with every image it ever ran. It deletes only DokForge's
// images (built ones, and ones some service deployed), never one a
// container uses, and keeps the images of each service's last deploys so a
// rollback starts at once. See docs/adr/0025-image-cleanup.md.
package prune

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/fileutil"
	"github.com/Disdemon/DokForge/internal/workload"
)

// When cleanups run.
const (
	// Interval is the time between daily cleanups.
	Interval = 24 * time.Hour
	// FirstRun is how soon after the agent starts the first one runs.
	FirstRun = 15 * time.Minute
	// DiskCheck is how often the disk is checked.
	DiskCheck = 5 * time.Minute
	// DiskFull is the share of the disk in use past which a cleanup runs at
	// once, before the disk alert at 90%.
	DiskFull = 0.8
	// DiskPause is the least time between cleanups the disk starts, so a
	// disk that stays full does not run one every check.
	DiskPause = time.Hour
	// MinAge keeps images built in the last hour: a build may have just made
	// one that no deploy names yet.
	MinAge = time.Hour
)

// What started a cleanup.
const (
	TriggerDaily   = "daily"
	TriggerDisk    = "disk"
	TriggerRequest = "request"
)

// Docker is what a Pruner needs from the Docker daemon. *docker.Client
// implements it.
type Docker interface {
	ListImages(ctx context.Context) ([]docker.Image, error)
	ListAllContainers(ctx context.Context) ([]docker.Container, error)
	DeleteImage(ctx context.Context, ref string) ([]string, error)
}

// Pruner runs a node's image cleanups.
type Pruner struct {
	Docker Docker
	// Settings returns the current desired state's image settings; nil
	// until dokd has sent them, and then nothing is deleted.
	Settings func() *agentv1.ImageSettings
	// Disk returns the bytes used and in all on the disk holding Docker's
	// data.
	Disk func() (used, total uint64)
	// OnReport is called with each cleanup's report.
	OnReport func(*agentv1.PruneReport)
	// File keeps the last report across restarts; empty keeps none.
	File string
	Log  *slog.Logger
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	mu   sync.Mutex
	last *agentv1.PruneReport
}

func (p *Pruner) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Last returns the last cleanup's report, or nil if there has been none.
func (p *Pruner) Last() *agentv1.PruneReport {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last
}

// Load reads the last report kept in File.
func (p *Pruner) Load() {
	if p.File == "" {
		return
	}
	raw, err := os.ReadFile(p.File)
	if err != nil {
		return
	}
	var r agentv1.PruneReport
	if protojson.Unmarshal(raw, &r) != nil {
		return
	}
	p.mu.Lock()
	p.last = &r
	p.mu.Unlock()
}

// Run cleans up once a day, and whenever the disk passes DiskFull, until
// ctx is done. Call Load first, so the day counts from the last cleanup.
func (p *Pruner) Run(ctx context.Context) {
	first := FirstRun
	if last := p.Last(); last != nil {
		first = max(FirstRun, Interval-p.now().Sub(last.GetTime().AsTime()))
	}
	daily := time.NewTimer(first)
	defer daily.Stop()
	check := time.NewTicker(DiskCheck)
	defer check.Stop()
	var lastDisk time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-daily.C:
			p.Prune(ctx, TriggerDaily)
			daily.Reset(Interval)
		case <-check.C:
			if p.Disk == nil || p.now().Sub(lastDisk) < DiskPause {
				continue
			}
			used, total := p.Disk()
			if total > 0 && float64(used)/float64(total) >= DiskFull {
				lastDisk = p.now()
				p.Prune(ctx, TriggerDisk)
			}
		}
	}
}

// Prune deletes the images the node may delete now, and reports how it
// went. Only one cleanup runs at a time; a second waits for the first.
func (p *Pruner) Prune(ctx context.Context, trigger string) *agentv1.PruneReport {
	p.mu.Lock()
	defer p.mu.Unlock()
	report := &agentv1.PruneReport{Time: timestamppb.New(p.now()), Trigger: trigger}
	settings := p.Settings()
	if settings == nil {
		report.Error = "dokd has not told this server which images are DokForge's yet, so none were deleted"
		return report
	}
	removed, freed, err := p.prune(ctx, settings)
	report.ImagesRemoved, report.BytesFreed = uint32(removed), freed
	if err != nil {
		report.Error = err.Error()
	}
	p.last = report
	p.save(report)
	if p.Log != nil {
		p.Log.Info("image cleanup", "trigger", trigger, "images_removed", removed, "bytes_freed", freed, "err", report.Error)
	}
	if p.OnReport != nil {
		p.OnReport(report)
	}
	return report
}

func (p *Pruner) prune(ctx context.Context, settings *agentv1.ImageSettings) (removed int, freed uint64, err error) {
	images, err := p.Docker.ListImages(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("list images: %w", err)
	}
	containers, err := p.Docker.ListAllContainers(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("list containers: %w", err)
	}
	byID := map[string]docker.Image{}
	for _, img := range images {
		byID[img.ID] = img
	}
	var errs []error
	for _, r := range Plan(images, containers, settings, p.now()) {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		deleted, err := p.Docker.DeleteImage(ctx, r.Ref)
		if errors.Is(err, docker.ErrConflict) {
			// A container started using it since the list: it stays.
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("delete %s: %w", r.Ref, err))
			continue
		}
		for _, id := range deleted {
			img, ok := byID[id]
			if !ok {
				continue
			}
			removed++
			freed += alone(img)
			delete(byID, id)
		}
	}
	return removed, freed, summarize(errs)
}

// alone is the space an image holds that no other image shares.
func alone(img docker.Image) uint64 {
	n := img.Size
	if img.SharedSize > 0 {
		n -= img.SharedSize
	}
	return uint64(max(n, 0))
}

// summarize keeps an error report short: the first few, and a count.
func summarize(errs []error) error {
	const show = 3
	if len(errs) <= show {
		return errors.Join(errs...)
	}
	return fmt.Errorf("%w (and %d more)", errors.Join(errs[:show]...), len(errs)-show)
}

func (p *Pruner) save(r *agentv1.PruneReport) {
	if p.File == "" {
		return
	}
	raw, err := protojson.Marshal(r)
	if err == nil {
		err = fileutil.WriteAtomic(p.File, raw, 0o600)
	}
	if err != nil && p.Log != nil {
		p.Log.Warn("keep the image cleanup report", "err", err)
	}
}

// Removal is a name to take off an image.
type Removal struct {
	Ref     string
	ImageID string
}

// Plan returns the names to remove: those of images no container uses,
// built in DokForge or deployed by some service, unless the image is one
// keep lists or was built in the last MinAge. Other names on the same image
// stay, and so the image does too.
func Plan(images []docker.Image, containers []docker.Container, settings *agentv1.ImageSettings, now time.Time) []Removal {
	used := map[string]bool{}
	for _, c := range containers {
		used[c.ImageID] = true
	}
	keep, known := refSet(settings.GetKeep()), refSet(settings.GetKnown())
	var out []Removal
	for _, img := range images {
		if used[img.ID] || now.Sub(time.Unix(img.Created, 0)) < MinAge {
			continue
		}
		refs := names(img)
		if slices.ContainsFunc(refs, func(r string) bool { return keep[r] }) {
			continue
		}
		for _, r := range refs {
			if workload.IsBuiltImage(r) || known[r] {
				out = append(out, Removal{Ref: r, ImageID: img.ID})
			}
		}
	}
	return out
}

// names are an image's tags and digests, as Docker lists them.
func names(img docker.Image) []string {
	var out []string
	for _, r := range append(slices.Clone(img.RepoTags), img.RepoDigests...) {
		if r == "" || strings.HasPrefix(r, "<none>") {
			continue
		}
		out = append(out, Canonical(r)...)
	}
	return out
}

func refSet(refs []string) map[string]bool {
	out := map[string]bool{}
	for _, r := range refs {
		for _, c := range Canonical(r) {
			out[c] = true
		}
	}
	return out
}

// Canonical spells an image reference the way Docker lists it: without
// docker.io/ or library/, and with :latest when it has neither a tag nor a
// digest. A reference with both, repository:tag@digest, gives both forms,
// repository:tag and repository@digest.
func Canonical(ref string) []string {
	repo, digest, _ := strings.Cut(ref, "@")
	tag := ""
	if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		repo, tag = repo[:i], repo[i+1:]
	}
	for _, prefix := range []string{"docker.io/", "index.docker.io/", "registry-1.docker.io/"} {
		if rest, ok := strings.CutPrefix(repo, prefix); ok {
			repo = rest
			break
		}
	}
	if rest, ok := strings.CutPrefix(repo, "library/"); ok && !strings.Contains(rest, "/") {
		repo = rest
	}
	var out []string
	if tag != "" || digest == "" {
		if tag == "" {
			tag = "latest"
		}
		out = append(out, repo+":"+tag)
	}
	if digest != "" {
		out = append(out, repo+"@"+digest)
	}
	return out
}
