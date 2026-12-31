package controlplane

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/jointoken"
	"github.com/Disdemon/Slipway/internal/s3"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/workload"
)

// fakeBucket is S3 enough for slipd: signed PUTs and DELETEs.
type fakeBucket struct {
	mu      sync.Mutex
	objects map[string]bool
	deny    bool
	// uploads are the unfinished multipart uploads, by ID, and noParts has
	// the bucket start none.
	uploads map[string]s3.Upload
	noParts bool
}

func (b *fakeBucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.deny || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AK/") {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>Access Denied</Message></Error>")
		return
	}
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodPost && b.noParts:
		w.WriteHeader(http.StatusNotImplemented)
		io.WriteString(w, "<Error><Code>NotImplemented</Code><Message>No parts here</Message></Error>")
		return
	case r.Method == http.MethodPost && q.Has("uploads"):
		id := fmt.Sprintf("u%d", len(b.uploads)+1)
		b.uploads[id] = s3.Upload{Key: strings.TrimPrefix(r.URL.Path, "/b/"), ID: id}
		fmt.Fprintf(w, "<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>", id)
		return
	case r.Method == http.MethodGet && q.Has("uploads"):
		var page struct {
			XMLName xml.Name    `xml:"ListMultipartUploadsResult"`
			Uploads []s3.Upload `xml:"Upload"`
		}
		for _, u := range b.uploads {
			if strings.HasPrefix(u.Key, q.Get("prefix")) {
				page.Uploads = append(page.Uploads, u)
			}
		}
		xml.NewEncoder(w).Encode(page)
		return
	case r.Method == http.MethodDelete && q.Has("uploadId"):
		delete(b.uploads, q.Get("uploadId"))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	switch r.Method {
	case http.MethodPut:
		b.objects[r.URL.Path] = true
	case http.MethodDelete:
		delete(b.objects, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}
}

