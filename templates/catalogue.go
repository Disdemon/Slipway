package templates

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing/fstest"
	"time"

	"github.com/Disdemon/DokForge/internal/manifest"
)

// Community catalogues: see docs/adr/0038-community-templates.md.

// IndexVersion is the version of a catalogue's index.json DokForge reads.
const IndexVersion = 1

// MaxIndexSize bounds a catalogue's index.json.
const MaxIndexSize = 16 << 20

// MaxCatalogueTemplates bounds how many templates one catalogue lists.
const MaxCatalogueTemplates = 2000

// Index is a catalogue's index.json: every template with its files, so a
// catalogue is one request.
type Index struct {
	Version int    `json:"version"`
	Title   string `json:"title,omitempty"`
	// Checks is where to read which of them start: the address of a
	// checks.json, relative to the index's own.
	Checks string `json:"checks,omitempty"`
	// Templates are by folder name, each with its template.toml and
	// dokforge.toml.
	Templates []IndexEntry `json:"templates"`
}

// IndexEntry is one template of a catalogue.
type IndexEntry struct {
	Name  string            `json:"name"`
	Files map[string]string `json:"files"`
	// Logo is its picture, as a data: address. It is not one of Files,
	// since a DokForge from before the marketplace refuses a template with a
	// file it does not know.
	Logo string `json:"logo,omitempty"`
	// Replaces are the digests of what the template was before, for the tested
	// ones only. See Newest.
	Replaces []string `json:"replaces,omitempty"`
}

// catalogueFiles are the files a template folder may hold.
var catalogueFiles = []string{"template.toml", manifest.FileName}

// BuildIndex writes the index.json of a folder of template folders, such
// as the repository's catalogue. Only the files a template is made of are
// read.
func BuildIndex(fsys fs.FS, title, checks string) ([]byte, error) {
	dirs, err := fs.Glob(fsys, "*/template.toml")
	if err != nil {
		return nil, err
	}
	ix := Index{Version: IndexVersion, Title: title, Checks: checks, Templates: []IndexEntry{}}
	for _, p := range dirs {
		e, err := readEntry(fsys, path.Dir(p))
		if err != nil {
			return nil, err
		}
		ix.Templates = append(ix.Templates, e)
	}
	return ix.write()
}

// readEntry reads one template folder.
func readEntry(fsys fs.FS, name string) (IndexEntry, error) {
	e := IndexEntry{Name: name, Files: map[string]string{}}
	for _, f := range catalogueFiles {
		b, err := fs.ReadFile(fsys, path.Join(name, f))
		if err != nil {
			return e, fmt.Errorf("%s: %w", name, err)
		}
		e.Files[f] = string(b)
	}
	for _, f := range LogoFiles {
		raw, err := fs.ReadFile(fsys, path.Join(name, f))
		if err != nil {
			continue
		}
		l, err := newLogo(f, raw)
		if err != nil {
			return e, fmt.Errorf("%s: %s: %w", name, f, err)
		}
		e.Logo = "data:" + l.Type + ";base64," + base64.StdEncoding.EncodeToString(l.Data)
		break
	}
	return e, nil
}

