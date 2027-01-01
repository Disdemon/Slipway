// Package api serves the dokd HTTP API: the REST endpoints, the
// server-sent events stream the dashboard and CLI follow, and the dashboard
// itself. Every /api/v1 route but a few needs a signed-in user: a session
// cookie from the dashboard or an API token (ADR-008).
package api

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/ai"
	"github.com/Disdemon/DokForge/internal/backup"
	"github.com/Disdemon/DokForge/internal/cloud"
	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/dbdata"
	"github.com/Disdemon/DokForge/internal/discover"
	"github.com/Disdemon/DokForge/internal/eject"
	"github.com/Disdemon/DokForge/internal/files"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/upgrade"
	"github.com/Disdemon/DokForge/internal/uptime"
	"github.com/Disdemon/DokForge/internal/version"
	"github.com/Disdemon/DokForge/internal/workload"
	"github.com/Disdemon/DokForge/templates"
)

// ControlPlane is what the API needs from the control plane.
type ControlPlane interface {
	RecordAudit(ctx context.Context, e state.AuditEntry)
	Audit(ctx context.Context, f state.AuditFilter) ([]state.AuditEntry, error)
	VerifyAudit(ctx context.Context) (state.AuditCheck, error)
	AuditRetention(ctx context.Context) (int, error)
	SetAuditRetention(ctx context.Context, days int) error
	CreateJoinToken(ctx context.Context, ttl time.Duration, uses int) (controlplane.IssuedToken, error)
	ListNodes(ctx context.Context) ([]controlplane.NodeStatus, error)
	RemoveNode(ctx context.Context, id string, losing []string) error
	NodeRemoval(ctx context.Context, id string) (controlplane.NodeRemoval, error)
	LeftDatabases(ctx context.Context, project, env string) ([]state.LeftDatabase, error)
	UseLeftDatabase(ctx context.Context, project, env, id, name, node string) (controlplane.ServiceView, error)
	CreateProject(ctx context.Context, name string) (state.Project, error)
	ListProjects(ctx context.Context) ([]state.Project, error)
	DeleteProject(ctx context.Context, name string, services int) error
	CreateEnvironment(ctx context.Context, project, name, from string) (controlplane.EnvironmentCopy, error)
	DeleteEnvironment(ctx context.Context, project, name, reason string) (state.Environment, error)
	// The service methods take a project, an environment ("" is
	// production) and a service name.
	PutService(ctx context.Context, project, env string, spec workload.Spec, opts state.ServiceOptions) (controlplane.ServiceView, error)
	DeleteService(ctx context.Context, project, env, name string) error
	ListServices(ctx context.Context, project, env string) ([]controlplane.ServiceView, error)
	ListDeploys(ctx context.Context, project, env, name string) ([]state.Deploy, error)
	Rollback(ctx context.Context, project, env, name string, to int) (controlplane.ServiceView, error)
	Build(ctx context.Context, project, env, name, commit string) (state.Build, error)
	ListBuilds(ctx context.Context, project, env, name string) ([]state.Build, error)
	GetBuild(ctx context.Context, project, env, name string, number int) (state.Build, error)
	Webhook(ctx context.Context, project, env, name string) (controlplane.WebhookInfo, error)
	DeployNewest(ctx context.Context, project, env, name, tag string) (controlplane.ServiceView, error)
	DeployLink(ctx context.Context, project, env, name string) (controlplane.DeployLinkInfo, error)
	NewDeployLink(ctx context.Context, project, env, name string) (controlplane.DeployLinkInfo, error)
	DeleteDeployLink(ctx context.Context, project, env, name string) error
	// UseDeployLink deploys the service a deploy link belongs to.
	UseDeployLink(ctx context.Context, id, secret, tag, address string) controlplane.DeployLinkResult
	SetBuilder(ctx context.Context, nodeID string, settings *state.BuilderSettings) (controlplane.NodeStatus, error)
	PruneNode(ctx context.Context, nodeID string) (controlplane.Cleanup, error)
	NodeSystemOf(ctx context.Context, nodeID string) (controlplane.NodeSystemDetails, error)
	CheckNodeUpdates(ctx context.Context, nodeID string) (controlplane.NodeSystemDetails, error)
	InstallNodeUpdates(ctx context.Context, nodeID string, securityOnly, docker bool) (controlplane.NodeSystemDetails, error)
	RestartNode(ctx context.Context, nodeID string) error
	Upgrade(ctx context.Context) (controlplane.UpgradeInfo, error)
	StartUpgrade(ctx context.Context, version, by string) (*upgrade.Status, error)
	UpgradeServers(ctx context.Context, by string) (*upgrade.Status, error)
	ControlPlaneBackup(ctx context.Context) (controlplane.ControlPlaneBackupView, error)
	EnableControlPlaneBackup(ctx context.Context, by string) (string, error)
	DisableControlPlaneBackup(ctx context.Context) error
	StartControlPlaneBackup(ctx context.Context) error
	// GitHook handles a delivery to a service's webhook, from any git host.
	// KnowsHook reports whether there is a webhook of a kind (HookService,
	// HookConnection or HookApp).
	KnowsHook(ctx context.Context, kind, id string) bool
	GitHook(ctx context.Context, webhookID string, h http.Header, body []byte) controlplane.HookResult
	// GitConnectionHook handles a delivery to a webhook DokForge added
	// through a git connection.
	GitConnectionHook(ctx context.Context, id string, h http.Header, body []byte) controlplane.HookResult
	RegistryLogins(ctx context.Context) (controlplane.RegistryLoginsView, error)
	SaveRegistryLogin(ctx context.Context, req controlplane.RegistryLoginRequest) (controlplane.RegistryLoginView, error)
	DeleteRegistryLogin(ctx context.Context, id string) (string, error)
	GitConnections(ctx context.Context) ([]controlplane.GitConnectionView, error)
	AddGitConnection(ctx context.Context, req controlplane.GitConnectionRequest) (controlplane.GitConnectionView, error)
	DeleteGitConnection(ctx context.Context, id string) error
	GitConnectionRepositories(ctx context.Context, id string) ([]controlplane.GitHubRepository, error)
	GitHub(ctx context.Context) (controlplane.GitHubInfo, error)
	GitHubManifest(ctx context.Context, origin, org string, writes bool) (controlplane.GitHubManifestForm, error)
	GitHubConnect(ctx context.Context, code, state string) (controlplane.GitHubInfo, error)
	GitHubInstalled(ctx context.Context, id int64) (controlplane.GitHubInfo, error)
	GitHubDisconnect(ctx context.Context) error
	GitHubRepositories(ctx context.Context) ([]controlplane.GitHubRepository, error)
	FindRepositories(ctx context.Context, q string) (controlplane.Found[discover.Repository], error)
	FindImages(ctx context.Context, q string) (controlplane.Found[discover.Image], error)
	LookAtRepository(ctx context.Context, src state.GitSource) (controlplane.RepositoryLook, error)
	LookAtImage(ctx context.Context, image string) (controlplane.ImageLook, error)
	ImageTags(ctx context.Context, image string) (controlplane.Found[string], error)
	AISettings(ctx context.Context) (controlplane.AISettingsView, error)
	SetAISettings(ctx context.Context, a state.AISettings) (controlplane.AISettingsView, error)
	DeleteAISettings(ctx context.Context) error
	ServiceLogs(ctx context.Context, project, env, name string, q controlplane.LogQuery) (controlplane.WorkloadLogs, error)
	SearchLogs(ctx context.Context, project, env, name string, q controlplane.LogSearchQuery) (controlplane.LogSearch, error)
	LogCounts(ctx context.Context, project, env, name string, q controlplane.LogSearchQuery) (controlplane.LogCounts, error)
	Traces(ctx context.Context, project, env string, q controlplane.TraceQuery) (controlplane.TraceList, error)
	Trace(ctx context.Context, project, env, id string, at time.Time) (controlplane.Trace, error)
	EnvironmentLogCounts(ctx context.Context, project, env string, services []string, q controlplane.LogSearchQuery) (controlplane.LogCounts, error)
	LogSettings(ctx context.Context) (controlplane.LogSettingsView, error)
	SetLogSettings(ctx context.Context, l state.LogSettings) (controlplane.LogSettingsView, error)
	LogDrains(ctx context.Context) ([]controlplane.DrainView, error)
	AddLogDrain(ctx context.Context, req controlplane.DrainRequest) (controlplane.DrainView, error)
	DeleteLogDrain(ctx context.Context, id string) error
	TestLogDrain(ctx context.Context, id string) ([]controlplane.DrainTest, error)
	OpenShell(ctx context.Context, project, env, name string, o controlplane.ShellOptions) (controlplane.ShellSession, error)
	DataTables(ctx context.Context, project, env, name string) ([]dbdata.Table, error)
	DatabaseHealth(ctx context.Context, project, env, name string) (dbdata.Health, error)
	SetQueryStats(ctx context.Context, project, env, name string, on bool) (controlplane.ServiceView, error)
	DataRows(ctx context.Context, project, env, name string, r dbdata.PageRequest) (dbdata.Page, error)
	DataQuery(ctx context.Context, project, env, name, sql string, write bool) ([]dbdata.Result, error)
	ChangeData(ctx context.Context, project, env, name string, c dbdata.Change) error
	ListFiles(ctx context.Context, project, env, name, path string) (files.Listing, error)
	ReadFile(ctx context.Context, project, env, name, path string) (files.Content, error)
	WriteFile(ctx context.Context, project, env, name, path, version string, size int64, in io.Reader) (string, error)
	FetchFile(ctx context.Context, project, env, name, path string, start func(files.Download) io.Writer) error
	ChangeFiles(ctx context.Context, project, env, name string, c controlplane.FileChange) error
	Diagnose(ctx context.Context, project, env, name string, req controlplane.DiagnoseRequest) (state.Diagnosis, error)
	ListDiagnoses(ctx context.Context, project, env, name string) ([]state.Diagnosis, error)
	CodeFixAccess(ctx context.Context, project, env, name string) (controlplane.CodeFixAccess, error)
	WriteFix(ctx context.Context, project, env, name string, number int, by, token string) (state.Plan, error)
	GetDiagnosis(ctx context.Context, project, env, name string, number int) (state.Diagnosis, error)
	ServiceMetrics(ctx context.Context, project, env, name, rng string) (controlplane.Metrics, error)
	EnvironmentMetrics(ctx context.Context, project, env, rng string) (controlplane.EnvMetrics, error)
	ServiceTraffic(ctx context.Context, project, env, name, rng string) (controlplane.Traffic, error)
	ServiceTrafficPages(ctx context.Context, project, env, name, rng string) (controlplane.TrafficPages, error)
	EnvironmentTraffic(ctx context.Context, project, env, rng string) (controlplane.EnvTraffic, error)
	EnvironmentLinks(ctx context.Context, project, env, rng string) (controlplane.EnvLinks, error)
	EnvironmentLogs(ctx context.Context, project, env string, q controlplane.EnvLogQuery) (controlplane.EnvLogs, error)
	SearchEnvironmentLogs(ctx context.Context, project, env string, services []string, q controlplane.LogSearchQuery) (controlplane.LogSearch, error)
	ServiceUsage(ctx context.Context, project, env, name string) (controlplane.ServiceUsage, error)
	NodeMetrics(ctx context.Context, nodeID, rng string) (controlplane.Metrics, error)
	ListAlerts(ctx context.Context, firingOnly bool, projects []string) ([]state.Alert, error)
	Inbox(ctx context.Context, u state.User) (controlplane.Inbox, error)
	Overview(ctx context.Context, u state.User) (controlplane.Overview, error)
	DeployRecords(ctx context.Context, u state.User, project string, f state.RecordFilter) ([]state.DeployRecord, error)
	BackupRecords(ctx context.Context, u state.User, project string, f state.RecordFilter) ([]state.BackupRecord, error)
	NewestBackups(ctx context.Context, u state.User) ([]state.BackupRecord, error)
	RequestsNow(ctx context.Context, u state.User) ([]controlplane.RequestsNow, error)
	HomePanels(ctx context.Context) ([]state.HomePanel, error)
	SetHomePanels(ctx context.Context, panels []state.HomePanel) error
	Brand(ctx context.Context) (state.Brand, error)
	SetBrand(ctx context.Context, b state.Brand) (state.Brand, error)
	BrandLogo(ctx context.Context) (state.BrandLogo, error)
	SetBrandLogo(ctx context.Context, data []byte) (state.Brand, error)
	Prefs(ctx context.Context, userID string) (state.Prefs, error)
	ChangePrefs(ctx context.Context, userID string, change state.Prefs) (state.Prefs, error)
	MarkInboxRead(ctx context.Context, userID string, items []string, to time.Time) error
	PushPublicKey(ctx context.Context) (string, error)
	ListDevices(ctx context.Context, userID string) ([]state.Device, error)
	AddDevice(ctx context.Context, userID string, req controlplane.DeviceRequest) (state.Device, error)
	SetDeviceWants(ctx context.Context, userID, id string, wants []string) error
	DeleteDevice(ctx context.Context, userID, id string) error
	TestDevice(ctx context.Context, userID, id string) error
	ListAlertRules(ctx context.Context) ([]controlplane.AlertRule, error)
	SetAlertRule(ctx context.Context, id string, patch controlplane.AlertRulePatch) (controlplane.AlertRule, error)
	ResetAlertRule(ctx context.Context, id string) (controlplane.AlertRule, error)
	ProjectAlertRules(ctx context.Context, project string) ([]controlplane.AlertRule, error)
	SetProjectAlertRule(ctx context.Context, project, id string, patch controlplane.AlertRulePatch) (controlplane.AlertRule, error)
	ResetProjectAlertRule(ctx context.Context, project, id string) (controlplane.AlertRule, error)
	ListAlertChannels(ctx context.Context) ([]controlplane.ChannelView, error)
	AddAlertChannel(ctx context.Context, req controlplane.ChannelRequest) (controlplane.ChannelView, error)
	DeleteAlertChannel(ctx context.Context, id string) error
	TestAlertChannel(ctx context.Context, id string) error
	SetAlertChannelRules(ctx context.Context, id string, rules []string) (controlplane.ChannelView, error)
	SMTP(ctx context.Context) (controlplane.SMTPView, error)
	DetachNode(ctx context.Context, id string, losing []string) error
	SetDomainCloudflare(ctx context.Context, project, host string, ch state.CloudflareChange) error
	ClearCache(ctx context.Context, project, host string) error
	ProjectDNS(ctx context.Context, project string) (controlplane.DNSStatus, error)
	EnableTunnel(ctx context.Context, nodeID, account string) (controlplane.NodeStatus, error)
	DisableTunnel(ctx context.Context, nodeID string) error
	CloudTokens(ctx context.Context) ([]state.CloudToken, error)
	SaveCloudToken(ctx context.Context, provider, token string) error
	DeleteCloudToken(ctx context.Context, provider string) error
	CloudOptions(ctx context.Context, provider string) (cloud.Options, error)
	CloudServers(ctx context.Context) ([]state.CloudServer, error)
	CopyFrom(ctx context.Context, project, env, name string, src backup.Source) (controlplane.DataCopy, error)
	CopyOld(ctx context.Context, project, env, name string) (controlplane.DataCopy, error)
	OldGroups(ctx context.Context, nodeID string) ([]controlplane.OldGroup, error)
	MoveOld(ctx context.Context, nodeID, project, env, service string, jobs bool) (controlplane.OldGroup, error)
	BackOld(ctx context.Context, nodeID, project, env, service string) (controlplane.OldGroup, error)
	SwitchDomain(ctx context.Context, nodeID, host string, here bool) (controlplane.NodeStatus, error)
	TakePorts(ctx context.Context, nodeID string, take bool) (controlplane.NodeStatus, error)
	OldPlatform(ctx context.Context, nodeID string) (controlplane.OldPlatform, error)
	ChangeOldPlatform(ctx context.Context, nodeID, do string, volumes []string, folder bool) (controlplane.OldPlatform, error)
	CopyOf(ctx context.Context, project, env, name string) (controlplane.DataCopy, error)
	ReadMoveIn(ctx context.Context, req controlplane.MoveInRequest) (controlplane.MoveInSurvey, error)
	MakeMoveIn(ctx context.Context, id string, req controlplane.MoveInMake) ([]controlplane.MoveInResult, error)
	CreateCloudServer(ctx context.Context, req controlplane.CreateCloudServerRequest) (state.CloudServer, error)
	RemoveCloudServer(ctx context.Context, id string) error
	DNSStatus(ctx context.Context) (controlplane.DNSStatus, error)
	// PublicURL is the dashboard's main address, OwnURL its address at a host,
	// and OwnURLs are all of them; "" and none when it is not known.
	PublicURL() string
	OwnURL(host string) string
	OwnURLs() []string
	Addresses(ctx context.Context) (controlplane.PanelAddresses, error)
	AddAddress(ctx context.Context, domain string) (controlplane.PanelAddresses, error)
	RemoveAddress(ctx context.Context, domain string) (controlplane.PanelAddresses, error)
	UseAddress(ctx context.Context, domain string) (controlplane.PanelAddresses, error)
	AddressCheckArrived(word string) bool
	SaveDNSToken(ctx context.Context, token string) (controlplane.DNSStatus, error)
	DeleteDNSToken(ctx context.Context) error
	// CheckDNS looks at Cloudflare again at once.
	CheckDNS(ctx context.Context) (controlplane.DNSStatus, error)
	Wildcards(ctx context.Context) ([]state.WildcardCert, error)
	AddWildcard(ctx context.Context, name string) (state.WildcardCert, error)
	RemoveWildcard(ctx context.Context, name string) error
	RenewWildcard(ctx context.Context, name string) error
	SetSMTP(ctx context.Context, m state.SMTPSettings) (controlplane.SMTPView, error)
	DeleteSMTP(ctx context.Context) error
	TestSMTP(ctx context.Context, to string) error
	BackupStorage(ctx context.Context) (controlplane.BackupStorageView, error)
	SetBackupStorage(ctx context.Context, b state.BackupStorage) (controlplane.BackupStorageView, error)
	DeleteBackupStorage(ctx context.Context) error
	ListCronJobs(ctx context.Context, project, env, service string) ([]controlplane.CronJobView, error)
	CreateCronJob(ctx context.Context, project, env, service string, req controlplane.CronJobRequest) (controlplane.CronJobView, error)
	UpdateCronJob(ctx context.Context, project, env, service, name string, p controlplane.CronJobPatch) (controlplane.CronJobView, error)
	DeleteCronJob(ctx context.Context, project, env, service, name string) error
	RunCronJob(ctx context.Context, project, env, service, name string) (state.CronRun, error)
	ScaleService(ctx context.Context, project, env, name string, replicas int) (controlplane.ServiceView, error)
	SetAutoscale(ctx context.Context, project, env, name string, a *state.Autoscale) (controlplane.ServiceView, error)
	MoveService(ctx context.Context, project, env, name, to string, useCopy bool) (controlplane.ServiceView, error)
	SetFailover(ctx context.Context, project, env, name, second, third string) (controlplane.ServiceView, error)
	RemoveFailover(ctx context.Context, project, env, name string) (controlplane.ServiceView, error)
	SwitchFailover(ctx context.Context, project, env, name string) (controlplane.ServiceView, error)
	PasswordUse(ctx context.Context, project, env, name string) (controlplane.PasswordUse, error)
	ChangePassword(ctx context.Context, project, env, name string) (controlplane.ServiceView, error)
	DatabaseLogins(ctx context.Context, project, env, name string) (controlplane.Logins, error)
	AddLogin(ctx context.Context, project, env, name, who string) (controlplane.NewLogin, error)
	RemoveLogin(ctx context.Context, project, env, name, login string) error
	UpgradeChoice(ctx context.Context, project, env, name string) (controlplane.UpgradeChoice, error)
	UpgradeDatabase(ctx context.Context, project, env, name, to string, practice bool) (controlplane.ServiceView, error)
	CancelDatabaseUpgrade(ctx context.Context, project, env, name string) (controlplane.ServiceView, error)
	ReturnDatabaseUpgrade(ctx context.Context, project, env, name string) (controlplane.ServiceView, error)
	CleanDatabaseUpgrade(ctx context.Context, project, env, name string) (controlplane.ServiceView, error)
	Pool(ctx context.Context, project, env, name string) (controlplane.PoolStatus, error)
	SetPool(ctx context.Context, project, env, name string, apps []string) (controlplane.PoolResult, error)
	RemovePool(ctx context.Context, project, env, name string) (controlplane.PoolResult, error)
	ReplaceFailover(ctx context.Context, project, env, name, lost, to string) (controlplane.ServiceView, error)
	CancelMove(ctx context.Context, project, env, name string, force bool) (controlplane.ServiceView, error)
	CleanUpMoves(ctx context.Context, project, env, name string, force bool, seen []string) (controlplane.ServiceView, error)
	MoveDNS(ctx context.Context, project, env, name string) (controlplane.MoveDNS, error)
	SetWatch(ctx context.Context, project, env, name string, watch []string) (controlplane.ServiceView, error)
	// SetSource changes what a service is built from, and builds it.
	SetSource(ctx context.Context, project, env, name string, git state.GitSource, token *string) (controlplane.ServiceView, error)
	SetCIGate(ctx context.Context, project, env, name string, wait bool, timeout, minWait time.Duration) (controlplane.ServiceView, error)
	SetBuildTimeout(ctx context.Context, project, env, name string, timeout time.Duration) (controlplane.ServiceView, error)
	CancelBuild(ctx context.Context, project, env, name string, number int) (state.Build, error)
	SetPublicAccess(ctx context.Context, project, env, name string, on bool, allow []string) (controlplane.ServiceView, error)
	ListCronRuns(ctx context.Context, project, env, service, name string) ([]state.CronRun, error)
	GetCronRun(ctx context.Context, project, env, service, name string, number int) (state.CronRun, error)
	CronPreview(schedule, timezone string) ([]time.Time, error)
	ListBackups(ctx context.Context, project, env, name string) ([]state.Backup, error)
	BackupNow(ctx context.Context, project, env, name string) (state.Backup, error)
	Restore(ctx context.Context, project, env, name string, number int) (state.Backup, error)
	BackupDownloadURL(ctx context.Context, project, env, name string, number int) (string, error)
	StreamBackup(ctx context.Context, project, env, name string, number int, start func(file string) io.Writer) error
	BackupRepositories(ctx context.Context) ([]controlplane.BackupRepositoryView, error)
	BackupRepositoryPassword(ctx context.Context, id string) (string, error)
	SetVolumeBackup(ctx context.Context, project, env, name string, v state.VolumeBackup) (controlplane.ServiceView, error)
	ChangeBackupSchedule(ctx context.Context, project, env, name string, ch state.BackupScheduleChange) (controlplane.ServiceView, error)
	DrillNow(ctx context.Context, project, env, name string, number int) (state.Backup, error)
	SetDrill(ctx context.Context, project, env, name string, d state.DrillSettings) (controlplane.ServiceView, error)
	PITR(ctx context.Context, project, env, name string) (controlplane.PITRView, error)
	SetPITR(ctx context.Context, project, env, name string, p *state.PITRSettings) (controlplane.ServiceView, error)
	RestoreToTime(ctx context.Context, project, env, name string, req controlplane.PITRRestoreRequest) (controlplane.ServiceView, error)
	SwitchDatabase(ctx context.Context, project, env, name string) ([]string, error)
	Timeline(ctx context.Context, project string, f state.TimelineFilter) ([]state.TimelineEvent, error)
	NodeTimeline(ctx context.Context, id, rangeName string) ([]state.TimelineEvent, error)
	SinceRange(rangeName string) (time.Time, error)
	GitHubAppHook(ctx context.Context, event, signature string, body []byte) controlplane.HookResult
	GetService(ctx context.Context, project, env, name string) (controlplane.ServiceView, error)
	Redeploy(ctx context.Context, project, env, name string) (controlplane.ServiceView, error)
	SetDomainRules(ctx context.Context, project, host string, rules state.EdgeRules) (state.EdgeRules, error)
	SetSleep(ctx context.Context, project, env, name string, minutes int) (controlplane.ServiceView, error)
	WakeService(ctx context.Context, project, env, name string) (controlplane.ServiceView, error)
	SetMaintenance(ctx context.Context, project, env, name string, c state.MaintenanceChange) (controlplane.ServiceView, error)
	SetServiceDomain(ctx context.Context, project, env, name string, d state.Domain) (controlplane.ServiceView, error)
	RemoveServiceDomain(ctx context.Context, project, env, name, host string) (controlplane.ServiceView, error)
	SetImage(ctx context.Context, project, env, name, image string) (controlplane.ServiceView, error)
	ChangeSettings(ctx context.Context, project, env, name string, ch state.SettingsChange) (controlplane.ServiceView, error)
	SetFile(ctx context.Context, project, env, name string, f state.FileChange) (controlplane.ServiceView, error)
	RemoveFile(ctx context.Context, project, env, name, path string) (controlplane.ServiceView, error)
	FreeDomain(ctx context.Context, project, env, name string) (controlplane.FreeDomain, error)
	SetPreDeploy(ctx context.Context, project, env, name string, p *workload.PreDeploy) (controlplane.ServiceView, error)
	GetPreDeployLog(ctx context.Context, project, env, name string, number int) (state.PreDeployLog, error)
	// GetDeployOutput returns what the container of a failed deploy wrote.
	GetDeployOutput(ctx context.Context, project, env, name string, number int) (state.DeployOutput, error)
	ScanSettings(ctx context.Context) (state.ScanSettings, error)
	SetScanSettings(ctx context.Context, set state.ScanSettings) (state.ScanSettings, error)
	ImageScans(ctx context.Context) ([]state.ServiceScan, error)
	ImageScan(ctx context.Context, project, env, name string, deploy int) (controlplane.ImageScanView, error)
	StartImageScan(ctx context.Context, project, env, name string) (controlplane.ImageScanView, error)
	AcceptHoles(ctx context.Context, project, env, name string, req controlplane.AcceptHoles) (controlplane.ImageScanView, error)
	SetEnv(ctx context.Context, project, env, name string, change state.EnvChange) (controlplane.ServiceView, error)
	Shared(ctx context.Context, project, env string) (controlplane.SharedView, error)
	SetShared(ctx context.Context, project, env string, change state.EnvChange) (controlplane.SharedView, error)
	SetSecretStore(ctx context.Context, project, env string, req controlplane.SetSecretStore) (controlplane.SharedView, error)
	SyncSecretStore(ctx context.Context, project, env string) (controlplane.SharedView, error)
	RemoveSecretStore(ctx context.Context, project, env string) (controlplane.SharedView, error)
	DuplicateService(ctx context.Context, project, env, from, name string) (controlplane.ServiceView, error)
	HeldChanges(ctx context.Context, project, env string, check bool) (state.HeldChanges, error)
	DeployHeld(ctx context.Context, project, env, revision, message string) (state.HeldChanges, error)
	DiscardHeld(ctx context.Context, project, env string, d state.Discard) (state.HeldChanges, error)
	CompareEnvironments(ctx context.Context, project, from, to string) (state.Comparison, error)
	CopyChanges(ctx context.Context, project, to string, req state.CopyRequest) (controlplane.ChangesCopied, error)
	SetReviewChanges(ctx context.Context, project, env string, on bool) error
	Subscribe() *controlplane.Subscription
	SetPreviewSettings(ctx context.Context, project string, settings state.PreviewSettings) (state.Project, error)
	DisablePreviews(ctx context.Context, project string) (state.Project, error)
	ListPreviews(ctx context.Context, project string) ([]state.Preview, error)
	CreatePreview(ctx context.Context, project string, of controlplane.PreviewOf) (controlplane.PreviewMade, error)
	Branches(ctx context.Context, project, env, name string) (controlplane.BranchList, error)
	RemovePreview(ctx context.Context, project, env, reason string) error
	PutStack(ctx context.Context, project, env, name string, req controlplane.StackRequest) (controlplane.StackView, error)
	ApplyStack(ctx context.Context, project, env, name string) (controlplane.StackView, error)
	GetStack(ctx context.Context, project, env, name string) (controlplane.StackView, error)
	ListStacks(ctx context.Context, project, env string) ([]controlplane.StackView, error)
	DeleteStack(ctx context.Context, project, env, name string) error
	// AppUpdate says what the newer version of an app's template changes, and
	// UpdateApp makes it.
	AppUpdate(ctx context.Context, project, env, name string) (controlplane.AppUpdate, error)
	UpdateApp(ctx context.Context, project, env, name, revision string, inputs map[string]string) (controlplane.StackView, error)
	UploadSource(ctx context.Context, r io.Reader) (controlplane.SourceInfo, error)
	ExportManifest(ctx context.Context, project, env string) (string, error)
	Eject(ctx context.Context, project, env string, withSecrets bool) (eject.Output, error)
	Templates(ctx context.Context) ([]templates.Template, error)
	AITools(ctx context.Context, project, env string) ([]controlplane.ToolView, error)
	ListPlans(ctx context.Context, f state.PlanFilter) ([]state.Plan, error)
	GetPlan(ctx context.Context, project string, id int64) (state.Plan, error)
	ApprovePlan(ctx context.Context, project string, id int64, by, token string) (state.Plan, error)
	ProposePlan(ctx context.Context, project string, req controlplane.ProposeRequest) (state.Plan, error)
	Ask(ctx context.Context, req controlplane.AskRequest, tools []ai.Callable, text func(string)) (controlplane.AskReply, error)
	DenyPlan(ctx context.Context, project string, id int64, by string) (state.Plan, error)
	UndoPlan(ctx context.Context, project string, id int64, by string) (state.Plan, error)
	AIPolicies(ctx context.Context) ([]state.AIPolicy, error)
	AddAIPolicy(ctx context.Context, p state.AIPolicy) (state.AIPolicy, error)
	DeleteAIPolicy(ctx context.Context, id int64) error
	Template(ctx context.Context, name, catalogue string) (templates.Template, error)
	// DraftOwnTemplate says what saving an environment as a template would
	// do, and SaveOwnTemplate does it.
	DraftOwnTemplate(ctx context.Context, project, env string) (controlplane.OwnTemplateDraft, error)
	SaveOwnTemplate(ctx context.Context, project, env string, req controlplane.OwnTemplateRequest) (templates.Template, error)
	DeleteOwnTemplate(ctx context.Context, name string) error
	TemplateCatalogues(ctx context.Context) ([]controlplane.CatalogueView, error)
	AddTemplateCatalogue(ctx context.Context, c state.TemplateCatalogue) (controlplane.CatalogueView, error)
	UpdateTemplateCatalogue(ctx context.Context, id string, u state.CatalogueUpdate) (controlplane.CatalogueView, error)
	DeleteTemplateCatalogue(ctx context.Context, id string) error
	RefreshCatalogues(ctx context.Context, only string) error
	DeployTemplate(ctx context.Context, project, env, name string, req controlplane.TemplateRequest) (controlplane.TemplateDeploy, error)
	ListUptimeChecks(ctx context.Context) ([]controlplane.UptimeCheckView, error)
	GetUptimeCheck(ctx context.Context, project string, id int64) (controlplane.UptimeCheckView, error)
	CreateUptimeCheck(ctx context.Context, project string, c state.UptimeCheck) (state.UptimeCheck, error)
	UpdateUptimeCheck(ctx context.Context, project string, id int64, u state.UptimeCheckUpdate) (state.UptimeCheck, error)
	DeleteUptimeCheck(ctx context.Context, project string, id int64) error
	ListProbes(ctx context.Context) ([]state.Probe, error)
	CreateProbe(ctx context.Context, name string) (controlplane.NewProbe, error)
	DeleteProbe(ctx context.Context, id string) error
	ProbeByToken(ctx context.Context, token string) (state.Probe, error)
	ProbeExchange(ctx context.Context, p state.Probe, address string, results []uptime.Result) ([]uptime.Check, error)
	ListStatusPages(ctx context.Context) ([]state.StatusPage, error)
	SaveStatusPage(ctx context.Context, p state.StatusPage) (state.StatusPage, error)
	DeleteStatusPage(ctx context.Context, id int64) error
	StatusDomains(ctx context.Context) ([]string, error)
	PublicStatusPage(ctx context.Context, slug, domain string) (state.StatusPage, error)
	StatusPageView(ctx context.Context, p state.StatusPage) (controlplane.StatusView, error)
	OpenIncident(ctx context.Context, pageID int64, r controlplane.IncidentRequest) (state.Incident, error)
	UpdateIncident(ctx context.Context, id int64, r controlplane.IncidentRequest) (state.Incident, error)
	ListIncidents(ctx context.Context) ([]state.Incident, error)
}

