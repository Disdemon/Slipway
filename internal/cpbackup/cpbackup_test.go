package cpbackup

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/s3"
	"github.com/Disdemon/Slipway/internal/seal"
)

func TestRecoveryKey(t *testing.T) {
	k, err := NewRecoveryKey()
	if err != nil {
		t.Fatal(err)
	}
	s := k.String()
	if !strings.HasPrefix(s, "SWRK1-") || len(strings.Split(s, "-")) != 15 {
		t.Fatalf("key %q", s)
	}
	for _, typed := range []string{s, strings.ToLower(s), " " + strings.ReplaceAll(s, "-", " ") + "\n",
		strings.NewReplacer("O", "0", "I", "1", "B", "8").Replace(s)} {
		got, err := ParseRecoveryKey(typed)
		if err != nil {
			t.Fatalf("parse %q: %v", typed, err)
		}
		if got.ID() != k.ID() {
			t.Fatalf("parse %q gave another key", typed)
		}
	}
	// One letter changed fails the check.
	b := []byte(s)
	i := len(b) - 6
	if b[i] == 'A' {
		b[i] = 'C'
	} else {
		b[i] = 'A'
	}
	for _, bad := range []string{string(b), "SWRK1-ABCD", "hello", s[6:]} {
		if _, err := ParseRecoveryKey(bad); !errors.Is(err, ErrBadRecoveryKey) {
			t.Errorf("parse %q: %v", bad, err)
		}
	}
}

func encrypt(t *testing.T, k RecoveryKey, plain []byte, writes int) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := Encrypt(&out, k.Public())
	if err != nil {
		t.Fatal(err)
	}
	step := max(1, len(plain)/writes)
	for i := 0; i < len(plain); i += step {
		if _, err := w.Write(plain[i:min(len(plain), i+step)]); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestEncryption(t *testing.T) {
	k, _ := NewRecoveryKey()
	for _, size := range []int{0, 1, chunkSize - 1, chunkSize, chunkSize + 1, 3*chunkSize + 77} {
		plain := make([]byte, size)
		rand.Read(plain)
		sealed := encrypt(t, k, plain, 7)
		r, err := Decrypt(bytes.NewReader(sealed), k)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("size %d: round trip: %v", size, err)
		}
	}

	plain := make([]byte, 2*chunkSize+10)
	sealed := encrypt(t, k, plain, 1)
	read := func(b []byte, key RecoveryKey) error {
		r, err := Decrypt(bytes.NewReader(b), key)
		if err != nil {
			return err
		}
		_, err = io.ReadAll(r)
		return err
	}
	other, _ := NewRecoveryKey()
	var wrong ErrWrongKey
	if err := read(sealed, other); !errors.As(err, &wrong) || wrong.Want != k.ID() {
		t.Errorf("another key: %v", err)
	}
	changed := bytes.Clone(sealed)
	changed[headerLen+100] ^= 1
	if err := read(changed, k); err == nil {
		t.Error("a changed backup read back")
	}
	// Cut after the first chunk: every chunk left is whole, but not the last.
	first := headerLen + 4 + chunkSize + overhead
	if err := read(sealed[:first], k); err == nil || !strings.Contains(err.Error(), "cut short") {
		t.Errorf("a cut backup: %v", err)
	}
	if err := read(sealed[:len(sealed)-3], k); err == nil {
		t.Error("a backup missing its last bytes read back")
	}
	if err := read(append(bytes.Clone(sealed), 0), k); err == nil {
		t.Error("a backup with data after its end read back")
	}
	if err := read([]byte("not a backup at all, really not one at all"), k); err == nil {
		t.Error("read something that is not a backup")
	}
}

