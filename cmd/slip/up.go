package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/manifest"
)

// slipway.toml: slip up, validate, export and eject. See
// docs/adr/0020-slipway-toml.md.

// upStack is the stack slip up applies the file as.
const upStack = "slipway"

const upUsage = `Usage: slip up [-f slipway.toml] [--project P] [--environment E] [--detach] [--prune [--yes]]
       slip validate [-f slipway.toml]
       slip export [--project P] [--environment E] [-o slipway.toml]
       slip eject [--project P] [--environment E] [--with-secrets] [-o DIR] [--force]

slip up applies a slipway.toml to an environment: each service and database
in it is made or changed to match. A service with build = "folder" is built
from that folder, which slip up uploads, without .git and what the
.gitignore files of the repository name; a .slipwayignore is used instead of
the .gitignore files beside and above it. .env files and node_modules stay
behind too, unless a .slipwayignore brings them back with a line such as
!.env. Services the file no longer has keep running; --prune removes them,
and their data. The project is the file's, or --project; it is made if it
does not exist.

slip up waits until everything it built and deployed is up, and exits with an
error if something is not; --detach returns at once. When something fails,
--prune removes nothing.

slip validate checks a slipway.toml without applying it. slip export writes
an environment's services as a slipway.toml. slip eject writes what runs them
without Slipway: docker-compose.yml, a Caddyfile, a .env and backup scripts.
`

func upFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, upUsage+"\nFlags:\n")
		fs.PrintDefaults()
	}
	return fs
}

// loadManifest reads and checks a slipway.toml.
func loadManifest(file string) (*manifest.File, []byte, error) {
	content, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) && file == manifest.FileName {
		return nil, nil, fmt.Errorf("no %s here; write one, or start from an environment with slip export", manifest.FileName)
	}
	if err != nil {
		return nil, nil, err
	}
	f, err := manifest.Load(content)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", file, err)
	}
	return f, content, nil
}

func validateCommand(args []string, stdout, stderr io.Writer) error {
	fs := upFlags("validate", stderr)
	file := fs.String("f", manifest.FileName, "the file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	f, _, err := loadManifest(*file)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s is valid: %d services, %d databases.\n", *file, len(f.Services), len(f.Databases))
	return nil
}

