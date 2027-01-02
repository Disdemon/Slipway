package sites

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type entry struct {
	name, body, link string
	kind             byte
}

func file(name, body string) entry { return entry{name: name, body: body, kind: tar.TypeReg} }
func link(name, to string) entry   { return entry{name: name, link: to, kind: tar.TypeSymlink} }

func archive(t *testing.T, entries ...entry) *bytes.Reader {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range append([]entry{{name: "dist/", kind: tar.TypeDir}}, entries...) {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Typeflag: e.kind, Size: int64(len(e.body)), Linkname: e.link, Mode: 0o777}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buf.Bytes())
}

func unpack(t *testing.T, s *Store, version string, entries ...entry) (Unpacked, error) {
	t.Helper()
	return s.Unpack(t.Context(), "web", Site{Version: version}, "/app/dist", archive(t, entries...))
}

// served lists the files visitors can get.
func served(t *testing.T, s *Store, which string) []string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(filepath.Join(s.Dir, "web", which))
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, Files)
	var out []string
	err = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			if !d.Type().IsRegular() {
				t.Errorf("%s is no plain file", p)
			}
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func TestUnpackKeepsWhatVisitorsMaySee(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	got, err := unpack(t, s, "one",
		file("dist/index.html", "hello"), file("dist/a/b.js", "b"),
		file("dist/.env", "SECRET=1"), file("dist/.git/config", "x"), file("dist/a/.htpasswd", "x"),
		file("dist/.well-known/security.txt", "mail"), file("dist/dokforge.toml", "x"), file("dist/a/dokforge.toml", "kept"),
		link("dist/latest.js", "a/b.js"), link("dist/again.js", "latest.js"), link("dist/abs.js", "/app/dist/a/b.js"),
		link("dist/passwd", "/etc/passwd"), link("dist/keys", "../../data"), link("dist/a/up", "../../../x"), link("dist/env.txt", ".env"),
		link("dist/loop", "loop"), link("dist/folder", "a"),
		entry{name: "dist/hard.js", link: "dist/a/b.js", kind: tar.TypeLink}, entry{name: "dist/null", kind: tar.TypeChar})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Use("web", "one"); err != nil {
		t.Fatal(err)
	}
	want := []string{".well-known/security.txt", "a/b.js", "a/dokforge.toml", "abs.js", "again.js", "hard.js", "index.html", "latest.js"}
	if files := served(t, s, Current); !slices.Equal(files, want) {
		t.Errorf("served %v, want %v", files, want)
	}
	if got.Files != len(want) || got.LeftOut != 11 {
		t.Errorf("unpacked %+v", got)
	}
	if raw, _ := os.ReadFile(filepath.Join(s.Dir, "web", "one", Files, "again.js")); string(raw) != "b" {
		t.Errorf("a link's copy holds %q", raw)
	}
}

func TestUnpackRefuses(t *testing.T) {
	s := &Store{Dir: t.TempDir(), MaxBytes: 1 << 30, MaxFiles: 3}
	for name, c := range map[string]struct {
		want    string
		entries []entry
	}{
		"no page":            {"has no index.html", []entry{file("dist/main.go", "package main")}},
		"above":              {"outside the website", []entry{file("dist/index.html", ""), file("dist/../../etc/cron.d/x", "")}},
		"elsewhere":          {"outside the website", []entry{file("etc/passwd", "")}},
		"too many":           {"more than 3 files", []entry{file("dist/index.html", ""), file("dist/1", ""), file("dist/2", ""), file("dist/3", "")}},
		"a link as the page": {"has no index.html", []entry{link("dist/index.html", "/etc/passwd")}},
	} {
		if _, err := unpack(t, s, "one", c.entries...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if s.Has("web", "one") {
			t.Errorf("%s: a version is there", name)
		}
		if _, err := os.Lstat(filepath.Join(s.Dir, "web", fresh)); err == nil {
			t.Errorf("%s: what was unpacked stayed", name)
		}
	}
	small := &Store{Dir: s.Dir, MaxBytes: 3}
	if _, err := unpack(t, small, "one", file("dist/index.html", "four")); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Errorf("too large: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Unpack(ctx, "web", Site{Version: "one"}, "/dist", archive(t, file("dist/index.html", ""))); !errors.Is(err, context.Canceled) {
		t.Errorf("stopped: %v", err)
	}
	for _, name := range []string{"", "..", "../x", "a/b", `a\b`, ".hidden"} {
		if _, err := s.Unpack(t.Context(), name, Site{Version: "one"}, "/dist", archive(t, file("dist/index.html", ""))); err == nil {
			t.Errorf("workload %q was taken", name)
		}
		if err := s.Remove(name); err == nil {
			t.Errorf("workload %q was removed", name)
		}
	}
	for _, v := range []string{"", Current, Previous, ".new", "../x"} {
		if _, err := unpack(t, s, v, file("dist/index.html", "")); err == nil {
			t.Errorf("version %q was taken", v)
		}
	}
	// The folder itself is a link: the caller follows it.
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "dist", Typeflag: tar.TypeSymlink, Linkname: "build/client"})
	_ = tw.Close()
	var to *LinkError
	if _, err := s.Unpack(t.Context(), "web", Site{Version: "one"}, "/app/dist", &buf); !errors.As(err, &to) || to.Target != "build/client" {
		t.Errorf("a link as the folder: %v", err)
	}
}

