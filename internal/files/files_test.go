package files

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// try works through everything in dir, an empty folder where run runs. It
// is shared with the test in real containers. Everything it changes or
// deletes is inside dir, because it also runs in the shell of whoever runs
// the tests: what must be refused for the whole system is tried only in a
// container, in docker_test.go.
func try(t *testing.T, run Run, dir string) {
	if !strings.HasPrefix(dir, "/") || strings.Count(dir, "/") < 2 {
		t.Fatalf("%q is no folder to try things in", dir)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	refused := func(what, code string, err error) {
		t.Helper()
		var e *Error
		if !errors.As(err, &e) || e.Code != code || e.Message == "" {
			t.Errorf("%s: %v, want %s", what, err, code)
		}
	}
	sh := func(cmd string) string {
		t.Helper()
		var out bytes.Buffer
		if _, err := run(ctx, []string{"/bin/sh", "-c", `cd "$1" && ` + cmd, "sh", dir}, strings.NewReader(""), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	names := func(p string) (out []string) {
		t.Helper()
		l, err := List(ctx, run, p)
		must(err)
		for _, e := range l.Entries {
			n := e.Name + " " + e.Kind
			if e.Link {
				n += " link"
			}
			out = append(out, n)
		}
		return out
	}
	expect := func(what string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	put := func(p, version, text string) (string, error) {
		return Write(ctx, run, p, version, int64(len(text)), strings.NewReader(text))
	}

	// An empty folder: the patterns that match nothing are not files.
	expect("empty", names(dir))

	// Names nobody should use, which must not run or confuse anything.
	odd := []string{"-rf", "$(touch pwned)", "a b", "it's quoted", ".hidden", "..also", "ümlaut"}
	windows := strings.Contains(sh("uname -s"), "_NT")
	if !windows {
		odd = append(odd, "line\nbreak 1 2", "*", `"double"`)
	}
	for _, n := range odd {
		_, err := put(dir+"/"+n, NewFile, "x")
		must(err)
	}
	must(MakeFolder(ctx, run, dir+"/zebra"))
	want := []string{"zebra folder"}
	sorted := slices.Clone(odd)
	slices.SortFunc(sorted, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	for _, n := range sorted {
		want = append(want, n+" file")
	}
	expect("odd names", names(dir), want...)
	for _, n := range odd {
		c, err := Read(ctx, run, dir+"/"+n)
		must(err)
		if c.Text != "x" {
			t.Errorf("%q holds %q", n, c.Text)
		}
		must(Move(ctx, run, dir+"/"+n, dir+"/zebra/"+n, nil))
	}
	expect("moved away", names(dir), "zebra folder")

	// Reading and changing.
	text := "listen 80;\n# grüße 🚢\nno line break at the end"
	conf := dir + "/app.conf"
	v, err := put(conf, NewFile, text)
	must(err)
	c, err := Read(ctx, run, conf)
	must(err)
	if c.Text != text || c.Size != int64(len(text)) || c.Version != v || !c.Writable || c.Binary || len(c.Mode) != 9 || time.Since(c.Modified).Abs() > time.Hour {
		t.Errorf("read %+v", c)
	}
	_, err = put(conf, NewFile, "again")
	refused("a new file over another", CodeExists, err)
	_, err = Write(ctx, run, conf, NewFile, 8<<20, bytes.NewReader(make([]byte, 8<<20)))
	refused("a large file over another", CodeExists, err)
	sh("chmod 640 app.conf")
	v2, err := put(conf, v, "listen 8080;\n")
	must(err)
	_, err = put(conf, v, "lost")
	refused("changed since", CodeChanged, err)
	if c, err = Read(ctx, run, conf); err != nil || c.Text != "listen 8080;\n" || c.Version != v2 {
		t.Errorf("after the change: %+v, %v", c, err)
	}
	if !windows && c.Mode != "rw-r-----" {
		t.Errorf("the mode became %s", c.Mode)
	}
	_, err = Write(ctx, run, conf, AnyVersion, 100, strings.NewReader("only this"))
	refused("cut off", CodeFailed, err)
	if c, _ = Read(ctx, run, conf); c.Text != "listen 8080;\n" {
		t.Errorf("a file cut off changed it to %q", c.Text)
	}
	_, err = put(conf, AnyVersion, "")
	must(err)
	if c, err = Read(ctx, run, conf); err != nil || c.Text != "" || c.Size != 0 {
		t.Errorf("empty: %+v, %v", c, err)
	}
	if left := sh("ls -A"); strings.Contains(left, ".dokforge-") {
		t.Errorf("left behind: %s", left)
	}
	_, err = put(dir+"/nowhere/file", NewFile, "x")
	refused("no such folder", CodeMissing, err)
	_, err = put(dir+"/gone", AnyVersion, "x")
	refused("no such file", CodeMissing, err)

	// What is not text, and what is too long.
	binary := make([]byte, 300<<10)
	for i := range binary {
		binary[i] = byte(i * 7)
	}
	_, err = Write(ctx, run, dir+"/logo.png", NewFile, int64(len(binary)), bytes.NewReader(binary))
	must(err)
	if c, err = Read(ctx, run, dir+"/logo.png"); err != nil || !c.Binary || c.Text != "" {
		t.Errorf("binary: %v %d %v", c.Binary, len(c.Text), err)
	}
	sh("head -c 1048577 /dev/zero | tr '\\0' x > long.log")
	if c, err = Read(ctx, run, dir+"/long.log"); err != nil || !c.TooLarge || c.Text != "" || c.Size != MaxText+1 {
		t.Errorf("too long: %v %d %v", c.TooLarge, c.Size, err)
	}
	_, err = Read(ctx, run, dir+"/zebra")
	refused("a folder as a file", CodeInvalid, err)
	_, err = Read(ctx, run, dir+"/nothing")
	refused("nothing there", CodeMissing, err)
	_, err = List(ctx, run, dir+"/nothing")
	refused("nothing to list", CodeMissing, err)
	_, err = List(ctx, run, conf)
	refused("a file as a folder", CodeInvalid, err)

	// Downloads.
	get := func(p string) (Download, []byte, error) {
		var d Download
		var out bytes.Buffer
		err := Fetch(ctx, run, p, func(x Download) io.Writer { d = x; return &out })
		return d, out.Bytes(), err
	}
	d, got, err := get(dir + "/logo.png")
	if err != nil || d.Folder || d.Size != int64(len(binary)) || !bytes.Equal(got, binary) {
		t.Errorf("download: %+v, %d bytes, %v", d, len(got), err)
	}
	d, got, err = get(dir + "/zebra")
	must(err)
	zr, err := gzip.NewReader(bytes.NewReader(got))
	must(err)
	files := 0
	for tr := tar.NewReader(zr); ; {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		must(err)
		if !strings.HasPrefix(strings.TrimPrefix(h.Name, "./"), "zebra") {
			t.Errorf("the archive has %q", h.Name)
		}
		if h.Typeflag == tar.TypeReg {
			files++
		}
	}
	if !d.Folder || files != len(odd) {
		t.Errorf("an archive of %d files, want %d", files, len(odd))
	}
	_, got, err = get(dir + "/nothing")
	refused("download nothing", CodeMissing, err)
	if len(got) > 0 {
		t.Errorf("sent %q", got)
	}

	// Renaming and deleting. A volume, and what holds it, stays.
	must(MakeFolder(ctx, run, dir+"/srv"))
	must(MakeFolder(ctx, run, dir+"/srv/data"))
	_, err = put(dir+"/srv/data/keep", NewFile, "x")
	must(err)
	vol := []string{dir + "/srv/data"}
	refused("a folder that exists", CodeExists, MakeFolder(ctx, run, dir+"/srv"))
	refused("rename onto another", CodeExists, Move(ctx, run, conf, dir+"/logo.png", nil))
	refused("into itself", CodeInvalid, Move(ctx, run, dir+"/srv", dir+"/srv/data/srv", nil))
	refused("move a volume", CodeInvalid, Move(ctx, run, dir+"/srv/data", dir+"/other", vol))
	refused("delete a volume", CodeInvalid, Delete(ctx, run, dir+"/srv/data", vol))
	refused("delete what holds it", CodeInvalid, Delete(ctx, run, dir+"/srv", vol))
	refused("delete nothing", CodeMissing, Delete(ctx, run, dir+"/nothing", nil))
	if sh("ln -s srv way && ln -s gone broken && [ -L way ] && echo yes") == "yes\n" {
		// A link in the path does not get around that, and deleting a link
		// leaves what it leads to.
		refused("a volume through a link", CodeInvalid, Delete(ctx, run, dir+"/way/data", vol))
		if l := names(dir); !slices.Contains(l, "way folder link") || !slices.Contains(l, "broken other link") {
			t.Errorf("links: %q", l)
		}
		must(Delete(ctx, run, dir+"/way", vol))
		must(Delete(ctx, run, dir+"/broken", vol))
	}
	expect("still in the volume", names(dir+"/srv/data"), "keep file")
	must(Delete(ctx, run, dir+"/srv/data/keep", vol))
	expect("inside the volume", names(dir+"/srv/data"))
	must(Delete(ctx, run, dir+"/zebra", vol))
	must(Delete(ctx, run, dir+"/logo.png", nil))
	must(Delete(ctx, run, dir+"/long.log", nil))
	if l := names(dir); !slices.Contains(l, "srv folder") || !slices.Contains(l, "app.conf file") || slices.Contains(l, "zebra folder") {
		t.Errorf("the end: %q", l)
	}
}

func TestInAShell(t *testing.T) {
	ran := false
	for _, name := range []string{"sh", "dash"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		ran = true
		t.Run(name, func(t *testing.T) {
			run := func(ctx context.Context, cmd []string, in io.Reader, out io.Writer) (int, error) {
				c := exec.CommandContext(ctx, path, cmd[1:]...)
				c.Stdin, c.Stdout, c.Stderr = in, out, out
				err := c.Run()
				var exit *exec.ExitError
				if errors.As(err, &exit) {
					return exit.ExitCode(), nil
				}
				return 0, err
			}
			// The folder as the shell names it, which on Windows differs.
			var out bytes.Buffer
			if _, err := run(t.Context(), []string{"sh", "-c", `cd "$1" && pwd -P`, "sh", t.TempDir()}, strings.NewReader(""), &out); err != nil {
				t.Fatal(err)
			}
			try(t, run, strings.TrimSpace(out.String()))
		})
	}
	if !ran {
		t.Skip("no shell here")
	}
}

// What is refused before anything runs.
func TestNothingRuns(t *testing.T) {
	run := func(context.Context, []string, io.Reader, io.Writer) (int, error) {
		t.Error("it ran")
		return 0, nil
	}
	ctx := t.Context()
	for _, p := range []string{"", "etc", "../etc", "/a\x00b", "/" + strings.Repeat("a", maxPath), "/\xff"} {
		if _, err := Read(ctx, run, p); err == nil {
			t.Errorf("%q passed", p)
		}
	}
	for what, err := range map[string]error{
		"delete everything":     Delete(ctx, run, "/", nil),
		"delete everything too": Delete(ctx, run, "/a/..", nil),
		"move everything":       Move(ctx, run, "/", "/x", nil),
		"move into itself":      Move(ctx, run, "/a", "/a/b", nil),
		"move onto itself":      Move(ctx, run, "/a", "/a", nil),
	} {
		if err == nil {
			t.Errorf("%s passed", what)
		}
	}
	for what, size := range map[string]int64{"no size": -1, "too big": MaxUpload + 1} {
		if _, err := Write(ctx, run, "/a", AnyVersion, size, strings.NewReader("")); err == nil {
			t.Errorf("%s passed", what)
		}
	}
	for p, want := range map[string]string{"/a/../b/": "/b", "//a//b": "/a/b", "/../..": "/"} {
		if got, err := Clean(p); got != want || err != nil {
			t.Errorf("%q is %q, %v", p, got, err)
		}
	}
	if Under("/database", "/data") || !Under("/data/x", "/data") || !Under("/data", "/data") || !Under("/x", "/") {
		t.Error("Under")
	}
}

// Whatever a container prints instead of an answer is an error, not a file.
func TestStrangeAnswers(t *testing.T) {
	for _, out := range []string{"", "ok", "ok\n/x", "ok\n/x\x00a\x00\x00", "sh: not found", "ok\n/x\x00a\x00\x00zz 1 2 3 u a\n\x00\x00"} {
		run := func(_ context.Context, _ []string, _ io.Reader, w io.Writer) (int, error) {
			_, err := io.WriteString(w, out)
			return 0, err
		}
		if l, err := List(t.Context(), run, "/x"); err == nil {
			t.Errorf("%q listed %+v", out, l)
		}
		if c, err := Read(t.Context(), run, "/x"); err == nil {
			t.Errorf("%q read %+v", out, c)
		}
	}
	// A file may come in one piece, or in the smallest.
	for _, size := range []int{1, 7, 1 << 20} {
		text := strings.Repeat("x", 400<<10)
		run := func(_ context.Context, _ []string, _ io.Reader, w io.Writer) (int, error) {
			for all := "ok\nfile 409600\n" + text; all != ""; all = all[min(size, len(all)):] {
				if _, err := io.WriteString(w, all[:min(size, len(all))]); err != nil {
					return 0, err
				}
			}
			return 0, nil
		}
		var got bytes.Buffer
		if err := Fetch(t.Context(), run, "/x", func(Download) io.Writer { return &got }); err != nil || got.String() != text {
			t.Errorf("in pieces of %d: %d bytes, %v", size, got.Len(), err)
		}
	}
	noShell := func(context.Context, []string, io.Reader, io.Writer) (int, error) {
		return 0, errors.New(`exec: "/bin/sh": stat /bin/sh: no such file or directory`)
	}
	if _, err := List(t.Context(), noShell, ""); err == nil || !strings.Contains(err.Error(), "no shell") {
		t.Errorf("without a shell: %v", err)
	}
	// A name with a line break in it cannot pass for another file.
	l, err := parseListing("/x\x00a\nb\x00c\x00\x0081a4 1 2 0 root a\nb\n81a4 3 4 0 root c\n\x0081a4 1 a\nb\n81a4 3 c\n\x00")
	if err != nil || len(l.Entries) != 2 || l.Entries[0].Name != "a\nb" || l.Entries[1].Size != 3 {
		t.Errorf("a line break: %+v, %v", l, err)
	}
}
