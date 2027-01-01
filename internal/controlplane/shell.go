package controlplane

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// MaxShells is how many terminal sessions may be open at once.
const MaxShells = 32

// defaultShell runs bash where the image has it, else sh.
var defaultShell = []string{"/bin/sh", "-c", "if command -v bash >/dev/null 2>&1; then exec bash; fi; exec sh"}

// consoles are the commands that open each engine's own client, signed in
// as the user DokForge made. Passwords stay out of command lines, read from
// the environment or a file only the user can read, except mongosh's, which
// reads it from no other place; only the container's own processes see it.
var consoles = map[string]string{
	"postgres": `export PGPASSWORD="$POSTGRES_PASSWORD"; exec psql -U "$POSTGRES_USER" -d "$POSTGRES_DB"`,
	"mysql": `umask 077; f=$(mktemp); printf '[client]\nuser=root\npassword=%s\n' "$MYSQL_ROOT_PASSWORD" > "$f"; ` +
		`mysql --defaults-extra-file="$f" "$MYSQL_DATABASE"; s=$?; rm -f "$f"; exit $s`,
	"mariadb": `umask 077; f=$(mktemp); printf '[client]\nuser=root\npassword=%s\n' "$MARIADB_ROOT_PASSWORD" > "$f"; ` +
		`mariadb --defaults-extra-file="$f" "$MARIADB_DATABASE"; s=$?; rm -f "$f"; exit $s`,
	"mongodb": `exec mongosh --quiet --username="$MONGO_INITDB_ROOT_USERNAME" --password="$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase=admin`,
	"redis":   `export REDISCLI_AUTH="$REDIS_PASSWORD"; exec redis-cli`,
}

// ShellOptions says what a terminal session runs.
type ShellOptions struct {
	// Command to run; empty for a shell.
	Command []string
	// Console opens a database service's own client instead.
	Console bool
	// TTY attaches a terminal of Rows by Cols.
	TTY        bool
	Rows, Cols int
}

// ShellSession is a terminal session into a service's running container.
// Its methods may be called from two goroutines: one reading, one writing.
type ShellSession interface {
	// SessionID names the session in the audit log and in node logs.
	SessionID() string
	// CommandLine is what runs.
	CommandLine() []string
	Write(p []byte) (int, error)
	Resize(rows, cols int) error
	CloseInput() error
	// Recv returns the command's next output. When the command has ended
	// it returns a nil output and how it ended.
	Recv() ([]byte, *ShellEnd, error)
	// Close ends the session; the command gets a hangup.
	Close()
}

// Shell is the ShellSession OpenShell returns.
type Shell struct {
	// ID names the session in the audit log and in node logs.
	ID string
	// Command is what runs.
	Command []string

	stream grpc.BidiStreamingServer[agentv1.ShellRequest, agentv1.ShellResponse]
	done   chan struct{}
	sendMu sync.Mutex
	once   sync.Once
	end    func()
}

// ShellEnd is how a session's command ended.
type ShellEnd struct {
	ExitCode int
	// Error is why the command could not run or was cut off, if it was.
	Error string
}

// SessionID implements ShellSession.
func (s *Shell) SessionID() string { return s.ID }

// CommandLine implements ShellSession.
func (s *Shell) CommandLine() []string { return s.Command }

// Write sends input to the command. It sends a copy: gRPC may look at a
// message after it was sent, and the caller may use p again.
func (s *Shell) Write(p []byte) (int, error) {
	if err := s.send(&agentv1.ShellResponse{Input: bytes.Clone(p)}); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Resize sets the terminal's size.
func (s *Shell) Resize(rows, cols int) error {
	if rows <= 0 || cols <= 0 || rows > 1000 || cols > 1000 {
		return nil
	}
	return s.send(&agentv1.ShellResponse{Rows: uint32(rows), Cols: uint32(cols)})
}

// CloseInput ends the command's input.
func (s *Shell) CloseInput() error { return s.send(&agentv1.ShellResponse{CloseInput: true}) }

func (s *Shell) send(m *agentv1.ShellResponse) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	select {
	case <-s.done:
		return io.ErrClosedPipe
	default:
	}
	return s.stream.Send(m)
}

// Recv returns the command's next output. When the command has ended it
// returns a nil output and how it ended; after that, io.EOF.
func (s *Shell) Recv() ([]byte, *ShellEnd, error) {
	for {
		m, err := s.stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, &ShellEnd{ExitCode: -1, Error: "the server ended the session"}, nil
			}
			return nil, nil, err
		}
		if m.GetExited() {
			return nil, &ShellEnd{ExitCode: int(m.GetExitCode()), Error: m.GetError()}, nil
		}
		if len(m.GetOutput()) > 0 {
			return m.GetOutput(), nil, nil
		}
	}
}

// Close ends the session; the command gets a hangup.
func (s *Shell) Close() {
	s.once.Do(func() {
		s.sendMu.Lock()
		close(s.done)
		s.sendMu.Unlock()
		s.end()
	})
}

