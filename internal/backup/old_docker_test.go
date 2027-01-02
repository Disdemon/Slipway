package backup

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

// TestCopyOldInDocker copies files between real volumes with the image that is
// used for it, and finishes a copy that was interrupted. It needs Docker, so it
// runs only with DOKFORGE_DOCKER_TESTS=1, as in CI.
func TestCopyOldInDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to copy files in Docker")
	}
	dc, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := dc.PullImage(ctx, HelperImage); err != nil {
		t.Fatal(err)
	}
	theirs := docker.Mount{Type: "bind", Source: t.TempDir(), Target: "/theirs"}
	const volume, workload = "dokforge-test-old-copy", "test-old-copy"
	// The app is a container that waits, with the volume it writes to.
	app, err := dc.CreateContainer(ctx, "dokforge-test-old-copy-app", docker.ContainerConfig{Image: HelperImage, Cmd: []string{"sleep", "600"},
		Labels:     map[string]string{reconcile.LabelWorkload: workload},
		HostConfig: docker.HostConfig{Mounts: []docker.Mount{theirs, {Type: "volume", Source: volume, Target: "/mine"}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dc.RemoveContainer(context.Background(), app) }()
	if err := dc.StartContainer(ctx, app); err != nil {
		t.Fatal(err)
	}
	sh := func(cmd string) string {
		t.Helper()
		var out strings.Builder
		if code, err := dc.Exec(ctx, app, []string{"sh", "-c", cmd}, nil, &out, &out); err != nil || code != 0 {
			t.Fatalf("%s: %d %v %s", cmd, code, err, &out)
		}
		return strings.TrimSpace(out.String())
	}
	// The container's own user wrote these, and has to take them away again.
	defer func() {
		var out strings.Builder
		_ = dc.StartContainer(context.Background(), app)
		_, _ = dc.Exec(context.Background(), app, []string{"sh", "-c", "find /theirs /mine -mindepth 1 -delete"}, nil, &out, &out)
	}()
	sh(`echo old > /mine/gone; mkdir -p /theirs/sub; echo hi > /theirs/sub/a; echo h > "/theirs/.hidden one"; ln -s sub/a /theirs/link; chown -R 70:70 /theirs; chmod 700 /theirs; chmod 640 /theirs/sub/a`)
	r := &Runner{Docker: dc, TempDir: t.TempDir(), Pauses: &reconcile.Pauses{}}
	look := `cd /mine && stat -c '%n %u:%g %a' . sub/a && readlink link && cat sub/a '.hidden one' && ls -A | wc -l`
	const want = ". 70:70 700\nsub/a 70:70 640\nsub/a\nhi\nh\n3"
	for range 2 {
		if err := r.CopyOld(ctx, workload, []OldFolder{{From: theirs, Volume: volume}}, ""); err != nil {
			t.Fatal(err)
		}
		if got := sh(look); got != want {
			t.Errorf("after the copy:\n%s", got)
		}
	}
	// As if it had been interrupted once all was there.
	sh(`cd /mine && mkdir -p .dokforge-copy/new && mv sub .dokforge-copy/new/ && chown 70:70 .dokforge-copy/new && chmod 700 .dokforge-copy/new &&
		mv link '.hidden one' .dokforge-copy/new/ && echo old > gone && touch .dokforge-copy/ready`)
	d, err := r.volumeDocker()
	if err != nil {
		t.Fatal(err)
	}
	if code, logs, err := r.runOldCopy(ctx, d, workload, "settle", nil, []string{volume}); err != nil || code != 0 {
		t.Fatalf("exit %d %v: %s", code, err, logs)
	}
	if got := sh(look); got != want {
		t.Errorf("after it was settled:\n%s", got)
	}
}
