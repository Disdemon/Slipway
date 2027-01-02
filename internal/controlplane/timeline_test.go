package controlplane

import (
	"testing"

	"github.com/Disdemon/DokForge/internal/state"
)

func TestNameAlerts(t *testing.T) {
	got := nameAlerts([]state.TimelineEvent{
		{Kind: state.EventAlert, Title: "shop/web", Changes: []string{RuleServiceDown}},
		{Kind: state.EventAlert, Title: "shop/web", Changes: []string{"someone_elses"}},
		{Kind: state.EventDeploy, Title: "Deploy #2", Changes: []string{RuleServiceDown}},
	})
	if got[0].Title != "Service down: shop/web" || got[1].Title != "shop/web" || got[2].Title != "Deploy #2" {
		t.Fatalf("%+v", got)
	}
}
