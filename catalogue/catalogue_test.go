package catalogue

import (
	"bytes"
	"os"
	"testing"

	"github.com/Disdemon/Slipway/templates"
)

// Every community template loads as slipd will load it, and index.json is
// built from the folders as they are.
func TestCatalogue(t *testing.T) {
	want, err := templates.BuildIndex(os.DirFS("templates"), Title, Checks)
	if err != nil {
		t.Fatal(err)
	}
	have, err := os.ReadFile("index.json")
	if err != nil || !bytes.Equal(have, want) {
		t.Fatalf("index.json is not up to date (%v): run go run ./catalogue/cmd/build-index", err)
	}
	res, err := templates.LoadCatalogue("slipway", have)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range res.Skipped {
		t.Errorf("does not load: %s", s)
	}
	if res.Checks != Checks {
		t.Errorf("checks %q", res.Checks)
	}
	if len(res.Templates) < 150 {
		t.Errorf("%d templates", len(res.Templates))
	}
	for _, tp := range res.Templates {
		if tp.Tier != templates.TierCommunity || tp.Catalogue != "slipway" || tp.Source == "" {
			t.Errorf("%s: %+v", tp.Name, tp)
		}
	}
}
