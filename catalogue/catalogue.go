// Package catalogue is Slipway's community template catalogue: the
// template folders, and the index.json slipd fetches from this repository.
// See docs/adr/0038-community-templates.md.
package catalogue

const (
	// Title is the catalogue's name in its index.json.
	Title = "Slipway community templates"
	// Checks is where CI writes which of the templates start, from the
	// address of index.json: the branch catalogue-checks of the same
	// repository. See docs/adr/0081-catalogue-checks.md.
	Checks = "../../catalogue-checks/checks.json"
)
