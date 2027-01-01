package upgrade

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Undone is what slipd upgrade undo would go back to.
type Undone struct {
	// From is the version that comes back, To the one that is installed.
	From, To string
	// SavedAt is when From's database was saved. What changed since is lost.
	SavedAt time.Time
}

// CanUndo says what undoing the last upgrade would do, or why it cannot be.
func CanUndo(ctx context.Context, p Plan) (Undone, error) {
	var u Undone
	if st, err := ReadStatus(p.DataDir); err != nil {
		return u, err
	} else if st != nil && (st.State == StateDownloading || st.State == StateUpgrading || st.State == StateRollingBack) {
		return u, fmt.Errorf("an upgrade is under way (%s); see slipd upgrade status", st.State)
	}
	previous := p.Binary + ".previous"
	if _, err := os.Stat(previous); err != nil {
		return u, errors.New("there is no earlier slipd on this server to go back to")
	}
	var err error
	if u.From, err = versionOf(ctx, previous); err != nil {
		return u, err
	}
	if u.To, err = versionOf(ctx, p.Binary); err != nil {
		return u, err
	}
	if u.From == u.To {
		return u, fmt.Errorf("slipd is already back on %s", u.To)
	}
	dump, err := os.Stat(filepath.Join(Dir(p.DataDir), dumpName(u.From)))
	if err != nil {
		return u, fmt.Errorf("the database of slipd %s was not kept, so there is no way back to it", u.From)
	}
	u.SavedAt = dump.ModTime()
	return u, nil
}

// Undo puts the slipd before the last upgrade back, with its database as that
// slipd left it. The database as it is now is saved first. Like Start, it
// returns once the step that does it has started.
func Undo(ctx context.Context, p Plan, by string, with func(context.Context, string) error) (*Status, error) {
	u, err := CanUndo(ctx, p)
	if err != nil {
		return nil, err
	}
	st := &Status{ID: NewID(), From: u.From, To: u.To, StartedBy: by, StartedAt: time.Now(), State: StateRollingBack, Step: "Starting"}
	p.ID, p.From, p.To, p.StartedBy, p.StartedAt = st.ID, u.From, u.To, by, st.StartedAt
	p.Undo, p.Reason = true, "undone by "+by
	// The earlier slipd may not know this kind of plan, so the installed one
	// carries it out.
	p.Helper = p.Binary + ".undo"
	if err := WriteStatus(p.DataDir, st); err != nil {
		return nil, err
	}
	if err := launch(ctx, p, with); err != nil {
		st.Finish(StateFailed, err.Error(), time.Now())
		_ = WriteStatus(p.DataDir, st)
		return nil, err
	}
	return st, nil
}