// shells pairs the sessions dokd asked nodes for with the streams the
// nodes open.
type shells struct {
	mu      sync.Mutex
	open    int
	waiting map[string]shellWait
}

type shellWait struct {
	node   string
	stream chan *Shell
	shell  *Shell
}

func (sh *shells) reserve() (func(), error) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if sh.open >= MaxShells {
		return nil, unavailableError{fmt.Sprintf("%d terminal sessions are open, the most dokd allows; close one first", MaxShells)}
	}
	sh.open++
	var once sync.Once
	return func() {
		once.Do(func() {
			sh.mu.Lock()
			sh.open--
			sh.mu.Unlock()
		})
	}, nil
}

// OpenShell starts a terminal session into a service's running container.
// The caller must Close it. See docs/adr/0032-container-shell.md.
func (cp *ControlPlane) OpenShell(ctx context.Context, project, env, name string, o ShellOptions) (ShellSession, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return nil, err
	}
	cmd := o.Command
	switch {
	case o.Console:
		if svc.Database == nil {
			return nil, &invalidArgError{fmt.Errorf("%s is not a database DokForge runs, so it has no console; open a shell instead", name)}
		}
		console, ok := consoles[svc.Database.Engine]
		if !ok {
			return nil, &invalidArgError{fmt.Errorf("there is no console for %s", svc.Database.Noun())}
		}
		cmd = []string{"/bin/sh", "-c", console}
	case len(cmd) == 0 && svc.Database.KeepsFiles():
		return nil, &invalidArgError{errors.New("the image of the file storage has no shell; use an S3 client instead")}
	case len(cmd) == 0:
		cmd = defaultShell
	}
	if svc.NodeID == "" {
		return nil, &invalidArgError{errors.New("the service is not placed on a server yet")}
	}
	o.Command = cmd
	return cp.openShellOn(ctx, svc.NodeID, svc.WorkloadName(), o)
}

// openShellOn is OpenShell for a workload on a node.
func (cp *ControlPlane) openShellOn(ctx context.Context, node, workload string, o ShellOptions) (ShellSession, error) {
	cmd := o.Command
	release, err := cp.shells.reserve()
	if err != nil {
		return nil, err
	}

	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		release()
		return nil, err
	}
	id := hex.EncodeToString(b[:])
	ready := make(chan *Shell, 1)
	cp.shells.mu.Lock()
	if cp.shells.waiting == nil {
		cp.shells.waiting = map[string]shellWait{}
	}
	cp.shells.waiting[id] = shellWait{node: node, stream: ready, shell: &Shell{ID: id, Command: cmd, done: make(chan struct{}), end: release}}
	cp.shells.mu.Unlock()
	opened := false
	defer func() {
		cp.shells.mu.Lock()
		delete(cp.shells.waiting, id)
		cp.shells.mu.Unlock()
		// A stream that arrived after dokd gave up is closed.
		if !opened {
			select {
			case s := <-ready:
				s.Close()
			default:
			}
		}
	}()

	rep, err := cp.requests.ask(ctx, node, &agentv1.WatchRequestsResponse{Request: &agentv1.WatchRequestsResponse_Shell{Shell: &agentv1.StartShellRequest{
		Session: id, Workload: workload, Command: cmd, Tty: o.TTY, Rows: uint32(max(o.Rows, 0)), Cols: uint32(max(o.Cols, 0)),
	}}})
	switch {
	case errors.Is(err, ErrNodeOffline):
		release()
		return nil, unavailableError{"the service's server is not connected"}
	case err != nil:
		release()
		return nil, unavailableError{"the service's server did not start the shell: " + err.Error()}
	case rep.GetError() != "":
		release()
		return nil, &conflictMessage{rep.GetError()}
	}
	select {
	case s := <-ready:
		opened = true
		return s, nil
	case <-time.After(10 * time.Second):
		release()
		return nil, unavailableError{"the service's server started the shell but did not connect it"}
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}

// conflictMessage is an ErrConflict with a node's own message, such as
// that a service has no running container.
type conflictMessage struct{ msg string }

func (e *conflictMessage) Error() string        { return e.msg }
func (e *conflictMessage) Is(target error) bool { return target == ErrConflict }

// Shell is the node's side of a session OpenShell asked for: it names the
// session first, and then carries it until the session is closed.
func (s *agentService) Shell(stream grpc.BidiStreamingServer[agentv1.ShellRequest, agentv1.ShellResponse]) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	node := nodeIDFrom(stream.Context())
	sh := &s.cp.shells
	sh.mu.Lock()
	w, ok := sh.waiting[first.GetSession()]
	if ok && w.node == node {
		delete(sh.waiting, first.GetSession())
	}
	sh.mu.Unlock()
	if !ok || w.node != node {
		return status.Error(codes.NotFound, "no such shell session")
	}
	w.shell.stream = stream
	w.stream <- w.shell
	select {
	case <-w.shell.done:
	case <-stream.Context().Done():
		w.shell.Close()
	}
	return nil
}