func upCommand(c *client, args []string, stdout, stderr io.Writer) error {
	fs := upFlags("up", stderr)
	file := fs.String("f", manifest.FileName, "the file to apply")
	project := fs.String("project", "", "the project (default: the file's project)")
	env := fs.String("environment", "", "the environment (default production)")
	prune := fs.Bool("prune", false, "remove the services the file no longer has, and their data")
	yes := fs.Bool("yes", false, "with --prune, do not ask first")
	detach := fs.Bool("detach", false, "return at once instead of following the builds and deploys")
	timeout := fs.Duration("wait", defaultBuildWait, "how long to wait for all builds and deploys together")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: slip up [-f slipway.toml] [--project P] [--environment E] [--detach] [--prune]")
	}
	f, content, err := loadManifest(*file)
	if err != nil {
		return err
	}
	switch {
	case *project == "" && f.Project == "":
		return fmt.Errorf("name the project: project = \"name\" in %s, or --project", *file)
	case *project == "":
		*project = f.Project
	case f.Project != "" && f.Project != *project:
		return fmt.Errorf("%s is for project %s, not %s", *file, f.Project, *project)
	}
	if err := ensureProject(c, *project, stdout); err != nil {
		return err
	}

	// Each folder is uploaded once, however many services build it.
	dir := filepath.Dir(*file)
	uploads := map[string]string{}
	digests := map[string]string{}
	builds := f.Builds()
	var envFiles []string
	for _, name := range slices.Sorted(maps.Keys(builds)) {
		folder := builds[name]
		if d, ok := digests[folder]; ok {
			uploads[name] = d
			continue
		}
		root := filepath.Join(dir, filepath.FromSlash(folder))
		src, err := packSource(root, sourceTop(root, dir))
		if err != nil {
			return fmt.Errorf("pack %s for %s: %w", root, name, err)
		}
		var info struct {
			Digest string `json:"digest"`
			Size   int64  `json:"size"`
		}
		if err := c.upload("/api/v1/sources", src.archive, &info); err != nil {
			return fmt.Errorf("upload %s for %s: %w", root, name, err)
		}
		fmt.Fprintf(stdout, "Uploaded %s for %s: %d files, %s.\n", displayDir(root), name, src.files, humanBytes(info.Size))
		for _, n := range src.notes {
			fmt.Fprintf(stdout, "  - %s\n", n)
		}
		envFiles = append(envFiles, src.env...)
		uploads[name], digests[folder] = info.Digest, info.Digest
	}

	if len(envFiles) > 0 {
		slices.Sort(envFiles)
		fmt.Fprintf(stdout, "Left out %s, as such files often hold secrets. Set what the app needs with slip env set,\n"+
			"or send one by naming it in %s, such as !%s\n", strings.Join(slices.Compact(envFiles), ", "), slipwayIgnore, path.Base(envFiles[0]))
	}

	before, err := stackServices(c, *project, *env)
	if err != nil {
		return err
	}
	ref := svcRef{project: *project, env: *env, name: upStack}
	body := map[string]any{"kind": "slipway", "content": string(content)}
	if len(uploads) > 0 {
		body["uploads"] = uploads
	}
	var st stackView
	if err := c.do(http.MethodPut, stackPath(ref, ""), body, &st); err != nil {
		return err
	}
	removed := st.Removed
	if *prune {
		st.Removed = nil
	}
	printStack(stdout, st, true)
	problems := st.failures()
	if !*detach {
		bad, err := followStack(c, st, before, *timeout, stdout)
		if err != nil {
			return err
		}
		problems = append(problems, bad...)
	}
	if len(problems) > 0 {
		if len(removed) > 0 && *prune {
			fmt.Fprintf(stdout, "\nNot everything is up, so nothing was removed. Still running: %s\n", strings.Join(removed, ", "))
		}
		return errors.New(strings.Join(problems, "; "))
	}
	if !*prune || len(removed) == 0 {
		return nil
	}
	if !*yes {
		fmt.Fprintf(stdout, "\nRemove %s, and their data? This cannot be undone. [y/N] ", strings.Join(removed, ", "))
		line, _ := bufio.NewReader(stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			fmt.Fprintln(stdout, "Nothing removed.")
			return nil
		}
	}
	for _, name := range removed {
		if err := c.do(http.MethodDelete, svcRef{project: *project, env: *env, name: name}.path(""), nil, nil); err != nil {
			return fmt.Errorf("remove %s: %w", name, err)
		}
		fmt.Fprintf(stdout, "Removed %s.\n", name)
	}
	return nil
}

// stackServices are an environment's services by name.
func stackServices(c *client, project, env string) (map[string]serviceView, error) {
	p := projectPath(project) + "/services"
	if env == "" {
		env = defaultEnvironment
	}
	var resp struct {
		Services []serviceView `json:"services"`
	}
	if err := c.do(http.MethodGet, p+"?environment="+url.QueryEscape(env), nil, &resp); err != nil {
		return nil, err
	}
	out := map[string]serviceView{}
	for _, s := range resp.Services {
		out[s.Name] = s
	}
	return out, nil
}

// followStack follows what applying a stack started, one service at a time,
// and returns what went wrong.
func followStack(c *client, st stackView, before map[string]serviceView, timeout time.Duration, stdout io.Writer) ([]string, error) {
	after, err := stackServices(c, st.Project, st.Environment)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	var problems []string
	for _, name := range st.Services {
		was, is := before[name], after[name]
		var err error
		switch {
		case is.Build.Number > was.Build.Number && is.Build.Status == "waiting":
			// The job that runs slip up may be part of the CI it waits for.
			fmt.Fprintf(stdout, "\n%s is built once its commit's CI passes; slip up does not wait for that.\n", is.ref())
		case is.Build.Number > was.Build.Number:
			fmt.Fprintf(stdout, "\n%s build #%d:\n", is.ref(), is.Build.Number)
			err = followBuild(c, is.ref(), is.Build.Number, time.Until(deadline), stdout)
		case is.Deploy.Number > was.Deploy.Number && is.NodeID == "":
			fmt.Fprintf(stdout, "\n%s starts when a server can run it.\n", is.ref())
		case is.Deploy.Number > was.Deploy.Number:
			fmt.Fprintln(stdout)
			err = waitForDeploy(c, is.ref(), is.Deploy.Number, time.Until(deadline), stdout)
		}
		if err != nil {
			problems = append(problems, name+": "+err.Error())
		}
	}
	return problems, nil
}

