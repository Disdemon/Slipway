package upgrade

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// signatureSuffix names a file's Sigstore bundle.
const signatureSuffix = ".sigstore.json"

// CheckFolder checks release files someone downloaded into dir: SHA256SUMS'
// signature, then each file SHA256SUMS lists that is there, and each file's
// own signature if that is there too. version, when set, is the release the
// signature must be for. complete also asks for every listed file, a
// signature for each, and nothing SHA256SUMS does not list: the release
// workflow checks what it is about to publish that way.
func CheckFolder(ctx context.Context, dir string, verify VerifyFunc, version string, complete bool, w io.Writer) error {
	s := Source{Dir: dir, Verify: verify}
	if _, err := os.Stat(filepath.Join(dir, SumsSignature)); err != nil {
		return fmt.Errorf("no signature to check: %w", err)
	}
	data, _, tag, err := s.sums(ctx, version)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "%s is signed by the release workflow for %s.\n", SumsFile, tag)
	listed := parseSums(data)
	checked := 0
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			if complete {
				return fmt.Errorf("%s is listed in %s and missing", name, SumsFile)
			}
			continue
		}
		if _, err := check(path, listed[name]); err != nil {
			return err
		}
		own, err := os.ReadFile(path + signatureSuffix)
		switch {
		case errors.Is(err, os.ErrNotExist) && !complete:
		case err != nil:
			return fmt.Errorf("%s has no signature: %w", name, err)
		default:
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if _, err := verify(ctx, body, own, tag); err != nil {
				return fmt.Errorf("the signature of %s does not check out: %w", name, err)
			}
		}
		fmt.Fprintf(w, "ok  %s\n", name)
		checked++
	}
	if checked == 0 {
		return fmt.Errorf("%s has none of the files %s lists", dir, SumsFile)
	}
	if !complete {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), signatureSuffix)
		if _, ok := listed[name]; !ok && name != SumsFile {
			return fmt.Errorf("%s is not listed in %s, so it is not covered by its signature", e.Name(), SumsFile)
		}
	}
	return nil
}
