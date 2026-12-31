package convert

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestNewestTag(t *testing.T) {
	for _, tc := range []struct {
		tag   string
		tags  []string
		patch bool
		want  string
	}{
		{"1.2.3", []string{"1.2.4", "1.10.0", "1.9.9", "2.0.0", "1.11.0-rc1", "v1.12.0", "latest", "1.12"}, false, "1.10.0"},
		{"v1.9", []string{"v1.10", "v1.11.2", "1.12", "v2.0"}, false, "v1.10"},
		{"1.27-alpine", []string{"1.29-alpine", "1.31", "1.30-alpine3.22"}, false, "1.29-alpine"},
		{"8.0.4", []string{"8.0.17", "8.2.1", "9.0.0"}, true, "8.0.17"},
		{"17.2", []string{"17.6", "18.1"}, true, "17.6"},
		{"2026.11.2", []string{"2026.12.1", "2027.1.0"}, false, "2027.1.0"},
		{"3.1.0.4875-ls40", []string{"3.1.0.4875-ls44", "3.1.2.5000-ls41", "3.2.0.1"}, false, "3.1.2.5000-ls41"},
		{"RELEASE.2026-10-15T00-00-00Z", []string{"RELEASE.2026-12-15T00-00-00Z"}, false, "RELEASE.2026-10-15T00-00-00Z"},
		{"0.0.1-alpha.107", []string{"0.0.1-alpha.110"}, false, "0.0.1-alpha.107"},
		{"1.4", []string{"1.20260101", "1.5"}, false, "1.5"},
		{"latest", []string{"1.0"}, false, "latest"},
		{"7-alpine", []string{"8-alpine"}, false, "7-alpine"},
		{"1.2.3", nil, false, "1.2.3"},
	} {
		if got := NewestTag(tc.tag, tc.tags, tc.patch); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.tag, got, tc.want)
		}
	}
}

func TestNewer(t *testing.T) {
	tags := map[string][]string{
		"acme/api": {"1.0.0", "1.1.0", "1.2.0"},
		"acme/web": {"1.0.0", "1.1.0"}, // its 1.2.0 is still being built
		"postgres": {"16.2", "16.9", "17.1"},
		"acme/pin": {"3.0.0", "3.0.1"},
	}
	look := func(image string) ([]string, error) {
		repo, _, _ := SplitTag(image)
		if tags[repo] == nil {
			return nil, errors.New("the registry is away")
		}
		return tags[repo], nil
	}
	digest := func(image string) (string, error) {
		if image == "acme/gone:latest" {
			return "", errors.New("no such image")
		}
		return "sha256:new-" + image, nil
	}
	got, notes := Newer([]string{"acme/api:1.0.0", "acme/web:1.0.0", "postgres:16.2", "acme/pin:3.0.0@sha256:old", "acme/moves:latest@sha256:old",
		"acme/bare@sha256:old", "acme/same:latest@sha256:new-acme/same:latest", "redis:7-alpine", "mariadb:latest@sha256:old", "acme/away:1.0.0", "acme/gone:latest@sha256:old"}, look, digest)
	want := []Change{{"acme/api:1.0.0", "acme/api:1.1.0"}, {"acme/web:1.0.0", "acme/web:1.1.0"}, {"postgres:16.2", "postgres:16.9"},
		{"acme/pin:3.0.0@sha256:old", "acme/pin:3.0.1@sha256:new-acme/pin:3.0.1"}, {"acme/moves:latest@sha256:old", "acme/moves:latest@sha256:new-acme/moves:latest"},
		{"acme/bare@sha256:old", "acme/bare@sha256:new-acme/bare"}}
	// acme/away has the version of the others, so nobody knows whether they
	// can move on together.
	if !slices.Equal(got, want[2:]) || len(notes) != 2 {
		t.Errorf("%v\n%v", got, notes)
	}
	got, notes = Newer([]string{"acme/api:1.0.0", "acme/web:1.0.0"}, look, digest)
	if !slices.Equal(got, want[:2]) || len(notes) != 0 {
		t.Errorf("%v\n%v", got, notes)
	}
}

// An import after two updates gives what the template has now.
func TestVersions(t *testing.T) {
	stack := func(tag string) string {
		return fmt.Sprintf("[services.web]\nimage = \"acme/web:%s\"\n[services.job]\nimage = \"acme/web:%s\"\nenv = { NEXT = \"acme/web:%s\" }\n", tag, tag, "1.0")
	}
	v := Versions{}
	v.Move("web", "acme/web:1.0", "acme/web:1.1")
	v.Move("web", "acme/web:1.1", "acme/web:1.2")
	if got := v.Lay("web", stack("1.0")); got != stack("1.2") {
		t.Errorf("%s", got)
	}
	if got := v.Lay("other", stack("1.0")); got != stack("1.0") {
		t.Errorf("another app: %s", got)
	}
	// The import found a newer one by itself: that is what counts.
	if got := v.Lay("web", stack("1.3")); got != stack("1.3") {
		t.Errorf("%s", got)
	}
	if got := Images(stack("1.0")); !slices.Equal(got, []string{"acme/web:1.0"}) {
		t.Errorf("%v", got)
	}
}
