// Package sites keeps the files of websites that have no container on a
// node, where the edge proxy serves them from. See
// docs/adr/0121-sites-without-a-container.md.
package sites

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The names in a workload's directory:
//
//	<version>/files/...   the website's files
//	<version>/site.json   how it is served
//	current               a link to the version that is served
//	previous              a link to the one before
//
// The proxy's configuration names the links, so that a new version is served
// by changing one, without a reload.
const (
	Current  = "current"
	Previous = "previous"
	Files    = "files"

	about = "site.json"
	fresh = ".new"
)

// Limits of one website.
const (
	DefaultMaxBytes = 4 << 30
	DefaultMaxFiles = 200_000
)

// notServed are files at the top of a website that say how to build or serve
// it, as when a whole repository is one.
var notServed = []string{"dokforge.toml", "Dockerfile", "Caddyfile", "Caddyfile.template", "Staticfile",
	"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml", "railpack.json"}

// Site is a version of a website on this node.
type Site struct {
	Version string `json:"version"`
	// Fallback and Assets are workload.Site's.
	Fallback string `json:"fallback,omitempty"`
	Assets   string `json:"assets,omitempty"`
}

// SameRoute reports whether the proxy serves both in the same way.
func (s Site) SameRoute(o Site) bool { return s.Fallback == o.Fallback && s.Assets == o.Assets }

// LinkError says that the folder asked for is a link to another place.
type LinkError struct{ Target string }

func (e *LinkError) Error() string { return "the folder is a link to " + e.Target }

// Store keeps websites under Dir.
type Store struct {
	Dir string
	// MaxBytes and MaxFiles default to the Default* limits.
	MaxBytes int64
	MaxFiles int
}

