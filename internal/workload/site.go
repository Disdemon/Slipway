package workload

import (
	"path"
	"slices"
	"strings"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// Site says that the workload is a website made of files only: its image is
// never run, and the edge proxy serves a folder of it. See
// docs/adr/0121-sites-without-a-container.md.
type Site struct {
	// Folder is the one in the image that holds the site, from the root, or
	// from the image's working directory. Empty means the one the build found.
	Folder string `json:"folder,omitempty"`
	// Fallback is what visitors get for an address without a file:
	// SiteIndex or SiteNotFound. Empty leaves it to what the build found.
	Fallback string `json:"fallback,omitempty"`
	// Assets is the folder, below the site's, whose files never change under
	// the same name. Empty means the one the build found, if any.
	Assets string `json:"assets,omitempty"`
	// Found is what the build of the image said about it. DokForge fills it
	// in.
	Found *FoundSite `json:"found,omitempty"`
}

// FoundSite is a website a build found in what it made.
type FoundSite struct {
	// Framework is what made it, such as vite; empty for plain files.
	Framework string `json:"framework,omitempty"`
	Folder    string `json:"folder"`
	Assets    string `json:"assets,omitempty"`
	// Index says that index.html answers every address without a file.
	Index bool `json:"index,omitempty"`
}

// What visitors get for an address without a file.
const (
	// SiteIndex gives them index.html, for a site whose pages are made in the
	// browser.
	SiteIndex = "index"
	// SiteNotFound gives them 404.html, or a plain message without one.
	SiteNotFound = "not_found"
	// SiteEither gives them 404.html, or index.html without one. It is only
	// what an empty Fallback comes to.
	SiteEither = "either"
)

// manyPages are the frameworks that write a file for each page, though the
// build says that index.html answers for those without one.
var manyPages = []string{"astro", "next"}

const maxSiteFolder = 512

// Resolved fills in what the build found and leaves out that it did: what the
// agent needs, and what the spec's hash is made of.
func (s *Site) Resolved() *Site {
	if s == nil {
		return nil
	}
	out := Site{Folder: s.Folder, Fallback: s.Fallback, Assets: strings.Trim(s.Assets, "/")}
	f := s.Found
	if f != nil && (out.Folder == "" || path.Clean(out.Folder) == f.Folder) {
		out.Folder = f.Folder
		if out.Assets == "" {
			out.Assets = f.Assets
		}
		if out.Fallback == "" && f.Index {
			out.Fallback = SiteIndex
			if slices.Contains(manyPages, f.Framework) {
				out.Fallback = SiteEither
			}
		}
	}
	if out.Folder != "" {
		out.Folder = path.Clean(out.Folder)
	}
	if out.Fallback == "" {
		out.Fallback = SiteNotFound
	}
	return &out
}

func (s Spec) validateSite(add func(string, ...any)) {
	site := s.Site
	if site == nil {
		return
	}
	for _, x := range []struct{ what, folder string }{{"folder", site.Folder}, {"folder of unchanging files", site.Assets}} {
		clean := path.Clean(x.folder)
		switch {
		case x.folder == "":
		case len(x.folder) > maxSiteFolder || strings.ContainsFunc(x.folder, func(r rune) bool { return r < ' ' || r == 0x7f || r == '\\' }):
			add("the website's %s %q is not a path", x.what, x.folder)
		case x.folder == site.Assets && strings.ContainsAny(x.folder, "*?[]{}%"):
			add("the website's %s %q has a character it cannot have", x.what, x.folder)
		case clean == "/":
			add("the website's folder cannot be the whole image")
		case clean == ".." || strings.HasPrefix(clean, "../"):
			add("the website's %s %q leads out of the app", x.what, x.folder)
		}
	}
	switch site.Fallback {
	case "", SiteIndex, SiteNotFound, SiteEither:
	default:
		add("the website's fallback %q must be %s or %s", site.Fallback, SiteIndex, SiteNotFound)
	}
	// Nothing runs, so what a program would need does nothing. Leaving it out
	// silently would hide that the service is no website.
	for _, x := range []struct {
		has  bool
		what string
	}{
		{len(s.Volumes) > 0, "keep files in volumes"},
		{len(s.Files) > 0, "have config files"},
		{len(s.Ports) > 0, "publish server ports"},
		{len(s.Command)+len(s.Entrypoint) > 0, "have a start command"},
		{s.PreDeploy != nil, "have a pre-deploy command"},
		{s.Once != nil, "run once"},
		{s.Trace != nil, "have its requests followed"},
	} {
		if x.has {
			add("a website without a container runs nothing, so it cannot %s", x.what)
		}
	}
}

func (s *Site) toProto() *agentv1.Site {
	if s == nil {
		return nil
	}
	r := s.Resolved()
	return &agentv1.Site{Folder: r.Folder, Fallback: r.Fallback, Assets: r.Assets}
}

func siteFromProto(p *agentv1.Site) *Site {
	if p == nil {
		return nil
	}
	return &Site{Folder: p.GetFolder(), Fallback: p.GetFallback(), Assets: p.GetAssets()}
}
