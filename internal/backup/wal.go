package backup

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

// WAL shipping: Postgres copies each segment it archives into a spool
// volume; the shipper uploads them through URLs dokd signs, and removes
// them from the spool once dokd has written down that it has them. See
// docs/adr/0042-restore-drills-and-pitr.md.

// Spool is where the spool volume is in a database's container.
const Spool = "/dokforge-wal"

// segmentName matches what the shipper takes from a spool.
var segmentName = regexp.MustCompile(`^([0-9A-F]{24}(\.partial|\.[0-9A-F]{8}\.backup)?|[0-9A-F]{8}\.history)$`)

// listSpool prints each file in the spool as "mtime size name". Files that
// start with a dot are being written.
const listSpool = `cd ` + Spool + ` 2>/dev/null || exit 0
for f in *; do [ -f "$f" ] && stat -c '%Y %s %n' "$f"; done; exit 0`

// shipBatch is how many segments one round uploads.
const shipBatch = 50

// Shipper ships the log of the node's databases that have point-in-time
// recovery on.
type Shipper struct {
	Docker Docker
	// Current returns the newest desired state, or nil before one arrives.
	Current func() *agentv1.DesiredState
	// Ship calls dokd's ShipWAL.
	Ship func(ctx context.Context, req *agentv1.ShipWALRequest) (*agentv1.ShipWALResponse, error)
	// HTTP reaches the storage; nil means one of its own.
	HTTP *http.Client
	// TempDir holds segments on their way; empty means os.TempDir.
	TempDir string
	Log     *slog.Logger
	// Every is how often each spool is looked at; 15s by default.
	Every time.Duration
}

// Run ships until ctx is done.
func (s *Shipper) Run(ctx context.Context) {
	if s.Every == 0 {
		s.Every = 15 * time.Second
	}
	for {
		s.Pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.Every):
		}
	}
}

// Pass ships what each database's spool holds.
func (s *Shipper) Pass(ctx context.Context) {
	if s.Log == nil {
		s.Log = slog.Default()
	}
	if s.HTTP == nil {
		s.HTTP = storageHTTP
	}
	ds := s.Current()
	if ds == nil {
		return
	}
	for _, w := range ds.GetPitrWorkloads() {
		// A spool more than a batch behind ships again at once.
		for range 20 {
			more, err := s.ship(ctx, w)
			if err != nil && ctx.Err() == nil {
				s.Log.Warn("ship write-ahead log", "workload", w, "err", err)
			}
			if !more || err != nil {
				break
			}
		}
	}
}

type spooled struct {
	name  string
	size  int64
	mtime time.Time
}

// spool lists the segments waiting in a database's spool, oldest first.
func (s *Shipper) spool(ctx context.Context, id string) ([]spooled, error) {
	var out bytes.Buffer
	stderr := &tail{max: 1 << 10}
	code, err := s.Docker.Exec(ctx, id, []string{"sh", "-c", listSpool}, nil, &out, stderr)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("list the spool: %s", stderr.text())
	}
	var list []spooled
	for line := range strings.Lines(out.String()) {
		f := strings.Fields(line)
		if len(f) != 3 || !segmentName.MatchString(f[2]) {
			continue
		}
		mtime, err1 := strconv.ParseInt(f[0], 10, 64)
		size, err2 := strconv.ParseInt(f[1], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		list = append(list, spooled{name: f[2], size: size, mtime: time.Unix(mtime, 0)})
	}
	slices.SortFunc(list, func(a, b spooled) int { return strings.Compare(a.name, b.name) })
	return list, nil
}

// ship uploads a batch of one database's spool, reports it, and then clears it
// out: a report that gets lost is made again, with the same segments. It
// reports whether more waits.
func (s *Shipper) ship(ctx context.Context, workload string) (bool, error) {
	list, err := s.Docker.ListContainers(ctx, map[string]string{reconcile.LabelWorkload: workload})
	if err != nil {
		return false, err
	}
	id := ""
	for _, c := range list {
		if c.State == "running" {
			id = c.ID
		}
	}
	if id == "" {
		return false, nil // not running: nothing archives either
	}
	files, err := s.spool(ctx, id)
	if err != nil {
		return false, err
	}
	batch := files[:min(len(files), shipBatch)]
	report := &agentv1.ShipWALRequest{Workload: workload}
	var shipErr error
	if len(batch) > 0 {
		want := &agentv1.ShipWALRequest{Workload: workload}
		for _, f := range batch {
			want.Want = append(want.Want, f.name)
		}
		resp, err := s.Ship(ctx, want)
		if err != nil {
			return false, err
		}
		urls := map[string]string{}
		for _, u := range resp.GetUrls() {
			urls[u.GetName()] = u.GetUrl()
		}
		for _, f := range batch {
			size, err := s.upload(ctx, id, f.name, urls[f.name])
			if err != nil {
				shipErr = fmt.Errorf("segment %s: %w", f.name, err)
				break
			}
			report.Shipped = append(report.Shipped, &agentv1.ShippedWAL{Name: f.name, Size: uint64(size), ArchivedAt: timestamppb.New(f.mtime)})
		}
	}
	rest := files[len(report.GetShipped()):]
	report.Pending = uint32(len(rest))
	if len(rest) > 0 {
		report.OldestPending = timestamppb.New(rest[0].mtime)
	}
	if shipErr != nil {
		report.Error = shipErr.Error()
	}
	if _, err := s.Ship(ctx, report); err != nil {
		return false, err
	}
	if err := s.clear(ctx, id, report.GetShipped()); err != nil {
		return false, err
	}
	return len(rest) > 0 && shipErr == nil, shipErr
}

// clear removes segments from the spool.
func (s *Shipper) clear(ctx context.Context, id string, shipped []*agentv1.ShippedWAL) error {
	if len(shipped) == 0 {
		return nil
	}
	cmd := []string{"rm", "-f"}
	for _, w := range shipped {
		cmd = append(cmd, Spool+"/"+w.GetName())
	}
	stderr := &tail{max: 1 << 10}
	code, err := s.Docker.Exec(ctx, id, cmd, nil, io.Discard, stderr)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("clear out the spool: %s", stderr.text())
	}
	return nil
}

// upload copies one segment out of the container, gzipped, to url.
func (s *Shipper) upload(ctx context.Context, id, name, url string) (int64, error) {
	if url == "" {
		return 0, errors.New("dokd gave no URL for it")
	}
	f, err := os.CreateTemp(s.TempDir, "dokforge-wal-*.gz")
	if err != nil {
		return 0, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	zw := gzip.NewWriter(f)
	stderr := &tail{max: 1 << 10}
	code, err := s.Docker.Exec(ctx, id, []string{"cat", Spool + "/" + name}, nil, zw, stderr)
	if err != nil {
		return 0, err
	}
	if code != 0 {
		return 0, fmt.Errorf("read it: %s", stderr.text())
	}
	if err := zw.Close(); err != nil {
		return 0, err
	}
	size, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, io.NopCloser(f))
	if err != nil {
		return 0, err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/gzip")
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return 0, fmt.Errorf("upload: %w", redact(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return 0, fmt.Errorf("upload: storage answered %s%s", resp.Status, storageMessage(resp.Body))
	}
	return size, nil
}
