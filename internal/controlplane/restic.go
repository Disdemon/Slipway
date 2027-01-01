package controlplane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/s3"
	"github.com/Disdemon/DokForge/internal/state"
)

// The storage side of restic volume backups. A node never holds the
// storage's keys: its restic talks to the agent, and the agent asks here for
// one object at a time. See docs/adr/0090-restic-volume-backups.md.

const (
	// objectURLExpiry is how long the URL for one object works. The node
	// asks for one right before it uses it.
	objectURLExpiry = 15 * time.Minute
	// dumpStart is how long a node has to start sending an archive.
	dumpStart = time.Minute
)

// objectName is the only shape a repository's object names have.
var objectName = regexp.MustCompile(`^[0-9a-f]{64}$`)

// objectTypes are the folders of a repository, besides config.
var objectTypes = []string{"keys", "locks", "data", "index", "snapshots"}

// ErrBackupStreamed is returned for the link to a backup that has none: it
// is sent by StreamBackup instead.
var ErrBackupStreamed = errors.New("this backup is sent as it is made")

// restics is what dokd holds in memory for restic: the snapshots each
// running backup made, which it may forget again, and the downloads.
type restics struct {
	mu    sync.Mutex
	made  map[string][]string
	dumps map[string]*dump
}

// dump is a download a node has been asked to send.
type dump struct {
	// repo is the key of the repository it reads.
	node, repo string
	stream     chan grpc.ClientStreamingServer[agentv1.SendDumpRequest, agentv1.SendDumpResponse]
	done       chan struct{}
	taken      bool
}

func jobID(serviceID string, number int) string { return fmt.Sprintf("%s#%d", serviceID, number) }

func (r *restics) add(job, snapshot string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.made == nil {
		r.made = map[string][]string{}
	}
	r.made[job] = append(r.made[job], snapshot)
}

func (r *restics) has(job, snapshot string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.made[job], snapshot)
}

func (r *restics) finished(job string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.made, job)
}

func (r *restics) dump(session, node string) *dump {
	r.mu.Lock()
	defer r.mu.Unlock()
	if d := r.dumps[session]; d != nil && d.node == node {
		return d
	}
	return nil
}

// resticJob is the restic backup or restore a node has to run.
func (s *agentService) resticJob(ctx context.Context, workload string, number uint64) (state.Backup, error) {
	b, err := s.cp.store.BackupFor(ctx, nodeIDFrom(ctx), workload, int(number))
	if errors.Is(err, state.ErrNotFound) || (err == nil && (b.Format != state.FormatRestic || (b.Kind != state.KindBackup && b.Kind != state.KindRestore))) {
		return b, status.Error(codes.NotFound, "this node has no such backup to run")
	}
	if err != nil {
		return b, status.Error(codes.Internal, "look up backup")
	}
	return b, nil
}

// ResticJob implements AgentService.
func (s *agentService) ResticJob(ctx context.Context, req *agentv1.ResticJobRequest) (*agentv1.ResticJobResponse, error) {
	b, err := s.resticJob(ctx, req.GetWorkload(), req.GetNumber())
	if err != nil {
		return nil, err
	}
	repo, password, err := s.cp.store.RepositoryPassword(ctx, b.ServiceID)
	if err != nil {
		s.cp.log.Error("open a backup repository", "service_id", b.ServiceID, "err", err)
		return nil, status.Error(codes.Internal, "open the backup repository")
	}
	resp := &agentv1.ResticJobResponse{Password: password, Repository: path.Base(b.Key)}
	if b.Kind == state.KindRestore {
		resp.Snapshot = b.Snapshot
	} else {
		resp.Forget = b.Forget
		resp.Check = repo.CheckedAt == nil || s.cp.now().Sub(*repo.CheckedAt) >= state.CheckEvery
	}
	s.cp.log.Info("backup repository opened", "node_id", nodeIDFrom(ctx), "workload", req.GetWorkload(), "number", req.GetNumber())
	return resp, nil
}

// access is what one caller may do in one repository.
type access struct {
	// repo is the repository's key, under the storage's prefix.
	repo string
	// job is the backup that writes; empty for a restore or a download.
	job    string
	forget []string
	// locks: a job may lock the repository; a download does not.
	locks bool
}

func (s *agentService) access(ctx context.Context, req *agentv1.BackupObjectRequest) (access, error) {
	if session := req.GetSession(); session != "" {
		d := s.cp.restics.dump(session, nodeIDFrom(ctx))
		if d == nil {
			return access{}, status.Error(codes.NotFound, "this node has no such download to send")
		}
		return access{repo: d.repo}, nil
	}
	b, err := s.resticJob(ctx, req.GetWorkload(), req.GetNumber())
	if err != nil {
		return access{}, err
	}
	a := access{repo: b.Key, locks: true}
	if b.Kind == state.KindBackup {
		a.job, a.forget = jobID(b.ServiceID, b.Number), b.Forget
	}
	return a, nil
}

