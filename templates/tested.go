package templates

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/Disdemon/DokForge/internal/upgrade"
)

// The tested templates between two releases: see
// docs/adr/0123-templates-between-releases.md.

// LoadTested reads the index.json of the tested templates that CI publishes.
func LoadTested(index []byte) (CatalogueResult, error) {
	return loadIndex(index, TierVerified, "")
}

// For leaves out the templates that need a newer DokForge than version, with
// the reason.
func (res CatalogueResult) For(version string) CatalogueResult {
	res.Templates = slices.DeleteFunc(res.Templates, func(t Template) bool {
		// A build of one's own has no version to compare.
		if t.Needs == "" || !upgrade.Newer(t.Needs, version) {
			return false
		}
		res.Skipped = append(res.Skipped, fmt.Sprintf("%s: needs DokForge %s", t.Name, t.Needs))
		return true
	})
	return res
}

// Newest puts the published templates over the built-in ones where they are
// newer: where the built-in one is one of those the published one replaces.
// Otherwise the built-in one is the newer: what was fetched is from before an
// upgrade of DokForge, or the test of the newer one failed. Published ones that
// this release does not have at all are added.
func Newest(builtin, published []Template) []Template {
	out := slices.Clone(builtin)
	for _, p := range published {
		i := slices.IndexFunc(out, func(t Template) bool { return t.Name == p.Name })
		switch {
		case i < 0:
			out = append(out, p)
		case slices.Contains(p.Replaces, out[i].Digest):
			out[i] = p
		}
	}
	slices.SortFunc(out, func(a, b Template) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// PublishTested makes the index.json of the tested templates: of those in
// passed, whose deploy test has just gone well, what the folder has; of the
// others what was published before, which may be nothing. history gives the
// digests of a template up to now, from the repository.
func PublishTested(fsys fs.FS, title string, before []byte, passed []string, history func(name string) ([]string, error)) (index []byte, notes []string, err error) {
	var old Index
	if len(before) > 0 {
		if err := json.Unmarshal(before, &old); err != nil {
			return nil, nil, fmt.Errorf("what was published before: %w", err)
		}
	}
	dirs, err := fs.Glob(fsys, "*/template.toml")
	if err != nil {
		return nil, nil, err
	}
	ix := Index{Version: IndexVersion, Title: title, Templates: []IndexEntry{}}
	for _, p := range dirs {
		e, err := readEntry(fsys, path.Dir(p))
		if err != nil {
			return nil, nil, err
		}
		digest := filesDigest(e.Files)
		had, err := history(e.Name)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", e.Name, err)
		}
		e.Replaces = slices.DeleteFunc(slices.Clone(had), func(d string) bool { return d == digest })
		slices.Sort(e.Replaces)
		e.Replaces = slices.Compact(e.Replaces)
		i := slices.IndexFunc(old.Templates, func(o IndexEntry) bool { return o.Name == e.Name })
		if i < 0 {
			if slices.Contains(passed, e.Name) {
				ix.Templates = append(ix.Templates, e)
				notes = append(notes, e.Name+": new")
			} else {
				notes = append(notes, e.Name+": not published yet, as its test has not passed")
			}
			continue
		}
		was := old.Templates[i]
		switch wasDigest := filesDigest(was.Files); {
		case wasDigest == digest:
			ix.Templates = append(ix.Templates, e)
		case !slices.Contains(had, wasDigest) && slices.Contains(was.Replaces, digest):
			// A run for a later commit was faster.
			ix.Templates = append(ix.Templates, was)
			notes = append(notes, e.Name+": a newer one is published already")
		case slices.Contains(passed, e.Name):
			ix.Templates = append(ix.Templates, e)
			notes = append(notes, e.Name+": changed")
		default:
			ix.Templates = append(ix.Templates, was)
			notes = append(notes, e.Name+": stays as it was, as the test of the new one has not passed")
		}
	}
	index, err = ix.write()
	return index, notes, err
}

// Digest is the hash of a template's two files, by which a version of it is
// known.
func Digest(template, stack string) string {
	return filesDigest(map[string]string{catalogueFiles[0]: template, catalogueFiles[1]: stack})
}

// Published is what CI publishes: the index.json as text, exactly as it was
// signed, and the signature. One file holds both, so that nobody gets the one
// without the other.
type Published struct {
	Version   int             `json:"version"`
	Index     string          `json:"index"`
	Signature json.RawMessage `json:"signature"`
}

// OpenPublished takes what CI published apart. The signature is still to be
// checked.
func OpenPublished(raw []byte) (index, signature []byte, err error) {
	if len(raw) > MaxIndexSize {
		return nil, nil, fmt.Errorf("it is larger than %d MiB", MaxIndexSize>>20)
	}
	var p Published
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, nil, fmt.Errorf("it is not JSON: %w", err)
	}
	if p.Version != IndexVersion || p.Index == "" || len(p.Signature) == 0 {
		return nil, nil, fmt.Errorf("version %d of it, or a part of it, is not for this DokForge", p.Version)
	}
	return []byte(p.Index), p.Signature, nil
}