// ensureProject makes the project if it does not exist.
func ensureProject(c *client, project string, stdout io.Writer) error {
	var resp struct {
		Projects []struct {
			Name string `json:"name"`
		} `json:"projects"`
	}
	if err := c.do(http.MethodGet, "/api/v1/projects", nil, &resp); err != nil {
		return err
	}
	for _, p := range resp.Projects {
		if p.Name == project {
			return nil
		}
	}
	if err := c.do(http.MethodPost, "/api/v1/projects", map[string]string{"name": project}, nil); err != nil {
		return fmt.Errorf("make project %s: %w", project, err)
	}
	fmt.Fprintf(stdout, "Made project %s.\n", project)
	return nil
}

// upload sends a gzipped archive, with no time limit: it can be large.
func (c *client) upload(p string, archive []byte, out any) error {
	req, err := http.NewRequest(http.MethodPost, c.base+p, bytes.NewReader(archive))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/gzip")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	hc := *c.http
	hc.Timeout = 0
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach slipd at %s: %w", c.base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return c.apiError(resp)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func displayDir(p string) string {
	if p == "." {
		return "this folder"
	}
	return p
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

func exportCommand(c *client, args []string, stdout, stderr io.Writer) error {
	fs := upFlags("export", stderr)
	scope := addScopeFlags(fs)
	out := fs.String("o", "", "write it to this file instead of printing it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ref := scope.ref("")
	p := projectPath(ref.project) + "/manifest"
	if !ref.production() {
		p += "?environment=" + url.QueryEscape(ref.env)
	}
	var resp struct {
		Content string `json:"content"`
	}
	if err := c.do(http.MethodGet, p, nil, &resp); err != nil {
		return err
	}
	if *out == "" {
		_, err := io.WriteString(stdout, resp.Content)
		return err
	}
	if err := os.WriteFile(*out, []byte(resp.Content), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Wrote %s. Apply it with: slip up -f %s\n", *out, *out)
	return nil
}

func ejectCommand(c *client, args []string, stdout, stderr io.Writer) error {
	fs := upFlags("eject", stderr)
	scope := addScopeFlags(fs)
	withSecrets := fs.Bool("with-secrets", false, "write the secrets' values into .env")
	dir := fs.String("o", "", "the folder to write to (default: PROJECT-eject, or PROJECT-ENVIRONMENT-eject)")
	force := fs.Bool("force", false, "write over files that are there")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ref := scope.ref("")
	if *dir == "" {
		*dir = ref.project + "-eject"
		if !ref.production() {
			*dir = ref.project + "-" + ref.env + "-eject"
		}
	}
	var out struct {
		Files map[string]string `json:"files"`
		Notes []string          `json:"notes"`
	}
	body := map[string]any{"environment": ref.env, "with_secrets": *withSecrets}
	if err := c.do(http.MethodPost, projectPath(ref.project)+"/eject", body, &out); err != nil {
		return err
	}
	names := slices.Sorted(maps.Keys(out.Files))
	if !*force {
		for _, name := range names {
			if _, err := os.Stat(filepath.Join(*dir, filepath.FromSlash(name))); err == nil {
				return fmt.Errorf("%s is there already; eject into another folder with -o, or write over it with --force", filepath.Join(*dir, name))
			}
		}
	}
	for _, name := range names {
		p := filepath.Join(*dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		switch {
		case path.Ext(name) == ".sh":
			mode = 0o755
		case name == ".env":
			mode = 0o600
		}
		if err := os.WriteFile(p, []byte(out.Files[name]), mode); err != nil {
			return err
		}
	}
	fmt.Fprintf(stdout, "Wrote %s to %s. Start it with: cd %s && docker compose up -d\n", strings.Join(names, ", "), *dir, *dir)
	if !*withSecrets {
		fmt.Fprintln(stdout, "The secrets' values are not in .env: fill them in, or eject again with --with-secrets.")
	}
	if len(out.Notes) > 0 {
		fmt.Fprintln(stdout, "\nTo do by hand:")
		for _, n := range out.Notes {
			fmt.Fprintf(stdout, "  - %s\n", n)
		}
	}
	return nil
}
