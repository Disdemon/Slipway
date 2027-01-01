package cpbackup

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/s3"
)

// Folder is where control-plane backups go in the bucket, under the backup
// storage's own prefix.
const Folder = "dokforge-control-plane/"

// Ext ends a backup's name.
const Ext = ".swbk"

const stamp = "20060102T150405Z"

// Keep is how many backups pruning keeps: the newest of each of the last
// Days days that have one, and of each of the last Weeks weeks.
var Keep = struct{ Days, Weeks int }{7, 4}

func runHost(ctx context.Context, env []string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 2000 {
			msg = msg[len(msg)-2000:]
		}
		return fmt.Errorf("%s: %w: %s", name, err, msg)
	}
	return nil
}

// Backup is one backup in the bucket.
type Backup struct {
	// Name is the object's name in Folder, such as 20261212T030000Z-abc123.swbk.
	Name string    `json:"name"`
	Size int64     `json:"size"`
	Time time.Time `json:"time"`
}

// Name names a new backup.
func Name(now time.Time, id string) string { return now.UTC().Format(stamp) + "-" + id + Ext }

// List returns the backups under prefix (the storage's prefix), newest
// first.
func List(ctx context.Context, bucket *s3.Client, prefix string) ([]Backup, error) {
	objs, err := bucket.List(ctx, prefix+Folder)
	if err != nil {
		return nil, err
	}
	var out []Backup
	for _, o := range objs {
		name := path.Base(o.Key)
		if o.Key != prefix+Folder+name || !strings.HasSuffix(name, Ext) {
			continue
		}
		b := Backup{Name: name, Size: o.Size, Time: o.LastModified}
		if t, err := time.Parse(stamp, strings.SplitN(name, "-", 2)[0]); err == nil {
			b.Time = t
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out, nil
}

// Expired returns the backups pruning removes, from a list newest first:
// all but the newest of each of the last Keep.Days days and Keep.Weeks
// weeks that have one, by UTC.
func Expired(backups []Backup) []Backup {
	days, weeks := map[string]bool{}, map[string]bool{}
	var out []Backup
	for _, b := range backups {
		t := b.Time.UTC()
		day := t.Format("2006-01-02")
		y, w := t.ISOWeek()
		week := fmt.Sprintf("%d-%d", y, w)
		keep := false
		if !days[day] && len(days) < Keep.Days {
			days[day], keep = true, true
		}
		if !weeks[week] && len(weeks) < Keep.Weeks {
			weeks[week], keep = true, true
		}
		if !keep {
			out = append(out, b)
		}
	}
	return out
}

// Job is a backup to make and upload.
type Job struct {
	Source   Source
	Manifest Manifest
	// Public is the recovery key's public half.
	Public []byte
	Bucket *s3.Client
	// Prefix is the backup storage's prefix.
	Prefix string
}

// Result is a finished backup.
type Result struct {
	Name string
	Size int64
	// Pruned is how many older backups were removed; PruneErr says why
	// pruning stopped, if it did. Neither fails the backup.
	Pruned   int
	PruneErr error
}

// Run makes a backup, uploads it, and prunes old ones.
func Run(ctx context.Context, j Job) (Result, error) {
	var r Result
	work := WorkDir(j.Source.DataDir)
	if err := os.MkdirAll(work, 0o700); err != nil {
		return r, err
	}
	r.Name = Name(j.Manifest.CreatedAt, j.Manifest.ID)
	file := filepath.Join(work, r.Name)
	f, err := os.OpenFile(file, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return r, err
	}
	defer os.Remove(file)
	err = Write(ctx, j.Source, j.Manifest, j.Public, f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return r, err
	}
	info, err := os.Stat(file)
	if err != nil {
		return r, err
	}
	r.Size = info.Size()
	if err := j.Bucket.PutFile(ctx, j.Prefix+Folder+r.Name, file); err != nil {
		return r, fmt.Errorf("upload the backup: %w", err)
	}
	all, err := List(ctx, j.Bucket, j.Prefix)
	if err != nil {
		r.PruneErr = err
		return r, nil
	}
	// The new one is the newest, also against one made the same second.
	for i, b := range all {
		if b.Name == r.Name {
			all = append(append([]Backup{b}, all[:i]...), all[i+1:]...)
			break
		}
	}
	for _, b := range Expired(all) {
		if b.Name == r.Name {
			continue
		}
		if err := j.Bucket.Delete(ctx, j.Prefix+Folder+b.Name); err != nil {
			r.PruneErr = err
			break
		}
		r.Pruned++
	}
	return r, nil
}

// Download fetches a backup into the work directory and returns its path.
func Download(ctx context.Context, bucket *s3.Client, prefix, name, dataDir string) (string, error) {
	if name != path.Base(name) || !strings.HasSuffix(name, Ext) {
		return "", fmt.Errorf("%q is not a backup's name, such as 20261212T030000Z-abc123%s", name, Ext)
	}
	work := WorkDir(dataDir)
	if err := os.MkdirAll(work, 0o700); err != nil {
		return "", err
	}
	file := filepath.Join(work, name)
	f, err := os.OpenFile(file, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	_, err = bucket.Get(ctx, prefix+Folder+name, f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(file)
		return "", err
	}
	return file, nil
}
