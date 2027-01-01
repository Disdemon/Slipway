// Command build-openapi writes the API reference from the API's source. Run
// it from the repository's root after changing a route or what it takes.
package main

import (
	"fmt"
	"os"

	"github.com/Disdemon/DokForge/internal/api/apidoc"
)

func main() {
	out, err := apidoc.Build(".")
	if err == nil {
		err = os.WriteFile(apidoc.File, out, 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("wrote", apidoc.File)
}
