package upgrade

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/Disdemon/Slipway/internal/fileutil"
)

// The states of an upgrade, in the order they happen.
const (
	// StateDownloading: slipd is fetching and checking the release.
	StateDownloading = "downloading"
	// StateUpgrading: `slipd upgrade apply` is replacing slipd.
	StateUpgrading = "upgrading"
	// StateRollingBack: the new slipd was not healthy; the old one and its
	// database are being put back.
	StateRollingBack = "rolling_back"
	// StateRolledBack: the old slipd runs again, on its database as it was.
	StateRolledBack = "rolled_back"
	// StateFailed: the upgrade stopped and something needs a person; the
	// message says what.
	StateFailed = "failed"
	// StateServers: slipd runs the new version and is upgrading the
	// servers' agents in waves.
	StateServers = "upgrading_servers"
	// StateServersStopped: a server's agent did not come back healthy; it
	// was rolled back and the servers after it were left as they are.
	StateServersStopped = "servers_stopped"
	// StateDone: slipd and every connected server run the new version.
	StateDone = "done"
)

// Active reports whether an upgrade in this state is still under way.
func Active(state string) bool {
	switch state {
	case StateDownloading, StateUpgrading, StateRollingBack, StateServers:
		return true
	}
	return false
}

// The states of one server's agent in a rollout.
const (
	ServerWaiting    = "waiting"
	ServerUpgrading  = "upgrading"
	ServerDone       = "done"
	ServerRolledBack = "rolled_back"
	// ServerSkipped: the server was offline, or its agent cannot upgrade
	// itself; the message says which.
	ServerSkipped = "skipped"
)

// Status is the last or current upgrade, kept in a file in slipd's data
// directory so it outlives a restore of the database.
type Status struct {
	ID         string     `json:"id"`
	From       string     `json:"from,omitempty"`
	To         string     `json:"to"`
	StartedBy  string     `json:"started_by,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	State      string     `json:"state"`
	// Step is what is happening now, for people.
	Step string `json:"step,omitempty"`
	// Message says why an upgrade was rolled back, failed or stopped.
	Message string   `json:"message,omitempty"`
	Servers []Server `json:"servers,omitempty"`
	// Recorded is set once slipd has put the outcome of its own upgrade in
	// the audit log.
	Recorded bool `json:"recorded,omitempty"`
}

// Server is one server's agent in a rollout.
type Server struct {
	NodeID   string `json:"node_id"`
	Hostname string `json:"hostname"`
	From     string `json:"from,omitempty"`
	State    string `json:"state"`
	Message  string `json:"message,omitempty"`
	// Wave is 0 for the canary, then 1, 2 and so on.
	Wave int `json:"wave"`
}

// NewID returns a random upgrade ID.
func NewID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Paths inside slipd's data directory.
const (
	upgradeDir = "upgrade"
	statusFile = "status.json"
	planFile   = "plan.json"
	// migrationFile is there while a starting slipd changes its database.
	migrationFile = "migrating.json"
	toldFile      = "told.json"
	releasesDir   = "releases"
)

// Dir is the folder for an upgrade's plan, status and database dump.
func Dir(dataDir string) string { return filepath.Join(dataDir, upgradeDir) }

// ReleaseDir is where a release's bundle is kept.
func ReleaseDir(dataDir, version string) string {
	return filepath.Join(dataDir, releasesDir, version)
}

// PlanPath is where the plan for `slipd upgrade apply` is written.
func PlanPath(dataDir string) string { return filepath.Join(Dir(dataDir), planFile) }

// ReadStatus returns the last upgrade, or nil if there has been none.
func ReadStatus(dataDir string) (*Status, error) {
	data, err := fileutil.ReadFile(filepath.Join(Dir(dataDir), statusFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st Status
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// WriteStatus replaces the status file in one step.
func WriteStatus(dataDir string, st *Status) error {
	return writeJSON(filepath.Join(Dir(dataDir), statusFile), st)
}

// told is the release the alert channels were told of last.
type told struct {
	Version string `json:"version"`
}

// ReadTold returns the release the alert channels were told of last, or "".
func ReadTold(dataDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(Dir(dataDir), toldFile))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var t told
	err = json.Unmarshal(data, &t)
	return t.Version, err
}

// WriteTold remembers it.
func WriteTold(dataDir, version string) error {
	return writeJSON(filepath.Join(Dir(dataDir), toldFile), told{Version: version})
}

// Finish sets a final state.
func (st *Status) Finish(state, message string, at time.Time) {
	st.State, st.Message, st.Step = state, message, ""
	st.FinishedAt = &at
}

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := fileutil.WriteAtomic(path, append(data, '\n'), 0o600); err != nil {
		return err
	}
	syncDir(filepath.Dir(path))
	return nil
}

// PruneReleases deletes the bundles of every release but those kept.
func PruneReleases(dataDir string, keep ...string) error {
	dir := filepath.Join(dataDir, releasesDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		kept := false
		for _, k := range keep {
			kept = kept || e.Name() == k
		}
		if !kept {
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
