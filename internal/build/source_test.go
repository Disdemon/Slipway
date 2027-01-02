package build

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
)

type entry struct {
	name, body, link string
	typ              byte
	mode             int64
}

func archive(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		hdr := &tar.Header{Name: e.name, Typeflag: typ, Mode: cmpOr(e.mode, 0o644), Size: int64(len(e.body)), Linkname: e.link}
		if typ != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func cmpOr(a, b int64) int64 {
	if a != 0 {
		return a
	}
	return b
}

func TestUnpackSource(t *testing.T) {
	dir := t.TempDir()
	entries := []entry{
		{name: "./", typ: tar.TypeDir},
		{name: "Dockerfile", body: "FROM scratch\n"},
		{name: "bin/run", body: "#!/bin/sh\n", mode: 0o755},
		{name: "deep/er/file.txt", body: "hi"},
	}
	if runtime.GOOS != "windows" {
		entries = append(entries, entry{name: "deep/link", typ: tar.TypeSymlink, link: "er/file.txt"})
	}
	if err := unpackSource(bytes.NewReader(archive(t, entries...)), dir); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"Dockerfile": "FROM scratch\n", "bin/run": "#!/bin/sh\n", "deep/er/file.txt": "hi"} {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(filepath.Join(dir, "bin/run")); fi.Mode().Perm() != 0o755 {
			t.Errorf("bin/run mode = %v", fi.Mode())
		}
		if target, err := os.Readlink(filepath.Join(dir, "deep/link")); err != nil || target != "er/file.txt" {
			t.Errorf("deep/link -> %q, %v", target, err)
		}
	}
}

func TestUnpackSourceStaysInside(t *testing.T) {
	cases := map[string][]entry{
		"dot dot":  {{name: "../evil", body: "x"}},
		"absolute": {{name: "/etc/evil", body: "x"}},
		"hardlink": {{name: "h", typ: tar.TypeLink, link: "/etc/passwd"}},
		"device":   {{name: "d", typ: tar.TypeChar}},
	}
	if runtime.GOOS != "windows" {
		// A link out, then a file written through it.
		cases["through a link"] = []entry{{name: "out", typ: tar.TypeSymlink, link: ".."}, {name: "out/evil", body: "x"}}
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "src")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := unpackSource(bytes.NewReader(archive(t, entries...)), dir); err == nil {
				t.Fatal("unpacked")
			}
			if _, err := os.Stat(filepath.Join(parent, "evil")); err == nil {
				t.Fatal("wrote outside the directory")
			}
		})
	}
}

func uploadJob(builder string) *agentv1.Build {
	return &agentv1.Build{
		Workload:   "default-web",
		Number:     1,
		Repository: UploadRepository,
		Commit:     strings.Repeat("ab", 32),
		Dockerfile: "Dockerfile",
		Builder:    builder,
		Image:      "dokforge.local/default-web:b1-abababababab",
	}
}

func uploadHarness(t *testing.T) (*harness, string) {
	h := newHarness(t)
	h.runner.Arch = "amd64"
	h.runner.SourceDir = t.TempDir()
	src := archive(t, entry{name: "Dockerfile", body: "FROM scratch\n"}, entry{name: "index.html", body: "hi"})
	var asked []string
	h.runner.Source = func(_ context.Context, workload string, number uint64, w io.Writer) error {
		asked = append(asked, workload)
		_, err := w.Write(src)
		return err
	}
	t.Cleanup(func() {
		if len(asked) != 1 || asked[0] != "default-web" {
			t.Errorf("source fetched for %v", asked)
		}
	})
	return h, h.runner.SourceDir
}

func TestUploadedSourceBuildsWithItsDockerfile(t *testing.T) {
	h, dir := uploadHarness(t)
	var seen []string
	h.docker.buildctl = func(cmd []string, stdout, stderr io.Writer) int {
		// The source is there while it builds.
		if b, err := os.ReadFile(filepath.Join(dir, "default-web-1", "index.html")); err == nil {
			seen = append(seen, string(b))
		}
		io.WriteString(stdout, "TAR:"+outputName(cmd))
		return 0
	}
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{uploadJob("dockerfile")}})
	h.runner.Pass(context.Background())

	st := h.status(t, 1)
	if st.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED || !strings.Contains(st.GetLogTail(), "Building uploaded source "+strings.Repeat("ab", 32)) {
		t.Fatalf("build = %v %q\n%s", st.GetState(), st.GetMessage(), st.GetLogTail())
	}
	var builds []string
	for _, c := range h.docker.execs {
		if len(c) > 1 && c[1] == "build" {
			builds = append(builds, strings.Join(c, " "))
		}
	}
	want := []string{"buildctl build --progress=plain --frontend=dockerfile.v0 --local context=/dokforge-sources/default-web-1 " +
		"--local dockerfile=/dokforge-sources/default-web-1 --opt filename=Dockerfile --output type=docker,name=" + uploadJob("").Image}
	if !slices.Equal(builds, want) {
		t.Fatalf("buildctl:\n got %q\nwant %q", builds, want)
	}
	if !slices.Equal(seen, []string{"hi"}) {
		t.Errorf("the build saw %q", seen)
	}
	if _, err := os.Stat(filepath.Join(dir, "default-web-1")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the source is still there: %v", err)
	}
	// BuildKit sees the sources, and cannot change them.
	var mounts []docker.Mount
	for _, cfg := range h.docker.configs {
		mounts = cfg.HostConfig.Mounts
	}
	if !slices.Contains(mounts, docker.Mount{Type: "bind", Source: dir, Target: "/dokforge-sources", ReadOnly: true}) {
		t.Errorf("mounts = %+v", mounts)
	}
}

func TestUploadedSourceWithoutADockerfileUsesRailpack(t *testing.T) {
	h, _ := uploadHarness(t)
	h.docker.prepared = "railpack"
	h.docker.plan = `{"deploy":{"startCommand":"node server.js"}}`
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{uploadJob("")}})
	h.runner.Pass(context.Background())

	if st := h.status(t, 1); st.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED {
		t.Fatalf("build = %v %q\n%s", st.GetState(), st.GetMessage(), st.GetLogTail())
	}
	var builds []string
	for _, c := range h.docker.execs {
		if len(c) > 1 && c[1] == "build" {
			builds = append(builds, strings.Join(c, " "))
		}
	}
	work := "/tmp/dokforge-builds/default-web-1"
	if len(builds) != 2 ||
		!strings.Contains(builds[0], "--opt context:src=local:src --local src=/dokforge-sources/default-web-1 ") ||
		strings.Contains(builds[0], "GIT_AUTH_TOKEN") ||
		!strings.Contains(builds[1], "--frontend=gateway.v0") || !strings.Contains(builds[1], "--local context="+work+"/out/src") {
		t.Fatalf("buildctl: %q", builds)
	}
}

func TestUploadedSourceThatCannotBeFetchedFails(t *testing.T) {
	h := newHarness(t)
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{uploadJob("dockerfile")}})
	h.runner.Pass(context.Background())
	if st := h.status(t, 1); st.GetState() != agentv1.BuildState_BUILD_STATE_FAILED || !strings.Contains(st.GetMessage(), "cannot fetch uploaded source") {
		t.Fatalf("build = %v %q", st.GetState(), st.GetMessage())
	}
}
