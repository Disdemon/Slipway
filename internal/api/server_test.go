package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/cpbackup"
	"github.com/Disdemon/DokForge/internal/dbdata"
	"github.com/Disdemon/DokForge/internal/files"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/upgrade"
	"github.com/Disdemon/DokForge/internal/uptime"
	"github.com/Disdemon/DokForge/internal/version"
	"github.com/Disdemon/DokForge/internal/workload"
)

type fakeControlPlane struct {
	// stackContent is the file of every stack; noHooks knows no webhooks.
	stackContent string
	noHooks      bool
	hooking      sync.Mutex // deliveries come at the same time
	// statusDomains are the status pages' domains, in place of the usual one.
	statusDomains func(context.Context) ([]string, error)

	failovers    [][]string
	cared        []string
	gotStore     controlplane.SetSecretStore
	scanSettings state.ScanSettings
	accepted     controlplane.AcceptHoles
	system       []string // what was asked of a server's system
	home         []state.HomePanel
	inboxRead    []string
	brand        state.Brand
	logo         string
	links        []string
	envLogs      controlplane.EnvLogQuery
	logServices  []string
	dataPage     dbdata.PageRequest
	dataSQL      string
	dataWrite    bool
	dataChange   dbdata.Change
	file         string
	fileErr      error

	deletedServices int
	prov            provisioningFake
	address         addressFake
	planFilter      state.PlanFilter
	proposed        controlplane.ProposeRequest
	proposedWith    string
	planBy          string
	policies        []state.AIPolicy
	catalogues      []controlplane.CatalogueView
	refreshed       []string
	audits          []state.AuditEntry
	auditMu         sync.Mutex
	// shell opens terminal sessions; nil refuses them.
	shell func(o controlplane.ShellOptions) (controlplane.ShellSession, error)
	// cron* record what the cron routes were given.
	cronEnv       string
	cronCreated   controlplane.CronJobRequest
	cronPatched   controlplane.CronJobPatch
	cronDeleted   string
	scaledTo      int
	watched       []string
	source        state.GitSource
	sourceToken   *string
	ciWait        *bool
	ciTimeout     time.Duration
	canceledBuild int
	buildTimeout  *time.Duration
	ciMinWait     time.Duration
	traces        controlplane.TraceQuery
	logSearch     controlplane.LogSearchQuery
	logSettings   state.LogSettings
	drainAdded    controlplane.DrainRequest
	auditDays     int
	upgradedBy    string
	cpBackupOn    bool
	gotTTL        time.Duration
	gotUses       int
	removed       string
	losing        []string
	setSpec       workload.Spec

	ruledHost    string
	rules        *state.EdgeRules
	maintained   string
	sleepAfter   int
	autoscale    *state.Autoscale
	autoscaleSet bool
	maintenance  *state.MaintenanceChange

	serviceChanges []string
	preDeploySet   bool
	preDeploy      *workload.PreDeploy

	uptimeCreated state.UptimeCheck
	uptimePatched state.UptimeCheckUpdate
	probeResults  []uptime.Result
	probeAddress  string
	savedPage     state.StatusPage
	incident      controlplane.IncidentRequest

	setPinned     string
	setDomains    []state.Domain
	listedProject string
	rolledBackTo  int

	setGit         *state.GitSource
	setToken       *string
	setDatabase    *state.Database
	bkStorage      *state.BackupStorage
	aiSettings     *state.AISettings
	diagnosed      controlplane.DiagnoseRequest
	logLines       int
	logQuery       controlplane.LogQuery
	metricsOf      string
	firingOnly     bool
	alertsOf       []string
	ruleSet        string
	channelAdded   controlplane.ChannelRequest
	channelRules   []string
	smtpSet        state.SMTPSettings
	smtpTestTo     string
	bkRestored     int
	volumeBackup   *state.VolumeBackup
	drilled        int
	drill          *state.DrillSettings
	pitrSet        bool
	queryStats     *bool
	pitr           *state.PITRSettings
	pitrRestore    *controlplane.PITRRestoreRequest
	switched       string
	timelineFilter state.TimelineFilter
	builtCommit    string
	builder        *state.BuilderSettings
	builderCalled  bool
	connections    []controlplane.GitConnectionView
	logins         []controlplane.RegistryLoginView
	hookEvent      string
	hookSignature  string
	hookBody       string

	redeployed string
	setEnv     map[string]string
	events     *controlplane.Broker

	previewSettings *state.PreviewSettings
	removeReason    string
	stackCalls      []stackCall

	ghConnected bool
	ghOrigin    string
	ghOrg       string
	ghInstalled int64

	gotEnv     string
	setSecrets map[string]*string
	changeEnv  map[string]*string
	newOnly    bool
	projects   []state.Project
	schedule   *state.BackupScheduleChange
	createdEnv [2]string
	deletedEnv string
}

