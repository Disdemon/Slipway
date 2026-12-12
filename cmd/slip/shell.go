package main

import (
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
	"golang.org/x/term"
)

const shellUsage = `usage: slip shell [--project P] [--environment E] [--console] <name> [-- command...]

Opens a shell in the service's running container: bash where the image has
it, else sh. --console opens a database's own client instead (psql, mysql,
mariadb, mongosh or redis-cli), signed in. After --, runs that command and
exits with its exit code; input piped to slip goes to the command.
What you type is kept in the audit log; what the container prints is not.
`

// exitStatus is an error that makes slip exit with a remote command's
// exit code, without a message.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// Standard input, and whether it and standard output are terminals; tests
// replace them.
var (
	shellStdin  io.Reader = os.Stdin
	shellIsTerm           = func() bool {
		return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
	}
)

// shellMessage is a message on the shell WebSocket; see the API's
// ShellMessage.
type shellMessage struct {
	Binary  string   `json:"b,omitempty"`
	Resize  []int    `json:"resize,omitempty"`
	EOF     bool     `json:"eof,omitempty"`
	Session string   `json:"session,omitempty"`
	Output  string   `json:"o,omitempty"`
	Exit    *int     `json:"exit,omitempty"`
	Error   string   `json:"error,omitempty"`
	Command []string `json:"command,omitempty"`
}

// shellCommand opens a terminal session: slip shell.
func shellCommand(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("shell", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, shellUsage) }
	scope := addScopeFlags(fs)
	console := fs.Bool("console", false, "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New(shellUsage)
	}
	name, cmd := fs.Arg(0), fs.Args()[1:]
	if len(cmd) > 0 && cmd[0] == "--" {
		cmd = cmd[1:]
	}
	if *console && len(cmd) > 0 {
		return errors.New("give --console or a command, not both")
	}

	tty := shellIsTerm()
	q := url.Values{}
	if *console {
		q.Set("console", "1")
	}
	for _, a := range cmd {
		q.Add("cmd", a)
	}
	if !tty {
		q.Set("tty", "0")
	} else if cols, rows, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
		q.Set("rows", fmt.Sprint(rows))
		q.Set("cols", fmt.Sprint(cols))
	}
	path := withQuery(scope.ref(name).path("/shell"), q)

	ws, err := c.dialWebSocket(path)
	if err != nil {
		return err
	}
	defer ws.Close()
	var first shellMessage
	if err := websocket.JSON.Receive(ws, &first); err != nil {
		return fmt.Errorf("open the shell: %w", err)
	}
	if first.Session == "" {
		return errors.New(first.Error)
	}

	var sendMu sync.Mutex
	send := func(m shellMessage) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		return websocket.JSON.Send(ws, m)
	}
	if tty {
		fd := int(os.Stdin.Fd())
		old, err := term.MakeRaw(fd)
		if err != nil {
			return fmt.Errorf("put the terminal in raw mode: %w", err)
		}
		defer term.Restore(fd, old)
		// The size, when the window changes; polling works everywhere.
		go func() {
			lastCols, lastRows, _ := term.GetSize(int(os.Stdout.Fd()))
			for range time.Tick(250 * time.Millisecond) {
				cols, rows, err := term.GetSize(int(os.Stdout.Fd()))
				if err == nil && (cols != lastCols || rows != lastRows) {
					lastCols, lastRows = cols, rows
					if send(shellMessage{Resize: []int{rows, cols}}) != nil {
						return
					}
				}
			}
		}()
	}
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := shellStdin.Read(buf)
			if n > 0 {
				if send(shellMessage{Binary: base64.StdEncoding.EncodeToString(buf[:n])}) != nil {
					return
				}
			}
			if err != nil {
				if !tty {
					_ = send(shellMessage{EOF: true})
				}
				return
			}
		}
	}()

	for {
		var m shellMessage
		if err := websocket.JSON.Receive(ws, &m); err != nil {
			if errors.Is(err, io.EOF) {
				return errors.New("the connection closed")
			}
			return err
		}
		if m.Output != "" {
			b, err := base64.StdEncoding.DecodeString(m.Output)
			if err != nil {
				return err
			}
			if _, err := stdout.Write(b); err != nil {
				return err
			}
		}
		if m.Exit != nil {
			if tty {
				fmt.Fprint(stdout, "\r\n")
			}
			if m.Error != "" {
				return errors.New(m.Error)
			}
			if *m.Exit != 0 {
				return exitStatus(*m.Exit)
			}
			return nil
		}
	}
}

// dialWebSocket opens a WebSocket to path with the client's token. When
// slipd refuses it, the same path asked plainly says why.
func (c *client) dialWebSocket(path string) (*websocket.Conn, error) {
	u, err := url.Parse(c.base + path)
	if err != nil {
		return nil, err
	}
	origin := *u
	origin.Path, origin.RawQuery = "/", ""
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	default:
		u.Scheme = "ws"
	}
	cfg, err := websocket.NewConfig(u.String(), origin.String())
	if err != nil {
		return nil, err
	}
	cfg.Header = http.Header{"Authorization": {"Bearer " + c.token}}
	if t, ok := c.http.Transport.(*http.Transport); ok && t.TLSClientConfig != nil {
		cfg.TlsConfig = t.TLSClientConfig.Clone()
	}
	ws, err := websocket.DialConfig(cfg)
	if err == nil {
		return ws, nil
	}
	if perr := c.do(http.MethodGet, path, nil, nil); perr != nil && !strings.Contains(perr.Error(), "WebSocket") {
		return nil, perr
	}
	return nil, fmt.Errorf("open the shell: %w", err)
}