// allows says whether the caller may write or remove an object.
func (a access) allows(s *restics, op agentv1.ObjectOp, typ, name string) bool {
	switch op {
	case agentv1.ObjectOp_OBJECT_OP_PUT:
		return a.job != "" || (a.locks && typ == "locks")
	case agentv1.ObjectOp_OBJECT_OP_DELETE:
		switch typ {
		case "locks":
			return a.locks
		case "snapshots":
			return a.job != "" && (slices.Contains(a.forget, name) || s.has(a.job, name))
		case "data", "index":
			return a.job != "" && len(a.forget) > 0
		}
		return false
	}
	return true
}

// BackupObject implements AgentService.
func (s *agentService) BackupObject(ctx context.Context, req *agentv1.BackupObjectRequest) (*agentv1.BackupObjectResponse, error) {
	a, err := s.access(ctx, req)
	if err != nil {
		return nil, err
	}
	op, typ, name := req.GetOp(), req.GetType(), req.GetName()
	list := op == agentv1.ObjectOp_OBJECT_OP_LIST
	switch {
	case typ == "config" && (name != "" || list),
		typ != "config" && !slices.Contains(objectTypes, typ),
		typ != "config" && list && name != "",
		typ != "config" && !list && !objectName.MatchString(name):
		return nil, status.Error(codes.InvalidArgument, "that is not an object of a backup repository")
	}
	if !a.allows(&s.cp.restics, op, typ, name) {
		return nil, status.Error(codes.PermissionDenied, "this backup may not do that")
	}
	storage, err := s.cp.store.BackupStorage(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return nil, status.Error(codes.FailedPrecondition, "no backup storage is set")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "look up the backup storage")
	}
	client := s.cp.bucket(storage)
	// The key is made here, from parts checked above: it cannot leave the
	// service's repository. The layout is restic's own.
	prefix := storage.Prefix + a.repo + "/"
	key := prefix + "config"
	switch {
	case typ == "data" && !list:
		key = prefix + "data/" + name[:2] + "/" + name
	case typ != "config":
		key = prefix + typ + "/" + name
	}
	resp, err := s.object(ctx, client, a, req, key)
	if err != nil {
		if _, ok := status.FromError(err); ok {
			return nil, err
		}
		// These requests are signed in their headers: the error names no secret.
		s.cp.log.Warn("backup storage", "op", op, "key", key, "err", err)
		return nil, status.Error(codes.Unavailable, "the backup storage did not answer")
	}
	return resp, nil
}

func (s *agentService) object(ctx context.Context, client *s3.Client, a access, req *agentv1.BackupObjectRequest, key string) (*agentv1.BackupObjectResponse, error) {
	resp := &agentv1.BackupObjectResponse{}
	var err error
	switch req.GetOp() {
	case agentv1.ObjectOp_OBJECT_OP_STAT:
		var size int64
		size, resp.Exists, err = client.Stat(ctx, key)
		resp.Size = uint64(max(size, 0))
	case agentv1.ObjectOp_OBJECT_OP_GET:
		resp.Url, err = client.Presign(http.MethodGet, key, objectURLExpiry)
	case agentv1.ObjectOp_OBJECT_OP_PUT:
		var size int64
		// A name says what is in the object, so what is there never changes.
		if size, resp.Exists, err = client.Stat(ctx, key); err != nil || resp.Exists {
			resp.Size = uint64(max(size, 0))
			return resp, err
		}
		if resp.Url, err = client.Presign(http.MethodPut, key, objectURLExpiry); err == nil && req.GetType() == "snapshots" {
			s.cp.restics.add(a.job, req.GetName())
		}
	case agentv1.ObjectOp_OBJECT_OP_LIST:
		var objects []s3.Object
		if objects, err = client.List(ctx, key); err != nil {
			return nil, err
		}
		for _, o := range objects {
			if name := path.Base(o.Key); objectName.MatchString(name) {
				resp.Objects = append(resp.Objects, &agentv1.StoredObject{Name: name, Size: uint64(max(o.Size, 0))})
			}
		}
	case agentv1.ObjectOp_OBJECT_OP_DELETE:
		err = client.Delete(ctx, key)
	default:
		return nil, status.Error(codes.InvalidArgument, "unknown request")
	}
	return resp, err
}

