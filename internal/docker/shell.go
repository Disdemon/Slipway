package docker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// Interactive is a command running in a container with its input open, as
// for a terminal session. See docs/adr/0032-container-shell.md.
type Interactive struct {
	c    *Client
	id   string
	tty  bool
	conn net.Conn
	out  io.Reader

	closeOnce sync.Once
}

// InteractiveOptions says how to run an interactive command.
type InteractiveOptions struct {
	Cmd []string
	Env []string
	// TTY attaches a terminal of Rows by Cols; without one, stdout and
	// stderr arrive as written, and closing input ends it.
	TTY        bool
	Rows, Cols uint
}

// StartInteractive starts a command in a running container and attaches to
// its input and output.
func (c *Client) StartInteractive(ctx context.Context, containerID string, o InteractiveOptions) (*Interactive, error) {
	if c.dial == nil {
		return nil, errors.New("docker: no connection to take over")
	}
	create := map[string]any{
		"AttachStdin":  true,
		"AttachStdout": true,
		"AttachStderr": true,
		"Tty":          o.TTY,
		"Cmd":          o.Cmd,
		"Env":          o.Env,
	}
	if o.TTY && o.Rows > 0 && o.Cols > 0 {
		create["ConsoleSize"] = []uint{o.Rows, o.Cols}
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(containerID)+"/exec", nil, create, &created); err != nil {
		return nil, fmt.Errorf("exec in %s: %w", short(containerID), err)
	}

	conn, err := c.dial(ctx)
	if err != nil {
		return nil, fmt.Errorf("docker: %w", err)
	}
	body := map[string]any{"Detach": false, "Tty": o.TTY}
	if o.TTY && o.Rows > 0 && o.Cols > 0 {
		body["ConsoleSize"] = []uint{o.Rows, o.Cols}
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, c.base+"/exec/"+url.PathEscape(created.ID)+"/start", strings.NewReader(string(raw)))
	if err != nil {
		conn.Close()
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("docker: %w", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("docker: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols && resp.StatusCode != http.StatusOK {
		defer conn.Close()
		return nil, responseError(resp)
	}

	x := &Interactive{c: c, id: created.ID, tty: o.TTY, conn: conn}
	if o.TTY {
		x.out = br
	} else {
		// stdout and stderr come framed; join them as a terminal would.
		pr, pw := io.Pipe()
		go func() { pw.CloseWithError(demux(br, pw, pw)) }()
		x.out = pr
	}
	return x, nil
}

// Read reads the command's output. It returns io.EOF once the command has
// ended and its output is read.
func (x *Interactive) Read(p []byte) (int, error) { return x.out.Read(p) }

// Write sends input to the command.
func (x *Interactive) Write(p []byte) (int, error) { return x.conn.Write(p) }

// CloseInput ends the command's input: it reads end of file.
func (x *Interactive) CloseInput() error {
	if cw, ok := x.conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return errors.New("docker: cannot close the input alone")
}

// Resize sets the size of the command's terminal.
func (x *Interactive) Resize(ctx context.Context, rows, cols uint) error {
	if !x.tty || rows == 0 || cols == 0 {
		return nil
	}
	q := url.Values{"h": {strconv.FormatUint(uint64(rows), 10)}, "w": {strconv.FormatUint(uint64(cols), 10)}}
	return x.c.do(ctx, http.MethodPost, "/exec/"+url.PathEscape(x.id)+"/resize", q, nil, nil)
}

// Wait returns the command's exit code once it has ended: call it after
// Read has returned io.EOF. A command that is still running, after Close,
// reports -1.
func (x *Interactive) Wait(ctx context.Context) (int, error) {
	var inspect struct {
		Running  bool `json:"Running"`
		ExitCode int  `json:"ExitCode"`
	}
	if err := x.c.do(ctx, http.MethodGet, "/exec/"+url.PathEscape(x.id)+"/json", nil, nil, &inspect); err != nil {
		return -1, err
	}
	if inspect.Running {
		return -1, nil
	}
	return inspect.ExitCode, nil
}

// Close lets go of the command. A shell whose terminal goes away gets a
// hangup and exits, as when an SSH connection drops.
func (x *Interactive) Close() error {
	var err error
	x.closeOnce.Do(func() { err = x.conn.Close() })
	return err
}