func (f *fakeControlPlane) CreateEnvironment(_ context.Context, project, name, from string) (controlplane.EnvironmentCopy, error) {
	if project != "shop" {
		return controlplane.EnvironmentCopy{}, controlplane.ErrNotFound
	}
	f.createdEnv = [2]string{name, from}
	return controlplane.EnvironmentCopy{Environment: state.Environment{Name: name}, Notes: []string{"db's secrets are not copied"}}, nil
}

func (f *fakeControlPlane) DeleteEnvironment(_ context.Context, project, name, reason string) (state.Environment, error) {
	if project != "shop" || name == "production" {
		return state.Environment{}, controlplane.ErrInvalidArgument
	}
	f.deletedEnv, f.removeReason = name, reason
	return state.Environment{Name: name}, nil
}

func (f *fakeControlPlane) ListDeploys(_ context.Context, project, env, name string) ([]state.Deploy, error) {
	if project != "default" || name != "web" {
		return nil, controlplane.ErrNotFound
	}
	return []state.Deploy{{DeploySummary: state.DeploySummary{Number: 2, Status: state.DeployFailed, Message: "health check did not pass"},
		Spec: workload.Spec{Name: "web", Image: "nginx:1.27"}}}, nil
}

func (f *fakeControlPlane) Rollback(_ context.Context, project, env, name string, to int) (controlplane.ServiceView, error) {
	if project != "default" || name != "web" {
		return controlplane.ServiceView{}, controlplane.ErrNotFound
	}
	if to == 2 {
		return controlplane.ServiceView{}, fmt.Errorf("%w: deploy #2 is failed", controlplane.ErrInvalidArgument)
	}
	f.rolledBackTo = to
	return controlplane.ServiceView{Service: state.Service{Project: project, Name: name,
		Deploy: state.DeploySummary{Number: 3, Status: state.DeployPending, RollbackOf: 1}}}, nil
}

func (f *fakeControlPlane) CreateProject(_ context.Context, name string) (state.Project, error) {
	if name == "default" {
		return state.Project{}, fmt.Errorf("%w: project default already exists", controlplane.ErrConflict)
	}
	if !state.ValidProjectName(name) {
		return state.Project{}, controlplane.ErrInvalidArgument
	}
	return state.Project{ID: "prj_1", Name: name}, nil
}

func (f *fakeControlPlane) ListProjects(context.Context) ([]state.Project, error) {
	if f.projects != nil {
		return f.projects, nil
	}
	return []state.Project{{ID: "prj_default", Name: "default"}}, nil
}

func (f *fakeControlPlane) DeleteProject(_ context.Context, name string, services int) error {
	if name != "shop" {
		return controlplane.ErrNotFound
	}
	f.deletedServices = services
	return nil
}

func (f *fakeControlPlane) PutService(_ context.Context, project, env string, spec workload.Spec, opts state.ServiceOptions) (controlplane.ServiceView, error) {
	pinned := opts.PinnedNode
	f.newOnly = opts.New
	f.setDomains = opts.Domains
	if project != "default" {
		return controlplane.ServiceView{}, controlplane.ErrNotFound
	}
	f.setGit, f.setToken = opts.Git, opts.GitToken
	f.setDatabase = opts.Database
	if err := spec.Validate(); err != nil && opts.Git == nil {
		return controlplane.ServiceView{}, controlplane.ErrInvalidArgument
	}
	f.setSpec, f.setPinned = spec, pinned
	return controlplane.ServiceView{Service: state.Service{Project: project, Name: spec.Name, Spec: spec, NodeID: "node-1"}}, nil
}

