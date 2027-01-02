package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// sourcePack is a folder packed for a build.
type sourcePack struct {
	archive []byte
	files   int
	// env are the .env files left out.
	env []string
	// notes say what else the build will not get as it is here.
	notes []string
}

// keepsModes is true where a file says whether it can be run. Windows does
// not. Tests replace it.
var keepsModes = runtime.GOOS != "windows"

// sourceTop is how far up ignore files count and links may lead: the git
// repository the folder is in, or else the folder of the dokforge.toml.
func sourceTop(root, manifestDir string) string {
	abs, err := filepath.Abs(root)
	if err != nil {
		return root
	}
	for dir := abs; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	if top, err := filepath.Abs(manifestDir); err == nil {
		if _, ok := within(top, abs); ok {
			return top
		}
	}
	return root
}

// within is p's path in dir, with slashes and empty for dir itself, and
// whether it is there at all. It looks at the names only.
func within(dir, p string) (string, bool) {
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	if rel == "." {
		return "", true
	}
	return rel, rel != ".." && !strings.HasPrefix(rel, "../")
}

// realPath is a folder's absolute path without links in it.
func realPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// packSource makes a gzipped tar archive of a folder, as the build gets it:
// without .git or what the ignore files name, from top down. Links to
// elsewhere under top are followed. The same files make the same archive, so
// an unchanged folder is not built again.
func packSource(root, top string) (sourcePack, error) {
	info, err := os.Stat(root)
	if err != nil {
		return sourcePack{}, err
	}
	if !info.IsDir() {
		return sourcePack{}, fmt.Errorf("%s is not a folder", root)
	}
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	p := packer{tw: tar.NewWriter(gz)}
	if p.top, err = realPath(top); err != nil {
		return sourcePack{}, err
	}
	if root, err = realPath(root); err != nil {
		return sourcePack{}, err
	}
	rel, ok := within(p.top, root)
	if !ok {
		p.top, rel = root, ""
	}
	if !keepsModes {
		p.modes = gitModes(p.top)
	}
	rules, _, err := p.rulesOf(rel, false)
	if err != nil {
		return sourcePack{}, err
	}
	if err := p.folder(root, "", rules, []string{root}); err != nil {
		return sourcePack{}, err
	}
	if p.out.files == 0 {
		return sourcePack{}, errors.New("there are no files to send: it is empty, or the ignore files leave everything out")
	}
	if err := p.tw.Close(); err != nil {
		return sourcePack{}, err
	}
	if err := gz.Close(); err != nil {
		return sourcePack{}, err
	}
	if len(p.crlf) > 0 {
		p.note("%s: Windows line endings, which a Linux shell cannot read. If it fails to start, save it with LF line endings.", strings.Join(p.crlf, ", "))
	}
	p.out.archive = buf.Bytes()
	return p.out, nil
}

type packer struct {
	top string
	tw  *tar.Writer
	out sourcePack
	// modes says which files git knows can be run; nil where the files say
	// so themselves.
	modes map[string]bool
	crlf  []string
}

func (p *packer) note(format string, args ...any) {
	p.out.notes = append(p.out.notes, fmt.Sprintf(format, args...))
}

// rulesOf are the ignore files that count in a folder under the top. With
// check it also reports whether they leave the folder itself out.
func (p *packer) rulesOf(rel string, check bool) (ignores, bool, error) {
	rules, err := ignores(nil).in(p.top, "")
	if err != nil || rel == "" {
		return rules, false, err
	}
	at := ""
	for _, seg := range strings.Split(rel, "/") {
		at = path.Join(at, seg)
		if check && (seg == ".git" || rules.leftOut(at, true) != sent) {
			return nil, true, nil
		}
		if rules, err = rules.in(filepath.Join(p.top, filepath.FromSlash(at)), at); err != nil {
			return nil, false, err
		}
	}
	return rules, false, nil
}

// folder packs what is in dir, a path without links, under prefix. mounts
// are the folders being packed: the one asked for, then each that a link led
// to.
func (p *packer) folder(dir, prefix string, rules ignores, mounts []string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		file := filepath.Join(dir, e.Name())
		rel, _ := within(p.top, file)
		name := prefix + e.Name()
		if e.Name() == ".git" {
			continue
		}
		switch rules.leftOut(rel, e.IsDir()) {
		case ignored:
			continue
		case secretFile:
			p.out.env = append(p.out.env, rel)
			continue
		case modulesFolder:
			p.note("%s: left out, as a build installs its own. To send it, add !node_modules/ to %s.", rel, dokforgeIgnore)
			continue
		}
		switch {
		case e.Type()&fs.ModeSymlink != 0:
			err = p.link(file, name, mounts)
		case e.IsDir():
			if err = p.header(&tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: 0o755}); err != nil {
				return err
			}
			var inner ignores
			if inner, err = rules.in(file, rel); err == nil {
				err = p.folder(file, name+"/", inner, mounts)
			}
		case e.Type().IsRegular():
			err = p.file(file, name, rel)
		}
		// The rest are sockets and devices: not source.
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *packer) header(h *tar.Header) error {
	h.ModTime, h.Format = time.Unix(0, 0), tar.FormatPAX
	return p.tw.WriteHeader(h)
}

