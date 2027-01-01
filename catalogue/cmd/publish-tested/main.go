// Command publish-tested writes the index.json of the templates DokForge tests,
// which servers fetch between two releases. Only templates whose deploy test
// has passed get in as they are now; the others stay as they were published
// last. It reads what each template was before from the git history, so it
// needs a full checkout. See docs/adr/0123-templates-between-releases.md.
//
//	go run ./catalogue/cmd/publish-tested -before old.json -out index.json ghost umami
//	go run ./catalogue/cmd/publish-tested -before old.json -pending [-release v0.6.0]
//
// With -pending it only prints the templates that are not published as they are
// now, but for those that need a newer DokForge than -release.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"

	"github.com/Disdemon/DokForge/internal/upgrade"
	"github.com/Disdemon/DokForge/templates"
)

func main() {
	before := flag.String("before", "", "the index.json published last, if there is one")
	out := flag.String("out", "index.json", "where to write the new one")
	pending := flag.Bool("pending", false, "print the templates that are not published as they are now, and write nothing")
	release := flag.String("release", "", "with -pending: leave out those that need a newer DokForge than this")
	flag.Parse()
	if *pending {
		if err := printPending(*before, *release); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := run(*before, *out, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(before, out string, passed []string) error {
	old, err := read(before)
	if err != nil {
		return err
	}
	index, notes, err := templates.PublishTested(os.DirFS("templates"), "Apps DokForge tests", old, passed, history)
	if err != nil {
		return err
	}
	for _, n := range notes {
		fmt.Println(n)
	}
	if len(notes) == 0 {
		fmt.Println("nothing changed")
	}
	return os.WriteFile(out, index, 0o644)
}

// read is the index published last, or nothing.
func read(file string) ([]byte, error) {
	if file == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return raw, err
}

func printPending(before, release string) error {
	old, err := read(before)
	if err != nil {
		return err
	}
	published := map[string]string{}
	if len(old) > 0 {
		res, err := templates.LoadTested(old)
		if err != nil {
			return err
		}
		for _, t := range res.Templates {
			published[t.Name] = t.Digest
		}
	}
	all, err := templates.All()
	if err != nil {
		return err
	}
	for _, t := range all {
		if published[t.Name] != t.Digest && !upgrade.Newer(t.Needs, release) {
			fmt.Println(t.Name)
		}
	}
	return nil
}

// history gives the digest of every version of a template in the git history.
func history(name string) ([]string, error) {
	dir := "templates/" + name
	log, err := git("log", "--format=%H", "HEAD", "--", dir+"/template.toml", dir+"/dokforge.toml")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, commit := range strings.Fields(string(log)) {
		// A commit that took the template away has no files of it.
		meta, err1 := git("show", commit+":"+dir+"/template.toml")
		stack, err2 := git("show", commit+":"+dir+"/dokforge.toml")
		if err1 == nil && err2 == nil {
			out = append(out, templates.Digest(string(meta), string(stack)))
		}
	}
	return out, nil
}

func git(args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
