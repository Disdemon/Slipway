package beside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/fileutil"
)

// The dashboard is behind the very ports that change hands. Should it not
// answer, the command slip-agent ports does the same on the server: it leaves a
// file for the agent, which looks at it in every pass.

// Asked is what the command may ask for.
const (
	AskTake = "take"
	AskBack = "back"
)

// pickUp is how long the agent may take to find the file.
const pickUp = 45 * time.Second

func askFile(file string) string  { return file + ".ask" }
func saidFile(file string) string { return file + ".said" }

// asked begins what the command asks for, if it does.
func (m *Manager) asked(ctx context.Context) {
	raw, err := os.ReadFile(askFile(m.File))
	if err != nil {
		return
	}
	back := strings.TrimSpace(string(raw)) == AskBack
	m.mu.Lock()
	busy := m.step != Stay || m.doing != ""
	off, failed, tried := !m.state.OffAt.IsZero(), m.state.Failed, m.turned
	m.mu.Unlock()
	if busy {
		return
	}
	if back && off {
		// It gets the ports once what is behind them runs.
		if !tried {
			if err := m.TurnOn(ctx); err == nil {
				m.mu.Lock()
				m.turned = true
				m.mu.Unlock()
				return
			}
		}
		m.Log.Warn("the other platform did not turn on completely; it gets the ports all the same", "err", failed)
		m.mu.Lock()
		m.state.OffAt, m.state.Failed = time.Time{}, ""
		m.mu.Unlock()
	}
	m.mu.Lock()
	m.turned = false
	m.mu.Unlock()
	_ = os.Remove(askFile(m.File))
	done := make(chan error, 1)
	say := func(err error) {
		text := ""
		if err != nil {
			text = err.Error()
		}
		if err := fileutil.WriteAtomic(saidFile(m.File), []byte(text), 0o600); err != nil {
			m.Log.Warn("the command on this server gets no answer", "err", err)
		}
	}
	if err := m.begins(ctx, back, done); err != nil {
		say(err)
		return
	}
	go func() { say(<-done) }()
}

// ErrNotPickedUp is that no agent looked at what was asked.
var ErrNotPickedUp = errors.New("the agent does not answer")

// Ask has the agent of this server, which keeps file, take the ports or give
// them back, and waits until that is done.
func Ask(ctx context.Context, file, what string) error {
	_ = os.Remove(saidFile(file))
	if err := fileutil.WriteAtomic(askFile(file), []byte(what), 0o600); err != nil {
		return err
	}
	begun := time.Now()
	for {
		if raw, err := os.ReadFile(saidFile(file)); err == nil {
			_ = os.Remove(saidFile(file))
			if len(raw) > 0 {
				return errors.New(string(raw))
			}
			return nil
		}
		if _, err := os.Stat(askFile(file)); err == nil && time.Since(begun) > pickUp {
			if s, err := readState(file); err != nil || s.OffAt.IsZero() {
				_ = os.Remove(askFile(file))
				return ErrNotPickedUp
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("it takes longer than expected: %w", ctx.Err())
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func readState(file string) (saved, error) {
	var s saved
	raw, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(raw, &s)
	}
	return s, err
}

// GiveBack starts the other platform's proxy again, and the platform too if it
// is turned off, when no agent runs that could.
func (m *Manager) GiveBack(ctx context.Context) error {
	if m.Gone() {
		return fmt.Errorf("%s was deleted from this server", m.Title())
	}
	if m.IsOff() {
		d, err := m.retire()
		if err != nil {
			return err
		}
		if err := m.turnOn(ctx, d); err != nil {
			m.Log.Warn("the other platform did not turn on completely", "err", err)
		}
	}
	if err := m.StartOld(ctx); err != nil {
		return err
	}
	m.Settled(false, nil)
	return nil
}
