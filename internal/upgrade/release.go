// Package upgrade upgrades slipd and the agents to a new release: it finds
// and checks releases, and runs the steps that replace slipd and undo the
// change if the new one is not healthy. See docs/adr/0029-self-upgrade.md.
package upgrade

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Where releases come from by default.
const (
	DefaultRepo = "Disdemon/Slipway"
	DefaultAPI  = "https://api.github.com"
	DefaultWeb  = "https://github.com"
)

// SumsFile lists a release's files with their SHA-256 sums, as sha256sum
// writes it.
const SumsFile = "SHA256SUMS"

// Release is a published Slipway release.
type Release struct {
	Version   string    `json:"version"`
	URL       string    `json:"url,omitempty"`
	Published time.Time `json:"published,omitzero"`
}

// Source is where releases come from: GitHub, or a folder of binaries
// built with deploy/build-release.sh.
type Source struct {
	// API is the GitHub API's base URL; empty means DefaultAPI.
	API string
	// Web is GitHub's base URL, which downloads come from; empty means
	// DefaultWeb.
	Web string
	// Repo is the repository, owner/name; empty means DefaultRepo.
	Repo string
	// Dir, when set, holds the binaries and their SHA256SUMS; nothing is
	// downloaded.
	Dir string
	// HTTP is the client for GitHub; nil means one with a timeout.
	HTTP *http.Client
}

func (s Source) client() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

func (s Source) repo() string {
	if s.Repo != "" {
		return s.Repo
	}
	return DefaultRepo
}

// Latest returns the newest published release.
func (s Source) Latest(ctx context.Context) (Release, error) {
	api := strings.TrimRight(s.API, "/")
	if api == "" {
		api = DefaultAPI
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"/repos/"+s.repo()+"/releases/latest", nil)
	if err != nil {
		return Release{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := s.client().Do(req.WithContext(ctx))
	if err != nil {
		return Release{}, fmt.Errorf("look up the latest release: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return Release{}, errors.New("no release has been published yet")
	}
	if res.StatusCode != http.StatusOK {
		return Release{}, fmt.Errorf("look up the latest release: GitHub answered %s", res.Status)
	}
	var body struct {
		Tag       string    `json:"tag_name"`
		URL       string    `json:"html_url"`
		Published time.Time `json:"published_at"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&body); err != nil {
		return Release{}, fmt.Errorf("read the latest release: %w", err)
	}
	if !ValidVersion(body.Tag) {
		return Release{}, fmt.Errorf("the latest release has an unexpected name %q", body.Tag)
	}
	return Release{Version: body.Tag, URL: body.URL, Published: body.Published}, nil
}

var versionRE = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?$`)

// ValidVersion reports whether v names a release, such as v1.4.2.
func ValidVersion(v string) bool { return versionRE.MatchString(v) }

// Newer reports whether release a is newer than b. A version that does not
// name a release, such as "dev", is newer than nothing and older than
// nothing.
func Newer(a, b string) bool {
	ma, mb := versionRE.FindStringSubmatch(a), versionRE.FindStringSubmatch(b)
	if ma == nil || mb == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(ma[i])
		y, _ := strconv.Atoi(mb[i])
		if x != y {
			return x > y
		}
	}
	// A pre-release comes before its release.
	switch {
	case ma[4] == mb[4]:
		return false
	case ma[4] == "":
		return true
	case mb[4] == "":
		return false
	}
	return ma[4] > mb[4]
}

// File is one checked file of a release.
type File struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Bundle is the part of a release this cluster needs, in a folder, each
// file checked against the release's SHA256SUMS.
type Bundle struct {
	Version string
	Dir     string
	Files   map[string]File
}

// Agent returns the slip-agent binary for an architecture, as Go names it.
func (b Bundle) Agent(arch string) (File, bool) {
	f, ok := b.Files["slip-agent-linux-"+arch]
	return f, ok
}

// Fetch copies the named files of a release into dir, checking each
// against the release's SHA256SUMS: every one of required, and those of
// optional the release has. A file that does not match is not kept.
func (s Source) Fetch(ctx context.Context, version, dir string, required, optional []string) (Bundle, error) {
	if s.Dir == "" && !ValidVersion(version) {
		return Bundle{}, fmt.Errorf("%q is not a release version, such as v1.2.3", version)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Bundle{}, err
	}
	sums, err := s.open(ctx, version, SumsFile)
	if err != nil {
		return Bundle{}, err
	}
	data, err := io.ReadAll(io.LimitReader(sums, 1<<20))
	sums.Close()
	if err != nil {
		return Bundle{}, fmt.Errorf("read %s: %w", SumsFile, err)
	}
	want := parseSums(data)
	if err := os.WriteFile(filepath.Join(dir, SumsFile), data, 0o600); err != nil {
		return Bundle{}, err
	}
	b := Bundle{Version: version, Dir: dir, Files: map[string]File{}}
	names := append([]string{}, required...)
	for _, n := range optional {
		if _, ok := want[n]; ok {
			names = append(names, n)
		}
	}
	for _, name := range names {
		sum, ok := want[name]
		if !ok {
			return Bundle{}, fmt.Errorf("release %s has no %s", version, name)
		}
		f, err := s.fetchFile(ctx, version, dir, name, sum)
		if err != nil {
			return Bundle{}, err
		}
		b.Files[name] = f
	}
	return b, nil
}

func (s Source) fetchFile(ctx context.Context, version, dir, name, sum string) (File, error) {
	path := filepath.Join(dir, name)
	if f, err := check(path, sum); err == nil {
		return f, nil // already here from an earlier try
	}
	r, err := s.open(ctx, version, name)
	if err != nil {
		return File{}, err
	}
	defer r.Close()
	tmp, err := os.CreateTemp(dir, name+".*")
	if err != nil {
		return File{}, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), r)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return File{}, fmt.Errorf("download %s: %w", name, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return File{}, fmt.Errorf("%s does not match the release's checksum; not using it", name)
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return File{}, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return File{}, err
	}
	return File{Path: path, SHA256: sum, Size: n}, nil
}

// open opens one file of a release.
func (s Source) open(ctx context.Context, version, name string) (io.ReadCloser, error) {
	if s.Dir != "" {
		f, err := os.Open(filepath.Join(s.Dir, name))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		return f, nil
	}
	web := strings.TrimRight(s.Web, "/")
	if web == "" {
		web = DefaultWeb
	}
	u := web + "/" + s.repo() + "/releases/download/" + version + "/" + name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	res, err := s.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", name, err)
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		if res.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("release %s has no %s; has it been published?", version, name)
		}
		return nil, fmt.Errorf("download %s: GitHub answered %s", name, res.Status)
	}
	return res.Body, nil
}

