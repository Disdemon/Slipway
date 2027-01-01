package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/Disdemon/Slipway/internal/signing"
	"github.com/Disdemon/Slipway/internal/upgrade"
)

// releaseVerifier checks releases of this repository. cacheDir keeps
// Sigstore's trusted root between runs; empty keeps nothing.
func releaseVerifier(cacheDir string) *signing.Verifier {
	return &signing.Verifier{Repo: upgrade.DefaultRepo, CacheDir: cacheDir}
}

const verifyReleaseUsage = `usage:
  slipd verify-release [--version vX.Y.Z] [--complete] DIR
      Check release files downloaded into DIR: that SHA256SUMS was signed by
      Slipway's release workflow, and that the files there match it.
      --version asks for that release's signature. --complete also asks for
      every file of the release, each with its own signature.
`

// runVerifyRelease is `slipd verify-release`. It needs neither slipd's
// database nor its settings. See docs/adr/0055-signed-releases.md.
func runVerifyRelease(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	fs := flag.NewFlagSet("slipd verify-release", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), verifyReleaseUsage) }
	version := fs.String("version", "", "the release the files must be, such as v1.2.3")
	complete := fs.Bool("complete", false, "also require every file of the release, each signed")
	// For rehearsals of the release workflow, which run it on a branch.
	ref := fs.String("ref", "", "accept the workflow run on this git ref, such as refs/heads/main, instead of a release tag")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errors.New("give the folder with the release's files")
	}
	v := releaseVerifier("")
	v.Ref = *ref
	return upgrade.CheckFolder(ctx, fs.Arg(0), v.Verify, *version, *complete, os.Stdout)
}

// testedVerifier checks that the templates published between two releases are
// signed by the workflow that tests them, on the main branch.
func testedVerifier(cacheDir string) func(context.Context, []byte, []byte) error {
	v := &signing.Verifier{Repo: upgrade.DefaultRepo, CacheDir: cacheDir, Workflow: signing.TemplatesWorkflow, Ref: "refs/heads/main"}
	return func(ctx context.Context, index, signature []byte) error {
		_, err := v.Verify(ctx, index, signature, "")
		return err
	}
}
