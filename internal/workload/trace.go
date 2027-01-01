package workload

import (
	"slices"
	"strings"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// Trace has what a workload does for each request recorded. See
// docs/adr/0122-following-a-request.md.
type Trace struct {
	// Language is what the app is written in, one of TraceLanguages; TraceOwn
	// for an app that records its requests itself. Empty has the server look
	// at the image.
	Language string `json:"language,omitempty"`
	// Every records one request in so many; 0 is every one.
	Every int `json:"every,omitempty"`
}

// TraceOwn is the Language of an app that has OpenTelemetry of its own.
const TraceOwn = "own"

// TraceLanguages are those whose apps can be recorded without changing them.
var TraceLanguages = []string{"node", "python", "java", "dotnet"}

// TraceShares are what Every may be. The proxy picks requests by the digits
// of a random number, which makes these.
var TraceShares = []int{1, 4, 16, 64, 256}

// OneIn is Every with its default.
func (t *Trace) OneIn() int {
	switch {
	case t == nil:
		return 0
	case t.Every == 0:
		return 1
	}
	return t.Every
}

func (t *Trace) validate(add func(string, ...any)) {
	if t == nil {
		return
	}
	if t.Language != "" && t.Language != TraceOwn && !slices.Contains(TraceLanguages, t.Language) {
		add("requests cannot be followed in %q: it is %s, or %s for an app that records them itself", t.Language, strings.Join(TraceLanguages, ", "), TraceOwn)
	}
	if t.Every != 0 && !slices.Contains(TraceShares, t.Every) {
		add("one request in %d cannot be followed: it is one in 1, 4, 16, 64 or 256", t.Every)
	}
}

func (t *Trace) normalized() *Trace {
	if t == nil {
		return nil
	}
	return &Trace{Language: t.Language, Every: t.OneIn()}
}

func (t *Trace) toProto() *agentv1.Trace {
	if t == nil {
		return nil
	}
	return &agentv1.Trace{Language: t.Language, Every: uint32(t.OneIn())}
}

func traceFromProto(p *agentv1.Trace) *Trace {
	if p == nil {
		return nil
	}
	return &Trace{Language: p.GetLanguage(), Every: int(p.GetEvery())}
}

// TraceLanguageName is how people write a language.
func TraceLanguageName(l string) string {
	switch l {
	case "node":
		return "Node.js"
	case "python":
		return "Python"
	case "java":
		return "Java"
	case "dotnet":
		return ".NET"
	}
	return l
}
