package cronjob

import (
	"errors"
	"os"
	"time"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/fileutil"
)

// lastLook is how long a run that the agent picks up again gets at least to
// say that it has ended: it may have while the agent was away, in time.
const lastLook = 5 * time.Second

// loadResultsLocked reads the results the last agent kept, once. r.mu is held.
func (r *Runner) loadResultsLocked() {
	if r.keptRead {
		return
	}
	r.keptRead = true
	r.kept = map[string]*agentv1.CronRunStatus{}
	if r.ResultsFile == "" {
		return
	}
	raw, err := os.ReadFile(r.ResultsFile)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var saved agentv1.ReportStatusRequest
	if err == nil {
		err = proto.Unmarshal(raw, &saved)
	}
	if err != nil {
		r.Log.Warn("read the results of finished cron runs", "err", err)
		return
	}
	for _, st := range saved.GetCronRuns() {
		r.kept[key(st.GetJobId(), st.GetNumber())] = st
	}
}

// keepResult writes down how a run ended.
func (r *Runner) keepResult(k string, st *agentv1.CronRunStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loadResultsLocked()
	r.kept[k] = st
	r.saveResultsLocked()
}

// dropResultsLocked forgets the results of runs dokd no longer lists, as it
// has them. r.mu is held.
func (r *Runner) dropResultsLocked(want map[string]*agentv1.CronRun) {
	before := len(r.kept)
	for k := range r.kept {
		if _, ok := want[k]; !ok {
			delete(r.kept, k)
		}
	}
	if len(r.kept) != before {
		r.saveResultsLocked()
	}
}

// saveResultsLocked writes the results down, as the report they are sent in.
// r.mu is held.
func (r *Runner) saveResultsLocked() {
	if r.ResultsFile == "" {
		return
	}
	out := &agentv1.ReportStatusRequest{}
	for _, st := range r.kept {
		out.CronRuns = append(out.CronRuns, st)
	}
	raw, err := proto.Marshal(out)
	if err == nil {
		err = fileutil.WriteAtomic(r.ResultsFile, raw, 0o600)
	}
	if err != nil {
		r.Log.Warn("write down the results of finished cron runs", "err", err)
	}
}
