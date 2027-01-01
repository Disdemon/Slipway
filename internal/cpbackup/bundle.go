package cpbackup

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Manifest says what a backup holds and where it came from.
type Manifest struct {
	Format    int       `json:"format"`
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	// Trigger is nightly, manual or upgrade.
	Trigger      string `json:"trigger"`
	SlipdVersion string `json:"slipd_version"`
	// Hostname is the control plane's server.
	Hostname string `json:"hostname"`
	// PublicURL is the dashboard's address, such as https://slip.example.com.
	PublicURL string `json:"public_url,omitempty"`
	// PanelDomains are the domains it has besides, which are in the database.
	PanelDomains []string `json:"panel_domains,omitempty"`
	// AgentAddress is where the other servers reach slipd, host:port.
	AgentAddress string `json:"agent_address,omitempty"`
	Nodes        []Node `json:"nodes,omitempty"`
	// Files are the data directory's files in the bundle, under data/.
	Files []string `json:"files"`
}

// Node is one of the cluster's servers when the backup was made.
type Node struct {
	ID       string `json:"id"`
	Hostname string `json:"hostname"`
}

const (
	format       = 1
	manifestName = "manifest.json"
	dumpName     = "slipd.dump"
	masterName   = "master.key"
	dataPrefix   = "data/"
)

// DataFiles are the files of slipd's data directory a backup holds: the
// cluster CA, which every server's certificate chains to, and the key that
// signs each server's desired state. Folders hold the code uploaded by
// slip up.
var DataFiles = []string{"ca.crt", "ca.key", "state-signing.key", "sources"}

// SkipTableData are tables whose rows a backup leaves out: metrics and counts
// of requests, which slipd keeps for a week and which come back as the
// servers report.
var SkipTableData = []string{"node_metrics", "workload_metrics", "workload_traffic", "workload_links"}

// Source is where a backup is made from.
type Source struct {
	DataDir       string
	MasterKeyFile string
	DatabaseURL   string
	// PostgresImage has pg_dump and pg_restore for slipd's database.
	PostgresImage string
	// Run runs a command with extra environment; nil runs it on this server.
	Run func(ctx context.Context, env []string, name string, args ...string) error
}

func (s Source) run(ctx context.Context, env []string, name string, args ...string) error {
	if s.Run != nil {
		return s.Run(ctx, env, name, args...)
	}
	return runHost(ctx, env, name, args...)
}

// postgres runs a shell script in the Postgres image, with the database's
// URL in $DATABASE_URL and dir at /backup.
func (s Source) postgres(ctx context.Context, dir, script string) error {
	return s.run(ctx, []string{"DATABASE_URL=" + s.DatabaseURL}, "docker", "run", "--rm", "--network", "host",
		"-e", "DATABASE_URL", "-v", dir+":/backup", s.PostgresImage, "sh", "-c", script)
}

// WorkDir is where backups are put together and restores unpacked.
func WorkDir(dataDir string) string { return filepath.Join(dataDir, "cp-backup") }

// Write makes a backup: it dumps the database, then writes the bundle,
// encrypted to the recovery key's public half, onto out.
func Write(ctx context.Context, src Source, m Manifest, public []byte, out io.Writer) error {
	work := WorkDir(src.DataDir)
	if err := os.MkdirAll(work, 0o700); err != nil {
		return err
	}
	dump := filepath.Join(work, dumpName)
	defer os.Remove(dump)
	script := "exec pg_dump --format=custom --file=/backup/" + dumpName
	for _, t := range SkipTableData {
		script += " --exclude-table-data=" + t
	}
	script += ` --dbname="$DATABASE_URL"`
	if err := src.postgres(ctx, work, script); err != nil {
		return fmt.Errorf("dump slipd's database: %w", err)
	}
	master, err := os.ReadFile(src.MasterKeyFile)
	if err != nil {
		return fmt.Errorf("read the master key: %w", err)
	}

	m.Format = format
	m.Files = nil
	type entry struct{ name, path string }
	var files []entry
	for _, name := range DataFiles {
		root := filepath.Join(src.DataDir, name)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.Type().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(src.DataDir, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			files = append(files, entry{dataPrefix + rel, p})
			m.Files = append(m.Files, rel)
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	manifest, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}

	enc, err := Encrypt(out, public)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(enc)
	add := func(name string, mode int64, size int64, r io.Reader) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: size, ModTime: m.CreatedAt, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := io.Copy(tw, r)
		return err
	}
	addFile := func(name, p string) error {
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		return add(name, int64(info.Mode().Perm()), info.Size(), f)
	}
	if err := add(manifestName, 0o600, int64(len(manifest)), strings.NewReader(string(manifest))); err != nil {
		return err
	}
	if err := add(masterName, 0o600, int64(len(master)), strings.NewReader(string(master))); err != nil {
		return err
	}
	if err := addFile(dumpName, dump); err != nil {
		return err
	}
	for _, f := range files {
		if err := addFile(f.name, f.path); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return enc.Close()
}

// Extract decrypts a backup into dir, which must be empty or missing, and
// returns its manifest. Nothing in it is put in place yet: see Restore.
func Extract(r io.Reader, k RecoveryKey, dir string) (Manifest, error) {
	var m Manifest
	plain, err := Decrypt(r, k)
	if err != nil {
		return m, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return m, err
	}
	tr := tar.NewReader(plain)
	first := true
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return m, err
		}
		name := h.Name
		if h.Typeflag != tar.TypeReg || strings.HasPrefix(name, "/") || path.Clean(name) != name || strings.HasPrefix(name, "../") ||
			(name != manifestName && name != dumpName && name != masterName && !strings.HasPrefix(name, dataPrefix)) {
			return m, fmt.Errorf("the backup holds an unexpected entry %q", name)
		}
		if first {
			if name != manifestName {
				return m, errors.New("the backup does not start with its manifest")
			}
			first = false
			if err := json.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(&m); err != nil {
				return m, fmt.Errorf("the backup's manifest: %w", err)
			}
			if m.Format != format {
				return m, fmt.Errorf("the backup is in format %d; this slipd reads format %d: install the release that made it (%s)", m.Format, format, m.SlipdVersion)
			}
			continue
		}
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return m, err
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return m, err
		}
		_, err = io.Copy(f, tr)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return m, err
		}
		if err := os.Chmod(p, os.FileMode(h.Mode).Perm()&0o644); err != nil {
			return m, err
		}
	}
	if first {
		return m, errors.New("the backup is empty")
	}
	for _, need := range []string{dumpName, masterName} {
		if _, err := os.Stat(filepath.Join(dir, need)); err != nil {
			return m, fmt.Errorf("the backup has no %s", need)
		}
	}
	// Reading on to the end checks the last chunk.
	if _, err := io.Copy(io.Discard, plain); err != nil {
		return m, err
	}
	return m, nil
}
