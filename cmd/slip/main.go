// Command slip is the Slipway CLI.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/Disdemon/Slipway/internal/version"
)

const usage = `slip is the command-line client for Slipway.

Usage:
  slip <command>

Commands:
  version   Print the CLI version
  help      Show this help
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "version", "--version", "-v":
		fmt.Fprintln(stdout, "slip "+version.Get().String())
		return 0
	case "help", "--help", "-h":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "slip: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}