func (f *fakeControlPlane) DeleteService(_ context.Context, project, env, name string) error {
	if project != "default" || name != "web" {
		return controlplane.ErrNotFound
	}
	return nil
}

func (f *fakeControlPlane) ListServices(_ context.Context, project, env string) ([]controlplane.ServiceView, error) {
	f.listedProject, f.gotEnv = project, env
	return []controlplane.ServiceView{{
		Service: state.Service{Project: "default", Name: "web", Spec: workload.Spec{Name: "web", Image: "nginx"}, NodeID: "node-1"},
		Status:  &controlplane.WorkloadStatus{State: "running", Current: true},
	}}, nil
}

func (f *fakeControlPlane) CreateJoinToken(_ context.Context, ttl time.Duration, uses int) (controlplane.IssuedToken, error) {
	f.gotTTL, f.gotUses = ttl, uses
	if uses > controlplane.MaxTokenUses {
		return controlplane.IssuedToken{}, controlplane.ErrInvalidArgument
	}
	return controlplane.IssuedToken{Token: "sj1.x", Uses: uses, JoinCommand: "dok-agent join"}, nil
}

func (f *fakeControlPlane) ListNodes(context.Context) ([]controlplane.NodeStatus, error) {
	return []controlplane.NodeStatus{{Node: state.Node{ID: "node-1", Hostname: "web-1"}, Connected: true}}, nil
}

func (f *fakeControlPlane) RemoveNode(_ context.Context, id string, losing []string) error {
	if id != "node-1" {
		return controlplane.ErrNotFound
	}
	if id == "node-1" {
		f.losing = losing
	}
	f.removed = id
	return nil
}

func serve(t *testing.T, cp ControlPlane, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, r)
	req.Header.Set("Authorization", "Bearer "+testToken)
	NewHandler(cp, Options{Auth: newFakeAuth(), Log: slog.New(slog.DiscardHandler)}).ServeHTTP(rec, req)
	return rec
}

func TestHealth(t *testing.T) {
	rec := serve(t, &fakeControlPlane{}, http.MethodGet, "/healthz", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "ok\n" {
		t.Fatalf("got %d %q, want 200 ok", rec.Code, rec.Body.String())
	}
}

func TestVersion(t *testing.T) {
	rec := serve(t, &fakeControlPlane{}, http.MethodGet, "/api/v1/version", "")
	var got version.Info
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got != version.Get() {
		t.Fatalf("version = %+v, want %+v", got, version.Get())
	}
}

func TestUnknownMethodRejected(t *testing.T) {
	rec := serve(t, &fakeControlPlane{}, http.MethodPost, "/healthz", "")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestCreateJoinToken(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodPost, "/api/v1/join-tokens", `{"ttl":"30m","uses":3}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201: %s", rec.Code, rec.Body)
	}
	if cp.gotTTL != 30*time.Minute || cp.gotUses != 3 {
		t.Fatalf("control plane got ttl=%s uses=%d", cp.gotTTL, cp.gotUses)
	}
}

func TestCreateJoinTokenDefaultsWithEmptyBody(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodPost, "/api/v1/join-tokens", "")
	if rec.Code != http.StatusCreated || cp.gotTTL != 0 || cp.gotUses != 0 {
		t.Fatalf("status = %d, ttl=%s uses=%d; want 201 with zero values", rec.Code, cp.gotTTL, cp.gotUses)
	}
}

func TestCreateJoinTokenBadInput(t *testing.T) {
	for name, body := range map[string]string{
		"not json":     `ttl=1h`,
		"bad duration": `{"ttl":"soon"}`,
		"rejected":     `{"uses":1000}`,
	} {
		t.Run(name, func(t *testing.T) {
			if rec := serve(t, &fakeControlPlane{}, http.MethodPost, "/api/v1/join-tokens", body); rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
		})
	}
}

func TestListNodes(t *testing.T) {
	rec := serve(t, &fakeControlPlane{}, http.MethodGet, "/api/v1/nodes", "")
	var got struct {
		Nodes []controlplane.NodeStatus `json:"nodes"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Nodes) != 1 || got.Nodes[0].ID != "node-1" || !got.Nodes[0].Connected {
		t.Fatalf("nodes = %+v", got.Nodes)
	}
}

func TestRemoveNode(t *testing.T) {
	cp := &fakeControlPlane{}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/nodes/node-1", ""); rec.Code != http.StatusNoContent || cp.removed != "node-1" {
		t.Fatalf("status = %d removed = %q", rec.Code, cp.removed)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/nodes/nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown node: status = %d, want 404", rec.Code)
	}
}

