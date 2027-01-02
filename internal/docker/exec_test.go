package docker

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func frame(stream byte, payload string) []byte {
	b := make([]byte, 8, 8+len(payload))
	b[0] = stream
	binary.BigEndian.PutUint32(b[4:], uint32(len(payload)))
	return append(b, payload...)
}

func TestExecDemuxesOutputAndReturnsExitCode(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.44/containers/bk/exec":
			var body struct {
				Cmd []string
				Env []string
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if strings.Join(body.Cmd, " ") != "buildctl build" || len(body.Env) != 1 || body.Env[0] != "TOKEN=s" {
				t.Errorf("exec body = %+v", body)
			}
			_, _ = io.WriteString(w, `{"Id":"ex1"}`)
		case "/v1.44/exec/ex1/start":
			w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
			_, _ = w.Write(frame(2, "#1 resolving\n"))
			_, _ = w.Write(frame(1, "TARBALL"))
			_, _ = w.Write(frame(2, "#2 done\n"))
			_, _ = w.Write(frame(1, "-END"))
		case "/v1.44/exec/ex1/json":
			_, _ = io.WriteString(w, `{"Running":false,"ExitCode":3}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	})
	var stdout, stderr bytes.Buffer
	code, err := c.Exec(context.Background(), "bk", []string{"buildctl", "build"}, []string{"TOKEN=s"}, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if code != 3 || stdout.String() != "TARBALL-END" || stderr.String() != "#1 resolving\n#2 done\n" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("load refused the image") }

func TestExecReturnsTheWriteError(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.44/containers/bk/exec":
			_, _ = io.WriteString(w, `{"Id":"ex1"}`)
		case "/v1.44/exec/ex1/start":
			_, _ = w.Write(frame(1, "TARBALL"))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	})
	_, err := c.Exec(context.Background(), "bk", []string{"true"}, nil, failingWriter{}, io.Discard)
	if err == nil || err.Error() != "load refused the image" {
		t.Fatalf("err = %v", err)
	}
}

func TestExecTruncatedStream(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.44/containers/bk/exec":
			_, _ = io.WriteString(w, `{"Id":"ex1"}`)
		case "/v1.44/exec/ex1/start":
			_, _ = w.Write(frame(1, "TARBALL")[:10])
		}
	})
	_, err := c.Exec(context.Background(), "bk", []string{"true"}, nil, io.Discard, io.Discard)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadImage(t *testing.T) {
	var got []byte
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.44/images/load" || r.Header.Get("Content-Type") != "application/x-tar" {
			t.Errorf("request = %s %s", r.URL, r.Header.Get("Content-Type"))
		}
		got, _ = io.ReadAll(r.Body)
		if string(got) == "bad" {
			_, _ = io.WriteString(w, `{"error":"unexpected EOF"}`)
			return
		}
		_, _ = io.WriteString(w, `{"stream":"Loaded image: dokforge.local/a:b1\n"}`)
	})
	if err := c.LoadImage(context.Background(), strings.NewReader("tar")); err != nil || string(got) != "tar" {
		t.Fatalf("err %v, body %q", err, got)
	}
	if err := c.LoadImage(context.Background(), strings.NewReader("bad")); err == nil || !strings.Contains(err.Error(), "unexpected EOF") {
		t.Fatalf("err = %v", err)
	}
}

func TestInfo(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"NCPU":8,"MemTotal":16000000000}`)
	})
	info, err := c.Info(context.Background())
	if err != nil || info.NCPU != 8 || info.MemTotal != 16000000000 {
		t.Fatalf("info %+v, err %v", info, err)
	}
}

func TestImagesDir(t *testing.T) {
	for name, c := range map[string]struct{ body, want string }{
		"Docker's own store": {`{"DockerRootDir":"/mnt/docker","DriverStatus":[["Backing Filesystem","extfs"]],"Containerd":{"Address":"/run/containerd/containerd.sock"}}`, "/mnt/docker"},
		"containerd's store": {`{"DockerRootDir":"/mnt/docker","DriverStatus":[["driver-type","io.containerd.snapshotter.v1"]],"Containerd":{"Address":"/run/containerd/containerd.sock"}}`, "/var/lib/containerd"},
		"its own containerd": {`{"DockerRootDir":"/mnt/docker","DriverStatus":[["driver-type","io.containerd.snapshotter.v1"]],"Containerd":{"Address":"/var/run/docker/containerd/containerd.sock"}}`, "/mnt/docker"},
		"nothing said of it": {`{"DockerRootDir":"/mnt/docker","DriverStatus":null}`, "/mnt/docker"},
	} {
		d := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, c.body) })
		info, err := d.Info(context.Background())
		if got := info.ImagesDir(); err != nil || got != c.want {
			t.Errorf("%s: images are in %q, want %q (%v)", name, got, c.want, err)
		}
	}
}

