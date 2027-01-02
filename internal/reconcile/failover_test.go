package reconcile

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/failover"
)

func TestAskPatroni(t *testing.T) {
	primary := http.StatusOK
	self := `{"state":"running","role":"primary","timeline":3}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/patroni":
			_, _ = w.Write([]byte(self))
		case "/primary":
			w.WriteHeader(primary)
		case "/cluster":
			_, _ = w.Write([]byte(`{"members":[{"name":"db-copy-2","role":"sync_standby","state":"streaming","lag":40000000},
				{"name":"db-copy-1","role":"leader","state":"running"},{"name":"db-copy-3","role":"replica","state":"starting","lag":"unknown"}]}`))
		}
	}))
	got := askPatroni(context.Background(), srv.URL)
	if !got.GetMain() || got.GetTimeline() != 3 || got.GetState() != "running" || len(got.GetMembers()) != 3 {
		t.Fatalf("%v", got)
	}
	// By name, and only about how far behind.
	if m := got.GetMembers(); m[0].GetRole() != "leader" || m[1].GetBehindBytes() != 32<<20 || m[2].GetBehindBytes() != -1 {
		t.Fatalf("members %v", m)
	}
	primary, self = http.StatusServiceUnavailable, `{"state":"running","role":"replica","replication_state":"streaming"}`
	if got = askPatroni(context.Background(), srv.URL); got.GetMain() || got.GetState() != "streaming" {
		t.Fatalf("second copy %v", got)
	}
	srv.Close()
	if got = askPatroni(context.Background(), srv.URL); got.GetError() == "" || got.GetMain() || strings.Contains(got.GetError(), "127.0.0.1") {
		t.Fatalf("gone: %v", got)
	}
	for n, want := range map[int64]int64{0: 0, 16<<20 - 1: 0, 16 << 20: 16 << 20, 33 << 20: 32 << 20} {
		if about(n) != want {
			t.Errorf("about(%d) = %d, want %d", n, about(n), want)
		}
	}
}

// makerRuntime makes images beside what fakeRuntime does.
type makerRuntime struct {
	Runtime
	have      map[string]bool
	exit      int
	made      docker.ContainerConfig
	committed []string
	removed   []string
}

func (m *makerRuntime) ImageExists(_ context.Context, ref string) (bool, error) {
	return m.have[ref], nil
}
func (m *makerRuntime) CreateContainer(_ context.Context, _ string, cfg docker.ContainerConfig) (string, error) {
	m.made = cfg
	return "0123456789abcdef", nil
}
func (m *makerRuntime) StartContainer(context.Context, string) error { return nil }
func (m *makerRuntime) WaitContainer(context.Context, string) (int, error) {
	return m.exit, nil
}
func (m *makerRuntime) RemoveContainerVolumes(_ context.Context, id string) error {
	m.removed = append(m.removed, id)
	return nil
}
func (m *makerRuntime) CommitContainer(_ context.Context, _, target string, entrypoint, cmd []string) error {
	m.committed = append([]string{target}, append(entrypoint, cmd...)...)
	return nil
}

func TestMakeFailoverImage(t *testing.T) {
	image := failover.Image("17.6", "trixie")
	rt := &makerRuntime{have: map[string]bool{"postgres:17.6-trixie": true}}
	w := &Workloads{Runtime: rt, Log: slog.New(slog.DiscardHandler)}
	base, ok := failover.BaseImage(image)
	if !ok {
		t.Fatal(image)
	}
	if err := w.makeFailoverImage(context.Background(), image, base); err != nil {
		t.Fatal(err)
	}
	if rt.made.Image != "postgres:17.6-trixie" || rt.made.User != "root" || len(rt.made.Labels) != 0 {
		t.Fatalf("container %+v", rt.made)
	}
	if want := []string{image, "docker-entrypoint.sh", "postgres"}; !slices.Equal(rt.committed, want) {
		t.Fatalf("committed %q", rt.committed)
	}
	if len(rt.removed) != 2 { // a leftover, and its own
		t.Fatalf("removed %q", rt.removed)
	}
	rt.exit, rt.committed = 100, nil
	if err := w.makeFailoverImage(context.Background(), image, base); err == nil || !strings.Contains(err.Error(), "exit code 100") || rt.committed != nil {
		t.Fatalf("%v, committed %q", err, rt.committed)
	}
}