func (ix Index) write() ([]byte, error) {
	slices.SortFunc(ix.Templates, func(a, b IndexEntry) int { return strings.Compare(a.Name, b.Name) })
	out, err := json.MarshalIndent(ix, "", " ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// filesDigest is a hash of a template's files, by name.
func filesDigest(files map[string]string) string {
	h := sha256.New()
	for _, name := range catalogueFiles {
		fmt.Fprintf(h, "%s %d\n%s", name, len(files[name]), files[name])
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// TrialResult is what deploying a community template on a test server gave.
type TrialResult struct {
	// At is the day, and OK whether it started and answered at its domain.
	At string `json:"at"`
	OK bool   `json:"ok"`
	// Why says what went wrong.
	Why string `json:"why,omitempty"`
}

// Trials is a checks.json: what trying the templates of a catalogue gave, by
// name.
type Trials struct {
	Version int `json:"version"`
	Apps    map[string]struct {
		TrialResult
		// Digest is of the files that were tried.
		Digest string `json:"digest"`
	} `json:"apps"`
}

// MaxChecksSize bounds a checks.json.
const MaxChecksSize = 4 << 20

// LoadTrials reads a checks.json.
func LoadTrials(raw []byte) (Trials, error) {
	var out Trials
	if err := json.Unmarshal(raw, &out); err != nil {
		return Trials{}, fmt.Errorf("it is not a checks.json: %w", err)
	}
	if out.Version != 1 {
		return Trials{}, fmt.Errorf("it is version %d; this DokForge reads version 1", out.Version)
	}
	return out, nil
}

// Of is the result of a template: nil when it was not tried, or has changed
// since.
func (c Trials) Of(t Template) *TrialResult {
	a, ok := c.Apps[t.Name]
	if _, err := time.Parse(time.DateOnly, a.At); !ok || err != nil || a.Digest == "" || a.Digest != t.Digest {
		return nil
	}
	r := a.TrialResult
	if r.OK {
		r.Why = ""
	}
	if len(r.Why) > 300 {
		r.Why = strings.ToValidUTF8(r.Why[:300], "") + "..."
	}
	return &r
}

// CatalogueResult is what loading a catalogue gave: the templates that
// load, and why each other one did not.
type CatalogueResult struct {
	Title     string
	Checks    string
	Templates []Template
	Skipped   []string
}

// LoadCatalogue reads a catalogue's index.json and checks every template
// in it as a built-in one is checked. Templates that do not load are left
// out, with the reason in Skipped; only an index that cannot be read at
// all is an error.
func LoadCatalogue(catalogue string, index []byte) (CatalogueResult, error) {
	return loadIndex(index, TierCommunity, catalogue)
}

func loadIndex(index []byte, tier, catalogue string) (CatalogueResult, error) {
	if len(index) > MaxIndexSize {
		return CatalogueResult{}, fmt.Errorf("the catalogue is larger than %d MiB", MaxIndexSize>>20)
	}
	var ix Index
	if err := json.Unmarshal(index, &ix); err != nil {
		return CatalogueResult{}, fmt.Errorf("the catalogue is not an index.json: %w", err)
	}
	switch {
	case ix.Version != IndexVersion:
		return CatalogueResult{}, fmt.Errorf("the catalogue is version %d; this DokForge reads version %d", ix.Version, IndexVersion)
	case len(ix.Templates) > MaxCatalogueTemplates:
		return CatalogueResult{}, fmt.Errorf("the catalogue lists %d templates, more than %d", len(ix.Templates), MaxCatalogueTemplates)
	}
	res := CatalogueResult{Title: ix.Title, Checks: ix.Checks}
	seen := map[string]bool{}
	for _, e := range ix.Templates {
		t, err := loadEntry(e, seen)
		if err != nil {
			res.Skipped = append(res.Skipped, fmt.Sprintf("%s: %v", e.Name, err))
			continue
		}
		t.Tier, t.Catalogue = tier, catalogue
		res.Templates = append(res.Templates, t)
	}
	slices.SortFunc(res.Templates, func(a, b Template) int { return strings.Compare(a.Name, b.Name) })
	return res, nil
}

// LoadOwn reads a template somebody saved from a project, from its two files.
func LoadOwn(name string, files map[string]string) (Template, error) {
	fsys := fstest.MapFS{}
	for file, content := range files {
		fsys[path.Join(name, file)] = &fstest.MapFile{Data: []byte(content)}
	}
	t, err := loadOne(fsys, name, true)
	t.Tier, t.Catalogue = TierOwn, OwnCatalogue
	return t, err
}

// OwnCatalogue is what the templates people saved go by where a catalogue is
// named. No catalogue can have that name.
const OwnCatalogue = "own"

func loadEntry(e IndexEntry, seen map[string]bool) (Template, error) {
	switch {
	case seen[e.Name]:
		return Template{}, errors.New("listed twice")
	case e.Name == "" || strings.ContainsAny(e.Name, "/\\.") || e.Name != strings.TrimSpace(e.Name):
		return Template{}, errors.New("not a folder name")
	}
	seen[e.Name] = true
	fsys := fstest.MapFS{}
	for name, content := range e.Files {
		if !slices.Contains(catalogueFiles, name) {
			return Template{}, fmt.Errorf("has a file %q; a template is %s", name, strings.Join(catalogueFiles, " and "))
		}
		fsys[e.Name+"/"+name] = &fstest.MapFile{Data: []byte(content)}
	}
	t, err := loadOne(fsys, e.Name, false)
	if err != nil {
		return t, err
	}
	t.Replaces = e.Replaces
	// A template without its logo is still a template.
	for _, name := range LogoFiles {
		if raw, ok := strings.CutPrefix(e.Logo, "data:"+logoTypes[path.Ext(name)]+";base64,"); ok {
			if data, err := base64.StdEncoding.DecodeString(raw); err == nil {
				t.setLogo(name, data)
			}
		}
	}
	return t, nil
}
