package workload

import (
	"strings"
	"testing"
)

func TestSiteResolved(t *testing.T) {
	vite := &FoundSite{Framework: "vite", Folder: "/app/dist", Assets: "assets", Index: true}
	astro := &FoundSite{Framework: "astro", Folder: "/app/dist", Assets: "_astro", Index: true}
	for _, c := range []struct {
		in, want Site
	}{
		{Site{}, Site{Fallback: SiteNotFound}},
		{Site{Folder: "public/"}, Site{Folder: "public", Fallback: SiteNotFound}},
		{Site{Found: vite}, Site{Folder: "/app/dist", Assets: "assets", Fallback: SiteIndex}},
		{Site{Found: astro}, Site{Folder: "/app/dist", Assets: "_astro", Fallback: SiteEither}},
		{Site{Found: vite, Fallback: SiteNotFound}, Site{Folder: "/app/dist", Assets: "assets", Fallback: SiteNotFound}},
		{Site{Found: vite, Folder: "/app/dist/"}, Site{Folder: "/app/dist", Assets: "assets", Fallback: SiteIndex}},
		// Another folder is another website, which nothing is known of.
		{Site{Found: vite, Folder: "docs"}, Site{Folder: "docs", Fallback: SiteNotFound}},
	} {
		got := c.in.Resolved()
		if *got != c.want {
			t.Errorf("%+v is %+v, want %+v", c.in, *got, c.want)
		}
		if again := got.Resolved(); *again != *got {
			t.Errorf("%+v once more is %+v", *got, *again)
		}
	}
	// The agent works out the same version as slipd.
	spec := Spec{Name: "web", Image: "app:1", Site: &Site{Found: vite}}
	if back := FromProto(spec.Proto()); back.Hash() != spec.Hash() {
		t.Error("the agent's version is another")
	}
	if plain := (Spec{Name: "web", Image: "app:1"}); plain.Hash() == spec.Hash() || FromProto(plain.Proto()).Site != nil {
		t.Error("an app is taken for a website")
	}
}

func TestSiteValidate(t *testing.T) {
	for _, c := range []struct {
		spec Spec
		want string
	}{
		{Spec{Site: &Site{}}, ""},
		{Spec{Site: &Site{Folder: "/usr/share/nginx/html", Fallback: SiteIndex}}, ""},
		{Spec{Site: &Site{Folder: "a b"}}, ""},
		{Spec{Site: &Site{Folder: "/"}}, "whole image"},
		{Spec{Site: &Site{Folder: "dist/../.."}}, "leads out"},
		{Spec{Site: &Site{Folder: "a\nb"}}, "not a path"},
		{Spec{Site: &Site{Assets: "a*"}}, "cannot have"},
		{Spec{Site: &Site{Fallback: "home"}}, "must be index or not_found"},
		{Spec{Site: &Site{}, Command: []string{"npm"}}, "cannot have a start command"},
		{Spec{Site: &Site{}, Volumes: []Volume{{Name: "data", Path: "/data"}}}, "cannot keep files"},
		{Spec{Site: &Site{}, Ports: []Port{{HostPort: 8080, ContainerPort: 80}}}, "cannot publish server ports"},
		{Spec{Site: &Site{}, PreDeploy: &PreDeploy{Command: "x"}}, "cannot have a pre-deploy command"},
		{Spec{Site: &Site{}, Once: &Once{}}, "cannot run once"},
	} {
		c.spec.Name, c.spec.Image = "web", "app:1"
		err := c.spec.Validate()
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v: %v, want %q", c.spec.Site, err, c.want)
		}
	}
}
