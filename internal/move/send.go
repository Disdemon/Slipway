package move

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/backup"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/mesh"
	"github.com/Disdemon/DokForge/internal/pki"
)

// HelperImage is what the helper containers are made of, the one volume
// backups use too.
const HelperImage = backup.HelperImage

// Port is where the old node listens on its mesh address, only while a move
// needs it.
const Port = mesh.MovePort

// The trailers that end a complete copy.
const (
	trailerDigest = "X-Dokforge-Digest"
	trailerFiles  = "X-Dokforge-Files"
	trailerBytes  = "X-Dokforge-Bytes"
)

// serve listens at addr, or nowhere if it is empty.
func (m *Mover) serve(addr string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if addr == m.addr {
		return
	}
	if m.server != nil {
		m.server.Close()
		m.server, m.addr = nil, ""
	}
	if addr == "" {
		return
	}
	cfg, err := m.tlsConfig(nil)
	if err != nil {
		m.Log.Warn("move: read the node's certificate", "err", err)
		return
	}
	l, err := m.listen(addr)
	if err != nil {
		m.Log.Warn("move: listen for the other server", "address", addr, "err", err)
		return // tried again on the next pass
	}
	cfg.ClientAuth = tls.RequireAnyClientCert
	srv := &http.Server{Handler: http.HandlerFunc(m.handle), ReadHeaderTimeout: 10 * time.Second}
	m.server, m.addr = srv, addr
	go func() {
		if err := srv.Serve(tls.NewListener(l, cfg)); err != nil && !errors.Is(err, http.ErrServerClosed) {
			m.Log.Warn("move: serve the other server", "err", err)
		}
	}()
}

// tlsConfig presents the node's certificate and accepts only another node's,
// from the cluster CA: any node's, or the named one's.
func (m *Mover) tlsConfig(peer *string) (*tls.Config, error) {
	caPEM, certPEM, keyPEM, err := m.TLSFiles()
	if err != nil {
		return nil, err
	}
	ca, err := pki.ParseCertPEM(caPEM)
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		// Nodes have no server certificates and no names: who the other side
		// is comes from its node certificate, checked below on both sides.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			id, err := peerID(ca, cs)
			if err != nil {
				return err
			}
			if peer != nil && id != *peer {
				return fmt.Errorf("the server that answered is %s, not %s", id, *peer)
			}
			return nil
		},
	}, nil
}

func peerID(ca *x509.Certificate, cs tls.ConnectionState) (string, error) {
	if len(cs.PeerCertificates) == 0 {
		return "", errors.New("no certificate presented")
	}
	return pki.VerifyNode(ca, cs.PeerCertificates[0], time.Now())
}

// Size is the answer to how much there is to copy.
type size struct {
	Bytes uint64 `json:"bytes"`
}

// handle answers the new node: GET /<workload>/<move's id>/size or /files.
func (m *Mover) handle(w http.ResponseWriter, r *http.Request) {
	// VerifyConnection has checked the certificate.
	peer := r.TLS.PeerCertificates[0].Subject.CommonName
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if r.Method != http.MethodGet || len(parts) != 3 {
		http.NotFound(w, r)
		return
	}
	mv := m.sending(parts[0], parts[1], peer)
	if mv == nil {
		http.Error(w, "this server has no such move", http.StatusNotFound)
		return
	}
	if err := checkVolumes(mv); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	// Stop when the move leaves the desired state, such as when it is
	// canceled: the service may start again here then.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		for {
			changed := m.Changed()
			if m.sending(parts[0], parts[1], peer) == nil {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-changed:
			}
		}
	}()
	switch parts[2] {
	case "size":
		m.sendSize(ctx, w, mv)
	case "files":
		if mv.GetStep() != agentv1.MoveStep_MOVE_STEP_SEND {
			http.Error(w, "the service has not been stopped yet", http.StatusConflict)
			return
		}
		m.sendFiles(ctx, w, mv)
	default:
		http.NotFound(w, r)
	}
}

