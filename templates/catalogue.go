package templates

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing/fstest"

	"github.com/Disdemon/Slipway/internal/manifest"
)

// Community catalogues: see docs/adr/0038-community-templates.md.

// IndexVersion is the version of a catalogue's index.json Slipway reads.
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
	// Templates are by folder name, each with its template.toml and
	// slipway.toml.
	Templates []IndexEntry `json:"templates"`
}

// IndexEntry is one template of a catalogue.
type IndexEntry struct {
	Name  string            `json:"name"`
	Files map[string]string `json:"files"`
	// Logo is its picture, as a data: address. It is not one of Files,
	// since a Slipway from before the marketplace refuses a template with a
	// file it does not know.
	Logo string `json:"logo,omitempty"`
}

// catalogueFiles are the files a template folder may hold.
var catalogueFiles = []string{"template.toml", manifest.FileName}

// BuildIndex writes the index.json of a folder of template folders, such
// as the repository's catalogue. Only the files a template is made of are
// read.
func BuildIndex(fsys fs.FS, title string) ([]byte, error) {
	dirs, err := fs.Glob(fsys, "*/template.toml")
	if err != nil {
		return nil, err
	}
	ix := Index{Version: IndexVersion, Title: title, Templates: []IndexEntry{}}
	for _, p := range dirs {
		name := path.Dir(p)
		e := IndexEntry{Name: name, Files: map[string]string{}}
		for _, f := range catalogueFiles {
			b, err := fs.ReadFile(fsys, path.Join(name, f))
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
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
				return nil, fmt.Errorf("%s: %s: %w", name, f, err)
			}
			e.Logo = "data:" + l.Type + ";base64," + base64.StdEncoding.EncodeToString(l.Data)
			break
		}
		ix.Templates = append(ix.Templates, e)
	}
	slices.SortFunc(ix.Templates, func(a, b IndexEntry) int { return strings.Compare(a.Name, b.Name) })
	out, err := json.MarshalIndent(ix, "", " ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// CatalogueResult is what loading a catalogue gave: the templates that
// load, and why each other one did not.
type CatalogueResult struct {
	Title     string
	Templates []Template
	Skipped   []string
}

// LoadCatalogue reads a catalogue's index.json and checks every template
// in it as a built-in one is checked. Templates that do not load are left
// out, with the reason in Skipped; only an index that cannot be read at
// all is an error.
func LoadCatalogue(catalogue string, index []byte) (CatalogueResult, error) {
	if len(index) > MaxIndexSize {
		return CatalogueResult{}, fmt.Errorf("the catalogue is larger than %d MiB", MaxIndexSize>>20)
	}
	var ix Index
	if err := json.Unmarshal(index, &ix); err != nil {
		return CatalogueResult{}, fmt.Errorf("the catalogue is not an index.json: %w", err)
	}
	switch {
	case ix.Version != IndexVersion:
		return CatalogueResult{}, fmt.Errorf("the catalogue is version %d; this Slipway reads version %d", ix.Version, IndexVersion)
	case len(ix.Templates) > MaxCatalogueTemplates:
		return CatalogueResult{}, fmt.Errorf("the catalogue lists %d templates, more than %d", len(ix.Templates), MaxCatalogueTemplates)
	}
	res := CatalogueResult{Title: ix.Title}
	seen := map[string]bool{}
	for _, e := range ix.Templates {
		t, err := loadEntry(e, seen)
		if err != nil {
			res.Skipped = append(res.Skipped, fmt.Sprintf("%s: %v", e.Name, err))
			continue
		}
		t.Tier, t.Catalogue = TierCommunity, catalogue
		res.Templates = append(res.Templates, t)
	}
	slices.SortFunc(res.Templates, func(a, b Template) int { return strings.Compare(a.Name, b.Name) })
	return res, nil
}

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
	t, err := loadOne(fsys, e.Name)
	if err != nil {
		return t, err
	}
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
