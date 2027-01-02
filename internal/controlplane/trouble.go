package controlplane

import (
	"fmt"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
)

// What an agent saw go wrong with a running container, in words: see
// docs/adr/0058-recovery.md.

// Kinds of trouble.
const (
	TroubleCrashLoop   = "crash_loop"
	TroubleNoAnswer    = "no_answer"
	TroubleRestarted   = "restarted"
	TroubleOutOfMemory = "out_of_memory"
	TroubleExited      = "exited"
)

// troubleShown is how long a service shows trouble that is over.
const troubleShown = 24 * time.Hour

// Trouble is what is wrong with a running service, or went wrong lately.
type Trouble struct {
	Kind string `json:"kind"`
	// Text says it in one or two sentences.
	Text string    `json:"text"`
	At   time.Time `json:"at"`
	// Ongoing is false for what DokForge or Docker already recovered from.
	Ongoing bool `json:"ongoing"`
}

// troubleOf returns the most pressing trouble of a workload with a memory
// limit (0 for none), or nil. Its text is about who: "It", or a service.
func troubleOf(t *agentv1.ContainerTrouble, memory int64, who string, now time.Time) *Trouble {
	if t == nil {
		return nil
	}
	if t.GetRetryAt() != 0 {
		why := fmt.Sprintf("%s keeps crashing with exit code %d.", who, t.GetExitCode())
		if t.GetOutOfMemory() {
			why = who + " keeps running out of memory. " + limitText(memory)
		}
		return &Trouble{Kind: TroubleCrashLoop, At: time.Unix(t.GetExitedAt(), 0), Ongoing: true,
			Text: why + " DokForge stops it and tries again every 5 minutes."}
	}
	silent := silentTrouble(t, who)
	if silent != nil && silent.Ongoing {
		return silent
	}
	// Otherwise the newest thing it got over.
	var out *Trouble
	for _, c := range []*Trouble{silent, memoryTrouble(t, memory, who), crashTrouble(t, who)} {
		if c != nil && now.Sub(c.At) < troubleShown && (out == nil || c.At.After(out.At)) {
			out = c
		}
	}
	return out
}

func limitText(memory int64) string {
	if memory > 0 {
		return "Its limit is " + bytesText(memory) + "."
	}
	return "The server had none left for it."
}

// silentTrouble is about a container that does not answer, or did not until
// it was restarted.
func silentTrouble(t *agentv1.ContainerTrouble, who string) *Trouble {
	switch {
	case t.GetUnansweredSince() != 0:
		out := &Trouble{Kind: TroubleNoAnswer, At: time.Unix(t.GetUnansweredSince(), 0), Ongoing: true,
			Text: who + " runs but does not answer (" + t.GetUnansweredError() + ")."}
		if t.GetGaveUp() {
			out.Text += fmt.Sprintf(" Restarting it %d times did not help, so DokForge leaves it running.", t.GetRestarts())
		}
		return out
	case t.GetRestartedAt() != 0:
		return &Trouble{Kind: TroubleRestarted, At: time.Unix(t.GetRestartedAt(), 0),
			Text: who + " stopped answering, so DokForge restarted it."}
	}
	return nil
}

// memoryTrouble is about a container, or a process in one, that ran out of
// memory.
func memoryTrouble(t *agentv1.ContainerTrouble, memory int64, who string) *Trouble {
	if t.GetOutOfMemory() && t.GetExitedAt() >= t.GetProcessKilledAt() {
		return &Trouble{Kind: TroubleOutOfMemory, At: time.Unix(t.GetExitedAt(), 0),
			Text: who + " ran out of memory and was restarted. " + limitText(memory)}
	}
	if t.GetProcessKilledAt() != 0 {
		return &Trouble{Kind: TroubleOutOfMemory, At: time.Unix(t.GetProcessKilledAt(), 0),
			Text: who + " ran out of memory, and one of its processes was stopped. " + limitText(memory)}
	}
	return nil
}

func crashTrouble(t *agentv1.ContainerTrouble, who string) *Trouble {
	if t.GetExitCode() == 0 || t.GetOutOfMemory() {
		return nil
	}
	return &Trouble{Kind: TroubleExited, At: time.Unix(t.GetExitedAt(), 0),
		Text: fmt.Sprintf("%s crashed with exit code %d and was restarted.", who, t.GetExitCode())}
}

// workloadStatus is a reported status as the API shows it.
func (cp *ControlPlane) workloadStatus(svc state.Service, st *agentv1.WorkloadStatus, hash string) *WorkloadStatus {
	var sleep *SleepStatus
	if s := st.GetSleep(); s != nil {
		at := func(unix int64) *time.Time {
			if unix == 0 {
				return nil
			}
			t := time.Unix(unix, 0).UTC()
			return &t
		}
		sleep = &SleepStatus{AsleepSince: at(s.GetAsleepSince()), WokenAt: at(s.GetWokenAt()), WakeMillis: s.GetWakeMillis()}
	}
	return &WorkloadStatus{
		Sleep:       sleep,
		State:       stateName(st.GetState()),
		ContainerID: st.GetContainerId(),
		Message:     st.GetMessage(),
		Current:     st.GetSpecHash() == hash,
		Trouble:     troubleOf(st.GetTrouble(), svc.Spec.MemoryBytes, "It", cp.now()),
	}
}
