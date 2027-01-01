package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) SetDomainRules(_ context.Context, project, host string, rules state.EdgeRules) (state.EdgeRules, error) {
	f.ruledHost, f.rules = project+"/"+host, &rules
	return rules, nil
}

func (f *fakeControlPlane) SetMaintenance(_ context.Context, project, env, name string, c state.MaintenanceChange) (controlplane.ServiceView, error) {
	f.maintained, f.maintenance = project+"/"+env+"/"+name, &c
	return controlplane.ServiceView{}, nil
}

func TestDomainRulesAndMaintenanceRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	res := serve(t, f, http.MethodPut, "/api/v1/projects/shop/domains/shop.example.com/rules",
		`{"redirects":[{"from":"/old","to":"/new","status":302}],"basic_auth":[{"username":"ann","password":"correct horse"}],"headers":[{"action":"set","name":"X-Frame-Options","value":"DENY"}]}`)
	if res.Code != http.StatusOK {
		t.Fatalf("rules: %d", res.Code)
	}
	if f.ruledHost != "shop/shop.example.com" || len(f.rules.Redirects) != 1 || f.rules.BasicAuth[0].Password != "correct horse" ||
		f.rules.Headers[0].Name != "X-Frame-Options" {
		t.Fatalf("got %q %+v", f.ruledHost, f.rules)
	}

	res = serve(t, f, http.MethodPut, "/api/v1/projects/shop/services/web/maintenance?environment=staging",
		`{"enabled":true,"title":"Back soon","retry_after_seconds":60,"allow":["203.0.113.7"]}`)
	if res.Code != http.StatusOK {
		t.Fatalf("maintenance: %d", res.Code)
	}
	m := f.maintenance
	if f.maintained != "shop/staging/web" || !m.Enabled || *m.Title != "Back soon" || *m.RetryAfter != 60 || (*m.Allow)[0] != "203.0.113.7" || m.Message != nil {
		t.Fatalf("got %q %+v", f.maintained, m)
	}

	// The audit log keeps who and where, never a password.
	f.auditMu.Lock()
	defer f.auditMu.Unlock()
	var actions []string
	for _, a := range f.audits {
		actions = append(actions, a.Action)
		if strings.Contains(string(a.Details), "correct horse") {
			t.Errorf("the password is in the audit log: %s", a.Details)
		}
	}
	if strings.Join(actions, ",") != "domain.rules,service.maintenance" {
		t.Errorf("audited %v", actions)
	}
}