// A backup too large for one upload gets a URL for each of its parts.
func TestBackupInParts(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	bucket := &fakeBucket{objects: map[string]bool{}, uploads: map[string]s3.Upload{}}
	srv := httptest.NewServer(bucket)
	defer srv.Close()
	if err := cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "db"},
		state.ServiceOptions{Database: &state.Database{Engine: "postgres"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.SetBackupStorage(ctx, state.BackupStorage{Endpoint: srv.URL, Bucket: "b", Prefix: "slip", PathStyle: true, AccessKey: "AK", SecretKey: "SK"}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.BackupNow(ctx, "shop", "", "db"); err != nil {
		t.Fatal(err)
	}
	const key = "slip/shop/production/db/20261231T120000Z-1.dump.gz"
	bucket.uploads = map[string]s3.Upload{
		"cut off":  {Key: key, ID: "cut off", Started: now.Add(-time.Minute)},
		"old":      {Key: "slip/shop/production/db/older.dump.gz", ID: "old", Started: now.Add(-BackupTimeout)},
		"running":  {Key: "slip/shop/production/db/base.tar.gz", ID: "running", Started: now.Add(-time.Hour)},
		"another":  {Key: "slip/shop/production/db2/older.dump.gz", ID: "another", Started: now.Add(-48 * time.Hour)},
		"not ours": {Key: "film.mp4", ID: "not ours", Started: now.Add(-48 * time.Hour)},
	}

	svc := &agentService{cp: cp}
	node := context.WithValue(ctx, nodeIDKey{}, "n1")
	ask := func(size uint64) (*agentv1.GetBackupURLResponse, error) {
		return svc.GetBackupURL(node, &agentv1.GetBackupURLRequest{Workload: "shop-db", Number: 1, Size: size})
	}
	// An older agent does not say how large it is, and a small one is quick
	// to send again.
	for _, size := range []uint64{0, 42, 1 << 30} {
		if resp, err := ask(size); err != nil || resp.GetUrl() == "" || resp.GetMultipart() != nil {
			t.Fatalf("%d bytes: %v %v", size, resp, err)
		}
	}
	if len(bucket.uploads) != 5 {
		t.Fatalf("uploads %v", bucket.uploads)
	}

	resp, err := ask(28<<30 + 1)
	m := resp.GetMultipart()
	if err != nil || resp.GetUrl() != "" || m.GetPartSize() != 64<<20 || len(m.GetPartUrls()) != 449 {
		t.Fatalf("in parts: %d of %d, %v", len(m.GetPartUrls()), m.GetPartSize(), err)
	}
	last, _ := url.Parse(m.GetPartUrls()[448])
	id := last.Query().Get("uploadId")
	if last.Path != "/b/"+key || last.Query().Get("partNumber") != "449" || last.Query().Get("X-Amz-Expires") != "21600" ||
		bucket.uploads[id].Key != key {
		t.Fatalf("last part %s of %v", last, bucket.uploads)
	}
	for _, s := range []string{m.GetCompleteUrl(), m.GetAbortUrl()} {
		if u, _ := url.Parse(s); u.Path != "/b/"+key || u.Query().Get("uploadId") != id {
			t.Errorf("finish at %s", s)
		}
	}
	// What an earlier try left is gone, and what others are doing is not.
	left := slices.Sorted(maps.Keys(bucket.uploads))
	if want := slices.Sorted(slices.Values([]string{id, "another", "not ours", "running"})); !slices.Equal(left, want) {
		t.Errorf("uploads left: %q, want %q", left, want)
	}

	// Storage that takes no parts still gets what fits in one upload.
	bucket.noParts = true
	if resp, err := ask(4 << 30); err != nil || resp.GetUrl() == "" || resp.GetMultipart() != nil {
		t.Errorf("4 GiB in one: %v %v", resp, err)
	}
	if _, err := ask(6 << 30); err == nil || !strings.Contains(err.Error(), "No parts here") {
		t.Errorf("6 GiB in one: %v", err)
	}
	if _, err := ask(1 << 60); err == nil {
		t.Error("a backup of an exabyte")
	}
}

func TestPartSize(t *testing.T) {
	for size, want := range map[int64]int64{1<<30 + 1: 64 << 20, 62 << 30: 64 << 20, 100 << 30: 103 << 20, maxParts * s3.MaxPut: s3.MaxPut} {
		got := partSize(size)
		if got != want || (size+got-1)/got > maxParts {
			t.Errorf("%d bytes: parts of %d, want %d", size, got, want)
		}
	}
}

func TestBackups(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	cp := newControlPlane(t, func() time.Time { return clock() })
	ctx := context.Background()
	store := cp.store
	bucket := &fakeBucket{objects: map[string]bool{}}
	srv := httptest.NewServer(bucket)
	defer srv.Close()

	if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "db"},
		state.ServiceOptions{Database: &state.Database{Engine: "postgres", Backup: "daily", Keep: 1}}); err != nil {
		t.Fatal(err)
	}

	// Storage is checked before it is saved.
	bad := state.BackupStorage{Endpoint: srv.URL, Bucket: "b", PathStyle: true, AccessKey: "AK", SecretKey: "SK"}
	bucket.deny = true
	if _, err := cp.SetBackupStorage(ctx, bad); !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "Access Denied") {
		t.Fatalf("denied: %v", err)
	}
	bucket.deny = false
	view, err := cp.SetBackupStorage(ctx, state.BackupStorage{Endpoint: srv.URL, Bucket: "b", Prefix: "slip", PathStyle: true, AccessKey: "AK", SecretKey: "SK"})
	if err != nil || !view.Configured || !view.SecretKeySet || len(bucket.objects) != 0 {
		t.Fatalf("storage %+v %v %v", view, err, bucket.objects)
	}

	// The sweep queues the scheduled backup; the node gets it in its
	// desired state and a URL for it.
	if err := cp.SweepBackups(ctx); err != nil {
		t.Fatal(err)
	}
	jobs, _ := store.ActiveBackups(ctx, "n1")
	if len(jobs) != 1 || backupJobs(jobs, nil)[0].GetKind() != agentv1.BackupKind_BACKUP_KIND_BACKUP {
		t.Fatalf("jobs %+v", jobs)
	}
	svc := &agentService{cp: cp}
	node := context.WithValue(ctx, nodeIDKey{}, "n1")
	resp, err := svc.GetBackupURL(node, &agentv1.GetBackupURLRequest{Workload: "shop-db", Number: 1})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(resp.GetUrl())
	if !strings.HasPrefix(u.Path, "/b/slip/shop/production/db/20261209T120000Z-1.dump.gz") || u.Query().Get("X-Amz-Signature") == "" ||
		u.Query().Get("X-Amz-Expires") != "3600" {
		t.Fatalf("url %s", resp.GetUrl())
	}
	if _, err := svc.GetBackupURL(context.WithValue(ctx, nodeIDKey{}, "n2"), &agentv1.GetBackupURLRequest{Workload: "shop-db", Number: 1}); err == nil {
		t.Fatal("another node got the URL")
	}

	report := func(number uint64, st agentv1.BackupState) {
		t.Helper()
		if _, err := svc.ReportStatus(node, &agentv1.ReportStatusRequest{Backups: []*agentv1.BackupStatus{
			{Workload: "shop-db", Number: number, State: st, Size: 42}}}); err != nil {
			t.Fatal(err)
		}
		cp.statusWG.Wait()
	}
	report(1, agentv1.BackupState_BACKUP_STATE_SUCCEEDED)
	bucket.objects["/b/slip/shop/production/db/20261209T120000Z-1.dump.gz"] = true
	list, _ := cp.ListBackups(ctx, "shop", "", "db")
	if len(list) != 1 || list[0].Status != state.BackupSucceeded || list[0].Size != 42 {
		t.Fatalf("list %+v", list)
	}
	if link, err := cp.BackupDownloadURL(ctx, "shop", "", "db", 1); err != nil || !strings.Contains(link, "X-Amz-Expires=900") {
		t.Fatalf("download %q %v", link, err)
	}

	// Not due again within the day; the next one, a day later, replaces
	// the first, as one is kept.
	if err := cp.SweepBackups(ctx); err != nil {
		t.Fatal(err)
	}
	if jobs, _ := store.ActiveBackups(ctx, "n1"); len(jobs) != 0 {
		t.Fatalf("queued again: %+v", jobs)
	}
	now = now.Add(24 * time.Hour)
	if err := cp.SweepBackups(ctx); err != nil {
		t.Fatal(err)
	}
	report(2, agentv1.BackupState_BACKUP_STATE_SUCCEEDED)
	if list, _ = cp.ListBackups(ctx, "shop", "", "db"); len(list) != 1 || list[0].Number != 2 ||
		bucket.objects["/b/slip/shop/production/db/20261209T120000Z-1.dump.gz"] {
		t.Fatalf("not expired: %+v %v", list, bucket.objects)
	}

	// Restore, by hand.
	r, err := cp.Restore(ctx, "shop", "", "db", 2)
	if err != nil || r.Kind != state.KindRestore || r.Key != list[0].Key {
		t.Fatalf("restore %+v %v", r, err)
	}
	if resp, err = svc.GetBackupURL(node, &agentv1.GetBackupURLRequest{Workload: "shop-db", Number: 3}); err != nil ||
		!strings.Contains(resp.GetUrl(), list[0].Key) {
		t.Fatalf("restore url %v %v", resp, err)
	}
	if _, err := cp.BackupNow(ctx, "shop", "", "db"); !errors.Is(err, state.ErrConflict) {
		t.Fatalf("during a restore: %v", err)
	}
	report(3, agentv1.BackupState_BACKUP_STATE_FAILED)
	if b, _ := cp.BackupNow(ctx, "shop", "", "db"); b.Number != 4 {
		t.Fatalf("backup now %+v", b)
	}

	// A backup its node never finishes fails after BackupTimeout.
	now = now.Add(BackupTimeout + time.Minute)
	if err := cp.SweepBackups(ctx); err != nil {
		t.Fatal(err)
	}
	if list, _ = cp.ListBackups(ctx, "shop", "", "db"); list[0].Number != 4 || list[0].Status != state.BackupFailed {
		t.Fatalf("stale %+v", list[0])
	}
}
