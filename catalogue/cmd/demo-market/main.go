// Command demo-market writes the marketplace of the website's live demo into
// a folder: what slipd would answer about the built-in templates and the
// community ones of this repository, as files. See docs/adr/0093-live-demo.md.
//
//	go run ./catalogue/cmd/demo-market FOLDER
//
// It makes list.json, apps/[CATALOGUE/]NAME.json with the whole of each, and
// logos/HASH.svg or .png, which is what a template's logo says here.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Disdemon/Slipway/templates"
)

var extensions = map[string]string{"image/svg+xml": ".svg", "image/png": ".png"}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: demo-market FOLDER")
		os.Exit(2)
	}
	if err := write(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "demo-market:", err)
		os.Exit(1)
	}
}

func write(dir string) error {
	all, err := templates.All()
	if err != nil {
		return err
	}
	index, err := os.ReadFile("catalogue/index.json")
	if err != nil {
		return fmt.Errorf("run it from the repository: %w", err)
	}
	community, err := templates.LoadCatalogue("community", index)
	if err != nil {
		return err
	}
	all = append(all, community.Templates...)
	for i, t := range all {
		// slipd says with each logo that it may run nothing. A website of
		// files cannot, so one with a script is left out.
		if bytes.Contains(bytes.ToLower(t.Logo.Data), []byte("<script")) {
			t.LogoID = ""
		}
		if t.LogoID != "" {
			t.LogoID += extensions[t.Logo.Type]
			if err := save(t.Logo.Data, dir, "logos", t.LogoID); err != nil {
				return err
			}
		}
		if err := saveJSON(t, dir, "apps", t.Catalogue, t.Name+".json"); err != nil {
			return err
		}
		if t.Tier != templates.TierVerified {
			// The list leaves these out, as slipd's does.
			t.File, t.Notes, t.Parts, t.Made = "", "", nil, nil
		}
		all[i] = t
	}
	return saveJSON(all, dir, "list.json")
}

func saveJSON(v any, to ...string) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return save(b, to...)
}

func save(b []byte, to ...string) error {
	path := filepath.Join(to...)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
