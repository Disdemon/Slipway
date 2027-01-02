package agent

import (
	"context"
	"errors"
	"io"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// ShellProcess is a command running in a container for a terminal session.
type ShellProcess interface {
	io.ReadWriter
	CloseInput() error
	Resize(ctx context.Context, rows, cols uint) error
	// Wait is the exit code, once Read has returned io.EOF.
	Wait(ctx context.Context) (int, error)
	Close() error
}

// ShellStarter starts the command a StartShellRequest asks for.
type ShellStarter func(ctx context.Context, req *agentv1.StartShellRequest) (ShellProcess, error)

// shellChunk is the most output one message carries.
const shellChunk = 32 << 10

// StartShell starts a terminal session dokd asked for: it starts the
// command, opens a Shell stream naming the session, and copies the
// command's output to dokd and dokd's input to the command until either
// ends. It replies once the stream is open. See
// docs/adr/0032-container-shell.md.
func (a *Agent) StartShell(ctx context.Context, req *agentv1.StartShellRequest, start ShellStarter) *agentv1.ReplyRequest {
	a.clientMu.Lock()
	client := a.client
	a.clientMu.Unlock()
	if client == nil {
		return &agentv1.ReplyRequest{Error: ErrNotConnected.Error()}
	}
	proc, err := start(ctx, req)
	if err != nil {
		return &agentv1.ReplyRequest{Error: err.Error()}
	}
	sctx, cancel := context.WithCancel(ctx)
	stream, err := client.Shell(sctx)
	if err == nil {
		err = stream.Send(&agentv1.ShellRequest{Session: req.GetSession()})
	}
	if err != nil {
		cancel()
		proc.Close()
		return &agentv1.ReplyRequest{Error: "open the shell stream: " + err.Error()}
	}
	a.log.Info("shell started", "session", req.GetSession(), "workload", req.GetWorkload())

	// dokd's side: input, resizes, end of input. When it goes away, so
	// does the command's terminal.
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		defer proc.Close()
		reads := true
		for {
			msg, err := stream.Recv()
			if err != nil {
				return
			}
			if reads && len(msg.GetInput()) > 0 {
				// A command that ended early takes no more. What it said of
				// why is still to come, so nothing is closed here.
				_, err := proc.Write(msg.GetInput())
				reads = err == nil
			}
			if msg.GetRows() > 0 && msg.GetCols() > 0 {
				_ = proc.Resize(sctx, uint(msg.GetRows()), uint(msg.GetCols()))
			}
			if msg.GetCloseInput() {
				_ = proc.CloseInput()
			}
		}
	}()
	// The command's side: output, then how it ended.
	go func() {
		defer cancel()
		defer proc.Close()
		buf := make([]byte, shellChunk)
		for {
			n, err := proc.Read(buf)
			if n > 0 {
				if serr := stream.Send(&agentv1.ShellRequest{Output: append([]byte(nil), buf[:n]...)}); serr != nil {
					return
				}
			}
			if err != nil {
				end := &agentv1.ShellRequest{Exited: true, ExitCode: -1}
				if errors.Is(err, io.EOF) {
					code, werr := proc.Wait(sctx)
					end.ExitCode = int32(code)
					if werr != nil {
						end.Error = werr.Error()
					}
				} else {
					end.Error = err.Error()
				}
				_ = stream.Send(end)
				_ = stream.CloseSend()
				a.log.Info("shell ended", "session", req.GetSession(), "exit_code", end.ExitCode)
				_ = proc.Close()
				// What was sent may still be on its way, and a stream that is
				// cancelled drops it: dokd would take a command that ended
				// for a lost connection. So it is dokd that hangs up.
				<-gone
				return
			}
		}
	}()
	return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_Shell{Shell: &agentv1.StartShellReply{}}}
}
