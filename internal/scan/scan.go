// Package scan looks for known holes in images, with Grype in a container of
// its own. See docs/adr/0107-image-scanning.md.
package scan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

// Image is Grype's own image.
const Image = "anchore/grype:v0.124.0"

// Timeout is how long one scan may take, the fetching of the list of known
// holes included.
const Timeout = 10 * time.Minute

// MaxHoles is how many holes an answer has at most.
const MaxHoles = 2000

const (
	label   = "dokforge.scan"
	listDir = "/db"
	workDir = "/work"
	// maxMemory keeps a scan from taking what the apps need. Grype reads its
	// list from disk, so it needs little more for a large image.
	maxMemory = 1536 << 20
	// listRoom is the disk space the list takes while a new one replaces it.
	listRoom = 6 << 30
)

// Runtime is what a scan needs of Docker.
type Runtime interface {
	ImageExists(ctx context.Context, ref string) (bool, error)
	PullImage(ctx context.Context, ref string) error
	ImageID(ctx context.Context, ref string) (id string, size int64, err error)
	SaveImage(ctx context.Context, ref string, w io.Writer) error
	ListContainers(ctx context.Context, labels map[string]string) ([]docker.Container, error)
	CreateContainer(ctx context.Context, name string, cfg docker.ContainerConfig) (string, error)
	StartContainer(ctx context.Context, id string) error
	WaitContainer(ctx context.Context, id string) (int, error)
	RemoveContainer(ctx context.Context, id string) error
	Logs(ctx context.Context, id string, opts docker.LogOptions) (string, error)
}

// Scanner scans the images of one server, one at a time.
type Scanner struct {
	Docker Runtime
	// Dir is where the list of known holes and the image being looked at
	// are, by a full path, since Docker mounts them.
	Dir string
	// Ensure pulls an image the server lacks.
	Ensure func(ctx context.Context, image, source string) error
	// Disk is the bytes used and in all where Dir is.
	Disk func() (used, total uint64)
	Log  *slog.Logger

	mu sync.Mutex
}

// Scan looks for known holes in an image.
func (s *Scanner) Scan(ctx context.Context, req *agentv1.ScanImageRequest) (*agentv1.ScanImageReply, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()

	if err := s.Ensure(ctx, req.GetImage(), req.GetSource()); err != nil {
		return nil, err
	}
	id, size, err := s.Docker.ImageID(ctx, req.GetImage())
	if err != nil {
		return nil, fmt.Errorf("look at the image: %w", err)
	}
	if id != "" && id == req.GetKnownId() {
		return &agentv1.ScanImageReply{ImageId: id, Unchanged: true}, nil
	}
	s.sweep(ctx)
	list, work := filepath.Join(s.Dir, "list"), filepath.Join(s.Dir, "work")
	if err := s.room(size, list); err != nil {
		return nil, err
	}
	for _, dir := range []string{list, work} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	defer func() { _ = os.RemoveAll(work) }()

	if ok, err := s.Docker.ImageExists(ctx, Image); err != nil {
		return nil, err
	} else if !ok {
		if err := s.Docker.PullImage(ctx, Image); err != nil {
			return nil, fmt.Errorf("pull %s: %w", Image, err)
		}
	}
	// The list comes first, with a network but without the image. If it
	// cannot be fetched, the one from before does, unless it is too old for
	// Grype.
	fetchErr := s.run(ctx, "list", docker.ContainerConfig{
		Cmd: []string{"db", "update"},
		Env: []string{"GRYPE_DB_UPDATE_DOWNLOAD_TIMEOUT=8m"},
		HostConfig: docker.HostConfig{Mounts: []docker.Mount{
			{Type: "bind", Source: list, Target: listDir},
		}},
	})
	if fetchErr != nil {
		if !hasList(list) {
			return nil, fmt.Errorf("fetch the list of known holes: %w", fetchErr)
		}
		s.Log.Warn("scan: the list of known holes could not be renewed", "err", fetchErr)
	}
	if err := s.save(ctx, req.GetImage(), filepath.Join(work, "image.tar")); err != nil {
		return nil, err
	}
	// Whoever made the image may have made it to harm what reads it: it is
	// read without a network, by a container that holds nothing else.
	err = s.run(ctx, "image", docker.ContainerConfig{
		Cmd: []string{"docker-archive:" + workDir + "/image.tar", "--output", "json", "--file", workDir + "/holes.json"},
		HostConfig: docker.HostConfig{NetworkMode: "none", Mounts: []docker.Mount{
			{Type: "bind", Source: list, Target: listDir, ReadOnly: true},
			{Type: "bind", Source: work, Target: workDir},
		}},
	})
	if err != nil {
		return nil, fmt.Errorf("look through the image: %w", err)
	}
	f, err := os.Open(filepath.Join(work, "holes.json"))
	if err != nil {
		return nil, fmt.Errorf("read what was found: %w", err)
	}
	defer f.Close()
	out, err := parse(f)
	if err != nil {
		return nil, fmt.Errorf("read what was found: %w", err)
	}
	out.ImageId = id
	s.Log.Info("image scanned", "image", req.GetImage(), "holes", out.Total)
	return out, nil
}