// environment is the environment a request names with ?environment=; empty
// means production.
func environment(r *http.Request) string { return r.URL.Query().Get("environment") }

// Options are what NewHandler serves besides the control plane.
type Options struct {
	// Auth checks sign-ins, sessions and tokens. It is required.
	Auth Authenticator
	// UI serves the dashboard at every path outside /api/; nil serves
	// nothing there.
	UI  http.Handler
	Log *slog.Logger
	// PublicURL is the dashboard's URL if the control plane knows none:
	// single sign-on providers send
	// people back to it, and passkeys belong to its host. Empty takes each
	// request's own.
	PublicURL string
}

// NewHandler returns the HTTP handler for the dokd API and dashboard.
func NewHandler(cp ControlPlane, opts Options) http.Handler {
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	s := &server{cp: cp, auth: opts.Auth, log: opts.Log, hooks: make(chan struct{}, hookSlots), publicURL: strings.TrimSuffix(opts.PublicURL, "/")}
	mux := http.NewServeMux()
	// Every signed-in route; audited records the ones in auditActions.
	// Each route names the least role that may use it (ADR-031).
	signedIn := func(h http.HandlerFunc) http.HandlerFunc { return s.authed(s.audited(s.allow(needSignedIn, h))) }
	view := func(h http.HandlerFunc) http.HandlerFunc { return s.authed(s.audited(s.allow(needView, h))) }
	deploy := func(h http.HandlerFunc) http.HandlerFunc { return s.authed(s.audited(s.allow(needDeploy, h))) }
	admin := func(h http.HandlerFunc) http.HandlerFunc { return s.authed(s.audited(s.allow(needAdmin, h))) }
	mux.HandleFunc("GET /healthz", handleHealth)
	mux.HandleFunc("GET /api/v1/version", handleVersion)
	mux.HandleFunc("GET /api/v1/openapi.json", handleOpenAPI)

	mux.HandleFunc("GET /api/v1/auth/session", s.session)
	mux.HandleFunc("POST /api/v1/auth/login", s.audited(s.login))
	mux.HandleFunc("POST /api/v1/auth/logout", s.audited(s.logout))
	mux.HandleFunc("POST /api/v1/auth/setup", s.audited(s.setup))
	mux.HandleFunc("POST /api/v1/auth/tokens", s.audited(s.tokenForPassword))
	mux.HandleFunc("GET /api/v1/auth/sso/{provider}/start", s.ssoStart)
	mux.HandleFunc("GET /api/v1/auth/sso/{provider}/callback", s.audited(s.ssoCallback))
	mux.HandleFunc("POST /api/v1/auth/passkey/begin", s.passkeyLoginBegin)
	mux.HandleFunc("POST /api/v1/auth/passkey/finish", s.audited(s.passkeyLoginFinish))
	mux.HandleFunc("GET /api/v1/passkeys", signedIn(s.listPasskeys))
	mux.HandleFunc("POST /api/v1/passkeys/begin", signedIn(s.passkeyRegisterBegin))
	mux.HandleFunc("POST /api/v1/passkeys", signedIn(s.addPasskey))
	mux.HandleFunc("DELETE /api/v1/passkeys/{id}", signedIn(s.removePasskey))
	mux.HandleFunc("GET /api/v1/sso", admin(s.ssoSettings))
	mux.HandleFunc("PUT /api/v1/sso/{provider}", admin(s.saveSSOProvider))
	mux.HandleFunc("PATCH /api/v1/sso/{provider}", admin(s.saveSSOProvider))
	mux.HandleFunc("DELETE /api/v1/sso/{provider}", admin(s.deleteSSOProvider))
	mux.HandleFunc("GET /api/v1/audit", admin(s.listAudit))
	mux.HandleFunc("GET /api/v1/audit/export", admin(s.exportAudit))
	mux.HandleFunc("GET /api/v1/audit/verify", admin(s.verifyAudit))
	mux.HandleFunc("GET /api/v1/audit/settings", admin(s.auditSettings))
	mux.HandleFunc("PUT /api/v1/audit/settings", admin(s.setAuditSettings))
	mux.HandleFunc("GET /api/v1/upgrade", view(s.upgradeInfo))
	mux.HandleFunc("POST /api/v1/upgrade", admin(s.startUpgrade))
	mux.HandleFunc("POST /api/v1/upgrade/servers", admin(s.upgradeServers))
	mux.HandleFunc("GET /api/v1/control-plane-backup", admin(s.getControlPlaneBackup))
	mux.HandleFunc("POST /api/v1/control-plane-backup/key", admin(s.newRecoveryKey))
	mux.HandleFunc("DELETE /api/v1/control-plane-backup/key", admin(s.disableControlPlaneBackup))
	mux.HandleFunc("POST /api/v1/control-plane-backup/run", admin(s.runControlPlaneBackup))
	mux.HandleFunc("GET /api/v1/tokens", view(s.listTokens))
	mux.HandleFunc("POST /api/v1/tokens", view(s.createToken))
	mux.HandleFunc("DELETE /api/v1/tokens/{id}", view(s.revokeToken))
	mux.HandleFunc("GET /api/v1/auth/totp", signedIn(s.totpStatus))
	mux.HandleFunc("POST /api/v1/auth/totp/setup", signedIn(s.totpSetup))
	mux.HandleFunc("POST /api/v1/auth/totp/enable", signedIn(s.totpEnable))
	mux.HandleFunc("POST /api/v1/auth/totp/disable", view(s.totpDisable))
	mux.HandleFunc("POST /api/v1/auth/totp/recovery-codes", view(s.totpRecoveryCodes))
	mux.HandleFunc("POST /api/v1/auth/password", signedIn(s.changePassword))
	mux.HandleFunc("GET /api/v1/members", admin(s.listMembers))
	mux.HandleFunc("POST /api/v1/members", admin(s.addMember))
	mux.HandleFunc("PUT /api/v1/members/{id}", admin(s.updateMember))
	mux.HandleFunc("PATCH /api/v1/members/{id}", admin(s.updateMember))
	mux.HandleFunc("POST /api/v1/members/{id}/password", admin(s.resetMemberPassword))
	mux.HandleFunc("DELETE /api/v1/members/{id}/totp", admin(s.resetMemberTOTP))
	mux.HandleFunc("DELETE /api/v1/members/{id}", admin(s.removeMember))
	mux.HandleFunc("GET /api/v1/team", admin(s.teamSettings))
	mux.HandleFunc("PUT /api/v1/team", admin(s.setTeamSettings))
	mux.HandleFunc("GET /api/v1/events", view(s.events))

	mux.HandleFunc("POST /api/v1/join-tokens", admin(s.createJoinToken))
	mux.HandleFunc("GET /api/v1/nodes", view(s.listNodes))
	mux.HandleFunc("DELETE /api/v1/nodes/{id}", admin(s.removeNode))
	mux.HandleFunc("GET /api/v1/nodes/{id}/removal", admin(s.nodeRemoval))
	mux.HandleFunc("PUT /api/v1/nodes/{id}/builder", admin(s.setBuilder))
	mux.HandleFunc("DELETE /api/v1/nodes/{id}/builder", admin(s.unsetBuilder))
	mux.HandleFunc("PUT /api/v1/nodes/{id}/tunnel", admin(s.enableTunnel))
	mux.HandleFunc("DELETE /api/v1/nodes/{id}/tunnel", admin(s.disableTunnel))
	mux.HandleFunc("POST /api/v1/nodes/{id}/beside/domains", admin(s.switchDomain))
	mux.HandleFunc("POST /api/v1/nodes/{id}/beside/ports", admin(s.takePorts))
	mux.HandleFunc("GET /api/v1/nodes/{id}/beside/apps", admin(s.oldGroups))
	mux.HandleFunc("POST /api/v1/nodes/{id}/beside/apps", admin(s.moveOld))
	mux.HandleFunc("POST /api/v1/nodes/{id}/beside/apps/back", admin(s.backOld))
	mux.HandleFunc("GET /api/v1/nodes/{id}/beside/platform", admin(s.oldPlatform))
	mux.HandleFunc("POST /api/v1/nodes/{id}/beside/platform", admin(s.changeOldPlatform))
	mux.HandleFunc("POST /api/v1/nodes/{id}/prune", admin(s.pruneNode))
	mux.HandleFunc("GET /api/v1/nodes/{id}/system", admin(s.nodeSystem))
	mux.HandleFunc("POST /api/v1/nodes/{id}/updates/check", admin(s.checkNodeUpdates))
	mux.HandleFunc("POST /api/v1/nodes/{id}/updates/install", admin(s.installNodeUpdates))
	mux.HandleFunc("POST /api/v1/nodes/{id}/restart", admin(s.restartNode))
	mux.HandleFunc("GET /api/v1/projects", view(s.listProjects))
	mux.HandleFunc("POST /api/v1/projects", deploy(s.createProject))
	mux.HandleFunc("DELETE /api/v1/projects/{project}", admin(s.deleteProject))
	mux.HandleFunc("PUT /api/v1/projects/{project}/previews", deploy(s.setPreviewSettings))
	mux.HandleFunc("PATCH /api/v1/projects/{project}/previews", deploy(s.setPreviewSettings))
	mux.HandleFunc("PUT /api/v1/projects/{project}/domains/{host}", deploy(s.setDomain))
	mux.HandleFunc("GET /api/v1/projects/{project}/dns", view(s.projectDNS))
	mux.HandleFunc("POST /api/v1/projects/{project}/domains/{host}/clear-cache", deploy(s.clearCache))
	mux.HandleFunc("PUT /api/v1/projects/{project}/domains/{host}/rules", deploy(s.setDomainRules))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/maintenance", deploy(s.setMaintenance))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/sleep", deploy(s.setSleep))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/wake", deploy(s.wakeService))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/previews", deploy(s.disablePreviews))
	mux.HandleFunc("GET /api/v1/projects/{project}/previews", view(s.listPreviews))
	mux.HandleFunc("POST /api/v1/projects/{project}/previews", deploy(s.createPreview))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/previews/{environment}", deploy(s.removePreview))
	mux.HandleFunc("GET /api/v1/previews", view(s.listPreviews))
	mux.HandleFunc("POST /api/v1/projects/{project}/environments", deploy(s.createEnvironment))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/environments/{environment}", deploy(s.deleteEnvironment))
	mux.HandleFunc("PATCH /api/v1/projects/{project}/environments/{environment}", deploy(s.updateEnvironment))
	mux.HandleFunc("GET /api/v1/projects/{project}/changes", deploy(s.heldChanges))
	mux.HandleFunc("POST /api/v1/projects/{project}/changes/deploy", deploy(s.deployChanges))
	mux.HandleFunc("POST /api/v1/projects/{project}/changes/discard", deploy(s.discardChanges))
	mux.HandleFunc("GET /api/v1/projects/{project}/changes/compare", deploy(s.compareEnvironments))
	mux.HandleFunc("POST /api/v1/projects/{project}/changes/copy", deploy(holdable(s.copyChanges)))
	mux.HandleFunc("GET /api/v1/projects/{project}/shared", view(s.getShared))
	mux.HandleFunc("PUT /api/v1/projects/{project}/shared", deploy(holdable(s.setShared)))
	// dokd sends requests to the address a store has, so an admin sets it.
	mux.HandleFunc("PUT /api/v1/projects/{project}/secret-store", admin(s.setSecretStore))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/secret-store", admin(s.removeSecretStore))
	mux.HandleFunc("POST /api/v1/projects/{project}/secret-store/sync", deploy(s.syncSecretStore))
	mux.HandleFunc("GET /api/v1/projects/{project}/stacks", view(s.listStacks))
	mux.HandleFunc("GET /api/v1/projects/{project}/stacks/{name}", view(s.getStack))
	mux.HandleFunc("PUT /api/v1/projects/{project}/stacks/{name}", deploy(s.putStack))
	mux.HandleFunc("POST /api/v1/projects/{project}/stacks/{name}/apply", deploy(s.applyStack))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/stacks/{name}", deploy(s.deleteStack))
	mux.HandleFunc("GET /api/v1/projects/{project}/stacks/{name}/update", view(s.appUpdate))
	mux.HandleFunc("POST /api/v1/projects/{project}/stacks/{name}/update", deploy(s.updateApp))
	mux.HandleFunc("POST /api/v1/sources", deploy(s.uploadSource))
	mux.HandleFunc("GET /api/v1/projects/{project}/manifest", view(s.exportManifest))
	mux.HandleFunc("POST /api/v1/projects/{project}/eject", deploy(s.eject))
	mux.HandleFunc("GET /api/v1/templates", view(s.listTemplates))
	mux.HandleFunc("GET /api/v1/templates/{name}", view(s.getTemplate))
	mux.HandleFunc("GET /api/v1/templates/{name}/logo", view(s.templateLogo))
	mux.HandleFunc("POST /api/v1/projects/{project}/templates/{name}", deploy(s.deployTemplate))
	mux.HandleFunc("GET /api/v1/projects/{project}/template", deploy(s.draftOwnTemplate))
	mux.HandleFunc("POST /api/v1/projects/{project}/template", deploy(s.saveOwnTemplate))
	mux.HandleFunc("DELETE /api/v1/own-templates/{name}", admin(s.deleteOwnTemplate))
	// Where community templates come from is an admin's call.
	mux.HandleFunc("GET /api/v1/template-catalogues", admin(s.listCatalogues))
	mux.HandleFunc("POST /api/v1/template-catalogues", admin(s.addCatalogue))
	mux.HandleFunc("POST /api/v1/template-catalogues/refresh", admin(s.refreshCatalogues))
	mux.HandleFunc("PUT /api/v1/template-catalogues/{id}", admin(s.updateCatalogue))
	mux.HandleFunc("DELETE /api/v1/template-catalogues/{id}", admin(s.deleteCatalogue))
	mux.HandleFunc("GET /api/v1/services", view(s.listServices))
	mux.HandleFunc("GET /api/v1/projects/{project}/services", view(s.listServices))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}", view(s.getService))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}", deploy(s.putService))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/services/{name}", deploy(s.deleteService))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/env", deploy(holdable(s.setEnv)))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/redeploy", deploy(s.redeploy))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/duplicate", deploy(s.duplicateService))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/replicas", deploy(s.scaleService))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/autoscale", deploy(s.setAutoscale))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/services/{name}/autoscale", deploy(s.stopAutoscale))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/move", deploy(s.moveService))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/move/cancel", deploy(s.cancelMove))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/move/cleanup", deploy(s.cleanUpMoves))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/move/dns", view(s.moveDNS))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/source", deploy(s.setSource))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/watch", deploy(s.setWatch))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/wait-for-ci", deploy(s.setCIGate))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/build-limit", deploy(s.setBuildLimit))
	// Opening a database to the internet is an admin's call.
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/public", admin(s.setPublicAccess))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/deploys", view(s.listDeploys))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/rollback", deploy(s.rollback))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/domains/{host}", deploy(s.setServiceDomain))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/services/{name}/domains/{host}", deploy(s.removeServiceDomain))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/free-domain", view(s.freeDomain))
	mux.HandleFunc("PATCH /api/v1/projects/{project}/services/{name}/settings", deploy(holdable(s.changeSettings)))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/files", deploy(holdable(s.setFile)))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/services/{name}/files", deploy(holdable(s.removeFile)))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/image", deploy(holdable(s.setImage)))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/pre-deploy", deploy(holdable(s.setPreDeploy)))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/deploys/{number}/pre-deploy", view(s.getPreDeployLog))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/deploys/{number}/output", view(s.getDeployOutput))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/builds", deploy(s.build))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/builds", view(s.listBuilds))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/branches", deploy(s.listBranches))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/builds/{number}", view(s.getBuild))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/builds/{number}/cancel", deploy(s.cancelBuild))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/webhook", deploy(s.webhook))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/deploy-link", deploy(s.deployLink))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/deploy-link", deploy(s.newDeployLink))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/services/{name}/deploy-link", deploy(s.deleteDeployLink))
	mux.HandleFunc("GET /api/v1/github", view(s.getGitHub))
	mux.HandleFunc("DELETE /api/v1/github", admin(s.githubDisconnect))
	mux.HandleFunc("POST /api/v1/github/manifest", admin(s.githubManifest))
	mux.HandleFunc("POST /api/v1/github/connect", admin(s.githubConnect))
	mux.HandleFunc("POST /api/v1/github/installations", admin(s.githubInstalled))
	mux.HandleFunc("GET /api/v1/github/repositories", deploy(s.githubRepositories))
	mux.HandleFunc("GET /api/v1/discover/repositories", deploy(s.findRepositories))
	mux.HandleFunc("GET /api/v1/discover/images", deploy(s.findImages))
	mux.HandleFunc("GET /api/v1/discover/tags", deploy(s.imageTags))
	mux.HandleFunc("GET /api/v1/discover/repository", deploy(s.lookAtRepository))
	mux.HandleFunc("GET /api/v1/discover/image", deploy(s.lookAtImage))
	mux.HandleFunc("GET /api/v1/ai", view(s.getAISettings))
	mux.HandleFunc("PUT /api/v1/ai", admin(s.setAISettings))
	mux.HandleFunc("DELETE /api/v1/ai", admin(s.deleteAISettings))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/logs", view(s.serviceLogs))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/logs/search", view(s.searchLogs))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/logs/counts", view(s.logCounts))
	mux.HandleFunc("GET /api/v1/log-settings", admin(s.getLogSettings))
	mux.HandleFunc("PUT /api/v1/log-settings", admin(s.setLogSettings))
	mux.HandleFunc("PATCH /api/v1/log-settings", admin(s.setLogSettings))
	mux.HandleFunc("GET /api/v1/log-drains", admin(s.listLogDrains))
	mux.HandleFunc("POST /api/v1/log-drains", admin(s.addLogDrain))
	mux.HandleFunc("DELETE /api/v1/log-drains/{id}", admin(s.deleteLogDrain))
	mux.HandleFunc("POST /api/v1/log-drains/{id}/test", admin(s.testLogDrain))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/shell", deploy(s.shell))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/data/tables", deploy(s.dataTables))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/data/health", deploy(s.databaseHealth))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/query-stats", deploy(s.setQueryStats))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/data/rows", deploy(s.dataRows))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/data/query", deploy(s.dataQuery))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/data/change", deploy(s.changeData))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/files", deploy(s.listFiles))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/files/content", deploy(s.readFile))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/files/content", deploy(s.saveFile))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/files/upload", deploy(s.uploadFile))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/files/download", deploy(s.downloadFile))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/files/change", deploy(s.changeFiles))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/crons", view(s.listCronJobs))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/crons", deploy(s.createCronJob))
	mux.HandleFunc("PATCH /api/v1/projects/{project}/services/{name}/crons/{job}", deploy(s.updateCronJob))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/services/{name}/crons/{job}", deploy(s.deleteCronJob))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/crons/{job}/run", deploy(s.runCronJob))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/crons/{job}/runs", view(s.listCronRuns))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/crons/{job}/runs/{number}", view(s.getCronRun))
	mux.HandleFunc("GET /api/v1/cron/preview", view(s.cronPreview))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/diagnoses", view(s.listDiagnoses))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/diagnoses", deploy(s.diagnose))
	// AI actions: plans are approved, denied and undone by whoever could
	// take their steps by hand; policies are an admin's.
	mux.HandleFunc("GET /api/v1/ai/tools", view(s.aiTools))
	mux.HandleFunc("POST /api/v1/ai/ask", deploy(s.ask))
	mux.HandleFunc("GET /api/v1/ai/plans", view(s.listPlans))
	mux.HandleFunc("GET /api/v1/projects/{project}/ai/plans", view(s.listPlans))
	mux.HandleFunc("POST /api/v1/projects/{project}/ai/plans", deploy(s.proposePlan))
	mux.HandleFunc("GET /api/v1/projects/{project}/ai/plans/{id}", view(s.getPlan))
	mux.HandleFunc("POST /api/v1/projects/{project}/ai/plans/{id}/approve", deploy(s.decidePlan(approvePlan)))
	mux.HandleFunc("POST /api/v1/projects/{project}/ai/plans/{id}/deny", deploy(s.decidePlan(denyPlan)))
	mux.HandleFunc("POST /api/v1/projects/{project}/ai/plans/{id}/undo", deploy(s.decidePlan(undoPlan)))
	mux.HandleFunc("GET /api/v1/ai/policies", view(s.listAIPolicies))
	mux.HandleFunc("POST /api/v1/ai/policies", admin(s.addAIPolicy))
	mux.HandleFunc("DELETE /api/v1/ai/policies/{id}", admin(s.deleteAIPolicy))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/diagnoses/{number}", view(s.getDiagnosis))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/code-fix", view(s.codeFixAccess))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/diagnoses/{number}/fix", deploy(s.writeFix))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/metrics", view(s.serviceMetrics))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/usage", view(s.serviceUsage))
	mux.HandleFunc("GET /api/v1/nodes/{id}/metrics", view(s.nodeMetrics))
	mux.HandleFunc("GET /api/v1/nodes/{id}/timeline", view(s.nodeTimeline))
	mux.HandleFunc("GET /api/v1/projects/{project}/timeline", view(s.timeline))
	mux.HandleFunc("GET /api/v1/projects/{project}/traces", view(s.listTraces))
	mux.HandleFunc("GET /api/v1/projects/{project}/traces/{id}", view(s.getTrace))
	mux.HandleFunc("GET /api/v1/projects/{project}/logs", view(s.environmentLogs))
	mux.HandleFunc("GET /api/v1/projects/{project}/logs/search", view(s.searchEnvironmentLogs))
	mux.HandleFunc("GET /api/v1/projects/{project}/logs/counts", view(s.environmentLogCounts))
	mux.HandleFunc("GET /api/v1/projects/{project}/metrics", view(s.environmentMetrics))
	mux.HandleFunc("GET /api/v1/projects/{project}/traffic", view(s.environmentTraffic))
	mux.HandleFunc("GET /api/v1/projects/{project}/traffic/between", view(s.environmentLinks))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/traffic", view(s.serviceTraffic))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/traffic/pages", view(s.serviceTrafficPages))
	mux.HandleFunc("GET /api/v1/alerts", view(s.listAlerts))
	mux.HandleFunc("GET /api/v1/inbox", view(s.inbox))
	mux.HandleFunc("GET /api/v1/overview", view(s.overview))
	mux.HandleFunc("GET /api/v1/deploys", view(s.allDeploys))
	mux.HandleFunc("GET /api/v1/backups", view(s.allBackups))
	mux.HandleFunc("GET /api/v1/backups/newest", view(s.newestBackups))
	mux.HandleFunc("GET /api/v1/requests", view(s.requestsNow))
	mux.HandleFunc("POST /api/v1/inbox/read", view(s.readInbox))
	mux.HandleFunc("GET /api/v1/devices", view(s.listDevices))
	mux.HandleFunc("GET /api/v1/devices/key", view(s.deviceKey))
	mux.HandleFunc("POST /api/v1/devices", view(s.addDevice))
	mux.HandleFunc("PATCH /api/v1/devices/{id}", view(s.changeDevice))
	mux.HandleFunc("DELETE /api/v1/devices/{id}", view(s.deleteDevice))
	mux.HandleFunc("POST /api/v1/devices/{id}/test", view(s.testDevice))
	mux.HandleFunc("GET /api/v1/home", view(s.home))
	mux.HandleFunc("PUT /api/v1/home", admin(s.setHome))
	mux.HandleFunc("GET /api/v1/image-scans", view(s.imageScans))
	mux.HandleFunc("PUT /api/v1/image-scans", admin(s.setImageScans))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/scan", view(s.imageScan))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/scan", deploy(s.startImageScan))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/scan/accept", deploy(s.acceptHoles))
	mux.HandleFunc("GET /api/v1/brand", s.brand)
	mux.HandleFunc("PUT /api/v1/brand", admin(s.setBrand))
	mux.HandleFunc("GET /api/v1/brand/logo", s.brandLogo)
	mux.HandleFunc("PUT /api/v1/brand/logo", admin(s.setBrandLogo))
	mux.HandleFunc("DELETE /api/v1/brand/logo", admin(s.deleteBrandLogo))
	mux.HandleFunc("GET /api/v1/prefs", view(s.prefs))
	mux.HandleFunc("PATCH /api/v1/prefs", view(s.changePrefs))
	mux.HandleFunc("GET /api/v1/alert-rules", view(s.listAlertRules))
	mux.HandleFunc("PUT /api/v1/alert-rules/{rule}", admin(s.setAlertRule))
	mux.HandleFunc("DELETE /api/v1/alert-rules/{rule}", admin(s.resetAlertRule))
	mux.HandleFunc("GET /api/v1/projects/{project}/alert-rules", view(s.listProjectAlertRules))
	mux.HandleFunc("PUT /api/v1/projects/{project}/alert-rules/{rule}", deploy(s.setProjectAlertRule))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/alert-rules/{rule}", deploy(s.resetProjectAlertRule))
	mux.HandleFunc("GET /api/v1/alert-channels", admin(s.listAlertChannels))
	mux.HandleFunc("POST /api/v1/alert-channels", admin(s.addAlertChannel))
	mux.HandleFunc("DELETE /api/v1/alert-channels/{id}", admin(s.deleteAlertChannel))
	mux.HandleFunc("POST /api/v1/alert-channels/{id}/test", admin(s.testAlertChannel))
	mux.HandleFunc("PUT /api/v1/alert-channels/{id}/rules", admin(s.setAlertChannelRules))
	mux.HandleFunc("GET /api/v1/cloud", admin(s.getCloud))
	mux.HandleFunc("PUT /api/v1/cloud/providers/{provider}/token", admin(s.setCloudToken))
	mux.HandleFunc("DELETE /api/v1/cloud/providers/{provider}/token", admin(s.deleteCloudToken))
	mux.HandleFunc("GET /api/v1/cloud/providers/{provider}/options", admin(s.cloudOptions))
	mux.HandleFunc("POST /api/v1/cloud/servers", admin(s.createCloudServer))
	mux.HandleFunc("POST /api/v1/move-in", admin(s.readMoveIn))
	mux.HandleFunc("POST /api/v1/move-in/{id}", admin(s.makeMoveIn))
	mux.HandleFunc("DELETE /api/v1/cloud/servers/{id}", admin(s.removeCloudServer))
	mux.HandleFunc("GET /api/v1/addresses", admin(s.listAddresses))
	mux.HandleFunc("PUT /api/v1/addresses/{domain}", admin(s.ownerOnly(s.addAddress)))
	mux.HandleFunc("DELETE /api/v1/addresses/{domain}", admin(s.ownerOnly(s.removeAddress)))
	mux.HandleFunc("POST /api/v1/addresses/{domain}/main", admin(s.ownerOnly(s.useAddress)))
	mux.HandleFunc("GET "+controlplane.AddressCheckPath+"{word}", s.addressCheck)
	mux.HandleFunc("GET /api/v1/dns", admin(s.getDNS))
	mux.HandleFunc("PUT /api/v1/dns", admin(s.setDNS))
	mux.HandleFunc("DELETE /api/v1/dns", admin(s.deleteDNS))
	mux.HandleFunc("POST /api/v1/dns/check", admin(s.checkDNS))
	mux.HandleFunc("GET /api/v1/certificates", admin(s.listCertificates))
	mux.HandleFunc("POST /api/v1/certificates", admin(s.addCertificate))
	mux.HandleFunc("DELETE /api/v1/certificates/{name}", admin(s.removeCertificate))
	mux.HandleFunc("POST /api/v1/certificates/{name}/renew", admin(s.renewCertificate))
	mux.HandleFunc("GET /api/v1/smtp", admin(s.getSMTP))
	mux.HandleFunc("PUT /api/v1/smtp", admin(s.setSMTP))
	mux.HandleFunc("DELETE /api/v1/smtp", admin(s.deleteSMTP))
	mux.HandleFunc("POST /api/v1/smtp/test", admin(s.testSMTP))
	mux.HandleFunc("GET /api/v1/backup-storage", view(s.getBackupStorage))
	mux.HandleFunc("PUT /api/v1/backup-storage", admin(s.setBackupStorage))
	mux.HandleFunc("DELETE /api/v1/backup-storage", admin(s.deleteBackupStorage))
	mux.HandleFunc("GET /api/v1/backup-repositories", admin(s.listBackupRepositories))
	mux.HandleFunc("GET /api/v1/backup-repositories/{id}/password", admin(s.backupRepositoryPassword))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/backups", view(s.listBackups))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/backups", deploy(s.backupNow))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/backups/{number}/restore", deploy(s.restore))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/backups/{number}/download", admin(s.downloadBackup))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/volume-backup", deploy(s.setVolumeBackup))
	mux.HandleFunc("PATCH /api/v1/projects/{project}/services/{name}/backup-schedule", deploy(s.changeBackupSchedule))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/drills", deploy(s.drillNow))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/copy-from", deploy(s.copyOf))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/copy-from", deploy(s.copyFrom))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/copy-old", deploy(s.copyOld))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/drill", deploy(s.setDrill))
	mux.HandleFunc("PATCH /api/v1/projects/{project}/services/{name}/drill", deploy(s.setDrill))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/failover", deploy(s.setFailover))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/services/{name}/failover", deploy(s.removeFailover))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/failover/switch", deploy(s.switchFailover))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/failover/replace", deploy(s.replaceFailover))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/password", deploy(s.passwordUse))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/password", deploy(s.changeDatabasePassword))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/logins", deploy(s.databaseLogins))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/logins", deploy(s.addLogin))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/services/{name}/logins/{login}", deploy(s.removeLogin))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/upgrade", deploy(s.upgradeChoice))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/upgrade", deploy(s.upgradeDatabase))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/services/{name}/upgrade", deploy(s.cancelDatabaseUpgrade))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/upgrade/back", deploy(s.returnDatabaseUpgrade))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/services/{name}/upgrade/left", deploy(s.cleanDatabaseUpgrade))
	mux.HandleFunc("GET /api/v1/projects/{project}/left-databases", deploy(s.leftDatabases))
	mux.HandleFunc("POST /api/v1/projects/{project}/left-databases/{id}", deploy(s.useLeftDatabase))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/pool", deploy(s.pool))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/pool", deploy(holdable(s.setPool)))
	mux.HandleFunc("DELETE /api/v1/projects/{project}/services/{name}/pool", deploy(s.removePool))
	mux.HandleFunc("GET /api/v1/projects/{project}/services/{name}/pitr", view(s.getPITR))
	mux.HandleFunc("PUT /api/v1/projects/{project}/services/{name}/pitr", deploy(s.setPITR))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/pitr/restore", deploy(s.restoreToTime))
	mux.HandleFunc("POST /api/v1/projects/{project}/services/{name}/switch", deploy(s.switchDatabase))
	mux.HandleFunc("GET /api/v1/registries", view(s.listRegistryLogins))
	mux.HandleFunc("POST /api/v1/registries", admin(s.saveRegistryLogin))
	mux.HandleFunc("DELETE /api/v1/registries/{id}", admin(s.deleteRegistryLogin))
	mux.HandleFunc("GET /api/v1/git/connections", view(s.listGitConnections))
	mux.HandleFunc("POST /api/v1/git/connections", admin(s.addGitConnection))
	mux.HandleFunc("DELETE /api/v1/git/connections/{id}", admin(s.deleteGitConnection))
	mux.HandleFunc("GET /api/v1/git/connections/{id}/repositories", deploy(s.gitConnectionRepositories))
	s.uptimeRoutes(mux, view, deploy, admin)
	s.aiToolRoutes(mux, view)
	// Webhook deliveries are checked by their signature instead.
	s.hookRoutes(mux)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "no such API route")
	})
	if opts.UI != nil {
		mux.Handle("/", opts.UI)
	}
	s.self = mux
	return securityHeaders(s.statusHosts(mux))
}

