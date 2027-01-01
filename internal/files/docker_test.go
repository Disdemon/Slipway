package files

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
)

// TestInDocker does the same in containers with GNU's tools and with
// BusyBox's, run the way a server does. It needs Docker, so it runs only
// with DOKFORGE_DOCKER_TESTS=1, as in CI.
func TestInDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to look at files in Docker")
	}
	dc, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	start := func(t *testing.T, name, image string, cmd []string) (context.Context, Run) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		t.Cleanup(cancel)
		if err := dc.PullImage(ctx, image); err != nil {
			t.Fatal(err)
		}
		id, err := dc.CreateContainer(ctx, "dokforge-test-files-"+name, docker.ContainerConfig{Image: image, Cmd: cmd})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = dc.RemoveContainer(context.Background(), id) })
		if err := dc.StartContainer(ctx, id); err != nil {
			t.Fatal(err)
		}
		return ctx, func(ctx context.Context, cmd []string, in io.Reader, out io.Writer) (int, error) {
			x, err := dc.StartInteractive(ctx, id, docker.InteractiveOptions{Cmd: cmd})
			if err != nil {
				return 0, err
			}
			defer x.Close()
			go func() {
				_, _ = io.Copy(x, in)
				_ = x.CloseInput()
			}()
			if _, err := io.Copy(out, x); err != nil {
				return 0, err
			}
			return x.Wait(ctx)
		}
	}

	for name, image := range map[string]string{"gnu": "debian:bookworm-slim", "busybox": "alpine:3.22"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, run := start(t, name, image, []string{"sleep", "600"})
			var out strings.Builder
			if _, err := run(ctx, []string{"/bin/sh", "-c", "mkdir -p /srv/try && echo made"}, strings.NewReader(""), &out); err != nil || out.String() != "made\n" {
				t.Fatalf("%q, %v", out.String(), err)
			}
			try(t, run, "/srv/try")

			// What nobody may do to a container's own folders.
			var e *Error
			for _, p := range []string{"/etc", "/srv/../etc", "/usr/"} {
				if err := Delete(ctx, run, p, nil); !errors.As(err, &e) || e.Code != CodeInvalid {
					t.Errorf("delete %s: %v", p, err)
				}
				if err := Move(ctx, run, p, "/srv/moved", nil); !errors.As(err, &e) || e.Code != CodeInvalid {
					t.Errorf("move %s: %v", p, err)
				}
			}
			l, err := List(ctx, run, "/")
			if err != nil || l.Path != "/" || len(l.Entries) < 10 || l.Entries[0].Owner != "root" {
				t.Errorf("/: %+v, %v", l, err)
			}
			// With no path, where the app starts.
			if l, err := List(ctx, run, ""); err != nil || l.Path != "/" {
				t.Errorf("the start: %+v, %v", l, err)
			}
		})
	}

	// An image with nothing but its program.
	t.Run("no shell", func(t *testing.T) {
		t.Parallel()
		ctx, run := start(t, "none", "traefik/whoami:v1.11", nil)
		var e *Error
		if _, err := List(ctx, run, "/"); !errors.As(err, &e) || !strings.Contains(e.Message, "no shell") {
			t.Errorf("list: %v", err)
		}
	})

	// A user who may not see or change everything is told so.
	t.Run("another user", func(t *testing.T) {
		t.Parallel()
		ctx, run := start(t, "user", "alpine:3.22", []string{"sh", "-c", "mkdir -p /srv/shut && chmod 700 /srv/shut && touch /srv/mine && chmod 600 /srv/mine && sleep 600"})
		as := func(ctx context.Context, cmd []string, in io.Reader, out io.Writer) (int, error) {
			return run(ctx, append([]string{"/bin/su", "-s", "/bin/sh", "-c", cmd[2], "nobody"}, cmd[3:]...), in, out)
		}
		time.Sleep(time.Second)
		var e *Error
		for what, err := range map[string]error{
			"open a folder": func() error { _, err := List(ctx, as, "/srv/shut"); return err }(),
			"read a file":   func() error { _, err := Read(ctx, as, "/srv/mine"); return err }(),
			"change a file": func() error {
				_, err := Write(ctx, as, "/srv/mine", AnyVersion, 1, strings.NewReader("x"))
				return err
			}(),
			"make a file": func() error {
				_, err := Write(ctx, as, "/srv/new", NewFile, 1, strings.NewReader("x"))
				return err
			}(),
		} {
			if !errors.As(err, &e) || e.Code != CodeDenied {
				t.Errorf("%s: %v", what, err)
			}
		}
	})
}
