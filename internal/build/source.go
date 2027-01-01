package build

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// Builds of source uploaded with dok up rather than fetched from git. See
// docs/adr/0020-dokforge-toml.md.
const (
	// UploadRepository is a build's repository when its source was
	// uploaded; its commit is then the archive's digest.
	UploadRepository = "upload"
	// sourceMount is where Runner.SourceDir is in the BuildKit container.
	sourceMount = "/dokforge-sources"
	// Limits on what an archive unpacks to. The control plane checks them
	// too, as it takes the upload.
	maxUnpacked = 2 << 30
	maxEntries  = 200_000
)

func isUpload(job *agentv1.Build) bool { return job.GetRepository() == UploadRepository }

// fetchSource fetches a build's uploaded source and unpacks it into
// SourceDir, and returns where it is in the BuildKit container and how to
// remove it.
func (r *Runner) fetchSource(ctx context.Context, job *agentv1.Build) (string, func(), error) {
	if r.Source == nil || r.SourceDir == "" {
		return "", nil, errors.New("this agent cannot fetch uploaded source")
	}
	name := fmt.Sprintf("%s-%d", job.GetWorkload(), job.GetNumber())
	dir := filepath.Join(r.SourceDir, name)
	if err := os.RemoveAll(dir); err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", nil, err
	}
	cleanup := func() {
		if err := os.RemoveAll(dir); err != nil {
			r.Log.Warn("remove the uploaded source", "dir", dir, "err", err)
		}
	}
	pr, pw := io.Pipe()
	fetched := make(chan error, 1)
	go func() {
		err := r.Source(ctx, job.GetWorkload(), job.GetNumber(), pw)
		pw.CloseWithError(err)
		fetched <- err
	}()
	err := unpackSource(pr, dir)
	pr.CloseWithError(err)
	if ferr := <-fetched; ferr != nil && err == nil {
		err = ferr
	}
	if err != nil {
		cleanup()
		return "", nil, err
	}
	return sourceMount + "/" + name, cleanup, nil
}

// unpackSource unpacks a gzipped tar archive into dir. Nothing it holds
// can be written outside dir: every name is opened inside it, without
// following links out of it.
func unpackSource(r io.Reader, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("the source is not gzipped: %w", err)
	}
	tr := tar.NewReader(gz)
	var total int64
	for entries := 0; ; entries++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read the source: %w", err)
		}
		if entries >= maxEntries {
			return fmt.Errorf("the source has more than %d files", maxEntries)
		}
		name := path.Clean(hdr.Name)
		if name == "." {
			continue
		}
		if path.IsAbs(hdr.Name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("the source has %q, outside it", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o755)
		case tar.TypeReg:
			if total += hdr.Size; total > maxUnpacked {
				return fmt.Errorf("the source unpacks to more than %d GiB", maxUnpacked>>30)
			}
			err = writeFile(root, name, hdr, tr)
		case tar.TypeSymlink:
			if err = root.MkdirAll(path.Dir(name), 0o755); err == nil {
				err = root.Symlink(hdr.Linkname, name)
			}
		default:
			return fmt.Errorf("the source has %q, which is not a file, directory or link", hdr.Name)
		}
		if err != nil {
			return fmt.Errorf("unpack %s: %w", hdr.Name, err)
		}
	}
	// The rest of the stream, so the sender sees it all read.
	_, _ = io.Copy(io.Discard, gz)
	return nil
}

func writeFile(root *os.Root, name string, hdr *tar.Header, r io.Reader) error {
	if err := root.MkdirAll(path.Dir(name), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if hdr.Mode&0o111 != 0 {
		mode = 0o755
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, io.LimitReader(r, hdr.Size))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// localCommand builds the Dockerfile of source already in the BuildKit
// container, at dir.
func localCommand(job *agentv1.Build, dir string) []string {
	return []string{
		"buildctl", "build",
		"--progress=plain",
		"--frontend=dockerfile.v0",
		"--local", "context=" + dir,
		"--local", "dockerfile=" + dir,
		"--opt", "filename=" + dockerfileName(job),
		"--output", "type=docker,name=" + job.GetImage(),
	}
}
