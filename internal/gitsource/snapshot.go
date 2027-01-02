package gitsource

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// The files of a repository at one commit, for the AI that writes a fix: see
// docs/adr/0118-code-fixes.md.

const (
	// MaxTextFile bounds a file whose text a snapshot keeps.
	MaxTextFile = 512 << 10
	// maxSnapshotText bounds the text of all of them.
	maxSnapshotText = 64 << 20
	// maxSnapshotFiles, maxArchive and maxUnpacked bound the archive.
	maxSnapshotFiles = 50_000
	maxArchive       = 200 << 20
	maxUnpacked      = 1 << 30
	snapshotTimeout  = 3 * time.Minute
)

// SnapshotFile is one file of a snapshot.
type SnapshotFile struct {
	Text       string
	Size       int64
	Executable bool
	// Unread says why Text is empty: "binary" or "too large".
	Unread string
}

// Snapshot reads the files of owner/repo at a commit.
func (c *StatusClient) Snapshot(ctx context.Context, token, owner, repo, commit string) (map[string]SnapshotFile, error) {
	api := c.API
	if api == "" {
		api = "https://api.github.com"
	}
	target := fmt.Sprintf("%s/repos/%s/%s/tarball/%s", strings.TrimSuffix(api, "/"), url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(commit))
	return snapshot(ctx, c.HTTP, target, "GitHub", token)
}

// Snapshot reads the files of a repository at a commit.
func (f *Forge) Snapshot(ctx context.Context, repo, commit string) (map[string]SnapshotFile, error) {
	var target string
	switch f.Provider {
	case GitLab:
		target = f.api() + f.project(repo) + "/repository/archive.tar.gz?sha=" + url.QueryEscape(commit)
	case Gitea:
		target = f.api() + f.project(repo) + "/archive/" + url.PathEscape(commit) + ".tar.gz"
	default:
		target = strings.TrimSuffix(f.Base, "/") + "/" + escapePath(repo) + "/get/" + url.PathEscape(commit) + ".tar.gz"
	}
	return snapshot(ctx, f.HTTP, target, f.Name(), f.Token)
}

func snapshot(ctx context.Context, hc *http.Client, target, host, token string) (map[string]SnapshotFile, error) {
	if hc == nil {
		hc = DefaultClient
	}
	slow := *hc
	slow.Timeout = snapshotTimeout
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "dokforge")
	if token != "" {
		// Every host takes this one, and Go does not send it on when the host
		// redirects to its storage elsewhere.
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := slow.Do(req)
	if err != nil {
		return nil, unreached(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s when asked for the code", host, resp.Status)
	}
	files, err := unpack(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read the code %s sent: %w", host, err)
	}
	return files, nil
}

// unpack reads a tar.gz whose files are all in one directory, whose name is
// dropped.
func unpack(r io.Reader) (map[string]SnapshotFile, error) {
	gz, err := gzip.NewReader(io.LimitReader(r, maxArchive))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(io.LimitReader(gz, maxUnpacked))
	files := map[string]SnapshotFile{}
	var kept int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		_, name, ok := strings.Cut(strings.TrimPrefix(h.Name, "./"), "/")
		if h.Typeflag != tar.TypeReg || !ok || name == "" {
			continue
		}
		if len(files) >= maxSnapshotFiles {
			return nil, fmt.Errorf("the repository has more than %d files", maxSnapshotFiles)
		}
		f := SnapshotFile{Size: h.Size, Executable: h.Mode&0o100 != 0}
		if h.Size > MaxTextFile || kept+h.Size > maxSnapshotText {
			f.Unread = "too large"
			files[name] = f
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		if bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
			f.Unread = "binary"
		} else {
			f.Text = string(b)
			kept += h.Size
		}
		files[name] = f
	}
	if len(files) == 0 {
		return nil, errors.New("it holds no files")
	}
	return files, nil
}