// StreamBackup sends a restic backup as a .tar.gz, which its service's node
// makes. start is called once, before the first byte.
func (cp *ControlPlane) StreamBackup(ctx context.Context, project, env, name string, number int, start func(file string) io.Writer) error {
	b, err := cp.store.GetBackup(ctx, project, env, name, number)
	if err != nil {
		return storeErr(err)
	}
	if b.Kind != state.KindBackup || b.Status != state.BackupSucceeded || b.Format != state.FormatRestic {
		return &invalidArgError{fmt.Errorf("#%d is not a finished backup", number)}
	}
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return storeErr(err)
	}
	if svc.NodeID == "" {
		return &conflictMessage{"the service is not on a server now, and its server is what makes the download"}
	}
	_, password, err := cp.store.RepositoryPassword(ctx, b.ServiceID)
	if err != nil {
		return err
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	session := hex.EncodeToString(raw[:])
	d := &dump{node: svc.NodeID, repo: b.Key, done: make(chan struct{}),
		stream: make(chan grpc.ClientStreamingServer[agentv1.SendDumpRequest, agentv1.SendDumpResponse], 1)}
	cp.restics.mu.Lock()
	if cp.restics.dumps == nil {
		cp.restics.dumps = map[string]*dump{}
	}
	cp.restics.dumps[session] = d
	cp.restics.mu.Unlock()
	defer func() {
		cp.restics.mu.Lock()
		delete(cp.restics.dumps, session)
		cp.restics.mu.Unlock()
		close(d.done)
	}()

	ctx, cancel := context.WithTimeout(ctx, FileTransfer)
	defer cancel()
	rep, err := cp.requests.askWithin(ctx, svc.NodeID, &agentv1.WatchRequestsResponse{Request: &agentv1.WatchRequestsResponse_Dump{
		Dump: &agentv1.StartDumpRequest{Session: session, Password: password, Snapshot: b.Snapshot}}}, dumpStart)
	if errors.Is(err, ErrNodeOffline) {
		return &conflictMessage{"the service's server is not connected, and it is what makes the download"}
	}
	if err != nil {
		return unavailableError{err.Error()}
	}
	if rep.GetError() != "" {
		return &conflictMessage{"the service's server cannot send it: " + cleanMessage(rep.GetError())}
	}
	var stream grpc.ClientStreamingServer[agentv1.SendDumpRequest, agentv1.SendDumpResponse]
	select {
	case stream = <-d.stream:
	case <-time.After(dumpStart):
		return unavailableError{"the service's server did not start sending the backup"}
	case <-ctx.Done():
		return ctx.Err()
	}
	var w io.Writer
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) && w != nil {
			return stream.SendAndClose(&agentv1.SendDumpResponse{})
		}
		if err != nil {
			return unavailableError{"the server stopped sending the backup"}
		}
		if msg.GetError() != "" {
			return unavailableError{"the backup could not be read: " + cleanMessage(msg.GetError())}
		}
		if len(msg.GetChunk()) == 0 {
			continue
		}
		if w == nil {
			w = start(fmt.Sprintf("%s-backup-%d.tar.gz", name, number))
		}
		if _, err := w.Write(msg.GetChunk()); err != nil {
			return err
		}
	}
}

// SendDump implements AgentService: it hands the stream to the download
// that asked for it, and waits until that is done with it.
func (s *agentService) SendDump(stream grpc.ClientStreamingServer[agentv1.SendDumpRequest, agentv1.SendDumpResponse]) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	d := s.cp.restics.dump(first.GetSession(), nodeIDFrom(stream.Context()))
	if d != nil {
		s.cp.restics.mu.Lock()
		if d.taken {
			d = nil
		} else {
			d.taken = true
		}
		s.cp.restics.mu.Unlock()
	}
	if d == nil {
		return status.Error(codes.NotFound, "no such download")
	}
	d.stream <- stream
	select {
	case <-d.done:
	case <-stream.Context().Done():
	}
	return nil
}

// BackupRepositoryView is a service's restic repository as the API shows it.
type BackupRepositoryView struct {
	state.BackupRepository
	// Address opens it with restic and the storage's keys.
	Address string `json:"address,omitempty"`
}

// BackupRepositories lists the services' restic repositories, those of
// deleted services too.
func (cp *ControlPlane) BackupRepositories(ctx context.Context) ([]BackupRepositoryView, error) {
	repos, err := cp.store.BackupRepositories(ctx)
	if err != nil {
		return nil, err
	}
	storage, err := cp.store.BackupStorage(ctx)
	if err != nil && !errors.Is(err, state.ErrNotFound) {
		return nil, err
	}
	configured := err == nil
	out := make([]BackupRepositoryView, 0, len(repos))
	for _, r := range repos {
		v := BackupRepositoryView{BackupRepository: r}
		if configured {
			v.Address = "s3:" + storage.Endpoint + "/" + storage.Bucket + "/" + storage.Prefix + r.Key
		}
		out = append(out, v)
	}
	return out, nil
}

// keepPassword backs dokd up, if its backups are on, once a repository has
// been made that none of them know: without its password the volume backups
// in it cannot be opened, and the next night can be too late.
func (cp *ControlPlane) keepPassword(ctx context.Context, serviceID string) {
	if cp.cpBackups.cfg.Blocked != "" {
		return
	}
	set, err := cp.store.ControlPlaneBackup(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return
	}
	var repo state.BackupRepository
	if err == nil {
		repo, _, err = cp.store.RepositoryPassword(ctx, serviceID)
	}
	if err != nil {
		cp.log.Warn("look up whether a backup repository's password is backed up", "service_id", serviceID, "err", err)
		return
	}
	// A run that failed is tried again with the next volume backup.
	if run := set.LastRun; run != nil && run.OK && run.StartedAt.After(repo.CreatedAt) {
		return
	}
	cp.startCPBackup(ctx, CPBackupRepository)
}

// BackupRepositoryPassword returns the password that opens a repository.
func (cp *ControlPlane) BackupRepositoryPassword(ctx context.Context, id string) (string, error) {
	_, password, err := cp.store.RepositoryPassword(ctx, id)
	if err != nil {
		return "", storeErr(err)
	}
	return password, nil
}