func (p *packer) symlink(name, target string) error {
	return p.header(&tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: filepath.ToSlash(target), Mode: 0o777})
}

// link packs a symbolic link. One that stays in the folder being packed goes
// along as a link; what one leads to elsewhere under the top is copied in
// its place, as the build gets nothing from there.
func (p *packer) link(file, name string, mounts []string) error {
	target, err := os.Readlink(file)
	if err != nil {
		return err
	}
	rel, _ := within(p.top, file)
	mount := mounts[len(mounts)-1]
	// stays is true when the link's own words do not lead out of the folder.
	stays := false
	if !filepath.IsAbs(target) {
		dir, _ := within(mount, filepath.Dir(file))
		to := path.Join(dir, filepath.ToSlash(target))
		stays = to != ".." && !strings.HasPrefix(to, "../")
	}
	real, err := filepath.EvalSymlinks(file)
	if err != nil && stays {
		return p.symlink(name, target) // the build may make what it leads to
	}
	if err == nil {
		if _, ok := within(mount, real); ok {
			if !stays {
				if target, err = filepath.Rel(filepath.Dir(file), real); err != nil {
					return err
				}
			}
			return p.symlink(name, target)
		}
		if at, ok := within(p.top, real); ok {
			return p.follow(real, at, rel, name, mounts)
		}
	}
	p.note("%s: a link to %s, which the build does not have.", rel, target)
	if filepath.VolumeName(target) != "" {
		return nil // a path on this computer means nothing on a server
	}
	return p.symlink(name, target)
}

// follow packs what a link leads to, at being its path under the top, in the
// link's place.
func (p *packer) follow(real, at, rel, name string, mounts []string) error {
	for _, m := range mounts {
		if _, ok := within(real, m); ok {
			p.note("%s: left out, as it is a link to a folder it is in itself.", rel)
			return nil
		}
	}
	info, err := os.Stat(real)
	if err != nil {
		return err
	}
	dir := at
	if !info.IsDir() {
		if dir = path.Dir(at); dir == "." {
			dir = ""
		}
	}
	rules, left, err := p.rulesOf(dir, true)
	if err != nil {
		return err
	}
	if left || !info.IsDir() && rules.leftOut(at, false) != sent {
		p.note("%s: left out, as it is a link to %s, which is ignored.", rel, at)
		return nil
	}
	switch {
	case info.IsDir():
		if err := p.header(&tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: 0o755}); err != nil {
			return err
		}
		return p.folder(real, name+"/", rules, append(slices.Clone(mounts), real))
	case info.Mode().IsRegular():
		return p.file(real, name, at)
	}
	return nil
}

// file packs one file; rel is its path under the top.
func (p *packer) file(file, name, rel string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	r := bufio.NewReaderSize(f, 8<<10)
	head, err := r.Peek(8 << 10)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	script := bytes.HasPrefix(head, []byte("#!"))
	runs := info.Mode()&0o111 != 0
	if !keepsModes {
		var known bool
		if runs, known = p.modes[rel]; !known {
			runs = script
		}
	}
	if (script || path.Ext(rel) == ".sh") && bytes.Contains(head, []byte("\r\n")) {
		p.crlf = append(p.crlf, rel)
	}
	h := &tar.Header{Typeflag: tar.TypeReg, Name: name, Size: info.Size(), Mode: 0o644}
	if runs {
		h.Mode = 0o755
	}
	if err := p.header(h); err != nil {
		return err
	}
	p.out.files++
	_, err = io.Copy(p.tw, io.LimitReader(r, h.Size))
	return err
}

// gitModes says for each file git tracks under top whether it can be run.
// It is empty when git cannot say.
func gitModes(top string) map[string]bool {
	out, err := exec.Command("git", "-C", top, "-c", "core.fsmonitor=false", "ls-files", "-s", "-z").Output()
	if err != nil {
		return nil
	}
	modes := map[string]bool{}
	for _, line := range strings.Split(string(out), "\x00") {
		if info, name, ok := strings.Cut(line, "\t"); ok {
			modes[name] = strings.HasPrefix(info, "100755")
		}
	}
	return modes
}