// securityHeaders sets the headers every response carries.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		if secureRequest(r) {
			// Browsers that have seen it over HTTPS never ask over HTTP.
			h.Set("Strict-Transport-Security", "max-age=15552000")
		}
		next.ServeHTTP(w, r)
	})
}

// NewHooksHandler serves only the webhook routes, for a listener that faces
// the internet. Deliveries are checked by their signature.
func NewHooksHandler(cp ControlPlane, log *slog.Logger) http.Handler {
	s := &server{cp: cp, log: log, hooks: make(chan struct{}, hookSlots)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealth)
	s.hookRoutes(mux)
	return mux
}

type server struct {
	cp      ControlPlane
	auth    Authenticator
	log     *slog.Logger
	domains statusDomains
	// hooks are the slots for reading large webhook deliveries.
	hooks    chan struct{}
	refusals refusals
	// self answers the requests dokd makes to its own API.
	self http.Handler
	// publicURL is Options.PublicURL.
	publicURL   string
	logSearches searchLimiter
}

func handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

func handleVersion(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, version.Get())
}

//go:embed openapi.json
var openAPI []byte

// handleOpenAPI answers with the reference of this version's API. It is made
// by internal/api/apidoc; see docs/adr/0085-api-reference.md.
func handleOpenAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(openAPI)
}