// room refuses a scan that could fill the disk apps write to: the image is
// there twice more meanwhile, packed and unpacked.
func (s *Scanner) room(size int64, list string) error {
	used, total := s.Disk()
	if total == 0 {
		return nil
	}
	need := uint64(max(size, 0))*2 + 1<<30
	if !hasList(list) {
		need += listRoom
	}
	if free := total - min(used, total); free < need {
		return fmt.Errorf("a scan needs %.1f GB of free disk space for a while, and the server has %.1f GB", float64(need)/1e9, float64(free)/1e9)
	}
	return nil
}

func hasList(dir string) bool {
	left, err := os.ReadDir(dir)
	return err == nil && len(left) > 0
}

func (s *Scanner) save(ctx context.Context, image, file string) error {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := s.Docker.SaveImage(ctx, image, f); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// run runs Grype to its end.
func (s *Scanner) run(ctx context.Context, name string, cfg docker.ContainerConfig) error {
	cfg.Image = Image
	cfg.Labels = map[string]string{reconcile.LabelManaged: "true", label: "true"}
	cfg.Env = append(cfg.Env, "GRYPE_DB_CACHE_DIR="+listDir, "GRYPE_DB_AUTO_UPDATE=false", "GRYPE_CHECK_FOR_APP_UPDATE=false")
	h := &cfg.HostConfig
	h.CapDrop, h.SecurityOpt = []string{"ALL"}, []string{"no-new-privileges:true"}
	// Last in line for the CPU, and first to go when memory runs out.
	h.Memory, h.CPUShares, h.PidsLimit, h.OomScoreAdj = maxMemory, 128, 512, 1000
	id, err := s.Docker.CreateContainer(ctx, "dokforge-scan-"+name, cfg)
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := s.Docker.RemoveContainer(ctx, id); err != nil {
			s.Log.Warn("scan: remove its container", "err", err)
		}
	}()
	if err := s.Docker.StartContainer(ctx, id); err != nil {
		return err
	}
	code, err := s.Docker.WaitContainer(ctx, id)
	if ctx.Err() != nil {
		return errors.New("it took too long")
	}
	if err != nil {
		return err
	}
	switch code {
	case 0:
		return nil
	case 137:
		return errors.New("the scanner ran out of memory")
	}
	out, _ := s.Docker.Logs(ctx, id, docker.LogOptions{Tail: 5})
	if msg := lastLine(out); msg != "" {
		return errors.New(msg)
	}
	return fmt.Errorf("the scanner ended with code %d", code)
}

// sweep removes the containers of an agent that stopped half way.
func (s *Scanner) sweep(ctx context.Context) {
	left, err := s.Docker.ListContainers(ctx, map[string]string{label: "true"})
	if err != nil {
		return // making the next one says what is wrong
	}
	for _, c := range left {
		if err := s.Docker.RemoveContainer(ctx, c.ID); err != nil {
			s.Log.Warn("scan: remove an old container", "err", err)
		}
	}
}

// lastLine is the last thing the scanner said, without the time.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	line := lines[len(lines)-1]
	if at, rest, ok := strings.Cut(line, " "); ok {
		if _, err := time.Parse(time.RFC3339Nano, at); err == nil {
			line = rest
		}
	}
	line = strings.TrimSpace(line)
	return line[:min(len(line), 500)]
}

// severities are from the worst to the least.
var severities = []string{"critical", "high", "medium", "low", "unknown"}

func rank(severity string) int {
	if i := slices.Index(severities, severity); i >= 0 {
		return i
	}
	return len(severities) - 1
}