func TestVersions(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	if _, ok := s.Current("web"); ok || s.Has("web", "one") {
		t.Error("a website before any")
	}
	if names, err := s.Workloads(); err != nil || len(names) != 0 {
		t.Errorf("%v %v", names, err)
	}
	if err := s.Remove("web"); err != nil {
		t.Error(err)
	}
	deploy := func(version, page string) Unpacked {
		t.Helper()
		got, err := unpack(t, s, version, file("dist/index.html", page), file("dist/logo.png", "logo"), file("dist/"+version+".js", version))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Use("web", version); err != nil {
			t.Fatal(err)
		}
		return got
	}
	at := func(name string) time.Time {
		t.Helper()
		info, err := os.Stat(filepath.Join(s.Dir, "web", Current, Files, name))
		if err != nil {
			t.Fatal(err)
		}
		return info.ModTime()
	}
	deploy("one", "first")
	logo, page := at("logo.png"), at("index.html")
	time.Sleep(20 * time.Millisecond)
	// Same length, other content: only the time tells a browser.
	if got := deploy("two", "later"); got.Kept != 1 {
		t.Errorf("%+v", got)
	}
	if !at("logo.png").Equal(logo) || at("index.html").Equal(page) {
		t.Error("an unchanged file got a new time, or a changed one kept its own")
	}
	if files := served(t, s, Previous); !slices.Contains(files, "one.js") {
		t.Errorf("the version before: %v", files)
	}
	deploy("three", "third")
	if s.Has("web", "one") || !s.Has("web", "two") || !s.Has("web", "three") {
		t.Error("more or fewer versions than the last two")
	}
	// Back to the one before, which is still here.
	if err := s.Use("web", "two"); err != nil {
		t.Fatal(err)
	}
	if err := s.Use("web", "two"); err != nil {
		t.Fatal(err)
	}
	if cur, ok := s.Current("web"); !ok || cur.Version != "two" || !s.Has("web", "three") {
		t.Errorf("back: %+v %v", cur, ok)
	}
	if err := s.Use("web", "one"); err == nil {
		t.Error("a version that is not here is served")
	}
	if names, _ := s.Workloads(); !slices.Equal(names, []string{"web"}) {
		t.Errorf("%v", names)
	}
	if err := s.Remove("web"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Current("web"); ok {
		t.Error("still there")
	}
}

// Links that lead to each other in a ring as large as a website may be end
// at once, not after as many steps for each as there are links.
func TestUnpackRingOfLinks(t *testing.T) {
	const n = 50_000
	entries := []entry{file("dist/index.html", "home")}
	for i := range n {
		entries = append(entries, link(fmt.Sprintf("dist/l%d", i), fmt.Sprintf("l%d", (i+1)%n)))
	}
	start := time.Now()
	out, err := unpack(t, &Store{Dir: t.TempDir()}, "v1", entries...)
	if err != nil || out.LeftOut != n || out.Files != 1 {
		t.Fatalf("got %+v %v", out, err)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("it took %s", took)
	}
}
