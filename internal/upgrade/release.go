// Package upgrade upgrades slipd and the agents to a new release: it finds
// and checks releases, and runs the steps that replace slipd and undo the
// change if the new one is not healthy. See docs/adr/0029-self-upgrade.md
// and, for how releases are signed, docs/adr/0055-signed-releases.md.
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
	"slices"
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

// SumsSignature is SumsFile's Sigstore bundle: who signed it, and the proof.
const SumsSignature = SumsFile + ".sigstore.json"

// VerifyFunc checks that bundle is a signature over sums by the release
// workflow on the tag version, or on any release tag when version is empty,
// and returns the tag. signing.Verifier.Verify is one.
type VerifyFunc func(ctx context.Context, sums, bundle []byte, version string) (string, error)

// Release is a published Slipway release.
type Release struct {
	Version   string    `json:"version"`
	URL       string    `json:"url,omitempty"`
	Published time.Time `json:"published,omitzero"`
	// Summary is how its notes begin, as plain text.
	Summary string `json:"summary,omitempty"`
	// Security says that it, or a release between it and the running one,
	// fixes a security problem.
	Security bool `json:"security,omitempty"`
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
	// Verify checks each release's signature. Without it, nothing is
	// fetched unless Unsigned allows the folder.
	Verify VerifyFunc
	// Unsigned accepts a Dir that has no signature, for binaries built by
	// hand. It never applies to a download.
	Unsigned bool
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

// githubRelease is a release as GitHub's API has it.
type githubRelease struct {
	Tag        string    `json:"tag_name"`
	URL        string    `json:"html_url"`
	Published  time.Time `json:"published_at"`
	Body       string    `json:"body"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
}

// github reads path of the repository from GitHub's API.
func (s Source) github(ctx context.Context, path string, limit int64, into any) error {
	api := strings.TrimRight(s.API, "/")
	if api == "" {
		api = DefaultAPI
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"/repos/"+s.repo()+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := s.client().Do(req)
	if err != nil {
		return fmt.Errorf("look up the latest release: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return errors.New("no release has been published yet")
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("look up the latest release: GitHub answered %s", res.Status)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, limit)).Decode(into); err != nil {
		return fmt.Errorf("read the latest release: %w", err)
	}
	return nil
}

// Latest returns the newest published release.
func (s Source) Latest(ctx context.Context) (Release, error) {
	var r githubRelease
	if err := s.github(ctx, "/releases/latest", 1<<20, &r); err != nil {
		return Release{}, err
	}
	if !ValidVersion(r.Tag) {
		return Release{}, fmt.Errorf("the latest release has an unexpected name %q", r.Tag)
	}
	return Release{Version: r.Tag, URL: r.URL, Published: r.Published, Summary: summary(r.Body), Security: fixesSecurity(r.Body)}, nil
}

// SecuritySince reports whether a release newer than running fixes a security
// problem, among the last 20.
func (s Source) SecuritySince(ctx context.Context, running string) (bool, error) {
	var list []githubRelease
	// Each release lists its files, so the answer is long.
	if err := s.github(ctx, "/releases?per_page=20", 16<<20, &list); err != nil {
		return false, err
	}
	return slices.ContainsFunc(list, func(r githubRelease) bool {
		return !r.Draft && !r.Prerelease && Newer(r.Tag, running) && fixesSecurity(r.Body)
	}), nil
}

var (
	securityHeading = regexp.MustCompile(`(?m)^### Security[ \t\r]*$`)
	markdownLink    = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
)

// fixesSecurity reports whether release notes have a Security section. Ours
// have one only when a release fixes a security problem.
func fixesSecurity(notes string) bool { return securityHeading.MatchString(notes) }

// summary returns the paragraph release notes begin with, without its
// markup, or "" when they begin with something else.
func summary(notes string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(strings.ReplaceAll(notes, "\r\n", "\n")), "\n\n")
	if first == "" || strings.ContainsAny(first[:1], "#-*>|`<") {
		return ""
	}
	first = strings.NewReplacer("**", "", "`", "").Replace(markdownLink.ReplaceAllString(first, "$1"))
	r := []rune(strings.Join(strings.Fields(first), " "))
	if len(r) > 600 {
		r = append(r[:599], '…')
	}
	return string(r)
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

// sums reads a release's SHA256SUMS and checks its signature. The tag it
// returns is the release the signature was made for, or "" for a folder
// that Unsigned let through.
func (s Source) sums(ctx context.Context, version string) (sums, signature []byte, tag string, err error) {
	sums, err = s.read(ctx, version, SumsFile)
	if err != nil {
		return nil, nil, "", err
	}
	if s.Dir != "" {
		if _, err := os.Stat(filepath.Join(s.Dir, SumsSignature)); errors.Is(err, os.ErrNotExist) {
			if s.Unsigned {
				return sums, nil, "", nil
			}
			return nil, nil, "", fmt.Errorf("%s has no %s, so nothing says who made these files; pass --unsigned if you built them yourself", s.Dir, SumsSignature)
		}
	}
	name := "release " + version
	if s.Dir != "" {
		name = s.Dir
	}
	signature, err = s.read(ctx, version, SumsSignature)
	if err != nil {
		return nil, nil, "", fmt.Errorf("%s has no usable signature; not installing it: %w", name, err)
	}
	if s.Verify == nil {
		return nil, nil, "", errors.New("this program cannot check release signatures; not installing anything")
	}
	tag, err = s.Verify(ctx, sums, signature, version)
	if err != nil {
		return nil, nil, "", fmt.Errorf("the signature of %s does not check out; not installing it: %w", name, err)
	}
	return sums, signature, tag, nil
}

// read reads one small file of a release.
func (s Source) read(ctx context.Context, version, name string) ([]byte, error) {
	r, err := s.open(ctx, version, name)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	return data, nil
}

// SignedVersion checks a Dir's signature and returns the release it was
// signed for, or "" for an unsigned folder that Unsigned allows.
func (s Source) SignedVersion(ctx context.Context) (string, error) {
	_, _, tag, err := s.sums(ctx, "")
	return tag, err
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

// Fetch copies the named files of a release into dir: every one of required,
// and those of optional the release has. The release's SHA256SUMS must be
// signed by the release workflow for this version, and each file must match
// it; a file that does not is not kept.
func (s Source) Fetch(ctx context.Context, version, dir string, required, optional []string) (Bundle, error) {
	if s.Dir == "" && !ValidVersion(version) {
		return Bundle{}, fmt.Errorf("%q is not a release version, such as v1.2.3", version)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Bundle{}, err
	}
	data, signature, _, err := s.sums(ctx, version)
	if err != nil {
		return Bundle{}, err
	}
	want := parseSums(data)
	if err := os.WriteFile(filepath.Join(dir, SumsFile), data, 0o600); err != nil {
		return Bundle{}, err
	}
	if signature != nil {
		if err := os.WriteFile(filepath.Join(dir, SumsSignature), signature, 0o600); err != nil {
			return Bundle{}, err
		}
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