func TestListAndRemoveVolumes(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1.44/volumes":
			var filters map[string][]string
			if err := json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters); err != nil || len(filters["label"]) != 1 || filters["label"][0] != "dokforge.discard=true" {
				t.Errorf("filters = %q (%v)", r.URL.Query().Get("filters"), err)
			}
			_, _ = io.WriteString(w, `{"Volumes":[{"Name":"dokforge-shop-pr12-pg","Labels":{"dokforge.discard":"true"}}],"Warnings":null}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/v1.44/volumes/dokforge-gone":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"no such volume"}`)
		default:
			t.Errorf("request = %s %s", r.Method, r.URL)
		}
	})
	got, err := c.ListVolumes(context.Background(), map[string]string{"dokforge.discard": "true"})
	if err != nil || len(got) != 1 || got[0].Name != "dokforge-shop-pr12-pg" || got[0].Labels["dokforge.discard"] != "true" {
		t.Fatalf("ListVolumes = %+v, %v", got, err)
	}
	if err := c.RemoveVolume(context.Background(), "dokforge-gone"); err != nil {
		t.Fatalf("removing a missing volume: %v", err)
	}
}

func TestLogs(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.44/containers/web1/logs" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			return
		}
		q := r.URL.Query()
		if q.Get("tail") != "50" || q.Get("timestamps") != "1" || q.Get("stdout") != "1" || q.Get("stderr") != "1" {
			t.Errorf("query = %v", q)
		}
		_, _ = w.Write(frame(1, "2026-12-09T10:00:00Z listening on :8080\n"))
		_, _ = w.Write(frame(2, "2026-12-09T10:00:01Z panic: no DATABASE_URL\n"))
	})
	logs, err := c.Logs(context.Background(), "web1", LogOptions{Tail: 50})
	if err != nil {
		t.Fatal(err)
	}
	if logs != "2026-12-09T10:00:00Z listening on :8080\n2026-12-09T10:00:01Z panic: no DATABASE_URL\n" {
		t.Fatalf("logs = %q", logs)
	}
}

// Programs write bytes that are not text, which the protocol refuses.
func TestLogsAreText(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(frame(1, "caf\xe9 \xff\xfe ok\n"))
	})
	logs, err := c.Logs(context.Background(), "web1", LogOptions{Tail: 50})
	if err != nil || logs != "caf\uFFFD \uFFFD ok\n" {
		t.Fatalf("logs = %q, %v", logs, err)
	}
}

func TestLogsAreCapped(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		line := strings.Repeat("x", 1023) + "\n"
		for range 2100 {
			_, _ = w.Write(frame(1, line))
		}
		_, _ = w.Write(frame(1, "the end\n"))
	})
	logs, err := c.Logs(context.Background(), "web1", LogOptions{Tail: 2000})
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != maxLogBytes || !strings.HasSuffix(logs, "the end\n") {
		t.Fatalf("len = %d, want the last %d bytes", len(logs), maxLogBytes)
	}
}

func TestLogsSince(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("since"); got != "1781006400.250000000" {
			t.Errorf("since = %q", got)
		}
	})
	since := time.Date(2026, 6, 9, 12, 0, 0, 250_000_000, time.UTC)
	if _, err := c.Logs(context.Background(), "web1", LogOptions{Tail: 10, Since: since}); err != nil {
		t.Fatal(err)
	}
}

func TestFollowReadsTimedLinesAndJoinsLongOnes(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.44/containers/app/logs" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		q := r.URL.Query()
		if q.Get("since") != "1765627200.000000005" || q.Get("tail") != "7" || q.Get("follow") != "" || q.Get("timestamps") != "1" {
			t.Errorf("query = %v", q)
		}
		// Docker cuts a long line into pieces, each with a time, and only
		// the last ends it. Another stream's lines may come between them.
		_, _ = w.Write(frame(1, "2026-12-13T12:00:00.000000001Z a long "))
		_, _ = w.Write(frame(2, "2026-12-13T12:00:00.000000002Z oh no\r\n"))
		_, _ = w.Write(frame(1, "2026-12-13T12:00:00.000000003Z line\n"))
		_, _ = w.Write(frame(1, "2026-12-13T12:00:00.000000004Z \n"))
		_, _ = w.Write(frame(1, "2026-12-13T12:00:00.000000005Z no newline at the end"))
	})
	var got []string
	err := c.Follow(context.Background(), "app", FollowOptions{Since: time.Unix(1765627200, 5), Tail: 7},
		func(stderr bool, at time.Time, line string) {
			stream := "out"
			if stderr {
				stream = "err"
			}
			got = append(got, fmt.Sprintf("%s %d %q", stream, at.Nanosecond(), line))
		})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`err 2 "oh no"`, `out 1 "a long line"`, `out 4 ""`, `out 5 "no newline at the end"`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
