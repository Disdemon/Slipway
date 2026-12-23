package move

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
)

// manifest sums up a set of files: every entry's name, kind, mode, owner and
// content. Two copies with the same digest hold the same files, in whatever
// order they were read.
type manifest struct {
	entries [][sha256.Size]byte
	files   uint64
	bytes   uint64
}

func (m *manifest) digest() string {
	slices.SortFunc(m.entries, func(a, b [sha256.Size]byte) int { return bytes.Compare(a[:], b[:]) })
	h := sha256.New()
	for _, e := range m.entries {
		h.Write(e[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// relay reads Docker's archive of /volumes, whose entries start with
// volumes/, and writes it to w with that left off, adding every entry to m.
// Owners are kept as numbers only: names mean something else on another
// server. progress, if set, counts the bytes read as it goes.
func relay(r io.Reader, w io.Writer, m *manifest, progress *atomic.Uint64) error {
	tr, tw := tar.NewReader(r), tar.NewWriter(w)
	prefix := strings.TrimPrefix(volumesDir, "/") + "/"
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return tw.Close()
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(h.Name, prefix)
		if name == h.Name || name == "" {
			continue // the volumes directory itself
		}
		h.Name, h.Uname, h.Gname = name, "", ""
		if h.Typeflag == tar.TypeLink {
			h.Linkname = strings.TrimPrefix(h.Linkname, prefix)
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		sum := sha256.New()
		fmt.Fprintf(sum, "%q %d %o %d %d %q %d\n", strings.TrimSuffix(h.Name, "/"), h.Typeflag, h.Mode&0o7777, h.Uid, h.Gid, h.Linkname, h.Size)
		var body io.Writer = io.MultiWriter(tw, sum)
		if progress != nil {
			body = io.MultiWriter(tw, sum, counter{progress})
		}
		n, err := io.Copy(body, tr)
		if err != nil {
			return err
		}
		m.entries = append(m.entries, [sha256.Size]byte(sum.Sum(nil)))
		m.bytes += uint64(n)
		if h.Typeflag != tar.TypeDir {
			m.files++
		}
	}
}

type counter struct{ n *atomic.Uint64 }

func (c counter) Write(p []byte) (int, error) {
	c.n.Add(uint64(len(p)))
	return len(p), nil
}

// hasFiles reports whether a Docker archive of /volumes has anything in the
// named volume.
func hasFiles(r io.Reader, volume string) (bool, error) {
	tr := tar.NewReader(r)
	prefix := strings.TrimPrefix(volumesDir, "/") + "/" + volume + "/"
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if strings.HasPrefix(h.Name, prefix) && h.Name != prefix {
			return true, nil
		}
	}
}
