package move

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

// attempts is how often a copy that broke off is started again from the
// beginning.
const attempts = 3

// notReady is an answer that a later try may turn into the files: the other
// node has not heard of the move yet, or has not stopped the service.
type notReady struct{ msg string }

func (e notReady) Error() string { return e.msg }

// broken is a copy that broke off on the way.
type broken struct{ err error }

func (e broken) Error() string { return "the copy broke off: " + e.err.Error() }
func (e broken) Unwrap() error { return e.err }

// prepare checks, while the service still runs on the old node, everything
// that could stop the copy: other files in the way, the way to the old node,
// room on the disk, and the service's image.
func (m *Mover) prepare(ctx context.Context, mv *agentv1.Move, update func(func(*agentv1.MoveStatus))) error {
	if err := checkVolumes(mv); err != nil {
		return err
	}
	if mv.GetUseCopy() {
		if err := m.checkThere(ctx, mv); err != nil {
			return err
		}
	} else if len(mv.GetVolumes()) > 0 {
		if err := m.removeOldHelpers(ctx, mv.GetWorkload()); err != nil {
			return err
		}
		if err := m.checkFree(ctx, mv); err != nil {
			return err
		}
		n, err := m.askSize(ctx, mv)
		if err != nil {
			return err
		}
		update(func(st *agentv1.MoveStatus) { st.TotalBytes = n })
		if free := m.free(); free > 0 && n+spare > free {
			return fmt.Errorf("there is not enough room. The files take %s, and %s is free. Free up space there or pick another server", human(n), human(free))
		}
	}
	if mv.GetImage() != "" && m.Image != nil {
		if err := m.Image(ctx, mv.GetImage(), mv.GetImageSource()); err != nil {
			return fmt.Errorf("get the image %s: %w", mv.GetImage(), err)
		}
	}
	return nil
}

func (m *Mover) free() uint64 {
	if m.Free == nil {
		return 0
	}
	return m.Free()
}

func human(n uint64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MiB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d KiB", (n+1023)>>10)
}

// checkThere makes sure this node has the files the service is to start on.
func (m *Mover) checkThere(ctx context.Context, mv *agentv1.Move) error {
	for _, v := range mv.GetVolumes() {
		_, err := m.Docker.GetVolume(ctx, v.GetVolume())
		if errors.Is(err, errNotFound) {
			return fmt.Errorf("the volume %s is no longer there", v.GetVolume())
		}
		if err != nil {
			return err
		}
	}
	used, err := m.users(ctx, mv, false)
	if err == nil && len(used) > 0 {
		err = fmt.Errorf("the container %s uses the copy there", used[0])
	}
	return err
}

// checkFree makes sure the copy overwrites nothing but what this very move
// made, and an older copy of the same service's files that dokd knows of. Any
// other volume may have files that are nowhere else.
func (m *Mover) checkFree(ctx context.Context, mv *agentv1.Move) error {
	used, err := m.users(ctx, mv, false)
	if err != nil {
		return err
	}
	if len(used) > 0 {
		return fmt.Errorf("the container %s already uses a volume with the same name there", used[0])
	}
	for _, v := range mv.GetVolumes() {
		vol, err := m.Docker.GetVolume(ctx, v.GetVolume())
		if errors.Is(err, errNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if mine(vol, mv) || slices.Contains(mv.GetReplace(), v.GetVolume()) {
			continue
		}
		full, err := m.volumeHasFiles(ctx, mv, v)
		if err != nil {
			return err
		}
		if full {
			return fmt.Errorf("there is already a volume %s there with other files in it. Move those files away or delete the volume, then try again", v.GetVolume())
		}
	}
	return nil
}

func (m *Mover) volumeHasFiles(ctx context.Context, mv *agentv1.Move, v *agentv1.BackupVolume) (bool, error) {
	one := &agentv1.Move{Workload: mv.GetWorkload(), Number: mv.GetNumber(), Volumes: []*agentv1.BackupVolume{v}}
	id, err := m.helper(ctx, one, true)
	if err != nil {
		return false, err
	}
	defer m.removeHelper(id)
	ctx, cancel := context.WithCancel(ctx) // so a big volume is not read to its end
	defer cancel()
	rc, err := m.Docker.ArchiveFrom(ctx, id, volumesDir)
	if err != nil {
		return false, fmt.Errorf("read the volume %s: %w", v.GetVolume(), err)
	}
	defer rc.Close()
	return hasFiles(rc, v.GetName())
}

// client reaches the old node, and no other.
func (m *Mover) client(mv *agentv1.Move) (*http.Client, error) {
	peer := mv.GetPeer()
	cfg, err := m.tlsConfig(&peer)
	if err != nil {
		return nil, err
	}
	dial := m.dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: cfg, DialContext: dial, DisableKeepAlives: true,
		ResponseHeaderTimeout: m.Patience, DisableCompression: true}}, nil
}

