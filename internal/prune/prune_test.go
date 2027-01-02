package prune

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
)

var now = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

func old() int64 { return now.Add(-48 * time.Hour).Unix() }

func TestCanonical(t *testing.T) {
	for in, want := range map[string][]string{
		"nginx":                               {"nginx:latest"},
		"nginx:alpine":                        {"nginx:alpine"},
		"docker.io/library/nginx:1.27":        {"nginx:1.27"},
		"docker.io/grafana/grafana":           {"grafana/grafana:latest"},
		"ghcr.io/org/app:v1":                  {"ghcr.io/org/app:v1"},
		"localhost:5000/app":                  {"localhost:5000/app:latest"},
		"postgres:17@sha256:abc":              {"postgres:17", "postgres@sha256:abc"},
		"ghcr.io/org/app@sha256:def":          {"ghcr.io/org/app@sha256:def"},
		"dokforge.local/shop-web:b3-0123abcd": {"dokforge.local/shop-web:b3-0123abcd"},
	} {
		if got := Canonical(in); !slices.Equal(got, want) {
			t.Errorf("Canonical(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPlan(t *testing.T) {
	images := []docker.Image{
		// Built, not running, not kept: goes.
		{ID: "built-old", RepoTags: []string{"dokforge.local/web:b1-aaa"}, Created: old()},
		// Built, but one of the last deploys: stays.
		{ID: "built-kept", RepoTags: []string{"dokforge.local/web:b2-bbb"}, Created: old()},
		// Built and running: stays.
		{ID: "built-running", RepoTags: []string{"dokforge.local/web:b3-ccc"}, Created: old()},
		// Built minutes ago, no deploy names it yet: stays.
		{ID: "built-new", RepoTags: []string{"dokforge.local/web:b4-ddd"}, Created: now.Add(-time.Minute).Unix()},
		// Pulled for an old deploy: goes.
		{ID: "pg16", RepoTags: []string{"postgres:16"}, Created: old()},
		// Pulled by digest, as templates pin them: goes.
		{ID: "pinned", RepoDigests: []string{"grafana/grafana@sha256:111"}, Created: old()},
		// The user's own image: stays.
		{ID: "mine", RepoTags: []string{"my/tool:1"}, Created: old()},
		// Ours and the user's name on one image: only ours goes.
		{ID: "shared", RepoTags: []string{"redis:7", "my/redis:prod"}, Created: old()},
		// Untagged: not ours to judge.
		{ID: "dangling", RepoTags: []string{"<none>:<none>"}, RepoDigests: []string{"<none>@<none>"}, Created: old()},
		// Kept by its digest though deployed by tag elsewhere: stays.
		{ID: "kept-digest", RepoTags: []string{"caddy:2"}, RepoDigests: []string{"caddy@sha256:999"}, Created: old()},
	}
	containers := []docker.Container{{ImageID: "built-running"}}
	settings := &agentv1.ImageSettings{
		Keep:  []string{"dokforge.local/web:b2-bbb", "caddy:2@sha256:999"},
		Known: []string{"docker.io/library/postgres:16", "grafana/grafana:13@sha256:111", "redis:7", "caddy:2"},
	}
	var got []string
	for _, r := range Plan(images, containers, settings, now) {
		got = append(got, r.ImageID+" "+r.Ref)
	}
	want := []string{
		"built-old dokforge.local/web:b1-aaa",
		"pg16 postgres:16",
		"pinned grafana/grafana@sha256:111",
		"shared redis:7",
	}
	if !slices.Equal(got, want) {
		t.Errorf("Plan = %q\nwant %q", got, want)
	}
}

type fakeDocker struct {
	images     []docker.Image
	containers []docker.Container
	deleted    []string
	conflict   map[string]bool
	fail       map[string]bool
}

func (f *fakeDocker) ListImages(context.Context) ([]docker.Image, error) { return f.images, nil }
func (f *fakeDocker) ListAllContainers(context.Context) ([]docker.Container, error) {
	return f.containers, nil
}

func (f *fakeDocker) DeleteImage(_ context.Context, ref string) ([]string, error) {
	if f.conflict[ref] {
		return nil, fmt.Errorf("%w: image is being used", docker.ErrConflict)
	}
	if f.fail[ref] {
		return nil, errors.New("disk on fire")
	}
	f.deleted = append(f.deleted, ref)
	for _, img := range f.images {
		if slices.Contains(img.RepoTags, ref) || slices.Contains(img.RepoDigests, ref) {
			// Deleted once its last name goes.
			left := 0
			for _, n := range append(slices.Clone(img.RepoTags), img.RepoDigests...) {
				if !slices.Contains(f.deleted, n) {
					left++
				}
			}
			if left == 0 {
				return []string{img.ID}, nil
			}
		}
	}
	return nil, nil
}

func TestPrune(t *testing.T) {
	d := &fakeDocker{
		images: []docker.Image{
			{ID: "a", RepoTags: []string{"dokforge.local/web:b1-aaa"}, Created: old(), Size: 500, SharedSize: 200},
			{ID: "b", RepoTags: []string{"dokforge.local/web:b2-bbb"}, Created: old(), Size: 400, SharedSize: -1},
			{ID: "c", RepoTags: []string{"dokforge.local/web:b3-ccc"}, Created: old(), Size: 100},
			{ID: "d", RepoTags: []string{"dokforge.local/web:b4-ddd"}, Created: old(), Size: 100},
		},
		conflict: map[string]bool{"dokforge.local/web:b3-ccc": true},
		fail:     map[string]bool{"dokforge.local/web:b4-ddd": true},
	}
	var reports []*agentv1.PruneReport
	file := filepath.Join(t.TempDir(), "last-prune.json")
	settings := &agentv1.ImageSettings{}
	p := &Pruner{
		Docker:   d,
		Settings: func() *agentv1.ImageSettings { return settings },
		OnReport: func(r *agentv1.PruneReport) { reports = append(reports, r) },
		File:     file,
		Now:      func() time.Time { return now },
	}
	r := p.Prune(context.Background(), TriggerRequest)
	if r.GetImagesRemoved() != 2 || r.GetBytesFreed() != 300+400 {
		t.Errorf("removed %d images, %d bytes; want 2 images, 700 bytes", r.GetImagesRemoved(), r.GetBytesFreed())
	}
	// The one in use is skipped quietly; the one that failed is reported.
	if r.GetError() != "delete dokforge.local/web:b4-ddd: disk on fire" {
		t.Errorf("error = %q", r.GetError())
	}
	if r.GetTrigger() != TriggerRequest || !r.GetTime().AsTime().Equal(now) {
		t.Errorf("report = %v", r)
	}
	if len(reports) != 1 || p.Last() != r {
		t.Errorf("reports = %v, last = %v", reports, p.Last())
	}

	// The report outlives a restart.
	again := &Pruner{File: file}
	again.Load()
	if again.Last().GetImagesRemoved() != 2 || again.Last().GetTrigger() != TriggerRequest {
		t.Errorf("loaded %v", again.Last())
	}

	// Without settings from dokd, nothing goes and nothing is recorded.
	p.Settings = func() *agentv1.ImageSettings { return nil }
	d.deleted = nil
	r = p.Prune(context.Background(), TriggerDaily)
	if r.GetError() == "" || len(d.deleted) != 0 || len(reports) != 1 || p.Last().GetTrigger() != TriggerRequest {
		t.Errorf("without settings: report %v, deleted %v, %d reports", r, d.deleted, len(reports))
	}
}

func TestSummarize(t *testing.T) {
	var errs []error
	for i := range 5 {
		errs = append(errs, fmt.Errorf("e%d", i))
	}
	if got := summarize(errs).Error(); got != "e0\ne1\ne2 (and 2 more)" {
		t.Errorf("summarize = %q", got)
	}
	if summarize(nil) != nil {
		t.Error("summarize(nil) != nil")
	}
}
