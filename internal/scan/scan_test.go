package scan

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
)

const found = `{"matches": [
 {"vulnerability": {"id": "CVE-2024-1", "dataSource": "https://example.org/CVE-2024-1", "severity": "High", "fix": {"versions": ["1.2", "2.0"], "state": "fixed"}},
  "matchDetails": [{"fix": {"suggestedVersion": "2.0"}}], "artifact": {"name": "libssl", "version": "1.1", "type": "apk"}},
 {"vulnerability": {"id": "CVE-2024-1", "dataSource": "https://example.org/CVE-2024-1", "severity": "Critical", "fix": {"versions": [], "state": "not-fixed"}},
  "artifact": {"name": "libcrypto", "version": "1.1", "type": "apk"}},
 {"vulnerability": {"id": "CVE-2024-1", "severity": "High", "fix": {"versions": ["1.2"], "state": "fixed"}},
  "artifact": {"name": "libssl", "version": "1.1", "type": "apk"}},
 {"vulnerability": {"id": "CVE-2023-9", "dataSource": "javascript:alert(1)", "severity": "Negligible", "fix": {"versions": [], "state": "wont-fix"}},
  "artifact": {"name": "tar", "version": "1", "type": "deb"}},
 {"vulnerability": {"id": "CVE-2025-7", "severity": "Critical", "description": "App lets\n anyone in.", "knownExploited": [{"cve": "CVE-2025-7"}], "fix": {"versions": ["3"], "state": "fixed"}},
  "artifact": {"name": "app", "version": "2", "type": "npm"}}],
 "descriptor": {"db": {"status": {"built": "2026-12-27T06:18:46Z"}}}}`

func TestAbout(t *testing.T) {
	long := strings.Repeat("word ", 80)
	for in, want := range map[string]string{
		" A hole\n\n in  it. ":                "A hole in it.",
		"It is " + long:                       "It is " + strings.TrimSpace(strings.Repeat("word ", 46)) + "…",
		strings.Repeat("a", 90) + ". " + long: strings.Repeat("a", 90) + ".",
	} {
		if got := about(in); got != want {
			t.Errorf("about(%.20q) = %q, want %q", in, got, want)
		}
	}
}

