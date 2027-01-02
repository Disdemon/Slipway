package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) AISettings(context.Context) (controlplane.AISettingsView, error) {
	if f.aiSettings == nil {
		return controlplane.AISettingsView{}, nil
	}
	return controlplane.AISettingsView{Configured: true, AISettings: f.aiSettings, APIKeySet: true}, nil
}

func (f *fakeControlPlane) SetAISettings(ctx context.Context, a state.AISettings) (controlplane.AISettingsView, error) {
	if a.APIKey == "" && f.aiSettings == nil {
		return controlplane.AISettingsView{}, fmt.Errorf("%w: an API key is required", controlplane.ErrInvalidArgument)
	}
	if a.Model == "" {
		a.Model = state.DefaultAIModel
	}
	f.aiSettings = &a
	return f.AISettings(ctx)
}

func (f *fakeControlPlane) DeleteAISettings(context.Context) error {
	f.aiSettings = nil
	return nil
}

func (f *fakeControlPlane) ServiceLogs(_ context.Context, project, env, name string, q controlplane.LogQuery) (controlplane.WorkloadLogs, error) {
	if name == "offline" {
		return controlplane.WorkloadLogs{}, fmt.Errorf("%w: the service's node is not connected", controlplane.ErrUnavailable)
	}
	f.logLines, f.logQuery = q.Lines, q
	return controlplane.WorkloadLogs{Logs: "listening\n", ContainerState: "running", FailedDeploy: 3, FailedLogs: "panic\n"}, nil
}

func (f *fakeControlPlane) Diagnose(_ context.Context, project, env, name string, req controlplane.DiagnoseRequest) (state.Diagnosis, error) {
	if f.aiSettings == nil {
		return state.Diagnosis{}, fmt.Errorf("%w: no AI provider is set", controlplane.ErrInvalidArgument)
	}
	f.diagnosed = req
	return state.Diagnosis{Number: 1, Subject: state.SubjectDeploy, SubjectNumber: 3, Status: state.DiagnosisRunning, RequestedBy: req.By}, nil
}

func (f *fakeControlPlane) CodeFixAccess(context.Context, string, string, string) (controlplane.CodeFixAccess, error) {
	return controlplane.CodeFixAccess{Why: "DokForge needs access", Link: "/settings#git"}, nil
}

func (f *fakeControlPlane) WriteFix(_ context.Context, project, env, name string, number int, by, _ string) (state.Plan, error) {
	if number != 1 {
		return state.Plan{}, controlplane.ErrNotFound
	}
	return state.Plan{ID: 9, Project: project, Environment: env, Service: name, DiagnosisNumber: number, RequestedBy: by, Status: state.PlanWriting, Code: true}, nil
}

func (f *fakeControlPlane) ListDiagnoses(context.Context, string, string, string) ([]state.Diagnosis, error) {
	return []state.Diagnosis{{Number: 1, Status: state.DiagnosisSucceeded, Result: "**Summary**: x"}}, nil
}

func (f *fakeControlPlane) GetDiagnosis(_ context.Context, project, env, name string, number int) (state.Diagnosis, error) {
	if number != 1 {
		return state.Diagnosis{}, errors.Join(controlplane.ErrNotFound, fmt.Errorf("no diagnosis #%d", number))
	}
	return state.Diagnosis{Number: 1, Status: state.DiagnosisSucceeded, Prompt: "Why?", Result: "**Summary**: x"}, nil
}

func TestDiagnosisRoutes(t *testing.T) {
	f := &fakeControlPlane{}
	if rec := serve(t, f, http.MethodGet, "/api/v1/ai", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"configured":false`) {
		t.Fatalf("no settings: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/web/diagnoses", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("diagnose without a provider: %d %s", rec.Code, rec.Body)
	}
	rec := serve(t, f, http.MethodPut, "/api/v1/ai", `{"api_key":"sk-ant-TOPSECRET"}`)
	if rec.Code != http.StatusOK || f.aiSettings.APIKey != "sk-ant-TOPSECRET" || strings.Contains(rec.Body.String(), "TOPSECRET") ||
		!strings.Contains(rec.Body.String(), `"api_key_set":true`) || !strings.Contains(rec.Body.String(), `"model":"claude-opus-5-6"`) {
		t.Fatalf("set: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodPut, "/api/v1/ai", `{"api_key":"x","extra":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}

	rec = serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/web/diagnoses?environment=staging", `{"subject":"deploy","number":3}`)
	if rec.Code != http.StatusAccepted || f.diagnosed.Subject != state.SubjectDeploy || f.diagnosed.Number != 3 ||
		!strings.Contains(rec.Body.String(), `"status":"running"`) {
		t.Fatalf("diagnose: %d %s %+v", rec.Code, rec.Body, f.diagnosed)
	}
	if rec := serve(t, f, http.MethodPost, "/api/v1/projects/shop/services/web/diagnoses", ""); rec.Code != http.StatusAccepted || f.diagnosed.Subject != "" {
		t.Fatalf("diagnose with no body: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/web/diagnoses", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"diagnoses":[`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/web/diagnoses/1", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"prompt":"Why?"`) {
		t.Fatalf("get: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/web/diagnoses/2", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("missing: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/web/diagnoses/x", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad number: %d", rec.Code)
	}

	rec = serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/web/logs?lines=50", "")
	if rec.Code != http.StatusOK || f.logLines != 50 || !strings.Contains(rec.Body.String(), `"failed_deploy":3`) {
		t.Fatalf("logs: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/web/logs?lines=-1", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad lines: %d", rec.Code)
	}
	if rec := serve(t, f, http.MethodGet, "/api/v1/projects/shop/services/offline/logs", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("offline: %d %s", rec.Code, rec.Body)
	}

	if rec := serve(t, f, http.MethodDelete, "/api/v1/ai", ""); rec.Code != http.StatusNoContent || f.aiSettings != nil {
		t.Fatalf("delete: %d", rec.Code)
	}
}
