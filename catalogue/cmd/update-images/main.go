// Command update-images moves the community apps to newer versions of what they
// run. It works in two steps, so that a test can come between them:
//
//	go run ./catalogue/cmd/update-images -look plan.json [app...]
//	go run ./catalogue/cmd/update-images -apply plan.json [-results results.jsonl]
//
// The first asks the registries what is newer and writes it down. The second
// changes the templates, catalogue/versions.json and catalogue/index.json, for
// all of the plan or only for the apps that started, and prints a summary in
// Markdown. The workflow catalogue-updates.yml runs both every week. See
// docs/adr/0123-templates-between-releases.md.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/catalogue"
	"github.com/Disdemon/DokForge/catalogue/internal/convert"
	"github.com/Disdemon/DokForge/internal/registry"
	"github.com/Disdemon/DokForge/templates"
)

// plan is what is newer, by app.
type plan map[string][]convert.Change

// result is what check-community.sh writes for each app it started.
type result struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
	Why  string `json:"why"`
}

func main() {
	look := flag.String("look", "", "look for newer versions and write them to this file")
	apply := flag.String("apply", "", "apply the versions in this file")
	results := flag.String("results", "", "with -apply: apply only those of the apps that started, by these results")
	dir := flag.String("dir", "catalogue", "the catalogue's folder")
	flag.Parse()
	var err error
	switch {
	case *look != "" && *apply == "":
		err = lookUp(*dir, *look, flag.Args())
	case *apply != "" && *look == "":
		err = applyPlan(*dir, *apply, *results, os.Stdout)
	default:
		fmt.Fprintln(os.Stderr, "usage: update-images -look plan.json | -apply plan.json [-results results.jsonl]")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func stackFile(dir, app string) string { return filepath.Join(dir, "templates", app, "dokforge.toml") }

func lookUp(dir, out string, only []string) error {
	found, err := filepath.Glob(stackFile(dir, "*"))
	if err != nil {
		return err
	}
	if len(only) > 0 {
		found = slices.DeleteFunc(found, func(f string) bool { return !slices.Contains(only, filepath.Base(filepath.Dir(f))) })
	}
	digests := registry.NewDigests(nil)
	tags := once(func(ctx context.Context, repo string) ([]string, error) { return digests.Tags(ctx, repo) })
	digest := once(func(ctx context.Context, image string) (string, error) { return digests.Digest(ctx, image, nil) })
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 12)
	p, notes := plan{}, []string{}
	for _, file := range found {
		raw, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		app := filepath.Base(filepath.Dir(file))
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			changes, why := convert.Newer(convert.Images(string(raw)), func(image string) ([]string, error) {
				repo, _, _ := convert.SplitTag(image)
				return tags(repo)
			}, digest)
			mu.Lock()
			defer mu.Unlock()
			if len(changes) > 0 {
				p[app] = changes
			}
			for _, w := range why {
				notes = append(notes, app+": "+w)
			}
		})
	}
	wg.Wait()
	slices.Sort(notes)
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, "not looked up:", n)
	}
	raw, err := json.MarshalIndent(p, "", " ")
	if err != nil {
		return err
	}
	fmt.Printf("%d of %d apps have something newer; %d images could not be looked up\n", len(p), len(found), len(notes))
	return os.WriteFile(out, append(raw, '\n'), 0o644)
}

// once asks each question a single time, however many apps share an image, and
// again after a moment when the registry did not answer.
func once[T any](ask func(context.Context, string) (T, error)) func(string) (T, error) {
	type answer struct {
		once sync.Once
		got  T
		err  error
	}
	var mu sync.Mutex
	known := map[string]*answer{}
	return func(key string) (T, error) {
		mu.Lock()
		a := known[key]
		if a == nil {
			a = &answer{}
			known[key] = a
		}
		mu.Unlock()
		a.once.Do(func() {
			start := time.Now()
			defer func() {
				if took := time.Since(start); took > 15*time.Second {
					fmt.Fprintf(os.Stderr, "slow: %s took %s\n", key, took.Round(time.Second))
				}
			}()
			for try := range 3 {
				time.Sleep(time.Duration(try) * 5 * time.Second)
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
				a.got, a.err = ask(ctx, key)
				cancel()
				if a.err == nil {
					return
				}
			}
		})
		return a.got, a.err
	}
}

func applyPlan(dir, planFile, resultsFile string, w io.Writer) error {
	raw, err := os.ReadFile(planFile)
	if err != nil {
		return err
	}
	p := plan{}
	if err := json.Unmarshal(raw, &p); err != nil {
		return fmt.Errorf("%s: %w", planFile, err)
	}
	results := map[string]result{}
	if resultsFile != "" {
		if results, err = readResults(resultsFile); err != nil {
			return err
		}
	}
	versionFile := filepath.Join(dir, "versions.json")
	versions, err := convert.ReadVersions(versionFile)
	if err != nil {
		return err
	}
	var moved, failed, untried []string
	for _, app := range slices.Sorted(maps.Keys(p)) {
		r, tried := results[app]
		switch {
		case resultsFile != "" && !tried:
			untried = append(untried, app)
			continue
		case resultsFile != "" && !r.OK:
			failed = append(failed, fmt.Sprintf("| %s | %s |", app, cell(r.Why)))
			continue
		}
		file := stackFile(dir, app)
		stack, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		text, lines := string(stack), []string{}
		for _, c := range p[app] {
			next := convert.ReplaceImage(text, c.From, c.To)
			if next == text {
				return fmt.Errorf("%s does not run %s any more: look again", app, c.From)
			}
			text = next
			versions.Move(app, c.From, c.To)
			lines = append(lines, shown(c))
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			return err
		}
		moved = append(moved, fmt.Sprintf("| %s | %s |", app, strings.Join(lines, "<br>")))
	}
	if err := versions.Write(versionFile); err != nil {
		return err
	}
	index, err := templates.BuildIndex(os.DirFS(filepath.Join(dir, "templates")), catalogue.Title, catalogue.Checks)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), index, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(w, "**%d apps** move to newer versions.\n", len(moved))
	table(w, "What changes", "| App | |\n| --- | --- |", moved)
	table(w, fmt.Sprintf("%d did not start with the newer version and stay as they are", len(failed)), "| App | Why |\n| --- | --- |", failed)
	if len(untried) > 0 {
		fmt.Fprintf(w, "\n%d could not be tried and stay as they are: %s.\n", len(untried), strings.Join(untried, ", "))
	}
	return nil
}

func table(w io.Writer, title, head string, rows []string) {
	if len(rows) > 0 {
		fmt.Fprintf(w, "\n<details><summary>%s</summary>\n\n%s\n%s\n\n</details>\n", title, head, strings.Join(rows, "\n"))
	}
}

func cell(s string) string {
	return strings.NewReplacer("|", " ", "\n", " ", "<", "&lt;", "@", "@\u200b").Replace(s)
}

// shown is a change as people read it.
func shown(c convert.Change) string {
	repo, was, _ := convert.SplitTag(c.From)
	_, now, digest := convert.SplitTag(c.To)
	if was != now {
		return fmt.Sprintf("%s %s → %s", repo, was, now)
	}
	return fmt.Sprintf("%s: the newest %s (%s)", repo, strings.TrimSpace(now+" build"), strings.TrimPrefix(digest, "sha256:")[:min(12, max(0, len(digest)-7))])
}

func readResults(file string) (map[string]result, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	out := map[string]result{}
	s := bufio.NewScanner(bytes.NewReader(raw))
	for s.Scan() {
		var r result
		if err := json.Unmarshal(s.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		out[r.Name] = r
	}
	return out, s.Err()
}