func TestParse(t *testing.T) {
	out, err := parse(strings.NewReader(found))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range out.Holes {
		s := h.Id + " " + h.Severity
		if h.About != "" {
			s += " (" + h.About + ")"
		}
		if h.Attacked {
			s += " attacked"
		}
		for _, p := range h.Packages {
			s += " " + p.Name + "@" + p.Version + ">" + p.FixedIn
		}
		got = append(got, s)
	}
	want := []string{"CVE-2025-7 critical (App lets anyone in.) attacked app@2>3", "CVE-2024-1 critical libssl@1.1>2.0 libcrypto@1.1>", "CVE-2023-9 low tar@1>"}
	if !slices.Equal(got, want) {
		t.Errorf("holes = %q", got)
	}
	if out.Total != 3 || out.Holes[2].Url != "" || out.ListBuiltAt.AsTime().Day() != 27 {
		t.Errorf("answer = %v", out)
	}
	for _, bad := range []string{"", "{}", `{"matches": 1}`} {
		if _, err := parse(strings.NewReader(bad)); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
}

// fakeDocker plays Grype: a container with a command that writes what it
// found where it is told to.
type fakeDocker struct {
	Runtime
	made    []docker.ContainerConfig
	removed int
	codes   map[string]int // by what Grype is asked to do
	dir     string
}

func (d *fakeDocker) ImageExists(context.Context, string) (bool, error) { return true, nil }
func (d *fakeDocker) ImageID(context.Context, string) (string, int64, error) {
	return "sha256:abc", 1 << 30, nil
}
func (d *fakeDocker) SaveImage(_ context.Context, _ string, w io.Writer) error {
	_, err := io.WriteString(w, "image")
	return err
}
func (d *fakeDocker) ListContainers(context.Context, map[string]string) ([]docker.Container, error) {
	return nil, nil
}
func (d *fakeDocker) CreateContainer(_ context.Context, _ string, cfg docker.ContainerConfig) (string, error) {
	d.made = append(d.made, cfg)
	return "c", nil
}
func (d *fakeDocker) StartContainer(context.Context, string) error { return nil }
func (d *fakeDocker) WaitContainer(context.Context, string) (int, error) {
	cmd := d.made[len(d.made)-1].Cmd
	if code := d.codes[cmd[0]]; code != 0 {
		return code, nil
	}
	if cmd[0] != "db" {
		return 0, os.WriteFile(filepath.Join(d.dir, "work", "holes.json"), []byte(found), 0o600)
	}
	return 0, os.WriteFile(filepath.Join(d.dir, "list", "x.db"), nil, 0o600)
}
func (d *fakeDocker) RemoveContainer(context.Context, string) error { d.removed++; return nil }
func (d *fakeDocker) Logs(context.Context, string, docker.LogOptions) (string, error) {
	return "2026-12-27T10:00:00.5Z one\n2026-12-27T10:00:01.5Z no route to host\n", nil
}

func newScanner(t *testing.T) (*Scanner, *fakeDocker) {
	d := &fakeDocker{dir: t.TempDir(), codes: map[string]int{}}
	return &Scanner{Docker: d, Dir: d.dir, Log: slog.New(slog.DiscardHandler),
		Ensure: func(context.Context, string, string) error { return nil },
		Disk:   func() (uint64, uint64) { return 0, 100 << 30 }}, d
}

func TestScan(t *testing.T) {
	s, d := newScanner(t)
	out, err := s.Scan(t.Context(), &agentv1.ScanImageRequest{Image: "shop:1"})
	if err != nil || out.Total != 3 || out.ImageId != "sha256:abc" {
		t.Fatalf("scan = %v, %v", out, err)
	}
	if len(d.made) != 2 || d.removed != 2 {
		t.Fatalf("made %d containers, removed %d", len(d.made), d.removed)
	}
	// What reads the image has no network, and cannot change the list.
	h := d.made[1].HostConfig
	if h.NetworkMode != "none" || !h.Mounts[0].ReadOnly || h.CapDrop[0] != "ALL" || h.Memory == 0 {
		t.Errorf("the image is read by %+v", h)
	}
	if _, err := os.Stat(filepath.Join(d.dir, "work")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the packed image stays: %v", err)
	}

	// An image that has not changed is not looked at again.
	out, err = s.Scan(t.Context(), &agentv1.ScanImageRequest{Image: "shop:1", KnownId: "sha256:abc"})
	if err != nil || !out.Unchanged || len(d.made) != 2 {
		t.Errorf("the same image: %v, %v, %d containers", out, err, len(d.made))
	}

	// The list from before does when a new one cannot be fetched.
	d.codes["db"] = 1
	if _, err = s.Scan(t.Context(), &agentv1.ScanImageRequest{Image: "shop:1"}); err != nil {
		t.Errorf("with the list from before: %v", err)
	}
}

func TestScanCannot(t *testing.T) {
	s, d := newScanner(t)
	d.codes["db"] = 1
	if _, err := s.Scan(t.Context(), &agentv1.ScanImageRequest{Image: "shop:1"}); err == nil || !strings.HasSuffix(err.Error(), "known holes: no route to host") {
		t.Errorf("without a list: %v", err)
	}
	d.codes["db"], d.codes["docker-archive:/work/image.tar"] = 0, 137
	if _, err := s.Scan(t.Context(), &agentv1.ScanImageRequest{Image: "shop:1"}); err == nil || !strings.Contains(err.Error(), "out of memory") {
		t.Errorf("without memory: %v", err)
	}
	made := len(d.made)
	s.Disk = func() (uint64, uint64) { return 99 << 30, 100 << 30 }
	if _, err := s.Scan(t.Context(), &agentv1.ScanImageRequest{Image: "shop:1"}); err == nil || !strings.Contains(err.Error(), "disk space") || len(d.made) != made {
		t.Errorf("on a full disk: %v", err)
	}
}

// TestScanDocker runs Grype itself on an old image, whose holes are known.
func TestScanDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_ROOT_TESTS") == "" {
		t.Skip("set DOKFORGE_ROOT_TESTS=1 to run against Docker, as root like the agent")
	}
	c, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	const image = "alpine:3.18.0"
	s := &Scanner{Docker: c, Dir: t.TempDir(), Log: slog.Default(), Disk: func() (uint64, uint64) { return 0, 0 },
		Ensure: func(ctx context.Context, image, _ string) error { return c.PullImage(ctx, image) }}
	out, err := s.Scan(t.Context(), &agentv1.ScanImageRequest{Image: image})
	if err != nil {
		t.Fatal(err)
	}
	fixable := 0
	for _, h := range out.Holes {
		for _, p := range h.Packages {
			if p.FixedIn != "" {
				fixable++
			}
		}
	}
	t.Logf("%s has %d holes, %d packages with a fix; list of %v", image, out.Total, fixable, out.ListBuiltAt.AsTime())
	if out.Total == 0 || fixable == 0 || out.ListBuiltAt == nil || out.ImageId == "" {
		t.Errorf("answer = %v", out)
	}
}
