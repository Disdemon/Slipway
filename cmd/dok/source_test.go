package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The patterns mean what git says they mean.
func TestIgnoreAsGitDoes(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	dir := t.TempDir()
	git := func(stdin string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.ignorecase=false", "-c", "core.quotepath=false", "-c", "core.excludesfile="}, args...)...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.Output()
		if exit := (*exec.ExitError)(nil); err != nil && (!asExit(err, &exit) || exit.ExitCode() != 1) {
			t.Fatalf("git %v: %v", args, err)
		}
		return string(out)
	}
	git("", "init", "-q")
	writeFiles(t, dir, map[string]string{"x/a/keep": ""}) // the rest need not exist
	names := []string{"a", "b", "a.log", "x/a.log", "x/y/a.log", "abc", "a/b", "a/x/b", "a/x/y/b", "x/a/b", "foo", "foo/bar", "foo/x/bar",
		"x/foo/bar", "foobar", "fooxbar", "foo-bar", "[x", "x]", "!bang", "#hash", "with space", "trail ", "é.txt", "1", "9a", "-", "^", `a\b`, "a+b", "a.b", "axb", "foo/a/b/c"}
	if os.PathSeparator == '\\' {
		names = slices.DeleteFunc(names, func(n string) bool { return strings.ContainsAny(n, `\`) || strings.HasSuffix(n, " ") })
	}
	for _, content := range []string{
		"a", "/a", "a/b", "/a/b", "a/**/b", "**/b", "a/**", "**", "*", "*.log", "/*.log", "x/*.log", "x/**/*.log", "foo**bar", "foo*bar",
		"foo?bar", "[a-c]", "[!a]", "[^a]*", "[]x]", "x[]]", "[z-a]", "[x", `\[x`, `\!bang`, `\#hash`, "#hash", "!bang", "with space",
		"with space   ", `trail\ `, "é.*", "[[:digit:]]", "[[:digit:]a]*", `a\\b`, "a+b", "a.b", "[-a]", "[a-]", "[\\]x]*", "a\r\nb\r\n",
		"*\n!a\n!foo", "*.log\n!a.log\nx/a.log", "foo/**/c", "**/foo/bar", "foo/*", "/foo/*\n!/foo/bar", "a**/b", "\ufeffa\nb",
	} {
		writeFiles(t, dir, map[string]string{".gitignore": content})
		// check-ignore also says so for what is in an ignored folder; dok up
		// never gets to those, so the folders above are checked here too.
		listed := strings.Split(git(strings.Join(names, "\x00"), "check-ignore", "--no-index", "-z", "--stdin"), "\x00")
		rules := ignores{{rules: parseIgnore(content)}}
		for _, name := range names {
			got := rules.leftOut(name, false) == ignored
			for up := path.Dir(name); up != "."; up = path.Dir(up) {
				got = got || rules.leftOut(up, true) == ignored
			}
			if want := slices.Contains(listed, name); got != want {
				t.Errorf("%q on %q: left out %v, git says %v", content, name, got, want)
			}
		}
	}
}

func asExit(err error, to **exec.ExitError) bool {
	e, ok := err.(*exec.ExitError)
	*to = e
	return ok
}

// packed lists an archive's entries: a file's content, or what a link leads
// to, with * after the name of a file that can be run.
func packed(t *testing.T, archive []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		switch {
		case h.Typeflag == tar.TypeDir:
		case h.Typeflag == tar.TypeSymlink:
			out[h.Name] = "-> " + h.Linkname
		case h.Mode&0o111 != 0:
			out[h.Name+"*"] = string(b)
		default:
			out[h.Name] = string(b)
		}
	}
}

func wantPacked(t *testing.T, got sourcePack, want ...string) {
	t.Helper()
	var names []string
	for name := range packed(t, got.archive) {
		names = append(names, name)
	}
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("packed %q, want %q", names, want)
	}
}

func TestPackSourceReadsEveryIgnoreFile(t *testing.T) {
	repo := t.TempDir()
	writeFiles(t, repo, map[string]string{
		".git/HEAD":               "ref: refs/heads/main\n",
		".gitignore":              "\ufeffsecrets.json\n/web/dist/\n",
		"web/Dockerfile":          "FROM nginx\n",
		"web/secrets.json":        "{}",
		"web/dist/app.js":         "built",
		"web/api/.gitignore":      "*.tmp\n",
		"web/api/x.tmp":           "x",
		"web/api/.env.local":      "KEY=1",
		"web/x.tmp":               "x",
		"web/.env":                "KEY=1",
		"web/node_modules/a/i.js": "x",
	})
	web := filepath.Join(repo, "web")
	if top := sourceTop(web, web); top != repo {
		t.Fatalf("top %s, want %s", top, repo)
	}
	got, err := packSource(web, repo)
	if err != nil {
		t.Fatal(err)
	}
	wantPacked(t, got, "Dockerfile", "api/.gitignore", "x.tmp")
	if !slices.Equal(got.env, []string{"web/.env", "web/api/.env.local"}) {
		t.Errorf("env files left out: %q", got.env)
	}
	if len(got.notes) != 1 || !strings.HasPrefix(got.notes[0], "web/node_modules: left out") {
		t.Errorf("notes %q", got.notes)
	}

	// A .dokforgeignore is used instead of the .gitignore files beside and
	// above it, and brings back what it names.
	writeFiles(t, repo, map[string]string{"web/.dokforgeignore": "!.env\n!node_modules/\nsecrets.json\n"})
	if got, err = packSource(web, repo); err != nil {
		t.Fatal(err)
	}
	wantPacked(t, got, ".dokforgeignore", "Dockerfile", "api/.gitignore", "x.tmp", ".env", "dist/app.js", "node_modules/a/i.js")
	if !slices.Equal(got.env, []string{"web/api/.env.local"}) || len(got.notes) != 0 {
		t.Errorf("left out %q, notes %q", got.env, got.notes)
	}

	// Bringing back everything does not bring back secrets, and one left out
	// on purpose needs no word.
	writeFiles(t, repo, map[string]string{"web/.dokforgeignore": "*\n!*.tmp\n!.dokforgeignore\n!*\n.env.local\n"})
	if got, err = packSource(web, repo); err != nil {
		t.Fatal(err)
	}
	if files := packed(t, got.archive); files[".env"] != "" || files["Dockerfile"] == "" {
		t.Errorf("packed %v", files)
	}
	if !slices.Equal(got.env, []string{"web/.env"}) {
		t.Errorf("env files left out: %q", got.env)
	}

	writeFiles(t, repo, map[string]string{"web/.dokforgeignore": "*\n"})
	if _, err := packSource(web, repo); err == nil || !strings.Contains(err.Error(), "no files to send") {
		t.Errorf("nothing to send: %v", err)
	}
}

func TestPackSourceFollowsLinks(t *testing.T) {
	outside := t.TempDir()
	repo := t.TempDir()
	writeFiles(t, outside, map[string]string{"passwd": "root"})
	writeFiles(t, repo, map[string]string{
		".git/HEAD":          "ref: refs/heads/main\n",
		".gitignore":         "private/\n",
		"web/Dockerfile":     "FROM nginx\n",
		"web/lib/a.js":       "a",
		"shared/b.js":        "b",
		"shared/.env":        "KEY=1",
		"shared/deep/c.js":   "c",
		"LICENSE":            "free",
		"private/secret.txt": "s",
	})
	link := func(target, name string) {
		t.Helper()
		if err := os.Symlink(filepath.FromSlash(target), filepath.Join(repo, filepath.FromSlash(name))); err != nil {
			t.Skip("cannot make links here:", err)
		}
	}
	link("lib/a.js", "web/inside")
	link("../web/lib", "web/roundabout")
	link("../shared", "web/shared")
	link("../LICENSE", "web/LICENSE")
	link("../private/secret.txt", "web/secret")
	link("made-by-the-build", "web/later")
	link("..", "web/all")
	link("../web", "shared/back")
	link("deep/c.js", "shared/c.js")
	link(outside, "web/outside")
	got, err := packSource(filepath.Join(repo, "web"), repo)
	if err != nil {
		t.Fatal(err)
	}
	files := packed(t, got.archive)
	for name, want := range map[string]string{
		"inside":           "-> lib/a.js",
		"roundabout":       "-> lib",
		"later":            "-> made-by-the-build",
		"shared/b.js":      "b",
		"shared/deep/c.js": "c",
		"shared/c.js":      "-> deep/c.js",
		"LICENSE":          "free",
	} {
		if files[name] != want {
			t.Errorf("%s = %q, want %q", name, files[name], want)
		}
	}
	for name := range files {
		if name == "secret" || strings.HasPrefix(name, "all") || strings.HasPrefix(name, "shared/back") || strings.HasPrefix(name, "outside/") {
			t.Errorf("packed %s", name)
		}
	}
	if !slices.Equal(got.env, []string{"shared/.env"}) {
		t.Errorf("env files left out: %q", got.env)
	}
	notes := strings.Join(got.notes, "\n")
	for _, want := range []string{"web/secret: left out, as it is a link to private/secret.txt", "web/all: left out", "shared/back: left out", "web/outside: a link to"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
	if len(got.notes) != 4 {
		t.Errorf("notes:\n%s", notes)
	}
}

func TestPackSourceOnWindows(t *testing.T) {
	defer func(k bool) { keepsModes = k }(keepsModes)
	keepsModes = false
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"entrypoint":  "#!/bin/sh\necho hi\n",
		"start.sh":    "#!/bin/sh\r\necho hi\r\n",
		"plain.txt":   "hi\r\n",
		"tracked.sh":  "echo hi\n",
		"not-run.sh":  "#!/bin/sh\n",
		"app/main.js": "x",
	})
	got, err := packSource(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	wantPacked(t, got, "entrypoint*", "start.sh*", "plain.txt", "tracked.sh", "not-run.sh*", "app/main.js")
	if len(got.notes) != 1 || !strings.HasPrefix(got.notes[0], "start.sh: Windows line endings") {
		t.Errorf("notes %q", got.notes)
	}

	// Git knows better than the first line.
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "tracked.sh", "not-run.sh"},
		{"update-index", "--chmod=+x", "tracked.sh"}, {"update-index", "--chmod=-x", "not-run.sh"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if got, err = packSource(dir, dir); err != nil {
		t.Fatal(err)
	}
	wantPacked(t, got, "entrypoint*", "start.sh*", "plain.txt", "tracked.sh*", "not-run.sh", "app/main.js")
}