func TestProjects(t *testing.T) {
	cp := &fakeControlPlane{}
	if rec := serve(t, cp, http.MethodPost, "/api/v1/projects", `{"name":"shop"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	for body, want := range map[string]int{
		`{"name":"default"}`:          http.StatusConflict,
		`{"name":"Bad Name"}`:         http.StatusBadRequest,
		`{"name":"x","owner":"root"}`: http.StatusBadRequest,
	} {
		if rec := serve(t, cp, http.MethodPost, "/api/v1/projects", body); rec.Code != want {
			t.Errorf("create %s: %d, want %d", body, rec.Code, want)
		}
	}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/projects", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"default"`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/projects/shop", `{"services":3}`); rec.Code != http.StatusNoContent || cp.deletedServices != 3 {
		t.Errorf("delete with services = %d, %d services", rec.Code, cp.deletedServices)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/projects/shop", `{"services":-1}`); rec.Code != http.StatusBadRequest {
		t.Errorf("delete with -1 services = %d", rec.Code)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/projects/shop", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rec := serve(t, cp, http.MethodDelete, "/api/v1/projects/nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing: %d", rec.Code)
	}
}

func TestPutService(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodPut, "/api/v1/projects/default/services/web",
		`{"image":"nginx:1.27","ports":[{"host_port":8080,"container_port":80}],"pinned_node":"node-1","domains":[{"host":"web.example.com","port":8080}]}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"node_id":"node-1"`) {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if len(cp.setDomains) != 1 || cp.setDomains[0] != (state.Domain{Host: "web.example.com", Port: 8080}) {
		t.Fatalf("domains = %+v", cp.setDomains)
	}
	if cp.setSpec.Name != "web" || cp.setSpec.Image != "nginx:1.27" || cp.setSpec.Ports[0].HostPort != 8080 || cp.setPinned != "node-1" {
		t.Fatalf("spec = %+v, pinned %q", cp.setSpec, cp.setPinned)
	}
}

func TestPutServiceRejects(t *testing.T) {
	for name, c := range map[string]struct {
		path, body string
		want       int
	}{
		"unknown field":   {"/api/v1/projects/default/services/web", `{"image":"nginx","privileged":true}`, http.StatusBadRequest},
		"name mismatch":   {"/api/v1/projects/default/services/web", `{"name":"api","image":"nginx"}`, http.StatusBadRequest},
		"invalid spec":    {"/api/v1/projects/default/services/web", `{"image":""}`, http.StatusBadRequest},
		"unknown project": {"/api/v1/projects/nope/services/web", `{"image":"nginx"}`, http.StatusNotFound},
		"not json at all": {"/api/v1/projects/default/services/web", `image=nginx`, http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			if rec := serve(t, &fakeControlPlane{}, http.MethodPut, c.path, c.body); rec.Code != c.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, c.want, rec.Body)
			}
		})
	}
}

