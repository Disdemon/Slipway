package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// manifestTypes are the manifests BuildKit and Docker push.
var manifestTypes = []string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}

// kept is what of the registry stays.
type kept struct {
	// images in use, as repository:tag.
	images map[string]bool
	// workloads of the services there are; nil when nobody said.
	workloads map[string]bool
}

func keeping(b *agentv1.BuilderSettings) kept {
	k := kept{images: map[string]bool{}}
	for _, img := range b.GetKeepImages() {
		if name, ok := strings.CutPrefix(img, workload.BuiltImageRegistry+"/"); ok {
			k.images[name] = true
		}
	}
	if b.GetExisting() != nil {
		k.workloads = map[string]bool{}
		for _, name := range b.GetExisting().GetNames() {
			k.workloads[name] = true
		}
	}
	return k
}

// expired returns the tags of a repository to delete: all builds but the
// Keep newest, or all of a service that is gone, except those in use. Tags
// that are not builds stay.
func expired(repo string, tags []string, keep kept) []string {
	newest := Keep
	if keep.workloads != nil && !keep.workloads[repo] {
		newest = 0
	}
	type build struct {
		tag    string
		number int
	}
	var builds []build
	for _, t := range tags {
		if n, ok := buildNumber(t); ok {
			builds = append(builds, build{t, n})
		}
	}
	sort.Slice(builds, func(i, j int) bool { return builds[i].number > builds[j].number })
	var out []string
	for i, b := range builds {
		if i < newest || keep.images[repo+":"+b.tag] {
			continue
		}
		out = append(out, b.tag)
	}
	sort.Strings(out)
	return out
}

// buildNumber reads the build number from a tag such as b12-0123456789ab.
func buildNumber(tag string) (int, bool) {
	rest, ok := strings.CutPrefix(tag, "b")
	if !ok {
		return 0, false
	}
	num, _, ok := strings.Cut(rest, "-")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(num)
	return n, err == nil && n > 0
}

// collectTimeout bounds a clean-up: builds that want to push wait for it.
const collectTimeout = 30 * time.Minute

// Pushing keeps the clean-up away while a build pushes, which could lose
// layers of the image to it, and waits for one that is under way, after
// calling waiting. The caller calls done once it has pushed.
func (r *Registry) Pushing(ctx context.Context, waiting func()) (done func(), err error) {
	if done, ok := r.alone(); ok {
		return done, nil
	}
	waiting()
	r.pushes.Add(1) // the clean-up stops at its next step
	defer r.pushes.Add(-1)
	select {
	case r.turn() <- struct{}{}:
		return func() { <-r.turn() }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// alone is for a push or a clean-up, if neither goes on.
func (r *Registry) alone() (done func(), ok bool) {
	select {
	case r.turn() <- struct{}{}:
		return func() { <-r.turn() }, true
	default:
		return nil, false
	}
}

// turn holds a token while an image is pushed, or the clean-up runs.
func (r *Registry) turn() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.busy == nil {
		r.busy = make(chan struct{}, 1)
	}
	return r.busy
}

// cleanUp deletes old images in the background if it is time and no build
// pushes: it can take long, and deploys do not wait for it.
func (r *Registry) cleanUp(ctx context.Context, address string, builder *agentv1.BuilderSettings) {
	if r.now().Sub(r.lastGC) < gcEvery {
		return
	}
	done, ok := r.alone()
	if !ok {
		return
	}
	// Tried again in an hour, failed or not.
	r.lastGC = r.now()
	go func() {
		defer done()
		ctx, cancel := context.WithTimeout(ctx, collectTimeout)
		defer cancel()
		if err := r.collect(ctx, address, keeping(builder)); err != nil && ctx.Err() == nil {
			r.Log.Warn("registry retention", "err", err)
		}
	}()
}

// collect deletes the images past retention and frees their space. It runs
// only while no build pushes, and stops between two images when one wants to:
// the next clean-up goes on from there. Freeing the space is one step.
func (r *Registry) collect(ctx context.Context, address string, keep kept) error {
	c, err := r.client()
	if err != nil {
		return err
	}
	base := "https://" + address + "/v2/"
	repos, err := repositories(ctx, c, base)
	if err != nil {
		return err
	}
	deleted := 0
	for _, repo := range repos {
		n, err := deleteExpired(ctx, c, base, repo, keep, r.pushWaits)
		r.unfreed = r.unfreed || n > 0
		if err != nil {
			return err
		}
		deleted += n
	}
	if !r.unfreed || r.pushWaits() {
		return nil
	}
	containers, err := r.Docker.ListContainers(ctx, map[string]string{labelManaged: "true", LabelRegistry: r.NodeID, labelSide: "push"})
	if err != nil || len(containers) == 0 {
		return err
	}
	var out strings.Builder
	code, err := r.Docker.Exec(ctx, containers[0].ID,
		[]string{"registry", "garbage-collect", "--delete-untagged", "/etc/distribution/config.yml"}, nil, io.Discard, &out)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("garbage-collect exited with code %d: %s", code, strings.TrimSpace(out.String()))
	}
	r.unfreed = false
	r.Log.Info("old images deleted from the registry", "images", deleted)
	return nil
}

