package pathfilter

import (
	"slices"
	"strings"
	"testing"
)

func TestMatches(t *testing.T) {
	cases := []struct {
		name     string
		patterns []string
		files    []string
		want     bool
	}{
		{"no patterns watch everything", nil, []string{"README.md"}, true},
		{"no patterns, no files", nil, nil, true},
		{"directory glob", []string{"api/**"}, []string{"api/cmd/main.go"}, true},
		{"directory glob, other directory", []string{"api/**"}, []string{"web/main.ts"}, false},
		{"directory glob is not a file of that name", []string{"api/**"}, []string{"api"}, false},
		{"a plain path names what is under it", []string{"api"}, []string{"api/go.mod"}, true},
		{"a plain path names the file", []string{"go.mod"}, []string{"go.mod"}, true},
		{"a plain path is not a prefix of a name", []string{"api"}, []string{"api2/go.mod"}, false},
		{"a trailing slash is a directory", []string{"api/"}, []string{"api/a/b"}, true},
		{"star stays in its directory", []string{"*.md"}, []string{"docs/a.md"}, false},
		{"star at the root", []string{"*.md"}, []string{"README.md"}, true},
		{"double star at the root too", []string{"**/*.md"}, []string{"README.md"}, true},
		{"double star in the middle", []string{"services/**/Dockerfile"}, []string{"services/a/b/Dockerfile"}, true},
		{"double star in the middle, none", []string{"services/**/Dockerfile"}, []string{"services/Dockerfile"}, true},
		{"question mark", []string{"v?/x"}, []string{"v2/x"}, true},
		{"class", []string{"v[12]/x"}, []string{"v3/x"}, false},
		{"any file is enough", []string{"api/**"}, []string{"web/a", "api/b"}, true},
		{"no files change nothing watched", []string{"api/**"}, nil, false},
		{"not wins", []string{"api/**", "!**/*.md"}, []string{"api/README.md"}, false},
		{"not wins whatever the order", []string{"!**/*.md", "api/**"}, []string{"api/README.md"}, false},
		{"not, with another file watched", []string{"api/**", "!**/*.md"}, []string{"api/README.md", "api/x.go"}, true},
		{"only not patterns watch the rest", []string{"!docs/**"}, []string{"api/x.go"}, true},
		{"only not patterns", []string{"!docs/**"}, []string{"docs/a.md"}, false},
		{"not a directory", []string{"!docs"}, []string{"docs/a.md"}, false},
		{"case matters", []string{"API/**"}, []string{"api/x"}, false},
		{"dot files", []string{"**"}, []string{".github/workflows/ci.yml"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			patterns, err := Normalize(c.patterns)
			if err != nil {
				t.Fatalf("Normalize(%q): %v", c.patterns, err)
			}
			if got := Matches(patterns, c.files); got != c.want {
				t.Errorf("Matches(%q, %q) = %v, want %v", patterns, c.files, got, c.want)
			}
		})
	}
}

func TestNormalize(t *testing.T) {
	got, err := Normalize([]string{" ./api/** ", "/shared/", "", "! **/*.md", "api/**"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"api/**", "shared/**", "!**/*.md"}; !slices.Equal(got, want) {
		t.Errorf("Normalize = %q, want %q", got, want)
	}
	if got, err := Normalize([]string{}); err != nil || got != nil {
		t.Errorf("Normalize(empty) = %q, %v; want nil", got, err)
	}
	for _, bad := range []string{"../x", "a//b", "a/./b", "!", "a[", `api\x`, "a\nb", strings.Repeat("a", 201)} {
		if _, err := Normalize([]string{bad}); err == nil {
			t.Errorf("Normalize(%q) passed", bad)
		}
	}
	many := make([]string, MaxPatterns+1)
	for i := range many {
		many[i] = strings.Repeat("a", i+1)
	}
	if _, err := Normalize(many); err == nil {
		t.Errorf("%d patterns passed", len(many))
	}
}

func TestSkipMarker(t *testing.T) {
	cases := []struct{ message, want string }{
		{"Fix the cart [skip deploy]", "[skip deploy]"},
		{"Fix the cart [Deploy Skip]", "[deploy skip]"},
		{"docs\n\nlong body [skip slipway]\n", "[skip slipway]"},
		{"chore(release): 1.2.0 [skip ci]", "[skip ci]"},
		{"[CI SKIP] bump", "[ci skip]"},
		{"typo [no ci]", "[no ci]"},
		{"skip ci in the pipeline", ""},
		{"[skip tests]", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := SkipMarker(c.message); got != c.want {
			t.Errorf("SkipMarker(%q) = %q, want %q", c.message, got, c.want)
		}
	}
}