// about is the start of a description: the sentences that fit, or the words.
func about(text string) string {
	const most = 240
	text = strings.Join(strings.Fields(text), " ")
	r := []rune(text)
	if len(r) <= most {
		return text
	}
	cut := string(r[:most])
	if i := strings.LastIndex(cut, ". "); i > most/4 {
		return cut[:i+1]
	}
	if i := strings.LastIndexByte(cut, ' '); i > 0 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:") + "…"
}

// parse reads what Grype found, one hole once whatever number of packages
// have it.
func parse(r io.Reader) (*agentv1.ScanImageReply, error) {
	var doc struct {
		Matches []struct {
			Vulnerability struct {
				ID             string            `json:"id"`
				DataSource     string            `json:"dataSource"`
				Severity       string            `json:"severity"`
				Description    string            `json:"description"`
				KnownExploited []json.RawMessage `json:"knownExploited"`
				Fix            struct {
					Versions []string `json:"versions"`
					State    string   `json:"state"`
				} `json:"fix"`
			} `json:"vulnerability"`
			Related []struct {
				Description string `json:"description"`
			} `json:"relatedVulnerabilities"`
			MatchDetails []struct {
				Fix *struct {
					SuggestedVersion string `json:"suggestedVersion"`
				} `json:"fix"`
			} `json:"matchDetails"`
			Artifact struct {
				Name    string `json:"name"`
				Version string `json:"version"`
				Type    string `json:"type"`
			} `json:"artifact"`
		} `json:"matches"`
		Descriptor struct {
			DB struct {
				Status struct {
					Built time.Time `json:"built"`
				} `json:"status"`
			} `json:"db"`
		} `json:"descriptor"`
	}
	if err := json.NewDecoder(r).Decode(&doc); err != nil {
		return nil, err
	}
	if doc.Matches == nil {
		return nil, errors.New("it is not what the scanner writes")
	}
	byID := map[string]*agentv1.ImageHole{}
	out := &agentv1.ScanImageReply{}
	for _, m := range doc.Matches {
		v := m.Vulnerability
		severity := strings.ToLower(v.Severity)
		switch severity {
		case "negligible":
			severity = "low"
		case "critical", "high", "medium", "low":
		default:
			severity = "unknown"
		}
		h := byID[v.ID]
		if h == nil {
			h = &agentv1.ImageHole{Id: v.ID, Severity: severity}
			byID[v.ID] = h
			out.Holes = append(out.Holes, h)
		}
		if rank(severity) < rank(h.Severity) {
			h.Severity = severity
		}
		if h.Url == "" && strings.HasPrefix(v.DataSource, "https://") {
			h.Url = v.DataSource
		}
		if h.About == "" {
			h.About = about(v.Description)
		}
		for _, r := range m.Related {
			if h.About == "" {
				h.About = about(r.Description)
			}
		}
		h.Attacked = h.Attacked || len(v.KnownExploited) > 0
		p := &agentv1.HolePackage{Name: m.Artifact.Name, Version: m.Artifact.Version, Kind: m.Artifact.Type}
		if v.Fix.State == "fixed" && len(v.Fix.Versions) > 0 {
			p.FixedIn = v.Fix.Versions[0]
			for _, d := range m.MatchDetails {
				if d.Fix != nil && d.Fix.SuggestedVersion != "" {
					p.FixedIn = d.Fix.SuggestedVersion
					break
				}
			}
		}
		if !slices.ContainsFunc(h.Packages, func(o *agentv1.HolePackage) bool {
			return o.Name == p.Name && o.Version == p.Version && o.Kind == p.Kind
		}) {
			h.Packages = append(h.Packages, p)
		}
	}
	slices.SortStableFunc(out.Holes, func(a, b *agentv1.ImageHole) int {
		if d := rank(a.Severity) - rank(b.Severity); d != 0 {
			return d
		}
		if a.Attacked != b.Attacked {
			if a.Attacked {
				return -1
			}
			return 1
		}
		return strings.Compare(b.Id, a.Id) // the newest first
	})
	out.Total = uint32(len(out.Holes))
	out.Holes = out.Holes[:min(len(out.Holes), MaxHoles)]
	for _, h := range out.Holes {
		h.Packages = h.Packages[:min(len(h.Packages), 50)]
	}
	if built := doc.Descriptor.DB.Status.Built; !built.IsZero() {
		out.ListBuiltAt = timestamppb.New(built)
	}
	return out, nil
}