func TestExpired(t *testing.T) {
	now := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	var all []Backup
	// 40 nights, and a manual one this afternoon.
	all = append(all, Backup{Name: "manual", Time: now.Add(11 * time.Hour)})
	for i := range 40 {
		all = append(all, Backup{Name: now.AddDate(0, 0, -i).Format("01-02"), Time: now.AddDate(0, 0, -i)})
	}
	gone := map[string]bool{}
	for _, b := range Expired(all) {
		gone[b.Name] = true
	}
	var kept []string
	for _, b := range all {
		if !gone[b.Name] {
			kept = append(kept, b.Name)
		}
	}
	// Today's newest is the manual one; the 6 nights before; then the
	// newest of each week back to 4 weeks (Dec 12 is a Saturday).
	want := []string{"manual", "12-11", "12-10", "12-09", "12-08", "12-07", "12-06", "11-29", "11-22"}
	if strings.Join(kept, " ") != strings.Join(want, " ") {
		t.Errorf("kept %v, want %v", kept, want)
	}
	// Of two on one day, the newer stays.
	if gone := Expired(all[:3]); len(gone) != 1 || gone[0].Name != "12-12" {
		t.Errorf("pruned %v of three", gone)
	}
}

// fakeS3 is a bucket in memory, at /bucket/.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := strings.TrimPrefix(r.URL.Path, "/bucket/")
	switch {
	case r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
		type obj struct {
			Key          string
			Size         int
			LastModified time.Time
		}
		var res struct {
			XMLName  xml.Name `xml:"ListBucketResult"`
			Contents []obj
		}
		var keys []string
		for k := range f.objects {
			if strings.HasPrefix(k, r.URL.Query().Get("prefix")) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			res.Contents = append(res.Contents, obj{k, len(f.objects[k]), time.Now()})
		}
		_ = xml.NewEncoder(w).Encode(res)
	case r.Method == http.MethodPut:
		b, _ := io.ReadAll(r.Body)
		if int64(len(b)) != r.ContentLength {
			http.Error(w, "short", http.StatusBadRequest)
			return
		}
		f.objects[key] = b
	case r.Method == http.MethodGet:
		b, ok := f.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(b)
	case r.Method == http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	}
}

