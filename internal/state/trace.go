package state

import (
	"fmt"

	"github.com/Disdemon/DokForge/internal/workload"
)

// traceLabel says how a service's requests are followed, or "" for one whose
// requests are not. See docs/adr/0122-following-a-request.md.
func traceLabel(s workload.Spec) string {
	t := s.Trace
	if t == nil {
		return ""
	}
	out := "every request"
	if n := t.OneIn(); n > 1 {
		out = fmt.Sprintf("one request in %d", n)
	}
	switch t.Language {
	case "":
		return out + " is followed"
	case workload.TraceOwn:
		return out + " is followed, recorded by the app itself"
	}
	return out + " is followed, as an app in " + workload.TraceLanguageName(t.Language)
}
