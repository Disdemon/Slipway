package controlplane

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/files"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestFiles goes all the way from the control plane to a shell and back,
// with a stand-in for the server that runs the commands here, in a
// temporary folder.
func TestFiles(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no shell here")
	}
	var where bytes.Buffer
	c := exec.Command(shell, "-c", `cd "$1" && pwd -P`, "sh", t.TempDir())
	c.Stdout = &where
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	dir := strings.TrimSpace(where.String())

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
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
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx",
		Volumes: []workload.Volume{{Name: "data", Path: dir}}}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.ListFiles(ctx, "shop", "", "web", ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("offline: %v", err)
	}

	svc := &agentService{cp: cp}
	nodeCtx, disconnect := context.WithCancel(context.WithValue(ctx, nodeIDKey{}, "n1"))
	defer disconnect()
	requests := &fakeRequestStream{ctx: nodeCtx, sent: make(chan *agentv1.WatchRequestsResponse, 1)}
	go func() { _ = svc.WatchRequests(&agentv1.WatchRequestsRequest{}, requests) }()
	for i := 0; ; i++ {
		cp.requests.mu.Lock()
		attached := cp.requests.nodes["n1"] != nil
		cp.requests.mu.Unlock()
		if attached {
			break
		}
		if i > 1000 {
			t.Fatal("stream never attached")
		}
		time.Sleep(time.Millisecond)
	}
	go func() {
		for {
			var ask *agentv1.WatchRequestsResponse
			select {
			case ask = <-requests.sent:
			case <-nodeCtx.Done():
				return
			}
			req := ask.GetShell()
			stream := &fakeShellStream{ctx: nodeCtx, in: make(chan *agentv1.ShellRequest, 4), out: make(chan *agentv1.ShellResponse, 4)}
			stream.in <- &agentv1.ShellRequest{Session: req.GetSession()}
			go func() { _ = svc.Shell(stream) }()
			cp.requests.answer("n1", &agentv1.ReplyRequest{Id: ask.GetId(), Reply: &agentv1.ReplyRequest_Shell{Shell: &agentv1.StartShellReply{}}})
			go func() {
				c := exec.CommandContext(nodeCtx, shell, req.GetCommand()[1:]...)
				in, _ := c.StdinPipe()
				out, _ := c.StdoutPipe()
				if err := c.Start(); err != nil {
					t.Error(err)
					return
				}
				go func() {
					for {
						select {
						case m := <-stream.out:
							_, _ = in.Write(m.GetInput())
							if m.GetCloseInput() {
								_ = in.Close()
								return
							}
						case <-nodeCtx.Done():
							return
						}
					}
				}()
				for buf := make([]byte, 32<<10); ; {
					n, err := out.Read(buf)
					if n > 0 {
						stream.in <- &agentv1.ShellRequest{Output: bytes.Clone(buf[:n])}
					}
					if err != nil {
						break
					}
				}
				_ = c.Wait()
				stream.in <- &agentv1.ShellRequest{Exited: true, ExitCode: int32(c.ProcessState.ExitCode())}
			}()
		}
	}()

	big := bytes.Repeat([]byte("0123456789abcdef"), 40_000)
	if _, err := cp.WriteFile(ctx, "shop", "", "web", dir+"/big.bin", files.NewFile, int64(len(big)), bytes.NewReader(big)); err != nil {
		t.Fatal(err)
	}
	v, err := cp.WriteFile(ctx, "shop", "", "web", dir+"/app.conf", files.NewFile, 5, strings.NewReader("one 1"))
	if err != nil {
		t.Fatal(err)
	}
	// With no path, the volume.
	l, err := cp.ListFiles(ctx, "shop", "", "web", "")
	if err != nil || l.Path != dir || len(l.Entries) != 2 || l.Entries[1].Size != int64(len(big)) {
		t.Errorf("list %+v, %v", l, err)
	}
	if c, err := cp.ReadFile(ctx, "shop", "", "web", dir+"/app.conf"); err != nil || c.Text != "one 1" || c.Version != v {
		t.Errorf("read %+v, %v", c, err)
	}
	var got bytes.Buffer
	if err := cp.FetchFile(ctx, "shop", "", "web", dir+"/big.bin", func(files.Download) io.Writer { return &got }); err != nil || !bytes.Equal(got.Bytes(), big) {
		t.Errorf("%d bytes, %v", got.Len(), err)
	}

	// Refusals keep their kind and their words.
	if _, err := cp.WriteFile(ctx, "shop", "", "web", dir+"/app.conf", files.NewFile, 1, strings.NewReader("x")); !errors.Is(err, ErrConflict) || !strings.HasSuffix(err.Error(), "app.conf already exists") {
		t.Errorf("exists: %v", err)
	}
	if _, err := cp.ReadFile(ctx, "shop", "", "web", dir+"/nothing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
	if err := cp.ChangeFiles(ctx, "shop", "", "web", FileChange{Action: "delete", Path: dir}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("a volume: %v", err)
	}
	if err := cp.ChangeFiles(ctx, "shop", "", "web", FileChange{Action: "burn", Path: dir + "/app.conf"}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("an unknown action: %v", err)
	}
	for _, c := range []FileChange{
		{Action: "folder", Path: dir + "/conf"},
		{Action: "move", Path: dir + "/app.conf", To: dir + "/conf/app.conf"},
		{Action: "delete", Path: dir + "/big.bin"},
	} {
		if err := cp.ChangeFiles(ctx, "shop", "", "web", c); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
	}
	// An upload whose sender goes away changes nothing.
	broken := io.MultiReader(strings.NewReader("half"), iotestErr{})
	if _, err := cp.WriteFile(ctx, "shop", "", "web", dir+"/half", files.NewFile, 9, broken); err == nil {
		t.Error("half a file was taken")
	}
	if l, err := cp.ListFiles(ctx, "shop", "", "web", dir); err != nil || len(l.Entries) == 0 || l.Entries[0].Name != "conf" {
		t.Errorf("the end %+v, %v", l, err)
	} else {
		for _, e := range l.Entries {
			if e.Name == "half" || e.Name == "big.bin" || e.Name == "app.conf" {
				t.Errorf("%s is still there", e.Name)
			}
		}
	}
	cp.shells.mu.Lock()
	defer cp.shells.mu.Unlock()
	if cp.shells.open != 0 {
		t.Errorf("%d sessions still open", cp.shells.open)
	}
}

type iotestErr struct{}

func (iotestErr) Read([]byte) (int, error) { return 0, errors.New("the sender went away") }