func (m *Mover) get(ctx context.Context, mv *agentv1.Move, what string) (*http.Response, error) {
	c, err := m.client(mv)
	if err != nil {
		return nil, err
	}
	url := fmt.Sprintf("https://%s/%s/%s/%s", mv.GetAddress(), mv.GetWorkload(), mv.GetId(), what)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, notReady{"could not reach the other server over the private network: " + err.Error()}
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1000))
	msg := strings.TrimSpace(string(b))
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusConflict {
		return nil, notReady{msg}
	}
	return nil, fmt.Errorf("the other server: %s", msg)
}

// patiently repeats a request until the old node is ready for it.
func (m *Mover) patiently(ctx context.Context, mv *agentv1.Move, what string) (*http.Response, error) {
	deadline := time.Now().Add(m.Patience)
	for {
		resp, err := m.get(ctx, mv, what)
		var wait notReady
		if err == nil || !errors.As(err, &wait) || time.Now().After(deadline) {
			return resp, err
		}
		if err := sleep(ctx, min(time.Second, m.Interval)); err != nil {
			return nil, err
		}
	}
}

func (m *Mover) askSize(ctx context.Context, mv *agentv1.Move) (uint64, error) {
	resp, err := m.patiently(ctx, mv, "size")
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	var s size
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1000)).Decode(&s); err != nil {
		return 0, fmt.Errorf("read the size of the files: %w", err)
	}
	return s.Bytes, nil
}

// receive copies the files into new volumes, reads them back and compares
// them with what the old node read.
func (m *Mover) receive(ctx context.Context, mv *agentv1.Move, update func(func(*agentv1.MoveStatus))) error {
	if err := checkVolumes(mv); err != nil {
		return err
	}
	if len(mv.GetVolumes()) == 0 {
		return nil
	}
	if mv.GetUseCopy() {
		return m.checkThere(ctx, mv)
	}
	// The agent may have restarted since it made the copy, and not have
	// heard yet that the service has been told to start on it.
	done, ok, err := m.finishedCopy(ctx, mv)
	if err != nil {
		return err
	}
	if ok {
		update(func(st *agentv1.MoveStatus) { st.Bytes, st.TotalBytes, st.Files = done.Bytes, done.Bytes, done.Files })
		return nil
	}
	for try := 1; ; try++ {
		err := m.receiveOnce(ctx, mv, update)
		var b broken
		if err == nil || ctx.Err() != nil || try == attempts || !errors.As(err, &b) {
			return err
		}
		m.Log.Warn("move: trying the copy again", "workload", mv.GetWorkload(), "err", err)
	}
}