// CreateJoinTokenRequest is the body of POST /api/v1/join-tokens. Both
// fields are optional.
type CreateJoinTokenRequest struct {
	// TTL is a Go duration such as "1h" or "30m".
	TTL  string `json:"ttl,omitempty"`
	Uses int    `json:"uses,omitempty"`
}

func (s *server) createJoinToken(w http.ResponseWriter, r *http.Request) {
	var req CreateJoinTokenRequest
	body := http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "request body must be JSON")
		return
	}
	var ttl time.Duration
	if req.TTL != "" {
		var err error
		if ttl, err = time.ParseDuration(req.TTL); err != nil {
			writeError(w, http.StatusBadRequest, "ttl must be a duration such as 1h or 30m")
			return
		}
	}
	tok, err := s.cp.CreateJoinToken(r.Context(), ttl, req.Uses)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, tok)
}

func (s *server) listNodes(w http.ResponseWriter, r *http.Request) {
	nodes, err := s.cp.ListNodes(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if u := principalFrom(r.Context()).User; state.RoleRank(u.Role) < state.RoleRank(state.RoleAdmin) {
		// Whose domains come through a tunnel is not for every member.
		for i, n := range nodes {
			if n.Beside != nil {
				b := *n.Beside
				b.Domains, b.Others, nodes[i].Beside = []controlplane.BesideDomain{}, []string{}, &b
				b.PlainHTTP, b.LostPaths, b.AlsoLost, b.NewCertificates = nil, nil, nil, nil
			}
			nodes[i].Former = nil
			if n.Tunnel != nil {
				t := *n.Tunnel
				t.Domains, nodes[i].Tunnel = []string{}, &t
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes})
}

func (s *server) removeNode(w http.ResponseWriter, r *http.Request) {
	remove := s.cp.RemoveNode
	if r.URL.Query().Get("keep") == "true" {
		// Keep a cloud server running at its provider.
		remove = s.cp.DetachNode
	}
	// The services whose files on it may be lost, as GET …/removal names them.
	var losing []string
	if v := r.URL.Query().Get("losing"); v != "" {
		losing = strings.Split(v, ",")
	}
	if err := remove(r.Context(), r.PathValue("id"), losing); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// CreateProjectRequest is the body of POST /api/v1/projects.
type CreateProjectRequest struct {
	Name string `json:"name"`
}

func (s *server) createProject(w http.ResponseWriter, r *http.Request) {
	var req CreateProjectRequest
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	if principalFrom(r.Context()).User.Limited() {
		writeError(w, http.StatusForbidden, "you can reach only some projects, so you cannot make new ones; ask an Admin")
		return
	}
	p, err := s.cp.CreateProject(r.Context(), req.Name)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *server) listProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := s.cp.ListProjects(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	projects = reachable(r, projects, func(p state.Project) string { return p.Name })
	writeJSON(w, http.StatusOK, map[string]any{"projects": projects})
}

// DeleteProjectRequest is the optional body of DELETE
// /api/v1/projects/{project}. Services says how many services go with it: the
// project must have exactly that many, so what goes is what was agreed to.
// Without it, only an empty project is deleted.
type DeleteProjectRequest struct {
	Services int `json:"services,omitempty"`
}

func (s *server) deleteProject(w http.ResponseWriter, r *http.Request) {
	var req DeleteProjectRequest
	if r.ContentLength != 0 && !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	if req.Services < 0 {
		writeError(w, http.StatusBadRequest, "services cannot be negative")
		return
	}
	if err := s.cp.DeleteProject(r.Context(), r.PathValue("project"), req.Services); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listServices serves both GET /api/v1/services (every project) and
// GET /api/v1/projects/{project}/services, of every environment unless
// ?environment= names one.
func (s *server) listServices(w http.ResponseWriter, r *http.Request) {
	project, env := r.PathValue("project"), environment(r)
	if project == "" && env != "" {
		writeError(w, http.StatusBadRequest, "an environment belongs to a project; list /api/v1/projects/{project}/services")
		return
	}
	services, err := s.cp.ListServices(r.Context(), project, env)
	if err != nil {
		s.fail(w, err)
		return
	}
	services = reachable(r, services, func(v controlplane.ServiceView) string { return v.Project })
	writeJSON(w, http.StatusOK, map[string]any{"services": services})
}

// PutServiceRequest is the body of PUT /api/v1/projects/{project}/services/{name}:
// a workload spec, optionally the node to pin the service to, and the
// domains to route to it. The request replaces the service's previous pin and
// domains.
type PutServiceRequest struct {
	workload.Spec
	PinnedNode string         `json:"pinned_node,omitempty"`
	Domains    []state.Domain `json:"domains,omitempty"`
	// Git builds the service from a repository instead of running an image.
	Git *state.GitSource `json:"git,omitempty"`
	// GitToken replaces the service's git token; "" removes it, and leaving
	// it out keeps it.
	GitToken *string `json:"git_token,omitempty"`
	// Database makes the service a database DokForge runs; see
	// docs/adr/0012-databases.md.
	Database *state.Database `json:"database,omitempty"`
	// BuildVars names the variables and secrets the builds get, each
	// "build" or "build-only"; leaving it out keeps them. See
	// docs/adr/0049-build-variables.md.
	BuildVars map[string]state.BuildScope `json:"build_vars,omitempty"`
	// Secrets are a new service's secrets; those of a service that exists
	// are changed with its variables.
	Secrets map[string]string `json:"secrets,omitempty"`
	// New refuses a name that is taken, instead of changing the service that
	// has it.
	New bool `json:"new,omitempty"`
}

func (s *server) putService(w http.ResponseWriter, r *http.Request) {
	var req PutServiceRequest
	if !decodeStrict(w, r, &req, 1<<20) {
		return
	}
	name := r.PathValue("name")
	if req.Name == "" {
		req.Name = name
	}
	if req.Name != name {
		writeError(w, http.StatusBadRequest, "name in the body does not match the URL")
		return
	}
	if len(req.Secrets) > 0 && !req.New {
		switch _, err := s.cp.GetService(r.Context(), r.PathValue("project"), environment(r), name); {
		case err == nil:
			writeError(w, http.StatusBadRequest, "secrets are only for a new service; change those of one that exists with its variables")
			return
		case !errors.Is(err, controlplane.ErrNotFound):
			s.fail(w, err)
			return
		}
	}
	svc, err := s.cp.PutService(r.Context(), r.PathValue("project"), environment(r), req.Spec,
		state.ServiceOptions{PinnedNode: req.PinnedNode, Domains: req.Domains, Git: req.Git, GitToken: req.GitToken, Database: req.Database,
			BuildVars: req.BuildVars, InitialSecrets: req.Secrets, New: req.New})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, svc)
}

func (s *server) getService(w http.ResponseWriter, r *http.Request) {
	svc, err := s.cp.GetService(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, svc)
}

// SetEnvRequest is the body of PUT .../services/{name}/env. Env replaces
// the service's variables; leaving it out keeps them. ChangeEnv sets only the
// variables named, and removes those set to null. Secrets sets the secrets
// named, removing those set to null, and keeps the rest; their
// values are never returned. Build sets which of the variables named the
// builds get: "runtime", "build" or "build-only"; the others keep theirs.
type SetEnvRequest struct {
	Env       map[string]string  `json:"env,omitempty"`
	ChangeEnv map[string]*string `json:"change_env,omitempty"`
	Secrets   map[string]*string `json:"secrets,omitempty"`
	Build     map[string]string  `json:"build,omitempty"`
}

func (s *server) setEnv(w http.ResponseWriter, r *http.Request) {
	var req SetEnvRequest
	if !decodeStrict(w, r, &req, 1<<20) {
		return
	}
	if req.Env == nil && len(req.ChangeEnv) == 0 && len(req.Secrets) == 0 && len(req.Build) == 0 {
		writeError(w, http.StatusBadRequest, "give env, change_env, secrets or build")
		return
	}
	if req.Env != nil && len(req.ChangeEnv) > 0 {
		writeError(w, http.StatusBadRequest, "give env, which replaces every variable, or change_env, not both")
		return
	}
	var scopes map[string]state.BuildScope
	for name, v := range req.Build {
		scope, err := state.ParseBuildScope(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, name+": "+err.Error())
			return
		}
		if scopes == nil {
			scopes = map[string]state.BuildScope{}
		}
		scopes[name] = scope
	}
	svc, err := s.cp.SetEnv(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"),
		state.EnvChange{Env: req.Env, ChangeEnv: req.ChangeEnv, Secrets: req.Secrets, Scopes: scopes})
	if err != nil {
		s.fail(w, err)
		return
	}
	noteHeld(r, svc.ReviewChanges)
	writeJSON(w, http.StatusOK, svc)
}

func (s *server) getShared(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.Shared(r.Context(), r.PathValue("project"), environment(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// SetSharedRequest is the body of PUT .../shared: as SetEnvRequest, for the
// variables every service of the environment can refer to.
type SetSharedRequest struct {
	Env       map[string]string  `json:"env,omitempty"`
	ChangeEnv map[string]*string `json:"change_env,omitempty"`
	Secrets   map[string]*string `json:"secrets,omitempty"`
}

func (s *server) setShared(w http.ResponseWriter, r *http.Request) {
	var req SetSharedRequest
	if !decodeStrict(w, r, &req, 1<<20) {
		return
	}
	if req.Env == nil && len(req.ChangeEnv) == 0 && len(req.Secrets) == 0 {
		writeError(w, http.StatusBadRequest, "give env, change_env or secrets")
		return
	}
	if req.Env != nil && len(req.ChangeEnv) > 0 {
		writeError(w, http.StatusBadRequest, "give env, which replaces every variable, or change_env, not both")
		return
	}
	v, err := s.cp.SetShared(r.Context(), r.PathValue("project"), environment(r), state.EnvChange{Env: req.Env, ChangeEnv: req.ChangeEnv, Secrets: req.Secrets})
	if err != nil {
		s.fail(w, err)
		return
	}
	noteHeld(r, v.ReviewChanges)
	writeJSON(w, http.StatusOK, v)
}

// DuplicateRequest is the body of POST .../services/{name}/duplicate: the
// new service's name.
type DuplicateRequest struct {
	Name string `json:"name"`
}

func (s *server) duplicateService(w http.ResponseWriter, r *http.Request) {
	var req DuplicateRequest
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	auditNoteFrom(r.Context()).set("to", req.Name)
	svc, err := s.cp.DuplicateService(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Name)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, svc)
}

// RedeployRequest is the body of POST .../redeploy, which may be left out.
type RedeployRequest struct {
	// Newest asks the registry for the newest version of the service's
	// image first.
	Newest bool `json:"newest,omitempty"`
}

func (s *server) redeploy(w http.ResponseWriter, r *http.Request) {
	var req RedeployRequest
	if r.ContentLength != 0 && !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	var svc controlplane.ServiceView
	var err error
	if req.Newest {
		auditNoteFrom(r.Context()).set("newest", true)
		svc, err = s.cp.DeployNewest(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), "")
	} else {
		svc, err = s.cp.Redeploy(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, svc)
}

func (s *server) deleteService(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteService(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) listDeploys(w http.ResponseWriter, r *http.Request) {
	deploys, err := s.cp.ListDeploys(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deploys": deploys})
}

// RollbackRequest is the optional body of POST .../services/{name}/rollback.
// To is the deploy to return to; 0 or no body means the newest deploy that
// succeeded before the latest one.
type RollbackRequest struct {
	To int `json:"to,omitempty"`
}

func (s *server) rollback(w http.ResponseWriter, r *http.Request) {
	var req RollbackRequest
	if r.ContentLength != 0 && !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	if req.To < 0 {
		writeError(w, http.StatusBadRequest, "to must be a deploy number")
		return
	}
	svc, err := s.cp.Rollback(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.To)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, svc)
}

// BuildRequest is the optional body of POST .../services/{name}/builds.
// Commit is a full SHA; empty or no body means the head of the branch.
type BuildRequest struct {
	Commit string `json:"commit,omitempty"`
}

func (s *server) build(w http.ResponseWriter, r *http.Request) {
	var req BuildRequest
	if r.ContentLength != 0 && !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	b, err := s.cp.Build(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Commit)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

func (s *server) listBuilds(w http.ResponseWriter, r *http.Request) {
	builds, err := s.cp.ListBuilds(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"builds": builds})
}

func (s *server) getBuild(w http.ResponseWriter, r *http.Request) {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || number < 1 {
		writeError(w, http.StatusBadRequest, "a build is a positive number")
		return
	}
	b, err := s.cp.GetBuild(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), number)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// cancelBuild and setBuildLimit end builds that do not end by themselves; see
// docs/adr/0128-ending-builds.md.
func (s *server) cancelBuild(w http.ResponseWriter, r *http.Request) {
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || number < 1 {
		writeError(w, http.StatusBadRequest, "a build is a positive number")
		return
	}
	b, err := s.cp.CancelBuild(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), number)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *server) setBuildLimit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// TimeoutSeconds is how long a build may take; 0 is the default, an
		// hour.
		TimeoutSeconds *int `json:"timeout_seconds"`
	}
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	if req.TimeoutSeconds == nil {
		writeError(w, http.StatusBadRequest, "say how long a build may take: timeout_seconds, or 0 for an hour")
		return
	}
	v, err := s.cp.SetBuildTimeout(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"),
		time.Duration(*req.TimeoutSeconds)*time.Second)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) webhook(w http.ResponseWriter, r *http.Request) {
	info, err := s.cp.Webhook(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// SetBuilderRequest is the body of PUT /api/v1/nodes/{id}/builder: the
// limits of all builds on the node together. 0 or no body means half the
// node's cores or memory.
type SetBuilderRequest struct {
	CPUMillis   int64 `json:"cpu_millis,omitempty"`
	MemoryBytes int64 `json:"memory_bytes,omitempty"`
}

func (s *server) setBuilder(w http.ResponseWriter, r *http.Request) {
	var req SetBuilderRequest
	if r.ContentLength != 0 && !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	if req.CPUMillis < 0 || req.MemoryBytes < 0 {
		writeError(w, http.StatusBadRequest, "limits cannot be negative")
		return
	}
	n, err := s.cp.SetBuilder(r.Context(), r.PathValue("id"), &state.BuilderSettings{CPUMillis: req.CPUMillis, MemoryBytes: req.MemoryBytes})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, n)
}

func (s *server) unsetBuilder(w http.ResponseWriter, r *http.Request) {
	n, err := s.cp.SetBuilder(r.Context(), r.PathValue("id"), nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, n)
}

// pruneNode deletes the old images the node may delete now. See
// docs/adr/0025-image-cleanup.md.
func (s *server) pruneNode(w http.ResponseWriter, r *http.Request) {
	c, err := s.cp.PruneNode(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// maxHookBody is the largest delivery GitHub sends.
const maxHookBody = 25 << 20

// decodeStrict decodes a JSON body that may not have unknown fields. It
// writes the error response and returns false if the body is not valid.
func decodeStrict(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return false
	}
	return true
}

// fail maps a control-plane error to an HTTP status.
func (s *server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, controlplane.ErrInvalidArgument):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, controlplane.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, controlplane.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, controlplane.ErrForbidden):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, controlplane.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, err.Error())
	default:
		s.log.Error("api request failed", "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
