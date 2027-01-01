package controlplane

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/state"
)

// Limits on source uploaded with slip up. See docs/adr/0020-slipway-toml.md.
const (
	// MaxSourceSize bounds the gzipped tar archive.
	MaxSourceSize = 200 << 20
	// maxSourceUnpacked bounds what it holds, so a small archive cannot
	// fill a builder's disk.
	maxSourceUnpacked = 2 << 30
	maxSourceEntries  = 200_000
	// sourceGrace is how long an upload is kept before anything uses it:
	// slip up uploads, then applies the file.
	sourceGrace = time.Hour
)

// SourceInfo is an uploaded source.
type SourceInfo struct {
	// Digest is the hex SHA-256 of the archive.
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

// sourceStore keeps uploaded sources as files named by their digest.
type sourceStore struct{ dir string }

func (s sourceStore) path(digest string) string { return filepath.Join(s.dir, digest+".tar.gz") }

// Has reports whether the source is here.
func (s sourceStore) Has(digest string) bool {
	if !state.ValidDigest(digest) {
		return false
	}
	_, err := os.Stat(s.path(digest))
	return err == nil
}

// Open opens a source.
func (s sourceStore) Open(digest string) (*os.File, error) {
	if !state.ValidDigest(digest) {
		return nil, os.ErrNotExist
	}
	return os.Open(s.path(digest))
}

// put saves an archive and returns its digest. It must be a gzipped tar of
// plain files, directories and symbolic links, all inside it.
func (s sourceStore) put(r io.Reader) (SourceInfo, error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return SourceInfo{}, err
	}
	tmp, err := os.CreateTemp(s.dir, "upload-*")
	if err != nil {
		return SourceInfo{}, err
	}
	defer func() {
		tmp.Close()
		os.Remove(tmp.Name())
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, MaxSourceSize+1))
	switch {
	case err != nil:
		return SourceInfo{}, err
	case n > MaxSourceSize:
		return SourceInfo{}, invalidArg("the source is larger than %d MiB, gzipped: leave out what the build does not need with .slipwayignore", MaxSourceSize>>20)
	case n == 0:
		return SourceInfo{}, invalidArg("the source is empty")
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return SourceInfo{}, err
	}
	if err := checkArchive(tmp); err != nil {
		return SourceInfo{}, invalidArg("the source is not one slip up makes: %v", err)
	}
	if err := tmp.Close(); err != nil {
		return SourceInfo{}, err
	}
	info := SourceInfo{Digest: hex.EncodeToString(h.Sum(nil)), Size: n}
	if err := os.Rename(tmp.Name(), s.path(info.Digest)); err != nil {
		return SourceInfo{}, err
	}
	// Touched, so one uploaded again is not pruned before it is used.
	now := time.Now()
	_ = os.Chtimes(s.path(info.Digest), now, now)
	return info, nil
}

// checkArchive reads a gzipped tar through, checking each entry.
func checkArchive(r io.Reader) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	var total int64
	for entries := 0; ; entries++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if entries >= maxSourceEntries {
			return fmt.Errorf("it has more than %d files", maxSourceEntries)
		}
		if err := checkEntry(hdr); err != nil {
			return err
		}
		if total += hdr.Size; total > maxSourceUnpacked {
			return fmt.Errorf("it unpacks to more than %d GiB", maxSourceUnpacked>>30)
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return err
		}
	}
}

// checkEntry accepts files, directories and links whose names stay inside
// the archive. Where links point is the builder's to check, as it unpacks.
func checkEntry(hdr *tar.Header) error {
	name := hdr.Name
	clean := path.Clean(name)
	if name == "" || path.IsAbs(name) || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(name, `\`) {
		return fmt.Errorf("%q is outside the archive", name)
	}
	switch hdr.Typeflag {
	case tar.TypeReg, tar.TypeDir, tar.TypeSymlink:
		return nil
	}
	return fmt.Errorf("%q is not a file, directory or symbolic link", name)
}

// UploadSource keeps a gzipped tar archive of source for slip up, for a
// service of a slipway.toml to be built from.
func (cp *ControlPlane) UploadSource(ctx context.Context, r io.Reader) (SourceInfo, error) {
	info, err := cp.sources.put(r)
	if err != nil {
		return info, err
	}
	cp.log.Info("source uploaded", "digest", info.Digest, "bytes", info.Size)
	return info, nil
}

// pruneSources deletes uploaded sources nothing needs: not named by a
// stack, not being built, and not what a service last built, so it can be
// built again. Ones just uploaded stay, for the apply that follows.
func (cp *ControlPlane) pruneSources(ctx context.Context) error {
	entries, err := os.ReadDir(cp.sources.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	inUse, err := cp.store.UploadsInUse(ctx)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, d := range inUse {
		keep[d] = true
	}
	cutoff := cp.now().Add(-sourceGrace)
	for _, e := range entries {
		digest, ok := strings.CutSuffix(e.Name(), ".tar.gz")
		// An upload slipd stopped in the middle of.
		cutOff := strings.HasPrefix(e.Name(), "upload-")
		if !ok && !cutOff || keep[digest] {
			continue
		}
		if fi, err := e.Info(); err != nil || fi.ModTime().After(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(cp.sources.dir, e.Name())); err != nil {
			return err
		}
		cp.log.Info("uploaded source removed", "file", e.Name())
	}
	return nil
}