// Open loads a bundle Fetch made, checking every file again.
func Open(dir, version string) (Bundle, error) {
	data, err := os.ReadFile(filepath.Join(dir, SumsFile))
	if err != nil {
		return Bundle{}, err
	}
	b := Bundle{Version: version, Dir: dir, Files: map[string]File{}}
	for name, sum := range parseSums(data) {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		f, err := check(path, sum)
		if err != nil {
			return Bundle{}, err
		}
		b.Files[name] = f
	}
	return b, nil
}

// check hashes a file and compares it with sum.
func check(path, sum string) (File, error) {
	f, err := os.Open(path)
	if err != nil {
		return File{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return File{}, err
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return File{}, fmt.Errorf("%s does not match the release's checksum", filepath.Base(path))
	}
	return File{Path: path, SHA256: sum, Size: n}, nil
}

// parseSums reads sha256sum's output: "<hex>  <name>" (or " *<name>").
func parseSums(data []byte) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		sum, name, ok := strings.Cut(strings.TrimSpace(sc.Text()), " ")
		if !ok || len(sum) != 64 {
			continue
		}
		name = strings.TrimPrefix(strings.TrimSpace(name), "*")
		if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
			continue
		}
		out[name] = strings.ToLower(sum)
	}
	return out
}

// BinaryVersion runs a slipd or slip-agent binary to ask its version: a
// check that it runs on this server at all.
func BinaryVersion(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "-version").Output()
	if err != nil {
		return "", fmt.Errorf("the new binary does not run on this server: %w", err)
	}
	// "slipd v1.2.3 (commit abc, built ...)"
	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		return "", fmt.Errorf("the new binary printed %q for its version", strings.TrimSpace(string(out)))
	}
	return fields[1], nil
}