func TestBackupAndRestore(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	master, _ := seal.NewKey()
	masterFile := filepath.Join(t.TempDir(), "master.key")
	if err := seal.WriteFile(masterFile, master); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"ca.crt": "cert", "ca.key": "ca key", "state-signing.key": "signing",
		"sources/abc/site.tar.gz": "code", "upgrade/status.json": "not backed up"} {
		p := filepath.Join(data, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte(body), 0o600)
	}
	var restored string
	var scripts []string
	run := func(_ context.Context, env []string, name string, args ...string) error {
		script := args[len(args)-1]
		scripts = append(scripts, script)
		var dir string
		for i, a := range args {
			if a == "-v" {
				dir = strings.TrimSuffix(args[i+1], ":/backup")
			}
		}
		if strings.Contains(script, "pg_dump") {
			return os.WriteFile(filepath.Join(dir, "slipd.dump"), []byte("the database"), 0o600)
		}
		b, err := os.ReadFile(filepath.Join(dir, "slipd.dump"))
		restored = string(b)
		return err
	}
	src := Source{DataDir: data, MasterKeyFile: masterFile, DatabaseURL: "postgres://x", PostgresImage: "postgres:17", Run: run}

	srv := httptest.NewServer(&fakeS3{objects: map[string][]byte{}})
	defer srv.Close()
	bucket := &s3.Client{Endpoint: srv.URL, Region: "us-east-1", Bucket: "bucket", PathStyle: true, AccessKey: "a", SecretKey: "s"}
	k, _ := NewRecoveryKey()
	when := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	m := Manifest{ID: "abc123", CreatedAt: when, Trigger: "nightly", SlipdVersion: "v1.2.3", Hostname: "cp1",
		PublicURL: "https://slip.example.com", Nodes: []Node{{ID: "n1", Hostname: "cp1"}, {ID: "n2", Hostname: "web2"}}}
	res, err := Run(ctx, Job{Source: src, Manifest: m, Public: k.Public(), Bucket: bucket, Prefix: "slipway/"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Name != "20261212T030000Z-abc123.swbk" || res.Size == 0 {
		t.Fatalf("result %+v", res)
	}
	if !strings.Contains(scripts[0], "--exclude-table-data=node_metrics") {
		t.Errorf("dump script %q", scripts[0])
	}
	if left, _ := os.ReadDir(WorkDir(data)); len(left) != 0 {
		t.Errorf("left in the work directory: %v", left)
	}
	list, err := List(ctx, bucket, "slipway/")
	if err != nil || len(list) != 1 || list[0].Name != res.Name || !list[0].Time.Equal(when) {
		t.Fatalf("list %+v %v", list, err)
	}

	// A new server.
	data2 := t.TempDir()
	masterFile2 := filepath.Join(t.TempDir(), "etc", "master.key")
	file, err := Download(ctx, bucket, "slipway/", res.Name, data2)
	if err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(file)
	defer f.Close()
	if _, err := Extract(f, RecoveryKey{priv: mustKey(t).priv}, filepath.Join(t.TempDir(), "x")); err == nil {
		t.Fatal("another key opened the backup")
	}
	f.Seek(0, io.SeekStart)
	dir := filepath.Join(WorkDir(data2), "restore")
	got, err := Extract(f, k, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Hostname != "cp1" || len(got.Nodes) != 2 || len(got.Files) != 4 {
		t.Fatalf("manifest %+v", got)
	}
	src2 := Source{DataDir: data2, MasterKeyFile: masterFile2, DatabaseURL: "postgres://y", PostgresImage: "postgres:17", Run: run}
	if err := Restore(ctx, src2, dir, got); err != nil {
		t.Fatal(err)
	}
	if restored != "the database" {
		t.Errorf("restored %q", restored)
	}
	if last := scripts[len(scripts)-1]; !strings.Contains(last, "pg_restore") || !strings.Contains(last, "generation + 1000000") {
		t.Errorf("restore script %q", last)
	}
	if k2, err := seal.ReadFile(masterFile2); err != nil || !seal.Equal(k2, master) {
		t.Errorf("master key not restored: %v", err)
	}
	for name, want := range map[string]string{"ca.key": "ca key", "sources/abc/site.tar.gz": "code", "state-signing.key": "signing"} {
		if b, _ := os.ReadFile(filepath.Join(data2, filepath.FromSlash(name))); string(b) != want {
			t.Errorf("%s: %q", name, b)
		}
	}
	if _, err := os.Stat(filepath.Join(data2, "upgrade", "status.json")); err == nil {
		t.Error("restored a file that is not backed up")
	}
}

func mustKey(t *testing.T) RecoveryKey {
	k, err := NewRecoveryKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestRunPrunes(t *testing.T) {
	ctx := context.Background()
	data := t.TempDir()
	masterFile := filepath.Join(data, "master.key")
	master, _ := seal.NewKey()
	seal.WriteFile(masterFile, master)
	fake := &fakeS3{objects: map[string][]byte{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	bucket := &s3.Client{Endpoint: srv.URL, Region: "us-east-1", Bucket: "bucket", PathStyle: true, AccessKey: "a", SecretKey: "s"}
	now := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	for i := 1; i <= 60; i++ {
		fake.objects[Folder+Name(now.AddDate(0, 0, -i), "old")] = []byte("x")
	}
	fake.objects[Folder+"notes.txt"] = []byte("someone else's")
	run := func(_ context.Context, _ []string, _ string, args ...string) error {
		dir := strings.TrimSuffix(args[7], ":/backup")
		return os.WriteFile(filepath.Join(dir, "slipd.dump"), nil, 0o600)
	}
	k, _ := NewRecoveryKey()
	res, err := Run(ctx, Job{Source: Source{DataDir: data, MasterKeyFile: masterFile, Run: run},
		Manifest: Manifest{ID: "new", CreatedAt: now}, Public: k.Public(), Bucket: bucket})
	if err != nil || res.PruneErr != nil {
		t.Fatal(err, res.PruneErr)
	}
	// 7 days (today and 6 nights) cover two weeks; two more weeks keep
	// one each. Then the file that is not a backup.
	if left := len(fake.objects); res.Pruned != 52 || left != 10 {
		t.Errorf("pruned %d, %d left", res.Pruned, left)
	}
	if _, ok := fake.objects[Folder+"notes.txt"]; !ok {
		t.Error("pruned a file that is not a backup")
	}
}
