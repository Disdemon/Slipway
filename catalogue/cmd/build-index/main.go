// Command build-index writes catalogue/index.json, the file slipd fetches,
// from the template folders in catalogue/templates. Run it after changing
// a template; a test checks it is up to date. See
// docs/adr/0038-community-templates.md.
//
//	go run ./catalogue/cmd/build-index
package main

import (
	"fmt"
	"os"

	"github.com/Disdemon/Slipway/catalogue"
	"github.com/Disdemon/Slipway/templates"
)

func main() {
	out, err := templates.BuildIndex(os.DirFS("catalogue/templates"), catalogue.Title, catalogue.Checks)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile("catalogue/index.json", out, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
