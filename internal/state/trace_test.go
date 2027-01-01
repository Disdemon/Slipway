package state

import (
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestTraceChangesSayWhat(t *testing.T) {
	of := func(tr *workload.Trace) Service {
		return Service{Name: "web", Spec: workload.Spec{Name: "web", Image: "x", Trace: tr}}
	}
	for _, c := range []struct {
		from, to *workload.Trace
		want     string
	}{
		{nil, &workload.Trace{}, "every request is followed"},
		{&workload.Trace{}, &workload.Trace{Every: 16, Language: "dotnet"}, "one request in 16 is followed, as an app in .NET"},
		{&workload.Trace{}, nil, "requests are no longer followed"},
		{&workload.Trace{}, &workload.Trace{Every: 1}, ""},
	} {
		if got := strings.Join(describeChange(of(c.from), true, of(c.to)), "; "); got != c.want {
			t.Errorf("%+v to %+v: %q, want %q", c.from, c.to, got, c.want)
		}
	}
}