// pushWaits reports whether a build waits for the clean-up to push.
func (r *Registry) pushWaits() bool { return r.pushes.Load() > 0 }

// deleteExpired deletes a repository's images past retention, and returns how
// many. Two builds of the same code are one image with two tags, and deleting
// it takes every tag along: one that a kept tag names stays. It stops early
// when stop says so.
func deleteExpired(ctx context.Context, c *http.Client, base, repo string, keep kept, stop func() bool) (int, error) {
	if stop() {
		return 0, nil
	}
	var list struct {
		Tags []string `json:"tags"`
	}
	if err := getJSON(ctx, c, base+repo+"/tags/list", &list); err != nil {
		return 0, err
	}
	old := expired(repo, list.Tags, keep)
	if len(old) == 0 {
		return 0, nil
	}
	skip := map[string]bool{"": true} // by digest; "" is a tag that is gone
	for _, tag := range list.Tags {
		if slices.Contains(old, tag) {
			continue
		}
		digest, err := digestOf(ctx, c, base, repo, tag)
		if err != nil {
			return 0, fmt.Errorf("look up %s:%s: %w", repo, tag, err)
		}
		skip[digest] = true
	}
	deleted := 0
	for _, tag := range old {
		if stop() {
			return deleted, nil
		}
		digest, err := digestOf(ctx, c, base, repo, tag)
		if err != nil {
			return deleted, fmt.Errorf("look up %s:%s: %w", repo, tag, err)
		}
		if skip[digest] {
			continue
		}
		if err := deleteManifest(ctx, c, base, repo, digest); err != nil {
			return deleted, fmt.Errorf("delete %s:%s: %w", repo, tag, err)
		}
		skip[digest] = true
		deleted++
	}
	return deleted, nil
}

// catalogPage is how many repositories one catalog request asks for: the
// registry refuses more than 1000.
const catalogPage = 1000

// repositories lists the registry's repositories, a page at a time.
func repositories(ctx context.Context, c *http.Client, base string) ([]string, error) {
	var all []string
	last := ""
	for {
		u := base + "_catalog?n=" + strconv.Itoa(catalogPage)
		if last != "" {
			u += "&last=" + url.QueryEscape(last)
		}
		var page struct {
			Repositories []string `json:"repositories"`
		}
		if err := getJSON(ctx, c, u, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Repositories...)
		if len(page.Repositories) < catalogPage {
			return all, nil
		}
		last = page.Repositories[len(page.Repositories)-1]
	}
}

func getJSON(ctx context.Context, c *http.Client, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
}

// digestOf is the digest of the manifest a tag names, or "" if there is no
// such tag any more.
func digestOf(ctx context.Context, c *http.Client, base, repo, tag string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, base+repo+"/manifests/"+url.PathEscape(tag), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", strings.Join(manifestTypes, ", "))
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", nil
	}
	digest := resp.Header.Get("Docker-Content-Digest")
	if resp.StatusCode != http.StatusOK || digest == "" {
		return "", fmt.Errorf("the registry answered %s", resp.Status)
	}
	return digest, nil
}

// deleteManifest deletes a manifest by its digest, and with it every tag that
// names it.
func deleteManifest(ctx context.Context, c *http.Client, base, repo, digest string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, base+repo+"/manifests/"+digest, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("delete the manifest: %s", resp.Status)
	}
	return nil
}

// Remote is where an image DokForge built lives in the registry at address.
func Remote(address, image string) string {
	return address + "/" + strings.TrimPrefix(image, workload.BuiltImageRegistry+"/")
}

var _ Docker = (*docker.Client)(nil)