// sending is the move whose files a node may have now, or nil.
func (m *Mover) sending(workload, id, peer string) *agentv1.Move {
	for _, mv := range m.Current().GetMoves() {
		if mv.GetWorkload() == workload && id != "" && mv.GetId() == id && mv.GetPeer() == peer &&
			(mv.GetStep() == agentv1.MoveStep_MOVE_STEP_MEASURE || mv.GetStep() == agentv1.MoveStep_MOVE_STEP_SEND) {
			return mv
		}
	}
	return nil
}

func (m *Mover) sendSize(ctx context.Context, w http.ResponseWriter, mv *agentv1.Move) {
	n, err := m.measure(ctx, mv)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(size{Bytes: n})
}

// measure adds up the disk a service's volumes take.
func (m *Mover) measure(ctx context.Context, mv *agentv1.Move) (uint64, error) {
	id, err := m.helper(ctx, mv, true, "du", "-sk", volumesDir)
	if err != nil {
		return 0, err
	}
	defer m.removeHelper(id)
	if err := m.Docker.StartContainer(ctx, id); err != nil {
		return 0, fmt.Errorf("start the helper container: %w", err)
	}
	// Files that go while du looks at them make it exit with 1; the total
	// is still about right.
	if _, err := m.Docker.WaitContainer(ctx, id); err != nil {
		return 0, err
	}
	out, err := m.Docker.Logs(ctx, id, docker.LogOptions{Tail: 20})
	if err != nil {
		return 0, err
	}
	return parseDu(out)
}

// parseDu finds du's total in a container's log, whose lines may start with
// a time.
func parseDu(out string) (uint64, error) {
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && f[len(f)-1] == volumesDir {
			if kb, err := strconv.ParseUint(f[len(f)-2], 10, 64); err == nil {
				return kb << 10, nil
			}
		}
	}
	return 0, fmt.Errorf("could not measure the volumes: %s", strings.TrimSpace(out))
}

func (m *Mover) sendFiles(ctx context.Context, w http.ResponseWriter, mv *agentv1.Move) {
	why, err := m.inUse(ctx, mv, false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if why != "" {
		http.Error(w, why, http.StatusConflict)
		return
	}
	before, err := m.starts(ctx, mv)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	id, err := m.helper(ctx, mv, true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer m.removeHelper(id)
	rc, err := m.Docker.ArchiveFrom(ctx, id, volumesDir)
	if err != nil {
		http.Error(w, "read the volumes: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Trailer", trailerDigest+", "+trailerFiles+", "+trailerBytes)
	w.WriteHeader(http.StatusOK)
	// The other side times a copy that makes no progress from here on.
	_ = http.NewResponseController(w).Flush()
	var sum manifest
	if err := relay(rc, w, &sum, nil); err != nil {
		m.Log.Warn("move: send the files", "workload", mv.GetWorkload(), "err", err)
		panic(http.ErrAbortHandler) // so the other side sees it is not all
	}
	// Files that changed while they were read would pass every later check:
	// the copy only counts if nothing could write to them all along.
	// That takes a moment when this server is just at work on another
	// service. An archive may end in any number of zeros, which tell the
	// other side meanwhile that the copy has not broken off.
	settled := make(chan error, 1)
	go func() { settled <- m.awaitStopped(ctx, mv, false, time.Now().Add(m.Patience)) }()
	for waiting := true; waiting; {
		select {
		case err = <-settled:
			waiting = false
		case <-time.After(min(m.Interval, m.Stall/4)):
			if _, werr := w.Write(make([]byte, 512)); werr != nil {
				panic(http.ErrAbortHandler)
			}
			_ = http.NewResponseController(w).Flush()
		}
	}
	after, serr := m.starts(ctx, mv)
	if err = errors.Join(err, serr); err != nil || !maps.Equal(before, after) {
		m.Log.Warn("move: the files may have changed while they were sent", "workload", mv.GetWorkload(), "err", err)
		panic(http.ErrAbortHandler)
	}
	w.Header().Set(trailerDigest, sum.digest())
	w.Header().Set(trailerFiles, strconv.FormatUint(sum.files, 10))
	w.Header().Set(trailerBytes, strconv.FormatUint(sum.bytes, 10))
}

var _ io.Writer = counter{}
