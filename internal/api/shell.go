package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/net/websocket"

	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/state"
)

// ShellIdle is how long a terminal session may go without input or output
// before slipd closes it.
const ShellIdle = 30 * time.Minute

// ShellMessage is a JSON message on a shell WebSocket, in either direction.
// See docs/adr/0032-container-shell.md.
type ShellMessage struct {
	// From the client: text typed, bytes (base64) piped in, the terminal's
	// new size as [rows, cols], or the end of input.
	Input  string `json:"i,omitempty"`
	Binary string `json:"b,omitempty"`
	Resize []int  `json:"resize,omitempty"`
	EOF    bool   `json:"eof,omitempty"`

	// From slipd: the session started; output (base64); the command ended
	// with Exit; or Error, alone, when it could not start.
	Session string   `json:"session,omitempty"`
	Command []string `json:"command,omitempty"`
	Output  string   `json:"o,omitempty"`
	Exit    *int     `json:"exit,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// shell opens a terminal session into a service's container over a
// WebSocket: GET /api/v1/projects/{project}/services/{name}/shell, with
// environment, console=1 for a database's own client, cmd (repeated) for a
// command instead of a shell, tty=0 for no terminal, and rows and cols.
func (s *server) shell(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	// A WebSocket cannot carry the custom header, so a browser session
	// must come from slipd's own pages.
	if p.Token == nil && !webSocketSameOrigin(r) {
		writeError(w, http.StatusForbidden, errForgery.Error())
		return
	}
	q := r.URL.Query()
	o := controlplane.ShellOptions{Console: q.Get("console") == "1", TTY: q.Get("tty") != "0", Command: q["cmd"]}
	if o.Console && len(o.Command) > 0 {
		writeError(w, http.StatusBadRequest, "give console or cmd, not both")
		return
	}
	for key, dst := range map[string]*int{"rows": &o.Rows, "cols": &o.Cols} {
		if v := q.Get(key); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 1000 {
				writeError(w, http.StatusBadRequest, key+" is a number from 1 to 1000")
				return
			}
			*dst = n
		}
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		writeError(w, http.StatusBadRequest, "open the shell with a WebSocket")
		return
	}
	ws := websocket.Server{
		// The origin was checked above; API tokens send none.
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler:   func(conn *websocket.Conn) { s.runShell(conn, r, p, o) },
	}
	ws.ServeHTTP(w, r)
}

// webSocketSameOrigin checks a browser's WebSocket comes from slipd's own
// pages. Browsers always send Origin on a WebSocket.
func webSocketSameOrigin(r *http.Request) bool {
	u, err := url.Parse(r.Header.Get("Origin"))
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

func (s *server) runShell(conn *websocket.Conn, r *http.Request, p principal, o controlplane.ShellOptions) {
	defer conn.Close()
	// The request's own context is not tied to the connection once it is
	// taken over: this one ends with the session.
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	project, env, name := r.PathValue("project"), environment(r), r.PathValue("name")
	var sendMu sync.Mutex
	send := func(m ShellMessage) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
		return websocket.JSON.Send(conn, m)
	}
	audit := func(action string, status int, details map[string]any) {
		e := state.AuditEntry{Action: action, Project: project, Environment: env, Target: name, Status: status,
			Address: clientOf(r).Address, UserAgent: clientOf(r).UserAgent,
			ActorKind: state.ActorUser, ActorID: p.User.ID, Actor: p.User.Email}
		if p.Token != nil {
			e.ActorKind, e.Token = state.ActorToken, p.Token.Name
		}
		e.Details, _ = json.Marshal(details)
		s.cp.RecordAudit(ctx, e)
	}
	kind := "shell"
	switch {
	case o.Console:
		kind = "console"
	case len(o.Command) > 0:
		kind = "command"
	}

	started := time.Now()
	sh, err := s.cp.OpenShell(ctx, project, env, name, o)
	if err != nil {
		status, msg := errorStatus(err)
		if status == http.StatusInternalServerError {
			s.log.Error("open shell", "err", err)
		}
		audit("service.shell.open", status, map[string]any{"kind": kind, "error": msg})
		_ = send(ShellMessage{Error: msg})
		return
	}
	defer sh.Close()
	command := strings.Join(sh.CommandLine(), " ")
	audit("service.shell.open", http.StatusOK, map[string]any{"kind": kind, "session": sh.SessionID(), "command": shellCommand(o, sh.CommandLine())})
	if err := send(ShellMessage{Session: sh.SessionID(), Command: sh.CommandLine()}); err != nil {
		return
	}
	s.log.Info("shell opened", "session", sh.SessionID(), "service", project+"/"+name, "by", p.User.Email)

	rec := newLineRecorder()
	var last atomic.Int64
	touch := func() { last.Store(time.Now().UnixNano()) }
	touch()

	ended := make(chan *controlplane.ShellEnd, 1)
	go func() {
		for {
			out, end, err := sh.Recv()
			switch {
			case err != nil:
				ended <- &controlplane.ShellEnd{ExitCode: -1, Error: "the connection to the service's server was lost"}
				return
			case end != nil:
				ended <- end
				return
			}
			touch()
			rec.output(out)
			if err := send(ShellMessage{Output: base64.StdEncoding.EncodeToString(out)}); err != nil {
				return
			}
		}
	}()
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			var m ShellMessage
			if err := websocket.JSON.Receive(conn, &m); err != nil {
				return
			}
			touch()
			in := []byte(m.Input)
			if m.Binary != "" {
				b, err := base64.StdEncoding.DecodeString(m.Binary)
				if err != nil {
					return
				}
				in = append(in, b...)
			}
			if len(in) > 0 {
				if o.TTY {
					rec.input(in)
				}
				if _, err := sh.Write(in); err != nil {
					return
				}
			}
			if len(m.Resize) == 2 {
				_ = sh.Resize(m.Resize[0], m.Resize[1])
			}
			if m.EOF {
				_ = sh.CloseInput()
			}
		}
	}()

	watch := time.NewTicker(recheck)
	defer watch.Stop()
	var end *controlplane.ShellEnd
	how := "exited"
wait:
	for {
		select {
		case end = <-ended:
			code := end.ExitCode
			_ = send(ShellMessage{Exit: &code, Error: end.Error})
			break wait
		case <-closed:
			how = "closed"
			break wait
		case <-watch.C:
			if _, ok := s.still(r.WithContext(ctx), needDeploy); !ok {
				how = "no longer allowed"
				code := -1
				_ = send(ShellMessage{Exit: &code, Error: "closed: you were signed out, or may no longer open a shell here"})
				break wait
			}
			if time.Since(time.Unix(0, last.Load())) >= ShellIdle {
				how = "idle"
				code := -1
				_ = send(ShellMessage{Exit: &code, Error: "closed after 30 minutes without input or output"})
				break wait
			}
		}
	}
	sh.Close()
	lines, dropped := rec.result()
	details := map[string]any{"kind": kind, "session": sh.SessionID(), "command": shellCommand(o, sh.CommandLine()),
		"ended": how, "seconds": int(time.Since(started).Seconds()), "lines": lines}
	if dropped > 0 {
		details["lines_left_out"] = dropped
	}
	if end != nil {
		details["exit_code"] = end.ExitCode
		if end.Error != "" {
			details["error"] = end.Error
		}
	}
	audit("service.shell.close", http.StatusOK, details)
	s.log.Info("shell closed", "session", sh.SessionID(), "ended", how, "command", command)
}

// shellCommand is the command a session ran, as the audit log shows it: a
// command given is kept, with secrets cut; the shell and consoles slipd
// chose are named.
func shellCommand(o controlplane.ShellOptions, cmd []string) string {
	switch {
	case o.Console:
		return "database console"
	case len(o.Command) == 0:
		return "shell"
	}
	return redactLine(strings.Join(cmd, " "))
}

// errorStatus is the HTTP status and message fail would answer err with.
func errorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, controlplane.ErrInvalidArgument):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, controlplane.ErrNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, controlplane.ErrConflict):
		return http.StatusConflict, err.Error()
	case errors.Is(err, controlplane.ErrUnavailable):
		return http.StatusServiceUnavailable, err.Error()
	}
	return http.StatusInternalServerError, "internal error"
}

// MaxShellLines is how many typed lines one session keeps for the audit
// log; MaxShellLineLength cuts each.
const (
	MaxShellLines      = 500
	MaxShellLineLength = 1000
)

// lineRecorder rebuilds the lines typed into a terminal from its
// keystrokes, for the audit log: it applies backspace and Ctrl-U, drops a
// line ended with Ctrl-C, and skips escape sequences such as arrow keys.
// Lines recalled from history or completed with Tab show as typed, not as
// run. A reply to a password prompt is left out.
type lineRecorder struct {
	mu      sync.Mutex
	line    []rune
	esc     int // 0: none; 1: after ESC; 2: in a CSI sequence
	tail    []byte
	prompt  bool // the line started after a password prompt
	lines   []string
	dropped int
}

func newLineRecorder() *lineRecorder { return &lineRecorder{} }

var passwordPrompt = regexp.MustCompile(`(?i)(password|passphrase|passcode|pin)[^\n]{0,40}:\s*$`)

func (l *lineRecorder) output(p []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tail = append(l.tail, p...)
	if len(l.tail) > 256 {
		l.tail = l.tail[len(l.tail)-256:]
	}
}

func (l *lineRecorder) input(p []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for len(p) > 0 {
		r, size := utf8.DecodeRune(p)
		p = p[size:]
		switch {
		case l.esc == 1:
			l.esc = 0
			if r == '[' || r == 'O' {
				l.esc = 2
			}
			continue
		case l.esc == 2:
			if r >= 0x40 && r <= 0x7e {
				l.esc = 0
			}
			continue
		}
		switch r {
		case 0x1b:
			l.esc = 1
		case '\r', '\n':
			l.finish()
		case 0x7f, 0x08:
			if n := len(l.line); n > 0 {
				l.line = l.line[:n-1]
			}
		case 0x15: // Ctrl-U
			l.line = l.line[:0]
		case 0x03: // Ctrl-C
			l.line, l.prompt = l.line[:0], false
		default:
			if r == '\t' || r >= 0x20 {
				if len(l.line) == 0 {
					l.prompt = passwordPrompt.Match(l.tail)
				}
				if len(l.line) < MaxShellLineLength {
					l.line = append(l.line, r)
				}
			}
		}
	}
}

func (l *lineRecorder) finish() {
	line := strings.TrimSpace(string(l.line))
	prompt := l.prompt
	l.line, l.prompt = l.line[:0], false
	if line == "" {
		return
	}
	if prompt {
		line = "[a reply to a password prompt]"
	} else {
		line = redactLine(line)
	}
	if len(l.lines) >= MaxShellLines {
		l.dropped++
		return
	}
	l.lines = append(l.lines, line)
}

func (l *lineRecorder) result() ([]string, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.lines...), l.dropped
}

// secretsInLine match what looks like a secret on a command line: NAME=value
// where the name says it is one, password options, credentials in URLs and
// bearer tokens.
var secretsInLine = []*regexp.Regexp{
	// First, so a header's name does not take the word Bearer for its value.
	regexp.MustCompile(`(?i)(bearer\s+)(\S+)`),
	regexp.MustCompile(`(?i)(\b[A-Z0-9_]*(?:PASS|SECRET|TOKEN|KEY|PWD|AUTH|CREDENTIAL)[A-Z0-9_]*\s*[=:]\s*)("[^"]*"|'[^']*'|\S+)`),
	regexp.MustCompile(`(?i)((?:^|\s)(?:--password|--pass|--token|--secret|--api-key)(?:=|\s+))("[^"]*"|'[^']*'|\S+)`),
	regexp.MustCompile(`((?:^|\s)-p)(\S+)`),
	regexp.MustCompile(`(://[^/\s:@]+:)([^@\s]+)(@)`),
}

// redactLine cuts what looks like a secret from a command line.
func redactLine(line string) string {
	for i, re := range secretsInLine {
		repl := "${1}[redacted]"
		if i == 4 {
			repl = "${1}[redacted]${3}"
		}
		line = re.ReplaceAllString(line, repl)
	}
	return line
}