func (s *Store) open(workload string, create bool) (*os.Root, error) {
	if workload == "" || strings.HasPrefix(workload, ".") || strings.ContainsAny(workload, `/\`) || !filepath.IsLocal(workload) {
		return nil, fmt.Errorf("%q names no website", workload)
	}
	dir := filepath.Join(s.Dir, workload)
	if create {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	return os.OpenRoot(dir)
}

// Current returns the version of a workload's website that is served.
func (s *Store) Current(workload string) (Site, bool) {
	root, err := s.open(workload, false)
	if err != nil {
		return Site{}, false
	}
	defer root.Close()
	return read(root, Current)
}

// Has reports whether a version is unpacked here.
func (s *Store) Has(workload, version string) bool {
	root, err := s.open(workload, false)
	if err != nil {
		return false
	}
	defer root.Close()
	site, ok := read(root, version)
	return ok && site.Version == version
}

func read(root *os.Root, version string) (Site, bool) {
	raw, err := root.ReadFile(version + "/" + about)
	if err != nil {
		return Site{}, false
	}
	var site Site
	if json.Unmarshal(raw, &site) != nil || site.Version == "" {
		return Site{}, false
	}
	return site, true
}

// Workloads lists those with a website here.
func (s *Store) Workloads() ([]string, error) {
	entries, err := os.ReadDir(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// Remove deletes a workload's website.
func (s *Store) Remove(workload string) error {
	root, err := s.open(workload, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	root.Close()
	return os.RemoveAll(filepath.Join(s.Dir, workload))
}

// Unpacked says what Unpack made.
type Unpacked struct {
	Files int
	Bytes int64
	// Kept are the files that are the same as in the version served now.
	Kept int
	// LeftOut are hidden files, those that only say how to build, and links
	// out of the website.
	LeftOut int
}

// Unpack makes a version of a website from Docker's archive of folder, whose
// entries start with the folder's name. It is not served before Use.
//
// The archive is whatever an app's build made, and the proxy, which has the
// server's certificates, serves what comes of it. So only plain files and
// directories are made, nothing outside the version's directory, and a link
// becomes a copy of the file it leads to in the website, or nothing.
func (s *Store) Unpack(ctx context.Context, workload string, site Site, folder string, r io.Reader) (out Unpacked, err error) {
	if v := site.Version; v == "" || v == Current || v == Previous || strings.HasPrefix(v, ".") || strings.ContainsAny(v, `/\`) {
		return out, fmt.Errorf("%q is no version", v)
	}
	root, err := s.open(workload, true)
	if err != nil {
		return out, err
	}
	defer root.Close()
	if err := root.RemoveAll(fresh); err != nil {
		return out, err
	}
	defer func() {
		if err != nil {
			_ = root.RemoveAll(fresh)
		}
	}()
	files := fresh + "/" + Files
	if err := root.MkdirAll(files, 0o755); err != nil {
		return out, err
	}

	maxBytes, maxFiles := s.MaxBytes, s.MaxFiles
	if maxBytes == 0 {
		maxBytes = DefaultMaxBytes
	}
	if maxFiles == 0 {
		maxFiles = DefaultMaxFiles
	}
	base := path.Base(folder)
	links := map[string]string{}
	entries := 0
	for tr := tar.NewReader(r); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, fmt.Errorf("read the website's files: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return out, err
		}
		name, ok := below(base, h.Name)
		if !ok {
			return out, fmt.Errorf("the archive has %q, outside the website", h.Name)
		}
		if name == "" {
			if h.Typeflag == tar.TypeSymlink {
				return out, &LinkError{Target: h.Linkname}
			}
			if h.Typeflag != tar.TypeDir {
				return out, fmt.Errorf("%s is a file, not a folder", folder)
			}
			continue
		}
		if entries++; entries > maxFiles {
			return out, fmt.Errorf("the website has more than %d files and folders", maxFiles)
		}
		if hidden(name) {
			if h.Typeflag != tar.TypeDir {
				out.LeftOut++
			}
			continue
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(files+"/"+name, 0o755); err != nil {
				return out, err
			}
		case tar.TypeReg:
			if out.Bytes += h.Size; out.Bytes > maxBytes {
				return out, fmt.Errorf("the website is larger than %d GB", maxBytes>>30)
			}
			kept, err := write(root, name, h.Size, tr)
			if err != nil {
				return out, fmt.Errorf("write %s: %w", name, err)
			}
			out.Files++
			if kept {
				out.Kept++
			}
		case tar.TypeSymlink:
			to := h.Linkname
			if path.IsAbs(to) {
				to, ok = strings.CutPrefix(path.Clean(to), path.Clean(folder)+"/")
			} else {
				to = path.Join(path.Dir(name), to)
				ok = filepath.IsLocal(to)
			}
			if ok {
				links[name] = to
			} else {
				out.LeftOut++
			}
		case tar.TypeLink:
			if to, ok := below(base, h.Linkname); ok && to != "" {
				links[name] = to
			} else {
				out.LeftOut++
			}
		default: // devices, pipes
			out.LeftOut++
		}
	}
	made, bytes, err := follow(root, files, links, maxBytes-out.Bytes)
	if err != nil {
		return out, err
	}
	out.Files, out.Bytes, out.LeftOut = out.Files+made, out.Bytes+bytes, out.LeftOut+len(links)-made

	// The wrong folder, such as one with the app's source, is served to
	// nobody.
	if info, err := root.Lstat(files + "/index.html"); err != nil || !info.Mode().IsRegular() {
		return out, fmt.Errorf("the folder %s has no index.html, so it is not a website", folder)
	}
	raw, err := json.Marshal(site)
	if err != nil {
		return out, err
	}
	if err := root.WriteFile(fresh+"/"+about, raw, 0o644); err != nil {
		return out, err
	}
	// Written out before its name says it is complete: a server that loses
	// its power must not be left with half a website it takes for whole.
	if err := flush(root); err != nil {
		return out, err
	}
	if err := root.RemoveAll(site.Version); err != nil {
		return out, err
	}
	return out, root.Rename(fresh, site.Version)
}

// below returns a name in the archive as one below the folder, whose own is
// "".
func below(base, name string) (string, bool) {
	name = path.Clean(name)
	if name == base {
		return "", true
	}
	name, ok := strings.CutPrefix(name, base+"/")
	return name, ok && filepath.IsLocal(name)
}

// hidden reports whether a file is not for visitors. Tools leave secrets and
// histories in names that start with a dot; /.well-known/ is the one place
// of them that is meant to be read.
func hidden(name string) bool {
	parts := strings.Split(name, "/")
	for _, p := range parts {
		if strings.HasPrefix(p, ".") && p != ".well-known" {
			return true
		}
	}
	return len(parts) == 1 && slices.Contains(notServed, name)
}

// write makes one file. One that is the same as in the version served now
// keeps its time, which browsers know it by, so that they do not load it
// again.
func write(root *os.Root, name string, size int64, r io.Reader) (kept bool, err error) {
	to := fresh + "/" + Files + "/" + name
	if err := root.MkdirAll(path.Dir(to), 0o755); err != nil {
		return false, err
	}
	f, err := root.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return false, err
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, sum), r)
	if err == nil && n != size {
		err = io.ErrUnexpectedEOF
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return false, err
	}
	at := time.Now()
	if old, ok := same(root, Current+"/"+Files+"/"+name, size, sum.Sum(nil)); ok {
		at, kept = old, true
	}
	return kept, root.Chtimes(to, at, at)
}

// same returns the time of a file if it is there with this content.
func same(root *os.Root, name string, size int64, sum []byte) (time.Time, bool) {
	f, err := root.Open(name)
	if err != nil {
		return time.Time{}, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		return time.Time{}, false
	}
	have := sha256.New()
	if _, err := io.Copy(have, f); err != nil || string(have.Sum(nil)) != string(sum) {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

// maxLinkSteps is how many links lead to a file at most, as in Linux.
const maxLinkSteps = 40

// follow makes a copy of the file each link leads to, also through other
// links. Those that lead to no file of the website are left out.
func follow(root *os.Root, files string, links map[string]string, room int64) (made int, bytes int64, err error) {
	names := make([]string, 0, len(links))
	for name := range links {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		to := links[name]
		for range maxLinkSteps { // links may lead to each other for ever
			next, ok := links[to]
			if !ok {
				break
			}
			to = next
		}
		info, err := root.Lstat(files + "/" + to)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if bytes += info.Size(); bytes > room {
			return made, bytes, errors.New("the website is too large")
		}
		src, err := root.Open(files + "/" + to)
		if err != nil {
			return made, bytes, err
		}
		_, err = write(root, name, info.Size(), src)
		src.Close()
		if err != nil {
			return made, bytes, fmt.Errorf("write %s: %w", name, err)
		}
		made++
	}
	return made, bytes, nil
}

// Use has a version served from now on, keeps the one before it, and deletes
// older ones.
func (s *Store) Use(workload, version string) error {
	root, err := s.open(workload, false)
	if err != nil {
		return err
	}
	defer root.Close()
	if _, ok := read(root, version); !ok {
		return fmt.Errorf("version %s of %s is not here", version, workload)
	}
	before, _ := root.Readlink(Current)
	if before != version {
		if before != "" {
			if err := point(root, Previous, before); err != nil {
				return err
			}
		}
		if err := point(root, Current, version); err != nil {
			return err
		}
	}
	kept := []string{Current, Previous, version}
	if p, err := root.Readlink(Previous); err == nil {
		kept = append(kept, p)
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !slices.Contains(kept, e.Name()) {
			errs = append(errs, root.RemoveAll(e.Name()))
		}
	}
	return errors.Join(errs...)
}

// point changes a link in one step, so that a visitor always finds one.
func point(root *os.Root, link, to string) error {
	tmp := "." + link
	if err := root.RemoveAll(tmp); err != nil {
		return err
	}
	if err := root.Symlink(to, tmp); err != nil {
		return err
	}
	return replace(root, tmp, link)
}