func (m *Mover) receiveOnce(ctx context.Context, mv *agentv1.Move, update func(func(*agentv1.MoveStatus))) error {
	if err := m.removeOldHelpers(ctx, mv.GetWorkload()); err != nil {
		return err
	}
	// Looked at again: things may have changed since the move was prepared.
	if err := m.checkFree(ctx, mv); err != nil {
		return err
	}
	for _, v := range mv.GetVolumes() {
		if err := m.Docker.RemoveVolume(ctx, v.GetVolume()); err != nil {
			return fmt.Errorf("make room for the volume %s: %w", v.GetVolume(), err)
		}
		if err := m.Docker.CreateVolume(ctx, v.GetVolume(), map[string]string{
			reconcile.LabelManaged: "true", reconcile.LabelNode: m.NodeID, reconcile.LabelWorkload: mv.GetWorkload(),
			LabelMove: mv.GetServiceId() + "/" + mv.GetId(),
		}); err != nil {
			return fmt.Errorf("make the volume %s: %w", v.GetVolume(), err)
		}
	}
	id, err := m.helper(ctx, mv, false)
	if err != nil {
		return err
	}
	defer m.removeHelper(id)

	var got atomic.Uint64
	copyCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	resp, err := m.patiently(copyCtx, mv, "files")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	watched := make(chan struct{})
	defer func() { stop(nil); <-watched }()
	go func() {
		defer close(watched)
		m.watchCopy(copyCtx, stop, &got, update)
	}()
	body := &bodyReader{r: resp.Body, n: &got}
	err = m.Docker.ExtractTo(copyCtx, id, volumesDir, body)
	if err == nil {
		// What tar leaves unread, and with it the trailers.
		_, err = io.Copy(io.Discard, body)
	}
	switch {
	case body.err != nil:
		if cause := context.Cause(copyCtx); cause != nil && ctx.Err() == nil {
			return broken{cause}
		}
		return broken{body.err}
	case err != nil:
		return fmt.Errorf("write the files: %w", err)
	}
	digest := resp.Trailer.Get(trailerDigest)
	files, _ := strconv.ParseUint(resp.Trailer.Get(trailerFiles), 10, 64)
	size, _ := strconv.ParseUint(resp.Trailer.Get(trailerBytes), 10, 64)
	if digest == "" {
		return broken{errors.New("it ended early")}
	}
	stop(nil)
	<-watched

	update(func(st *agentv1.MoveStatus) {
		st.State, st.Bytes, st.TotalBytes, st.Files = agentv1.MoveState_MOVE_STATE_CHECKING, size, size, files
	})
	rc, err := m.Docker.ArchiveFrom(ctx, id, volumesDir)
	if err != nil {
		return fmt.Errorf("read the copy back: %w", err)
	}
	defer rc.Close()
	var sum manifest
	if err := relay(rc, io.Discard, &sum, nil); err != nil {
		return fmt.Errorf("read the copy back: %w", err)
	}
	if sum.digest() != digest {
		return fmt.Errorf("the copy is not the same as the original: %d files and %s there, %d files and %s here", files, human(size), sum.files, human(sum.bytes))
	}
	if err := m.rememberCopy(mv, files, size); err != nil {
		return fmt.Errorf("record the copy: %w", err)
	}
	return nil
}

// watchCopy reports progress, and stops a copy that makes none.
func (m *Mover) watchCopy(ctx context.Context, stop context.CancelCauseFunc, got *atomic.Uint64, update func(func(*agentv1.MoveStatus))) {
	last, since := uint64(0), time.Now()
	t := time.NewTicker(min(3*time.Second, m.Stall/4))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		n := got.Load()
		if n == last {
			if time.Since(since) > m.Stall {
				stop(fmt.Errorf("nothing arrived for %s", m.Stall))
				return
			}
			continue
		}
		last, since = n, time.Now()
		update(func(st *agentv1.MoveStatus) { st.Bytes = n })
	}
}

// bodyReader counts what is read and remembers why reading failed, which
// tells a broken connection from a problem writing.
type bodyReader struct {
	r   io.Reader
	n   *atomic.Uint64
	err error
}

func (b *bodyReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.n.Add(uint64(n))
	if err != nil && !errors.Is(err, io.EOF) {
		b.err = err
	}
	return n, err
}