func TestDeleteAndListServices(t *testing.T) {
	if rec := serve(t, &fakeControlPlane{}, http.MethodDelete, "/api/v1/projects/default/services/web", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rec := serve(t, &fakeControlPlane{}, http.MethodDelete, "/api/v1/projects/default/services/nope", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing: %d", rec.Code)
	}
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodGet, "/api/v1/projects/shop/services", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"running"`) || cp.listedProject != "shop" {
		t.Fatalf("list: %d %s (project %q)", rec.Code, rec.Body, cp.listedProject)
	}
	cp = &fakeControlPlane{}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/services", ""); rec.Code != http.StatusOK || cp.listedProject != "" {
		t.Fatalf("list all: %d (project %q)", rec.Code, cp.listedProject)
	}
}

func TestDeploysAndRollback(t *testing.T) {
	cp := &fakeControlPlane{}
	rec := serve(t, cp, http.MethodGet, "/api/v1/projects/default/services/web/deploys", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"failed"`) || !strings.Contains(rec.Body.String(), `"image":"nginx:1.27"`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodGet, "/api/v1/projects/default/services/nope/deploys", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("missing service: %d", rec.Code)
	}

	// No body means the previous deploy that succeeded.
	rec = serve(t, cp, http.MethodPost, "/api/v1/projects/default/services/web/rollback", "")
	if rec.Code != http.StatusOK || cp.rolledBackTo != 0 || !strings.Contains(rec.Body.String(), `"rollback_of":1`) {
		t.Fatalf("rollback: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(t, cp, http.MethodPost, "/api/v1/projects/default/services/web/rollback", `{"to":1}`); rec.Code != http.StatusOK || cp.rolledBackTo != 1 {
		t.Fatalf("rollback to 1: %d", rec.Code)
	}
	for body, want := range map[string]int{`{"to":2}`: http.StatusBadRequest, `{"to":-1}`: http.StatusBadRequest, `{"too":1}`: http.StatusBadRequest} {
		if rec := serve(t, cp, http.MethodPost, "/api/v1/projects/default/services/web/rollback", body); rec.Code != want {
			t.Errorf("rollback %s: %d, want %d", body, rec.Code, want)
		}
	}
}

func TestPutServiceTakesAHealthCheck(t *testing.T) {
	cp := &fakeControlPlane{}
	body := `{"image":"nginx","health":{"path":"/healthz","port":8080,"timeout_seconds":30}}`
	if rec := serve(t, cp, http.MethodPut, "/api/v1/projects/default/services/web", body); rec.Code != http.StatusOK {
		t.Fatalf("put: %d %s", rec.Code, rec.Body)
	}
	if h := cp.setSpec.Health; h == nil || h.Path != "/healthz" || h.Port != 8080 || h.TimeoutSeconds != 30 {
		t.Fatalf("health = %+v", h)
	}
}

func (f *fakeControlPlane) RecordAudit(_ context.Context, e state.AuditEntry) {
	f.auditMu.Lock()
	defer f.auditMu.Unlock()
	e.Seq = int64(len(f.audits) + 1)
	f.audits = append(f.audits, e)
}

func (f *fakeControlPlane) OpenShell(_ context.Context, project, env, name string, o controlplane.ShellOptions) (controlplane.ShellSession, error) {
	if f.shell == nil {
		return nil, fmt.Errorf("%w: the service has no running container on this server", controlplane.ErrConflict)
	}
	return f.shell(o)
}

func (f *fakeControlPlane) ListFiles(_ context.Context, _, _, _, path string) (files.Listing, error) {
	return files.Listing{Path: path, Entries: []files.Entry{{Name: "app.conf", Kind: files.KindFile}}}, f.fileErr
}

func (f *fakeControlPlane) ReadFile(_ context.Context, _, _, _, path string) (files.Content, error) {
	return files.Content{Path: path, Text: "s3cret", Version: "6 1"}, f.fileErr
}

func (f *fakeControlPlane) WriteFile(_ context.Context, _, _, _, path, version string, size int64, in io.Reader) (string, error) {
	b, err := io.ReadAll(in)
	f.file = fmt.Sprintf("%s %s %d %s", path, version, size, b)
	return "7 2", errors.Join(err, f.fileErr)
}

func (f *fakeControlPlane) FetchFile(_ context.Context, _, _, _, path string, start func(files.Download) io.Writer) error {
	if path == "/gone" {
		return f.fileErr
	}
	_, _ = io.WriteString(start(files.Download{Folder: path == "/srv", Size: 6}), "s3cret")
	return f.fileErr
}

func (f *fakeControlPlane) ChangeFiles(_ context.Context, _, _, _ string, c controlplane.FileChange) error {
	f.file = c.Action + " " + c.Path + " " + c.To
	return f.fileErr
}

func (f *fakeControlPlane) DatabaseHealth(context.Context, string, string, string) (dbdata.Health, error) {
	return dbdata.Health{Version: "17.2", Queries: dbdata.QueryStats{On: true}}, nil
}

func (f *fakeControlPlane) SetQueryStats(_ context.Context, _, _, _ string, on bool) (controlplane.ServiceView, error) {
	f.queryStats = &on
	return controlplane.ServiceView{}, nil
}

func (f *fakeControlPlane) DataTables(context.Context, string, string, string) ([]dbdata.Table, error) {
	return []dbdata.Table{{Schema: "public", Name: "pets", Kind: "table"}}, nil
}

func (f *fakeControlPlane) DataRows(_ context.Context, _, _, _ string, r dbdata.PageRequest) (dbdata.Page, error) {
	f.dataPage = r
	return dbdata.Page{Columns: []dbdata.Column{{Name: "id"}}, Rows: [][]*string{{nil}}}, nil
}

func (f *fakeControlPlane) DataQuery(_ context.Context, _, _, _, sql string, write bool) ([]dbdata.Result, error) {
	f.dataSQL, f.dataWrite = sql, write
	return []dbdata.Result{{Statement: sql}}, nil
}

func (f *fakeControlPlane) ChangeData(_ context.Context, _, _, _ string, c dbdata.Change) error {
	f.dataChange = c
	return nil
}

func (f *fakeControlPlane) Audit(_ context.Context, af state.AuditFilter) ([]state.AuditEntry, error) {
	var out []state.AuditEntry
	for i := len(f.audits) - 1; i >= 0; i-- {
		e := f.audits[i]
		if (af.Before == 0 || e.Seq < af.Before) && (af.Project == "" || e.Project == af.Project) {
			out = append(out, e)
		}
		if af.Limit > 0 && len(out) == af.Limit {
			break
		}
	}
	return out, nil
}

func (f *fakeControlPlane) VerifyAudit(context.Context) (state.AuditCheck, error) {
	return state.AuditCheck{OK: true, Checked: int64(len(f.audits)), From: 1, Head: int64(len(f.audits))}, nil
}

func (f *fakeControlPlane) AuditRetention(context.Context) (int, error) { return f.auditDays, nil }

func (f *fakeControlPlane) Upgrade(context.Context) (controlplane.UpgradeInfo, error) {
	return controlplane.UpgradeInfo{Version: "v1.0.0", Servers: []controlplane.ServerVersion{}}, nil
}

func (f *fakeControlPlane) StartUpgrade(_ context.Context, version, by string) (*upgrade.Status, error) {
	if version == "v0.9.0" {
		return nil, fmt.Errorf("%w: older", controlplane.ErrInvalidArgument)
	}
	f.upgradedBy = by
	return &upgrade.Status{ID: "u1", From: "v1.0.0", To: version, StartedBy: by, State: upgrade.StateDownloading}, nil
}

func (f *fakeControlPlane) ControlPlaneBackup(context.Context) (controlplane.ControlPlaneBackupView, error) {
	return controlplane.ControlPlaneBackupView{Available: true, StorageConfigured: true, Enabled: f.cpBackupOn, Backups: []cpbackup.Backup{}}, nil
}

func (f *fakeControlPlane) EnableControlPlaneBackup(_ context.Context, by string) (string, error) {
	f.cpBackupOn, f.upgradedBy = true, by
	return "DFRK1-TEST", nil
}

func (f *fakeControlPlane) DisableControlPlaneBackup(context.Context) error {
	f.cpBackupOn = false
	return nil
}

func (f *fakeControlPlane) StartControlPlaneBackup(context.Context) error {
	if !f.cpBackupOn {
		return fmt.Errorf("%w: turn control-plane backups on first", controlplane.ErrInvalidArgument)
	}
	return nil
}

func (f *fakeControlPlane) UpgradeServers(_ context.Context, by string) (*upgrade.Status, error) {
	f.upgradedBy = by
	return &upgrade.Status{ID: "u2", To: "v1.0.0", StartedBy: by, State: upgrade.StateServers}, nil
}

func (f *fakeControlPlane) SetAuditRetention(_ context.Context, days int) error {
	if !state.ValidAuditRetention(days) {
		return fmt.Errorf("%w: bad retention", controlplane.ErrInvalidArgument)
	}
	f.auditDays = days
	return nil
}
