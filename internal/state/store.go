package state

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

var (
	// ErrNotFound is returned when a record does not exist.
	ErrNotFound = errors.New("not found")
	// ErrConflict is returned when a record already exists, or cannot be
	// removed because others depend on it.
	ErrConflict = errors.New("conflict")
	// ErrTokenRejected is returned for a join token that does not exist, has
	// expired, has no uses left, or whose secret does not match. The causes
	// are not told apart, so a caller learns nothing about which tokens exist.
	ErrTokenRejected = errors.New("join token rejected")
	// ErrInvalid wraps the reasons a change was refused: a bad name or spec,
	// or a service that no node can run.
	ErrInvalid = errors.New("invalid")
)

// Node is a server that has enrolled with the control plane.
type Node struct {
	ID           string    `json:"id"`
	Hostname     string    `json:"hostname"`
	OS           string    `json:"os"`
	Arch         string    `json:"arch"`
	AgentVersion string    `json:"agent_version"`
	EnrolledAt   time.Time `json:"enrolled_at"`
	// Generation is the version of the node's desired state. It only grows.
	Generation uint64 `json:"generation"`
	// Builder is set when the node runs builds.
	Builder *BuilderSettings `json:"builder,omitempty"`
	// Switched are the domains that lead to DokForge there although the
	// platform it shares the server with still has them.
	Switched []string `json:"-"`
}

// NodeInfo is what an agent reports about its machine.
type NodeInfo struct {
	Hostname     string
	OS           string
	Arch         string
	AgentVersion string
}

// JoinToken is a stored join token. Only the hash of its secret is kept.
type JoinToken struct {
	ID         string
	SecretHash string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	UsesLeft   int
}

// Project groups services, in environments.
type Project struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	// Environments are the project's environments, production first.
	Environments []Environment `json:"environments"`
	// Previews is set when the project's pull requests get previews.
	Previews *PreviewSettings `json:"previews,omitempty"`
}

// Service is a workload spec inside a project. See
// docs/adr/0004-postgres-state-projects-and-placement.md.
type Service struct {
	ID      string `json:"id"`
	Project string `json:"project"`
	// Environment is the environment the service belongs to.
	Environment string `json:"environment"`
	Name        string `json:"name"`
	// Spec is the workload spec. Its Name is the service name.
	Spec workload.Spec `json:"spec"`
	// PinnedNode is the node the operator chose, or empty.
	PinnedNode string `json:"pinned_node,omitempty"`
	// NodeID is where the service, its first replica, is placed, or empty
	// while unplaced.
	NodeID string `json:"node_id,omitempty"`
	// Replicas is how many copies of the service run, 1 to MaxReplicas.
	// See docs/adr/0034-replicas.md.
	Replicas int `json:"replicas"`
	// ReplicaNodes places the replicas after the first, by ordinal.
	ReplicaNodes []ReplicaNode `json:"replica_nodes,omitempty"`
	// Autoscale has the number of replicas follow how busy the service is;
	// nil for a number that stays. See docs/adr/0086-automatic-scaling.md.
	Autoscale *Autoscale `json:"autoscale,omitempty"`
	// DrainTo, unless 0, is how many replicas stay: those after it get no
	// more visitors since DrainAt, and go soon.
	DrainTo int        `json:"-"`
	DrainAt *time.Time `json:"-"`
	// Replica, above 1, makes this the service's copy for that replica: it
	// runs as its own workload. NodeServices returns such copies.
	Replica int `json:"-"`
	// firstNode is the first replica's node, for a copy made by AsReplica.
	firstNode string
	copied    bool
	// Domains route HTTPS traffic to the service, sorted by host.
	Domains []Domain `json:"domains"`
	// Maintenance is set once a service's maintenance mode was used. See
	// docs/adr/0053-domain-rules-and-maintenance.md.
	Maintenance *Maintenance `json:"maintenance,omitempty"`
	// Waits are the services whose deploys the pending one waits for.
	Waits []Wait `json:"waits,omitempty"`
	// PathOf are the paths of other services' domains that lead to it.
	PathOf []PathOf `json:"path_of,omitempty"`
	// SleepAfter is how many minutes without a visitor the service waits
	// before it sleeps; 0 for never. See docs/adr/0070-sleeping-apps.md.
	SleepAfter int `json:"sleep_after_minutes,omitempty"`
	// Deploy is the service's latest deploy.
	Deploy DeploySummary `json:"deploy"`
	// Git is set for a service built from git; its image is DokForge's.
	Git *GitSource `json:"git,omitempty"`
	// GitTokenSet is true when the service has a git token. The token
	// itself is never shown.
	GitTokenSet bool `json:"git_token_set,omitempty"`
	// Build is the service's latest build.
	Build BuildSummary `json:"build"`
	// BuildVars names the variables and secrets the service's builds get.
	// See docs/adr/0049-build-variables.md.
	BuildVars map[string]BuildScope `json:"build_vars,omitempty"`
	// Preview is true for a service of a preview environment, whose
	// volumes are thrown away with it.
	Preview bool `json:"preview,omitempty"`
	// Database is set when the service is a database DokForge runs.
	Database *Database `json:"database,omitempty"`
	// Public is set when the database has a public port.
	Public *PublicAccess `json:"public,omitempty"`
	// VolumeBackup is how a service's volumes are backed up, if set.
	VolumeBackup *VolumeBackup `json:"volume_backup,omitempty"`
	// Drill is how a database's restore drills run; nil runs them daily.
	// See docs/adr/0042-restore-drills-and-pitr.md.
	Drill *DrillSettings `json:"drill,omitempty"`
	// LastDrill is a database's newest finished drill, if it had one.
	LastDrill *DrillSummary `json:"last_drill,omitempty"`
	// PITR is set when a Postgres database has point-in-time recovery on.
	PITR *PITRSettings `json:"pitr,omitempty"`
	// Failover is set once a Postgres database had a second copy on another
	// server. See docs/adr/0109-database-failover.md.
	Failover *Failover `json:"failover,omitempty"`
	standby  bool
	// Holes counts the known holes in the image it runs, once that was
	// scanned and while images are.
	Holes *HoleCounts `json:"holes,omitempty"`
	// QueryStats is set when a PostgreSQL or MariaDB database is started so
	// that it counts its statements; others always do. See
	// docs/adr/0100-database-overview.md.
	QueryStats bool `json:"query_stats,omitempty"`
	// RestoredFrom is set on a database a point-in-time restore made.
	RestoredFrom *RestoredFrom `json:"restored_from,omitempty"`
	// Moves are the service's newest move to another server, and older ones
	// that left something there. See docs/adr/0060-moving-a-service.md.
	Moves []Move `json:"moves,omitempty"`
	// Upgrades are a database's newest move to a newer version, or practice
	// of one, and older ones that left data behind. See
	// docs/adr/0119-database-care.md.
	Upgrades []Upgrade `json:"upgrades,omitempty"`
	// PasswordChangedAt is when DokForge last changed a database's password.
	PasswordChangedAt *time.Time `json:"password_changed_at,omitempty"`
	// PendingPasswords are new ones that the database was told to take, until
	// it is known whether it did.
	PendingPasswords map[string]string `json:"-"`
	// NeedsData is set while its next deploy must find its files on the
	// server, rather than begin with none.
	NeedsData bool `json:"-"`
	// Stack names the Compose stack that made the service, if one did.
	Stack string `json:"stack,omitempty"`
	// ReviewChanges is true when changes made to its settings in the
	// dashboard are held for review. See docs/adr/0065-reviewing-changes.md.
	ReviewChanges bool `json:"review_changes,omitempty"`
	// Held are the changes that wait to be deployed, if any do.
	Held *HeldView `json:"held,omitempty"`
	held *held
	// SecretKeys names the service's secrets. Their values are never shown.
	SecretKeys []string `json:"secret_keys,omitempty"`
	// Secrets are the secret variables, kept out of the API.
	Secrets map[string]string `json:"-"`
	// Resolved are the variables the container gets: references resolved,
	// secrets and DokForge's own added. Nil for a service not deployed since
	// environments came in; it then runs with Spec.Env.
	Resolved map[string]string `json:"-"`
	// projectID picks the data key its secrets are sealed with.
	projectID string
	// shared is true for the shared variables of an environment, which take
	// part in references as if they were a service's.
	shared bool
	// store is the outside secret store that shared variables come from, and
	// setHere names the secrets set by hand; see secretstores.go.
	store     *storeRow
	setHere   map[string]bool
	WasPlaced bool      `json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// WorkloadName is the name the service runs under on its node:
// <project>-<service> in production, <project>-<environment>-<service>
// elsewhere.
func (s Service) WorkloadName() string {
	return ReplicaWorkloadName(environmentPrefix(s.Project, s.Environment)+"-"+s.Name, s.Replica)
}

// Workload is the spec the node runs: named after the project, environment
// and service, with its variables resolved and its volumes scoped to the
// environment.
func (s Service) Workload() workload.Spec {
	w := s.Spec
	w.Name = s.WorkloadName()
	if s.Resolved != nil {
		w.Env = maps.Clone(s.Resolved)
	}
	w.Env = RuntimeEnv(w.Env, s.BuildVars)
	w.Volumes = nil
	prefix := environmentPrefix(s.Project, s.Environment)
	for _, v := range s.Spec.Volumes {
		v.Name = prefix + "-" + v.Name
		w.Volumes = append(w.Volumes, v)
	}
	return s.withFailover(s.withQueryStats(s.withPITR(s.withPublic(w))))
}

// Label names the service for people: project/service in production,
// project/environment/service elsewhere.
func (s Service) Label() string { return serviceLabel(s.Project, s.Environment, s.Name) }

func serviceLabel(project, env, name string) string {
	if environmentName(env) == DefaultEnvironment {
		return project + "/" + name
	}
	return project + "/" + env + "/" + name
}

var (
	projectNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,28}[a-z0-9])?$`)
	serviceNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)
)

// ValidProjectName reports whether name can name a project: a DNS label of
// at most 30 characters.
func ValidProjectName(name string) bool { return projectNameRe.MatchString(name) }

// ValidServiceName reports whether name can name a service: a DNS label of
// at most 32 characters, so project-service fits in 63.
func ValidServiceName(name string) bool { return serviceNameRe.MatchString(name) }

// NotRebuilt is a service a change left running an image built with its old
// variables.
type NotRebuilt struct {
	Service Service
	// Commit is what its image was built from, when known.
	Commit string
	Reason string
}

// Change lists the nodes whose desired state a store operation changed, so
// the caller can tell them.
type Change struct {
	Nodes []string
	// Rebuilt are the services the change queued a build for: it changed
	// their source, or what their builds get.
	Rebuilt []Service
	// Ended are the builds the change ended before they were done.
	Ended []EndedBuild
	// NotRebuilt are services whose builds would now get different
	// variables, which the change did not build again.
	NotRebuilt []NotRebuilt
}

// EndedBuild is a build that ended because something else took its place.
type EndedBuild struct {
	Service Service
	Build   Build
}

// Store holds the control plane's state.
type Store interface {
	// CountUsers returns how many accounts there are.
	CountUsers(ctx context.Context) (int, error)
	// CreateUser adds an account. With onlyFirst it fails with ErrConflict
	// unless there are no accounts yet, atomically.
	CreateUser(ctx context.Context, u User, onlyFirst bool) (User, error)
	// UserByEmail finds an account, ignoring the email's case.
	UserByEmail(ctx context.Context, email string) (User, error)
	UserByID(ctx context.Context, id string) (User, error)
	// ListUsers lists every member, the owner first, with when each was
	// last seen.
	ListUsers(ctx context.Context) ([]User, error)
	// UpdateMember changes a member's role and project limits. The owner
	// cannot be changed, and nobody becomes the owner.
	UpdateMember(ctx context.Context, id string, m MemberUpdate) (User, error)
	// SetMemberPassword replaces a member's password hash, ends their
	// sessions but keepSession and revokes their API tokens.
	SetMemberPassword(ctx context.Context, id, hash string, mustChange bool, keepSession []byte) (User, error)
	// DeleteUser removes a member; the owner cannot be removed.
	DeleteUser(ctx context.Context, id string) error
	TeamSettings(ctx context.Context) (TeamSettings, error)
	// SetTeamSettings saves the rules for every member. Turning on
	// RequireSSO ends the password sessions of everyone but the owner.
	SetTeamSettings(ctx context.Context, t TeamSettings, now time.Time) (TeamSettings, error)
	SSOProviders(ctx context.Context) ([]SSOProvider, error)
	SSOProvider(ctx context.Context, id string) (SSOProvider, error)
	SaveSSOProvider(ctx context.Context, p SSOProvider) error
	DeleteSSOProvider(ctx context.Context, id string) error
	// UserByIdentity finds the member an account at a provider is linked
	// to, recording its email and the time, or ErrNotFound.
	UserByIdentity(ctx context.Context, provider, subject, email string, now time.Time) (User, error)
	// LinkIdentity links an account at a provider to a member; ErrConflict
	// when it is linked already.
	LinkIdentity(ctx context.Context, id Identity) error
	ListIdentities(ctx context.Context, userID string) ([]Identity, error)
	UnlinkIdentities(ctx context.Context, userID, provider string) error
	AddPasskey(ctx context.Context, p Passkey) (Passkey, error)
	ListPasskeys(ctx context.Context, userID string) ([]Passkey, error)
	Passkey(ctx context.Context, id []byte) (Passkey, error)
	UsePasskey(ctx context.Context, id, credential []byte, now time.Time) error
	DeletePasskey(ctx context.Context, userID string, id []byte) error
	DeletePasskeys(ctx context.Context, userID string) error
	// SetPassword replaces an account's password hash and ends its sessions
	// and API tokens.
	SetPassword(ctx context.Context, email, hash string) (User, error)
	// EnableTOTP turns two-factor sign-in on with a secret, the step of the
	// code that confirmed it, and the hashes of new recovery codes. It
	// fails with ErrConflict when it is on already.
	EnableTOTP(ctx context.Context, userID string, secret []byte, step int64, recovery [][]byte) error
	// DisableTOTP turns two-factor sign-in off and drops recovery codes.
	DisableTOTP(ctx context.Context, userID string) error
	// UseTOTPStep records a code used for a 30-second step, and reports
	// false when a code for that step or a later one was used already.
	UseTOTPStep(ctx context.Context, userID string, step int64) (bool, error)
	// UseRecoveryCode removes a recovery code by its hash, and reports
	// whether it was there.
	UseRecoveryCode(ctx context.Context, userID string, hash []byte) (bool, error)
	// SetRecoveryCodes replaces an account's recovery codes.
	SetRecoveryCodes(ctx context.Context, userID string, hashes [][]byte) error
	CountRecoveryCodes(ctx context.Context, userID string) (int, error)
	CreateSession(ctx context.Context, sess Session) error
	// SessionUser returns the session with the given ID and its user, or
	// ErrNotFound if there is none or it has ended: past its expiry, or
	// unused for idle.
	SessionUser(ctx context.Context, id []byte, now time.Time, idle time.Duration) (User, Session, error)
	DeleteSession(ctx context.Context, id []byte) error
	// SessionAddresses returns the addresses the member with this email has
	// sessions from.
	SessionAddresses(ctx context.Context, email string) ([]string, error)
	CreateAPIToken(ctx context.Context, t APIToken) (APIToken, error)
	// TokenUser returns the API token with the given hash and its user, and
	// records its use.
	TokenUser(ctx context.Context, hash []byte, now time.Time) (User, APIToken, error)
	ListAPITokens(ctx context.Context, userID string) ([]APIToken, error)
	// DeleteAPIToken revokes one of a user's tokens.
	DeleteAPIToken(ctx context.Context, userID, id string) error
	// RenewAPIToken gives an app its next token for its renewal key.
	// ErrNotFound if the key does not work; ErrConflict, and the app is
	// signed out, if it is not the family's newest.
	RenewAPIToken(ctx context.Context, key, family []byte, client string, next Renewal, now time.Time) (APIToken, error)

	AddJoinToken(ctx context.Context, t JoinToken) error
	// EnrollNode consumes one use of the join token, creates the node and
	// places services waiting for one, as one step. It returns
	// ErrTokenRejected if the token is not usable.
	EnrollNode(ctx context.Context, tokenID, secret string, now time.Time, n Node) (Change, error)
	GetNode(ctx context.Context, id string) (Node, error)
	ListNodes(ctx context.Context) ([]Node, error)
	UpdateNodeInfo(ctx context.Context, id string, info NodeInfo) error
	// SetNodeMesh records a node's WireGuard key and endpoint; see
	// docs/adr/0016-mesh.md.
	SetNodeMesh(ctx context.Context, id, key, endpoint string, maxNodes int) ([]string, error)
	// NodeMesh returns a node's view of the mesh, after giving it networks.
	NodeMesh(ctx context.Context, id string) (MeshView, []string, error)
	// MeshNeighbours returns the nodes that share an environment with one.
	MeshNeighbours(ctx context.Context, id string) ([]string, error)
	// RefreshResolved resolves every environment's variables again.
	RefreshResolved(ctx context.Context, reason string, now time.Time) (Change, error)
	// BumpGeneration raises a node's generation by one and returns it.
	BumpGeneration(ctx context.Context, id string) (uint64, error)
	// DeleteNode removes a node and re-places the services it ran where
	// that is safe. It refuses while there are files on it that how does not
	// name.
	DeleteNode(ctx context.Context, id string, how NodeRemoval) (Change, error)
	// NodeFiles lists the services whose files are only on a node.
	NodeFiles(ctx context.Context, id string) ([]StayingFiles, error)
	// LeftDatabases lists the deleted databases of an environment whose files
	// are still on a server, the newest first.
	LeftDatabases(ctx context.Context, project, env string) ([]LeftDatabase, error)
	// UseLeftDatabase makes a database named name, or as it was named, on the
	// files that a deleted one left. nodeID says where they are, if its server
	// was removed since.
	UseLeftDatabase(ctx context.Context, project, env, id, name, nodeID string, now time.Time) (Service, Change, error)
	// SaveAddresses records where a node's workloads are reached, by workload,
	// in place of what it said before.
	SaveAddresses(ctx context.Context, nodeID string, addresses map[string]string) error
	// Addresses returns where workloads were reached last, by node and
	// workload.
	Addresses(ctx context.Context) (map[string]map[string]string, error)
	// NodeServices returns a node and the services placed on it.
	NodeServices(ctx context.Context, id string) (Node, []Service, error)

	// CreateProject makes a project with its production environment.
	CreateProject(ctx context.Context, name string, now time.Time) (Project, error)
	ListProjects(ctx context.Context) ([]Project, error)
	// DeleteProject removes a project with its services, which must be as
	// many as the caller expects: 0 for an empty project. It is ErrConflict
	// when it has more or fewer, previews, or a service being moved.
	DeleteProject(ctx context.Context, name string, services int) (Change, error)

	// CreateEnvironment makes an environment, empty or a copy of from.
	CreateEnvironment(ctx context.Context, project, name, from string, now time.Time) (EnvironmentCopy, error)
	// DeleteEnvironment removes an environment and its services; production
	// cannot be removed. For a preview, the result's Preview is set.
	DeleteEnvironment(ctx context.Context, project, name string) (Environment, Change, error)

	// SetPreviewSettings turns previews on for a project, or off if settings
	// is nil; turning them off fails with ErrConflict while it has some.
	SetPreviewSettings(ctx context.Context, project string, settings *PreviewSettings) (Project, error)
	// RecordSkip records a push that did not build a service, for the
	// timeline.
	RecordSkip(ctx context.Context, serviceID string, p SkippedPush, now time.Time) error
	// SetSource changes what a service is built from and queues the build
	// given, keeping the rest of the service. It runs what it ran until that
	// build is done.
	SetSource(ctx context.Context, project, env, name string, src SourceChange, now time.Time) (Service, Change, error)
	// SetWatch changes the paths a service watches, building nothing.
	SetWatch(ctx context.Context, project, env, name string, watch []string, now time.Time) (Service, error)
	// SetCIGate turns waiting for CI on or off for a service built from git,
	// building nothing. A timeout of zero keeps the one it has.
	SetCIGate(ctx context.Context, project, env, name string, wait bool, timeout, minWait time.Duration, now time.Time) (Service, error)
	// WaitingBuilds returns the builds held until CI passes, oldest first.
	WaitingBuilds(ctx context.Context) ([]WaitingBuild, error)
	// SetCIState records what was last learned about a waiting build.
	SetCIState(ctx context.Context, serviceID string, number int, st CIState) error
	// MarkCIDue makes the builds waiting on a commit of a repository due, and
	// returns how many there are.
	MarkCIDue(ctx context.Context, repository, commit string, now time.Time) (int, error)
	// ReleaseBuild gives a waiting build to a builder, as CI passed; ok is
	// false if it no longer waits.
	ReleaseBuild(ctx context.Context, serviceID string, number int, now time.Time) (b Build, change Change, ok bool, err error)
	// FailCIBuild ends a waiting build without building it; ok is false if it
	// no longer waits.
	FailCIBuild(ctx context.Context, serviceID string, number int, message, url string, now time.Time) (bool, error)
	// SyncPreview makes or updates a preview.
	SyncPreview(ctx context.Context, req PreviewRequest, now time.Time) (PreviewSync, error)
	// ListPreviews returns a project's previews, or all if project is empty.
	ListPreviews(ctx context.Context, project string) ([]Preview, error)
	// GetPreview returns the preview that is environment env of project.
	GetPreview(ctx context.Context, project, env string) (Preview, error)
	// PreviewByPR returns a pull request's preview; ErrNotFound if none.
	PreviewByPR(ctx context.Context, project, repository string, pr int) (Preview, error)
	// PreviewsOfBranch returns the previews of a repository's branch, in
	// every project if project is empty.
	PreviewsOfBranch(ctx context.Context, project, repository, branch string) ([]Preview, error)
	// ExpiredPreviews returns the previews that expired by now.
	ExpiredPreviews(ctx context.Context, now time.Time) ([]Preview, error)
	// SetPreviewComment records a preview's pull request comment.
	SetPreviewComment(ctx context.Context, project, env string, id int64) error

	// The methods below address a service by project, environment and name;
	// an empty environment is production.

	// PutService creates or replaces a service with its options and places
	// it. The options replace the service's previous ones; its secrets are
	// kept.
	PutService(ctx context.Context, project, env string, spec workload.Spec, opts ServiceOptions, now time.Time) (Service, Change, error)
	// DeleteService removes a service; ErrConflict if others refer to it.
	DeleteService(ctx context.Context, project, env, name string) (Change, error)
	// ListServices lists the services of an environment of a project, of
	// every environment if env is empty, or of every project if project is
	// empty too.
	ListServices(ctx context.Context, project, env string) ([]Service, error)
	// ServicesForPush returns the services of a project, or of every project
	// if project is empty, outside previews, that build a repository's
	// branch. Repositories match without regard to case.
	ServicesForPush(ctx context.Context, project, repository, branch string) ([]Service, error)

	// PutStack creates or replaces a stack by environment and name.
	PutStack(ctx context.Context, st Stack, now time.Time) (Stack, error)
	// GetStack returns one stack, or ErrNotFound.
	GetStack(ctx context.Context, project, env, name string) (Stack, error)
	// ListStacks lists the stacks of an environment, or of every
	// environment of the project if env is empty.
	ListStacks(ctx context.Context, project, env string) ([]Stack, error)
	// StacksForPush returns the stacks, outside previews, whose file is in
	// a repository's branch, of a project or of every project if project is
	// empty.
	StacksForPush(ctx context.Context, project, repository, branch string) ([]Stack, error)
	// UploadsInUse returns the digests of the uploaded sources still
	// needed: named by a stack, being built, or last built by a service.
	UploadsInUse(ctx context.Context) ([]string, error)
	// PreviewUpdate says what an update from a template would change in a
	// service, and UpdateFromTemplate makes it and deploys the service.
	PreviewUpdate(ctx context.Context, project, env, name string, u SpecUpdate) (UpdateChanges, error)
	UpdateFromTemplate(ctx context.Context, project, env, name, message string, u SpecUpdate, now time.Time) (Service, Change, error)
	// DeleteStack removes a stack; its services stay, made by no stack.
	DeleteStack(ctx context.Context, project, env, name string) error

	// ListDeploys returns a service's deploys, newest first, at most limit.
	ListDeploys(ctx context.Context, project, env, name string, limit int) ([]Deploy, error)
	// DeployRecords and BackupRecords return the deploys, and the backups,
	// restores and drills, of several projects, newest first.
	DeployRecords(ctx context.Context, f RecordFilter) ([]DeployRecord, error)
	BackupRecords(ctx context.Context, f RecordFilter) ([]BackupRecord, error)
	// NewestBackups returns the newest backup that succeeded and the newest
	// that failed of every service of some projects.
	NewestBackups(ctx context.Context, projects []string) ([]BackupRecord, error)
	// Timeline returns what changed and what broke in a project, or on a
	// server, newest first.
	Timeline(ctx context.Context, f TimelineFilter) ([]TimelineEvent, error)

	// Cloud servers, DNS records and wildcard certificates (ADR-044).
	CloudTokens(ctx context.Context) ([]CloudToken, error)
	CloudToken(ctx context.Context, provider string) (string, error)
	SaveCloudToken(ctx context.Context, provider, token string, now time.Time) error
	DeleteCloudToken(ctx context.Context, provider string) error
	AddCloudServer(ctx context.Context, c CloudServer) error
	UpdateCloudServer(ctx context.Context, c CloudServer, now time.Time) error
	CloudServers(ctx context.Context) ([]CloudServer, error)
	CloudServer(ctx context.Context, id string) (CloudServer, error)
	DeleteCloudServer(ctx context.Context, id string) error
	DNSToken(ctx context.Context) (string, time.Time, error)
	SaveDNSToken(ctx context.Context, token string, now time.Time) error
	DeleteDNSToken(ctx context.Context) error
	DNSRecords(ctx context.Context) ([]DNSRecord, error)
	SaveDNSRecord(ctx context.Context, r DNSRecord) error
	DeleteDNSRecord(ctx context.Context, r DNSRecord) error
	PublicHosts(ctx context.Context) ([]PublicHost, error)
	// SetDomainCloudflare says whether a domain goes through Cloudflare's
	// proxy, and whether that may store its answers (ADR-087).
	SetDomainCloudflare(ctx context.Context, project, host string, ch CloudflareChange) (Change, error)
	CachedHosts(ctx context.Context) ([]CachedHost, error)
	CacheCleared(ctx context.Context, hosts []CachedHost, now time.Time, again *time.Time) error
	// ReplaceDNSRecords stores a host's records after all of them changed.
	ReplaceDNSRecords(ctx context.Context, host string, records []DNSRecord) error
	// SwitchDomain has a domain lead to DokForge on a server although the
	// other platform there still has it, or to that one again.
	SwitchDomain(ctx context.Context, nodeID, host string, here bool) (Change, error)
	// SetOrigin records what a service was at the other platform on its
	// server, and OriginOf returns it, or ErrNotFound.
	SetOrigin(ctx context.Context, serviceID string, o Origin, now time.Time) error
	OriginOf(ctx context.Context, serviceID string) (Origin, error)
	// OriginsOn returns those on a node by the service's ID. SetCopied
	// records that the data came over, and what of it did not.
	OriginsOn(ctx context.Context, nodeID string) (map[string]Origin, error)
	SetCopied(ctx context.Context, serviceID, note string, now time.Time) error
	// AddOldMove records that apps move over from the other platform on a
	// node, of which there is one at a time, and SaveOldMove how that goes.
	// OldMoves are a node's, newest first; with no node, all that go on.
	AddOldMove(ctx context.Context, m OldMove) (OldMove, error)
	SaveOldMove(ctx context.Context, m OldMove) error
	OldMoves(ctx context.Context, nodeID string) ([]OldMove, error)
	Tunnels(ctx context.Context) ([]Tunnel, error)
	AddTunnel(ctx context.Context, t Tunnel) error
	RemoveTunnel(ctx context.Context, nodeID string) error
	DeleteTunnel(ctx context.Context, tunnelID string) error
	// SetNodeDashboard stores the domain a server serves the dashboard at.
	SetNodeDashboard(ctx context.Context, nodeID, domain string) error
	Dashboards(ctx context.Context) (map[string]string, error)
	// PanelAddresses are the dashboard's domains besides the one it was
	// installed with.
	PanelAddresses(ctx context.Context) ([]PanelAddress, error)
	AddPanelAddress(ctx context.Context, domain string, now time.Time) error
	SetMainPanelAddress(ctx context.Context, domain string) error
	// PromotePanelAddress makes a domain that waits to be the main one that,
	// and reports whether it still waited.
	PromotePanelAddress(ctx context.Context, domain string) (bool, error)
	DeletePanelAddress(ctx context.Context, domain string) error
	// SetDomainRules replaces the redirects, basic auth and response headers
	// of a domain of a service in project.
	SetDomainRules(ctx context.Context, project, host string, rules EdgeRules, now time.Time) (Service, Change, error)
	// SetSleep sets after how many minutes without a visitor a service
	// sleeps, 0 for never.
	SetSleep(ctx context.Context, project, env, name string, minutes int, now time.Time) (Service, Change, error)
	// SetMaintenance turns a service's maintenance mode on or off.
	SetMaintenance(ctx context.Context, project, env, name string, c MaintenanceChange, now time.Time) (Service, Change, error)
	NodeAddresses(ctx context.Context) (map[string]NodeAddress, error)
	WildcardCerts(ctx context.Context) ([]WildcardCert, error)
	AddWildcardCert(ctx context.Context, name string, auto bool, now time.Time) error
	DeleteWildcardCert(ctx context.Context, name string) error
	SaveWildcardCert(ctx context.Context, name, certPEM, keyPEM string, notAfter, now time.Time) error
	FailWildcardCert(ctx context.Context, name, message string, next time.Time) error
	RetryWildcardCert(ctx context.Context, name string) error
	PreviewDomains(ctx context.Context) ([]string, error)
	ACMEAccountKey(ctx context.Context, newKey func() ([]byte, error), now time.Time) (string, error)
	// GetDeploy returns one deploy, or ErrNotFound.
	GetDeploy(ctx context.Context, project, env, name string, number int) (Deploy, error)
	// LastGoodDeploy returns the newest deploy before a number that
	// succeeded, or ErrNotFound.
	LastGoodDeploy(ctx context.Context, project, env, name string, before int) (Deploy, error)
	// Rollback makes a new deploy with the spec of deploy to, or of the
	// newest succeeded deploy before the latest one if to is 0.
	Rollback(ctx context.Context, project, env, name string, to int, now time.Time) (Service, Change, error)
	// Redeploy makes a new deploy of a service's current spec, as a
	// restart: fresh containers, health-checked.
	Redeploy(ctx context.Context, project, env, name string, now time.Time) (Service, Change, error)
	// SetEnv changes a service's variables and secrets, keeping the rest of
	// it, and deploys the change.
	SetEnv(ctx context.Context, project, env, name string, change EnvChange, now time.Time) (Service, Change, error)
	// GetShared returns the variables every service of an environment can
	// refer to; SetShared changes them, and deploys the services that do.
	// SharedService has them as a service would, with the secrets' values: it
	// never leaves dokd but in an export that asks for secrets.
	SharedService(ctx context.Context, project, env string) (Service, error)
	GetShared(ctx context.Context, project, env string) (SharedVariables, error)
	SetShared(ctx context.Context, project, env string, change EnvChange, now time.Time) (SharedVariables, Change, error)
	// SetSecretStore has an environment's shared secrets come from an outside
	// store, which had found; SyncSecretStore takes over what the store has
	// now, and deploys the services that use what changed. SecretStoreFailed
	// records that it could not be read. RemoveSecretStore ends it: what it
	// had stays, as secrets set by hand.
	SetSecretStore(ctx context.Context, project, env string, store SecretStore, c StoreCredentials, found map[string]string, now time.Time) (StoreSync, error)
	SyncSecretStore(ctx context.Context, project, env string, store SecretStore, found map[string]string, now time.Time) (StoreSync, error)
	SecretStoreFailed(ctx context.Context, project, env, why string, now time.Time) error
	RemoveSecretStore(ctx context.Context, project, env string) (SharedVariables, error)
	// StartFailover gives a Postgres database a second copy on another
	// server, AdvanceFailover takes it to the next stage, and StopFailover
	// has it run alone again. SetFailoverMain records where the main copy is
	// now, and ReplaceFailover gives a lost server's part to another one.
	// Failovers returns the databases that have a second copy, and
	// NodeFailovers those a node has a part in. See
	// docs/adr/0109-database-failover.md.
	StartFailover(ctx context.Context, project, env, name string, want FailoverServers, codename string, away []string, now time.Time) (Service, Change, error)
	AdvanceFailover(ctx context.Context, svc Service, to FailoverStage, now time.Time) (Service, Change, error)
	StopFailover(ctx context.Context, project, env, name, message string, now time.Time) (Service, Change, error)
	SetFailoverMain(ctx context.Context, svc Service, nodeID string, timeline int64, now time.Time) (out Service, change Change, moved bool, err error)
	ReplaceFailover(ctx context.Context, project, env, name, lost, to string, away []string, now time.Time) (Service, Change, error)
	Failovers(ctx context.Context) ([]Service, error)
	NodeFailovers(ctx context.Context, nodeID string) ([]Service, error)
	// SecretStoreOf returns an environment's store with its credentials, and
	// SecretStores all of them, the longest unread first.
	SecretStoreOf(ctx context.Context, project, env string) (StoreToSync, error)
	SecretStores(ctx context.Context) ([]StoreToSync, error)
	// HeldChanges returns the changes that wait to be deployed. With check it
	// tries deploying them, and says what that would do and what fails.
	HeldChanges(ctx context.Context, project, env string, check bool, now time.Time) (HeldChanges, error)
	// DeployHeld deploys everything that waits, or nothing if any of it
	// fails. A revision that is not the current one is refused.
	DeployHeld(ctx context.Context, project, env, revision, message string, now time.Time) (HeldChanges, Change, error)
	// DiscardHeld forgets changes that wait, and returns what is left.
	DiscardHeld(ctx context.Context, project, env string, d Discard) (HeldChanges, error)
	// SetReviewChanges says whether an environment holds changes for review.
	SetReviewChanges(ctx context.Context, project, env string, on bool) error
	// CompareEnvironments says what from has that to does not.
	CompareEnvironments(ctx context.Context, project, from, to string) (Comparison, error)
	// CopyChanges makes some of that in to, or all of it if any fails. What
	// changes a service waits for review if it may; a new one starts.
	CopyChanges(ctx context.Context, project, to string, req CopyRequest, now time.Time) (CopiedChanges, error)
	// DuplicateService makes a new service of the same environment with the
	// settings, variables and secrets of another, and none of its data.
	DuplicateService(ctx context.Context, project, env, from, name string, now time.Time) (ServiceCopy, error)
	// PendingDeploys returns the services on a node whose latest deploy is
	// pending.
	PendingDeploys(ctx context.Context, nodeID string) ([]Service, error)
	// FinishDeploy marks a pending deploy succeeded or failed. A failed
	// deploy that is still the service's latest rolls the service back to
	// its newest succeeded deploy, if it has one.
	FinishDeploy(ctx context.Context, serviceID string, number int, status DeployStatus, message string, now time.Time) (DeployOutcome, error)
	// FinishPreDeploy records how a pending deploy's pre-deploy command
	// ended, with the end of its output; false if it was already recorded or
	// the deploy is no longer pending. See
	// docs/adr/0048-pre-deploy-command.md.
	FinishPreDeploy(ctx context.Context, serviceID string, number int, status PreDeployStatus, output string) (bool, error)
	// WaitingDeploys lists the services with a pending deploy that names
	// others to wait for, whether or not it still waits.
	WaitingDeploys(ctx context.Context) ([]Service, error)
	// ScanSettings say whether images are looked at for known holes, and
	// what stops a deploy. See docs/adr/0107-image-scanning.md.
	ScanSettings(ctx context.Context) (ScanSettings, error)
	SetScanSettings(ctx context.Context, in ScanSettings, now time.Time) error
	// ScanGates lists the services whose pending deploy waits for a look at
	// its image, or was stopped by one and has not ended yet.
	ScanGates(ctx context.Context) ([]Service, error)
	// SettleScanGate records what a pending deploy's look came to. It
	// returns false if the deploy no longer waits for one.
	SettleScanGate(ctx context.Context, serviceID string, number int, to ScanGate) (bool, error)
	// DueScans lists the services that run an image nobody looked at since
	// done, or since failed if that look failed, the longest ago first.
	DueScans(ctx context.Context, done, failed time.Time) ([]Service, error)
	// LastImageScan returns the newest look at a service's image that
	// succeeded.
	LastImageScan(ctx context.Context, serviceID string) (ImageScan, error)
	// SaveImageScan records a look at the image of a deploy; with an error
	// it says only that the look failed. It returns the scan with the
	// accepted holes marked.
	SaveImageScan(ctx context.Context, serviceID string, i ImageScan) (ImageScan, error)
	// ImageScan returns what was found in the image of a deploy, or of the
	// newest one that ran and was looked at if deploy is 0.
	ImageScan(ctx context.Context, project, env, name string, deploy int) (ImageScan, error)
	// ImageScans returns the newest look at the image each service runs.
	ImageScans(ctx context.Context) ([]ServiceScan, error)
	// AcceptHoles says that a service lives with some holes, or no longer.
	AcceptHoles(ctx context.Context, project, env, name string, holes []string, accept bool, now time.Time) error
	// PreDeployRunners lists the servers handed a command that has not
	// finished.
	PreDeployRunners(ctx context.Context) ([]PreDeployRunner, error)
	// SetPreDeployRunner records the server and replica handed a pending
	// deploy's command, or with "" that none has it. It does nothing, and
	// returns false, unless the server recorded so far is from.
	SetPreDeployRunner(ctx context.Context, serviceID string, number int, from, to string, replica int) (bool, error)
	// GetPreDeployLog returns what a deploy's pre-deploy command did.
	GetPreDeployLog(ctx context.Context, project, env, name string, number int) (PreDeployLog, error)
	// SaveDeployOutput keeps what the container of a failed deploy wrote, and
	// GetDeployOutput returns it.
	SaveDeployOutput(ctx context.Context, serviceID string, number int, output string) error
	GetDeployOutput(ctx context.Context, project, env, name string, number int) (DeployOutput, error)
	// SetPreDeploy sets or, with nil, removes a service's pre-deploy command
	// and deploys the change.
	SetPreDeploy(ctx context.Context, project, env, name string, p *workload.PreDeploy, now time.Time) (Service, Change, error)
	// SetServiceDomain adds a domain to a service, or changes the port of
	// one it has; the rest of the service, and of the domain, stays.
	SetServiceDomain(ctx context.Context, project, env, name string, d Domain, now time.Time) (Service, Change, error)
	// RemoveServiceDomain takes a domain, and its rules, off a service.
	RemoveServiceDomain(ctx context.Context, project, env, name, host string, now time.Time) (Service, Change, error)
	// SetImage makes a service that is neither built nor a database run
	// another image, and deploys it.
	SetImage(ctx context.Context, project, env, name, image string, now time.Time) (Service, Change, error)
	// ChangeSettings changes how a service's container runs; what the
	// change leaves out stays.
	ChangeSettings(ctx context.Context, project, env, name string, ch SettingsChange, now time.Time) (Service, Change, error)
	// SetFile adds a config file to a service or replaces its content, which
	// is kept as one of its variables, or as a secret.
	SetFile(ctx context.Context, project, env, name string, f FileChange, now time.Time) (Service, Change, error)
	// RemoveFile takes a config file and its content off a service.
	RemoveFile(ctx context.Context, project, env, name, path string, now time.Time) (Service, Change, error)

	// GetService returns one service.
	GetService(ctx context.Context, project, env, name string) (Service, error)
	// SetBuilder makes a node a builder with the given limits, or stops it
	// being one if settings is nil. A node that runs services built from git
	// cannot stop.
	SetBuilder(ctx context.Context, nodeID string, settings *BuilderSettings) (Node, Change, error)
	// DeployImage deploys a service with a version of its image that was
	// looked up, even if it runs that one already.
	DeployImage(ctx context.Context, project, env, name string, v ImageVersion, now time.Time) (Service, Change, error)
	// DeployLink returns a service's deploy link, or nil.
	DeployLink(ctx context.Context, project, env, name string) (*DeployLink, error)
	// NewDeployLink gives a service a deploy link in place of any it had.
	NewDeployLink(ctx context.Context, project, env, name string, now time.Time) (DeployLink, error)
	DeleteDeployLink(ctx context.Context, project, env, name string) error
	// ServiceByDeployLink returns the service a link's ID belongs to, and
	// the link, whose secret the caller compares.
	ServiceByDeployLink(ctx context.Context, linkID string) (Service, DeployLink, error)
	// DeployLinkUsed notes that a link deployed its service.
	DeployLinkUsed(ctx context.Context, linkID string, now time.Time) error
	// GitToken returns a service's git token for the repository it is built
	// from, or "". A token goes to no other repository than the one it was
	// given for, also when that changed a moment ago.
	GitToken(ctx context.Context, serviceID, repository string) (string, error)
	// Webhook returns a service's webhook ID and secret.
	Webhook(ctx context.Context, serviceID string) (id, secret string, err error)
	// ServiceByWebhook returns the service built from git with a webhook ID,
	// and the webhook's secret.
	ServiceByWebhook(ctx context.Context, webhookID string) (Service, string, error)
	// QueueBuild queues a build of a service built from git, canceling any
	// build of it still to finish.
	QueueBuild(ctx context.Context, serviceID string, req BuildRequest, now time.Time) (Build, Change, error)
	// ListBuilds returns a service's builds without their logs, newest
	// first, at most limit.
	ListBuilds(ctx context.Context, project, env, name string, limit int) ([]Build, error)
	// GetBuild returns one build with its log.
	GetBuild(ctx context.Context, project, env, name string, number int) (Build, error)
	// CancelBuild ends a build that has not finished; ErrConflict if it has.
	CancelBuild(ctx context.Context, project, env, name string, number int, now time.Time) (Service, Build, Change, error)
	// SweepBuilds ends the builds that do not end by themselves, and moves
	// those whose builder is gone.
	SweepBuilds(ctx context.Context, offline OfflineBuilders, now time.Time) ([]SweptBuild, error)
	// SetBuildTimeout sets how long a build of a service may take; zero is
	// the default.
	SetBuildTimeout(ctx context.Context, project, env, name string, timeout time.Duration, now time.Time) (Service, error)
	// BuildForDeploy returns the build that made a deploy.
	BuildForDeploy(ctx context.Context, serviceID string, deploy int) (Build, error)
	// SupersededBuilds returns the builds whose deploys a deploy took the
	// place of before they were done.
	SupersededBuilds(ctx context.Context, serviceID string, deploy int) ([]Build, error)
	// BuildGitHubDeployment returns the GitHub deployment recorded for a
	// build, or 0.
	BuildGitHubDeployment(ctx context.Context, serviceID string, number int) (int64, error)
	// ActiveBuilds returns the running and the oldest queued builds of a
	// node, MaxJobsSent at most.
	ActiveBuilds(ctx context.Context, nodeID string) ([]BuildJob, error)
	// BuildNodes returns the builder that made each of images that DokForge
	// built, by image. Images without a known builder are left out.
	BuildNodes(ctx context.Context, images []string) (map[string]string, error)
	// RegistryKeep returns the images built on a builder that services use
	// now, which its registry keeps past retention.
	RegistryKeep(ctx context.Context, nodeID string) ([]string, error)
	// WorkloadNames returns the workload of every service.
	WorkloadNames(ctx context.Context) ([]string, error)
	// RecentDeployImages returns the images of the services' newest deploys
	// and of their last KeepDeploys that succeeded.
	RecentDeployImages(ctx context.Context, serviceIDs []string) ([]string, error)
	// DeployedImages returns the images deploys have named, besides those
	// DokForge built: the MaxKnownImages newest.
	DeployedImages(ctx context.Context) ([]string, error)
	// PruneDeployedImages forgets images that no service has used for
	// ForgetImages.
	PruneDeployedImages(ctx context.Context, now time.Time) error
	// BuildToken returns the service's git token, or "", and the repository
	// of an active build of a service on the node; ErrNotFound if there is
	// no such build.
	BuildToken(ctx context.Context, nodeID, workloadName string, number int) (token, repository string, err error)
	// BuildValues returns the variables of a build on the node that is queued
	// or running; ErrNotFound if it has no such build.
	BuildValues(ctx context.Context, nodeID, workloadName string, number int) (BuildValues, error)
	// BuildUpload returns the digest of the uploaded source a build on the
	// node, queued or running, builds; ErrNotFound if there is no such
	// build or it is built from git.
	BuildUpload(ctx context.Context, nodeID, workloadName string, number int) (string, error)
	// AISettings returns the AI provider diagnosis uses, or ErrNotFound.
	AISettings(ctx context.Context) (AISettings, error)
	// SaveAISettings sets the AI provider; an empty API key keeps the
	// stored one.
	SaveAISettings(ctx context.Context, a AISettings, now time.Time) (AISettings, error)
	DeleteAISettings(ctx context.Context) error
	// CreateDiagnosis records a diagnosis that is starting. A service has
	// at most MaxRunningDiagnoses running: ErrConflict past that.
	CreateDiagnosis(ctx context.Context, project, env, name string, subject DiagnosisSubject, subjectNumber int, by string, now time.Time) (Diagnosis, error)
	// FinishDiagnosis records how a running diagnosis ended.
	FinishDiagnosis(ctx context.Context, project, env, name string, number int, out DiagnosisOutcome, now time.Time) error
	// FailStaleDiagnoses fails running diagnoses created before a time,
	// which dokd stopped before finishing.
	FailStaleDiagnoses(ctx context.Context, before, now time.Time) (int, error)
	// ListDiagnoses returns a service's diagnoses, newest first, without
	// their prompts.
	ListDiagnoses(ctx context.Context, project, env, name string, limit int) ([]Diagnosis, error)
	GetDiagnosis(ctx context.Context, project, env, name string, number int) (Diagnosis, error)
	// SaveMetrics stores a node's samples and its workloads'.
	SaveMetrics(ctx context.Context, nodeID string, nodes []NodeSample, workloads []WorkloadSample) error
	// NodeMetrics and WorkloadMetrics return points from a time on, one a
	// step.
	NodeMetrics(ctx context.Context, nodeID string, from time.Time, step time.Duration) ([]MetricPoint, error)
	// WorkloadMetrics sums the workloads' resource use: a service's
	// replicas.
	WorkloadMetrics(ctx context.Context, workloads []string, from time.Time, step time.Duration) ([]MetricPoint, error)
	// RecentNodeSamples returns each node's newest sample since a time.
	RecentNodeSamples(ctx context.Context, since time.Time) (map[string]NodeSample, error)
	// NodeCapacities returns what each node has and what its services may
	// use of it.
	NodeCapacities(ctx context.Context) (map[string]NodeCapacity, error)
	// WorkloadUsage returns what a service's replicas used since a time.
	WorkloadUsage(ctx context.Context, workloads []string, since time.Time) (WorkloadUsage, error)
	// RecentWorkloadSamples returns every workload sample since a time, by
	// workload, oldest first.
	RecentWorkloadSamples(ctx context.Context, since time.Time) ([]WorkloadSample, error)
	// SaveTraffic stores the requests a node counted, a minute each.
	SaveTraffic(ctx context.Context, nodeID string, samples []TrafficSample) error
	// Traffic returns workloads' requests since a time, added up over each
	// step, oldest first. Steps without requests are left out.
	Traffic(ctx context.Context, workloads []string, from time.Time, step time.Duration) ([]TrafficSample, error)
	// SaveLinks stores what the workloads of a node sent others, a minute
	// each.
	SaveLinks(ctx context.Context, nodeID string, samples []LinkSample) error
	// Links returns what workloads sent each other since a time, added up
	// over each step, oldest first.
	Links(ctx context.Context, workloads []string, from time.Time, step time.Duration) ([]LinkSample, error)
	// RecentRequests returns how many requests every workload got since a
	// time.
	RecentRequests(ctx context.Context, since time.Time) ([]RequestSample, error)
	// AppendAudit adds an entry to the audit log, giving it its number,
	// time (as given) and hash.
	AppendAudit(ctx context.Context, e AuditEntry) (AuditEntry, error)
	// ListAudit returns audit entries, newest first.
	ListAudit(ctx context.Context, f AuditFilter) ([]AuditEntry, error)
	// VerifyAudit checks the audit log's hash chain.
	VerifyAudit(ctx context.Context) (AuditCheck, error)
	// AuditRetention is how many days audit entries are kept; 0 is for good.
	AuditRetention(ctx context.Context) (int, error)
	SetAuditRetention(ctx context.Context, days int) error
	// PruneAudit deletes audit entries past the retention, as of now, and
	// returns how many.
	PruneAudit(ctx context.Context, now time.Time) (int64, error)
	// PruneMetrics deletes samples, and counts of requests, from before a
	// time, and makes one of each hour before minutes.
	PruneMetrics(ctx context.Context, before, minutes time.Time) error
	// CreateAlertChannel adds a channel; ErrConflict past MaxAlertChannels.
	CreateAlertChannel(ctx context.Context, c AlertChannel, now time.Time) (AlertChannel, error)
	ListAlertChannels(ctx context.Context) ([]AlertChannel, error)
	DeleteAlertChannel(ctx context.Context, id string) error
	// SetAlertChannelRules sets the rules a channel gets; nil is every rule.
	SetAlertChannelRules(ctx context.Context, id string, rules []string) error
	// SMTPSettings returns the server alert emails go through, or
	// ErrNotFound.
	SMTPSettings(ctx context.Context) (SMTPSettings, error)
	// SaveSMTPSettings sets it; an empty password keeps the stored one.
	SaveSMTPSettings(ctx context.Context, s SMTPSettings, now time.Time) (SMTPSettings, error)
	DeleteSMTPSettings(ctx context.Context) error
	// LogSettings returns how servers store logs, the defaults if unset.
	LogSettings(ctx context.Context) (LogSettings, error)
	SaveLogSettings(ctx context.Context, l LogSettings, now time.Time) error
	// CreateLogDrain adds a drain; ErrConflict past MaxLogDrains.
	CreateLogDrain(ctx context.Context, d LogDrain, now time.Time) (LogDrain, error)
	ListLogDrains(ctx context.Context) ([]LogDrain, error)
	DeleteLogDrain(ctx context.Context, id string) error
	// RecordAlertDelivery notes when a channel was last sent to, and the
	// error if that failed.
	RecordAlertDelivery(ctx context.Context, id string, at time.Time, sendErr string) error
	// AlertRules returns what was changed for everyone, by rule; other
	// rules have their built-in values.
	AlertRules(ctx context.Context) (map[string]AlertRuleSetting, error)
	// SetAlertRule replaces what was changed for a rule; an empty setting
	// forgets it.
	SetAlertRule(ctx context.Context, r AlertRuleSetting) error
	// ProjectAlertRules returns what projects changed, by project and then
	// rule; an empty project means every one.
	ProjectAlertRules(ctx context.Context, project string) (map[string]map[string]AlertRuleSetting, error)
	// SetProjectAlertRule replaces what a project changed for a rule; an
	// empty setting forgets it.
	SetProjectAlertRule(ctx context.Context, project string, r AlertRuleSetting) error
	// FireAlert records that a rule's condition holds for a key, unless it
	// already fires for it; created tells which. The targets are told of a
	// new one after AlertHold, or once ReleaseAlert is called.
	FireAlert(ctx context.Context, a Alert, now time.Time, to ...AlertTarget) (alert Alert, created bool, err error)
	// ReleaseAlert lets a new alert's messages go, saying whether the AI
	// looks into it.
	ReleaseAlert(ctx context.Context, id int64, investigating bool, now time.Time) error
	// ResolveAlert records that a firing alert's condition ended, and has
	// the targets told. Nobody is told any more that it fires.
	ResolveAlert(ctx context.Context, id int64, now time.Time, to ...AlertTarget) (Alert, bool, error)
	// DueAlerts returns the messages to send now, oldest first, but those to
	// the targets that are busy.
	DueAlerts(ctx context.Context, busy []string, now time.Time) ([]AlertDelivery, error)
	// AlertArrived records that a target got its message.
	AlertArrived(ctx context.Context, delivery int64, now time.Time) error
	// AlertFailed records that it did not, and when to try again; nil gives
	// it up.
	AlertFailed(ctx context.Context, delivery int64, reason string, next *time.Time) error
	// ListAlerts returns firing alerts, then resolved ones, newest first.
	// Unless projects is nil, those of other projects are left out: see
	// User.OnlyProjects. One without a project, about a server, is for
	// everyone.
	ListAlerts(ctx context.Context, firingOnly bool, projects []string, limit int) ([]Alert, error)
	// PruneHistory removes old logs, builds, deploys, diagnoses and plans,
	// and returns how many of each, by name.
	PruneHistory(ctx context.Context, now time.Time) (map[string]int64, error)
	// PruneAlerts deletes alerts resolved before a time.
	PruneAlerts(ctx context.Context, before time.Time) error
	// HomePanels is how Home is arranged for members who have not arranged
	// theirs; none is the usual order.
	HomePanels(ctx context.Context) ([]HomePanel, error)
	SetHomePanels(ctx context.Context, p []HomePanel, now time.Time) error
	// Brand returns the name and look the team gives its dashboard.
	Brand(ctx context.Context) (Brand, error)
	// SetBrand saves them, except for the logo.
	SetBrand(ctx context.Context, b Brand, now time.Time) error
	BrandLogo(ctx context.Context) (BrandLogo, error)
	// SetBrandLogo saves the logo; one without data removes it.
	SetBrandLogo(ctx context.Context, l BrandLogo, now time.Time) error
	// Prefs returns how a member likes the dashboard.
	Prefs(ctx context.Context, userID string) (Prefs, error)
	// ChangePrefs sets the preferences named and leaves the others; null
	// removes one. It returns all of them.
	ChangePrefs(ctx context.Context, userID string, change Prefs) (Prefs, error)
	// ListDevices lists the devices a member gets notifications on, or
	// everyone's with userID "".
	ListDevices(ctx context.Context, userID string) ([]Device, error)
	// SaveDevice adds a device, or what changed about it, in place of the
	// member's device replaces, if there is one.
	SaveDevice(ctx context.Context, d Device, replaces string) error
	// SetDeviceWants sets what a member's device is told of.
	SetDeviceWants(ctx context.Context, userID, id string, wants []string) error
	// DeleteDevice removes a member's device.
	DeleteDevice(ctx context.Context, userID, id string) error
	// RecordPush records that a device's push service took a message, or why
	// it did not, and whether the device's address is gone.
	RecordPush(ctx context.Context, id string, at time.Time, failed string, gone bool) error
	// PushKey returns the key pair push services know this DokForge by, and
	// keeps the one it is given by make the first time.
	PushKey(ctx context.Context, make func() (PushKey, error)) (PushKey, error)
	// InboxRead returns what a member has read of their inbox.
	InboxRead(ctx context.Context, userID string) (InboxRead, error)
	// MarkInboxRead marks items read, and everything up to a time unless it
	// is zero.
	MarkInboxRead(ctx context.Context, userID string, items []string, to, now time.Time) error
	// ControlPlaneBackup returns the control plane's backup settings and
	// last run, or ErrNotFound when its backups are off.
	ControlPlaneBackup(ctx context.Context) (ControlPlaneBackup, error)
	// SetRecoveryKey turns control-plane backups on, or changes the key
	// they are encrypted to.
	SetRecoveryKey(ctx context.Context, public []byte, id, by string, now time.Time) error
	DeleteControlPlaneBackup(ctx context.Context) error
	RecordControlPlaneBackup(ctx context.Context, r ControlPlaneBackupRun) error

	// CreateCronJob adds a cron job to a service that is not a database.
	CreateCronJob(ctx context.Context, project, env, service string, j CronJob, now time.Time) (CronJob, error)
	// UpdateCronJob changes a cron job with change; its name stays.
	UpdateCronJob(ctx context.Context, project, env, service, name string, change func(CronJob) CronJob, now time.Time) (CronJob, error)
	// DeleteCronJob removes a cron job and its runs.
	DeleteCronJob(ctx context.Context, project, env, service, name string) (Change, error)
	// ListCronJobs returns a service's cron jobs, each with its newest run.
	ListCronJobs(ctx context.Context, project, env, service string) ([]CronJob, error)
	GetCronJob(ctx context.Context, project, env, service, name string) (CronJob, error)
	// ListCronRuns returns a job's newest runs, without output.
	ListCronRuns(ctx context.Context, project, env, service, name string) ([]CronRun, error)
	// GetCronRun returns a run with its output.
	GetCronRun(ctx context.Context, project, env, service, name string, number int) (CronRun, error)
	// RunCronJob makes a run of a job now, by its overlap policy.
	RunCronJob(ctx context.Context, project, env, service, name string, now time.Time) (CronRun, Change, error)
	// DueCronJobs returns the jobs whose schedule fired by now.
	DueCronJobs(ctx context.Context, now time.Time) ([]CronJob, error)
	// ScheduleCronJob carries out the scheduler's plan for a job.
	ScheduleCronJob(ctx context.Context, jobID string, plan CronPlan, now time.Time) (CronScheduled, error)
	// PendingCronRuns returns the queued runs that may have to wait for a
	// pre-deploy command, or stop waiting.
	PendingCronRuns(ctx context.Context, now time.Time) ([]PendingCronRun, error)
	// HoldCronRun records that a queued run waits for the pre-deploy command
	// of a deploy of its service.
	HoldCronRun(ctx context.Context, jobID string, number, deploy int, now time.Time) (bool, error)
	// CronWait says since when runs of a job have waited for a deploy's
	// pre-deploy command, and whether one waited as long as it may.
	CronWait(ctx context.Context, jobID string, deploy int) (since *time.Time, expired bool, err error)
	// ReleaseCronRun lets a held run go, raises its server's generation and
	// reports whether it was held; expired says it waited as long as it may.
	ReleaseCronRun(ctx context.Context, jobID string, number int, expired bool, now time.Time) (Change, bool, error)
	// ActiveCronRuns returns the runs a node is to run.
	ActiveCronRuns(ctx context.Context, nodeID string) ([]CronRunJob, error)
	// UpdateCronRun records a node's report of a run, and queues a retry
	// of one that failed if the job has retries left.
	UpdateCronRun(ctx context.Context, nodeID, jobID string, number int, upd CronRunUpdate, now time.Time) (CronRunOutcome, error)
	// FailStaleCronRuns ends the runs servers did not start or stopped
	// reporting on.
	FailStaleCronRuns(ctx context.Context, now time.Time) ([]CronAlert, Change, error)
	// PruneCronRuns deletes finished runs made before a time.
	PruneCronRuns(ctx context.Context, before time.Time) (int64, error)
	// CronAlerts returns the jobs whose newest finished run went wrong.
	CronAlerts(ctx context.Context) ([]CronAlert, error)

	// ScaleService sets how many replicas a service runs and places them.
	// A database or a service with volumes keeps one. See
	// docs/adr/0034-replicas.md.
	ScaleService(ctx context.Context, project, env, name string, replicas int, now time.Time) (Service, Change, error)
	// SetAutoscale has a service's number of replicas follow how busy it is,
	// or, with nil, stay as it is now. New replicas do not go to the offline
	// nodes. See docs/adr/0086-automatic-scaling.md.
	SetAutoscale(ctx context.Context, project, env, name string, a *Autoscale, offline []string, now time.Time) (Service, Change, error)
	// Autoscaled lists the services that scale automatically.
	Autoscaled(ctx context.Context) ([]Service, error)
	// ServiceLoad is how busy a service's replicas were each minute since
	// from, or since they last changed.
	ServiceLoad(ctx context.Context, svc Service, from time.Time) (Load, error)
	// ScaleTo has an automatically scaled service run n replicas, or as many
	// as there is room for, and records why. Replicas too many get no more
	// visitors, and FinishDrains removes them.
	ScaleTo(ctx context.Context, serviceID string, n int, why string, offline []string, now time.Time) (Service, Change, error)
	// FinishDrains removes the replicas that got no more visitors since
	// before, and returns their services.
	FinishDrains(ctx context.Context, before time.Time) ([]Service, Change, error)
	// SetPublicAccess turns a database's public port on, with the IPv4
	// networks allowed to connect (none: any), or off.
	SetPublicAccess(ctx context.Context, project, env, name string, on bool, allow []string, now time.Time) (Service, Change, error)
	// AI plans and policies (docs/adr/0039-ai-actions.md).
	CreatePlan(ctx context.Context, p Plan, now time.Time) (Plan, error)
	GetPlan(ctx context.Context, id int64) (Plan, error)
	ListPlans(ctx context.Context, f PlanFilter) ([]Plan, error)
	MovePlan(ctx context.Context, id int64, from []PlanStatus, status PlanStatus, decidedBy string, auto bool, now time.Time) (Plan, error)
	// FinishWriting ends the writing of a code fix; PlanFiles are its files.
	FinishWriting(ctx context.Context, p Plan, files []PlanFile, now time.Time) (Plan, error)
	PlanFiles(ctx context.Context, id int64) ([]PlanFile, error)
	FinishPlan(ctx context.Context, id int64, status PlanStatus, steps []PlanStep, verification, message string, now time.Time) error
	ExpirePlans(ctx context.Context, before, stale, now time.Time) error
	CountAutoPlans(ctx context.Context, project, env string, since time.Time) (int, error)
	LinkDiagnosisAlert(ctx context.Context, project, env, name string, number int, alertID int64) error
	AIPolicies(ctx context.Context) ([]AIPolicy, error)
	AddAIPolicy(ctx context.Context, p AIPolicy, now time.Time) (AIPolicy, error)
	DeleteAIPolicy(ctx context.Context, id int64) error
	// TemplateCatalogues lists the community catalogues, DokForge's first;
	// TemplateCatalogue returns one.
	TemplateCatalogues(ctx context.Context) ([]TemplateCatalogue, error)
	TemplateCatalogue(ctx context.Context, id string) (TemplateCatalogue, error)
	AddTemplateCatalogue(ctx context.Context, c TemplateCatalogue, now time.Time) (TemplateCatalogue, error)
	UpdateTemplateCatalogue(ctx context.Context, id string, u CatalogueUpdate) (TemplateCatalogue, error)
	DeleteTemplateCatalogue(ctx context.Context, id string) error
	// SaveCatalogueFetch records a fetch of the catalogue at fetchedURL.
	SaveCatalogueFetch(ctx context.Context, id, fetchedURL string, f CatalogueFetch, now time.Time) error
	// OwnTemplates lists the templates people saved from their projects, by
	// name; SaveOwnTemplate adds one, or replaces the one that was saved from
	// the same environment under its name.
	OwnTemplates(ctx context.Context) ([]OwnTemplate, error)
	OwnTemplate(ctx context.Context, name string) (OwnTemplate, error)
	SaveOwnTemplate(ctx context.Context, t OwnTemplate, now time.Time) (OwnTemplate, error)
	DeleteOwnTemplate(ctx context.Context, name string) error
	// SetVolumeBackup sets how a service's volumes are backed up.
	SetVolumeBackup(ctx context.Context, project, env, name string, v VolumeBackup, now time.Time) (Service, error)
	// Uptime checks, probes, status pages and incidents
	// (docs/adr/0041-uptime.md).
	ListUptimeChecks(ctx context.Context) ([]UptimeCheck, error)
	GetUptimeCheck(ctx context.Context, id int64) (UptimeCheck, error)
	CreateUptimeCheck(ctx context.Context, c UptimeCheck, now time.Time) (UptimeCheck, error)
	UpdateUptimeCheck(ctx context.Context, id int64, u UptimeCheckUpdate) (UptimeCheck, error)
	DeleteUptimeCheck(ctx context.Context, id int64) error
	SyncDomainChecks(ctx context.Context, now time.Time) (added, removed int64, err error)
	RecordUptimeResults(ctx context.Context, results []UptimeResult) error
	UptimeResultsSince(ctx context.Context, checkID int64, since time.Time) ([]UptimeResult, error)
	SetUptimeVerdicts(ctx context.Context, verdicts map[int64]UptimeVerdict, elapsed time.Duration, now time.Time) error
	UptimeDays(ctx context.Context, ids []int64, since time.Time) ([]UptimeDay, error)
	PruneUptime(ctx context.Context, now time.Time) error
	CreateProbe(ctx context.Context, p Probe) (Probe, error)
	ListProbes(ctx context.Context) ([]Probe, error)
	ProbeByHash(ctx context.Context, hash []byte) (Probe, error)
	TouchProbe(ctx context.Context, id, address string, now time.Time) error
	DeleteProbe(ctx context.Context, id string) error
	ListStatusPages(ctx context.Context) ([]StatusPage, error)
	GetStatusPage(ctx context.Context, id int64, slug, domain string) (StatusPage, error)
	SaveStatusPage(ctx context.Context, p StatusPage, now time.Time) (StatusPage, error)
	DeleteStatusPage(ctx context.Context, id int64) error
	StatusDomains(ctx context.Context) ([]string, error)
	BumpAllGenerations(ctx context.Context) ([]string, error)
	OpenIncident(ctx context.Context, in Incident, first IncidentUpdate) (Incident, bool, error)
	UpdateIncident(ctx context.Context, id int64, u IncidentUpdate) (Incident, error)
	OpenAutoIncident(ctx context.Context, checkID int64) (Incident, error)
	GetIncident(ctx context.Context, id int64) (Incident, error)
	ListIncidents(ctx context.Context, f IncidentFilter) ([]Incident, error)
	// StartMove begins moving a service to another server; ErrConflict or
	// ErrInvalid if it cannot go there. See docs/adr/0060-moving-a-service.md.
	StartMove(ctx context.Context, project, env, name, to string, useCopy bool, now time.Time) (Service, Change, error)
	// CancelMove stops a move whose service has not been told to start on its
	// new server.
	CancelMove(ctx context.Context, project, env, name string, now time.Time) (Service, Change, error)
	// CleanUpMoves deletes what a service's moves left on other servers.
	CleanUpMoves(ctx context.Context, project, env, name string, force bool, now time.Time) (Service, Change, error)
	// BeginMoveCopy, MoveCopied, MoveArrived and FailMove take a move to its
	// next step. The bool is false if it was not at the step before.
	BeginMoveCopy(ctx context.Context, serviceID string, number int, now time.Time) (Service, Change, bool, error)
	MoveCopied(ctx context.Context, serviceID string, number int, bytes, files int64, now time.Time) (Service, Change, bool, error)
	MoveArrived(ctx context.Context, serviceID string, number int, now time.Time) (Service, Change, bool, error)
	FailMove(ctx context.Context, serviceID string, number int, message string, now time.Time) (Service, Change, bool, error)
	// MoveReturned ends a move whose service went back, once its new server
	// has stopped it; AbandonMove does so without waiting for that server.
	MoveReturned(ctx context.Context, serviceID string, number int, now time.Time) (Service, Change, bool, error)
	AbandonMove(ctx context.Context, serviceID string, number int, message string, now time.Time) (Service, Change, bool, error)
	// SetMoveProgress records how much is copied, and reports a change.
	SetMoveProgress(ctx context.Context, serviceID string, number int, bytes, total int64) (bool, error)
	// MoveCleaned records that a left-over copy is gone, or why it is not.
	MoveCleaned(ctx context.Context, serviceID string, number int, failure string) (Change, error)
	// ServicesMoving lists the services with a move a server, or any if
	// nodeID is empty, still has a part in.
	ServicesMoving(ctx context.Context, nodeID string) ([]Service, error)
	// SpreadReplicas moves replicas off the avoided nodes, and spreads
	// replicas that share a node onto nodes that run none of them.
	SpreadReplicas(ctx context.Context, avoid []string) (Change, []ReplicaMove, error)
	// ReplicaPeers returns the nodes that run replicas of the replicated
	// services on the given nodes.
	ReplicaPeers(ctx context.Context, nodes []string) ([]string, error)

	// UseNodeCertificate records when a certificate a node connected with
	// expires, and NodeCertificateExpiry returns that of its newest, or the
	// zero time if none is known.
	UseNodeCertificate(ctx context.Context, nodeID string, expires time.Time) error
	NodeCertificateExpiry(ctx context.Context, nodeID string) (time.Time, error)

	// SetNodeRestic records whether a node's agent backs volumes up with
	// restic.
	SetNodeRestic(ctx context.Context, nodeID string, ok bool) error
	// BackupRepositories lists the services' restic repositories, and
	// RepositoryPassword opens one.
	BackupRepositories(ctx context.Context) ([]BackupRepository, error)
	RepositoryPassword(ctx context.Context, serviceID string) (BackupRepository, string, error)
	// BackupStorage returns where backups go, or ErrNotFound.
	BackupStorage(ctx context.Context) (BackupStorage, error)
	// SaveBackupStorage sets where backups go; an empty secret key keeps
	// the stored one.
	SaveBackupStorage(ctx context.Context, b BackupStorage, now time.Time) (BackupStorage, error)
	DeleteBackupStorage(ctx context.Context) error
	// QueueBackup queues a backup or restore of a database. A database
	// runs one at a time: ErrConflict while another is queued or running.
	QueueBackup(ctx context.Context, project, env, name string, req BackupRequest, now time.Time) (Backup, Change, error)
	// ListBackups returns a database's backups and restores, newest first.
	ListBackups(ctx context.Context, project, env, name string) ([]Backup, error)
	GetBackup(ctx context.Context, project, env, name string, number int) (Backup, error)
	// ActiveBackups returns the queued and running backups and restores of
	// the databases on a node, oldest first.
	ActiveBackups(ctx context.Context, nodeID string) ([]BackupJob, error)
	// BackupFor returns an active backup or restore of a node's workload.
	BackupFor(ctx context.Context, nodeID, workload string, number int) (Backup, error)
	// UpdateBackup records a node's report of a backup or restore.
	UpdateBackup(ctx context.Context, nodeID, workload string, number int, upd BackupUpdate, now time.Time) (BackupOutcome, error)
	// DueBackups returns the databases a scheduled backup is due for.
	DueBackups(ctx context.Context, now time.Time) ([]Service, error)
	// ExpiredBackups returns a database's scheduled backups past the
	// newest keep.
	ExpiredBackups(ctx context.Context, serviceID string, keep int) ([]Backup, error)
	// DeleteBackupRecord forgets a backup, and restores of it.
	DeleteBackupRecord(ctx context.Context, serviceID string, number int) error
	// FailStaleBackups fails backups begun before a time and not finished,
	// and those their node did not get to.
	FailStaleBackups(ctx context.Context, before, now time.Time) (Change, error)

	// Restore drills and point-in-time recovery; see
	// docs/adr/0042-restore-drills-and-pitr.md.
	// ChangeBackupSchedule changes the schedule of a service's backups and
	// nothing else, whether it is a database, file storage or has volumes.
	ChangeBackupSchedule(ctx context.Context, project, env, name string, ch BackupScheduleChange, now time.Time) (Service, error)
	// SetDrill sets how a database's drills run.
	SetDrill(ctx context.Context, project, env, name string, d DrillSettings, now time.Time) (Service, error)
	// DueDrills returns the databases whose scheduled drill is due.
	DueDrills(ctx context.Context, now time.Time) ([]Service, error)
	// PruneDrills forgets old drills.
	PruneDrills(ctx context.Context) error
	// SetPITR turns a Postgres database's point-in-time recovery on, or
	// off with nil.
	SetPITR(ctx context.Context, project, env, name string, p *PITRSettings, now time.Time) (Service, Change, error)
	// SetQueryStats turns a database's counting of its statements on or
	// off, which restarts it.
	SetQueryStats(ctx context.Context, project, env, name string, on bool, now time.Time) (Service, Change, error)
	// DueBaseBackups returns the databases due a base backup, also as part of
	// the log is missing since the last.
	DueBaseBackups(ctx context.Context, now time.Time) ([]Service, error)
	// PITRService finds a database with point-in-time recovery on by the
	// node that runs it and its workload.
	PITRService(ctx context.Context, nodeID, workloadName string) (Service, error)
	// RecordWAL records the segments a node shipped and its spool's state.
	RecordWAL(ctx context.Context, serviceID string, r WALReport, now time.Time) error
	// GetPITRStatus returns how a database's point-in-time recovery stands.
	GetPITRStatus(ctx context.Context, serviceID string) (PITRStatus, error)
	// BaseFor returns the base backup a restore to target starts from, and
	// when the last of the log it can replay was archived.
	BaseFor(ctx context.Context, serviceID string, target *time.Time) (Backup, time.Time, error)
	// WALForRestore returns the segments a restore from base replays.
	WALForRestore(ctx context.Context, serviceID string, base int, target *time.Time) ([]WALSegment, error)
	// ExpiredPITR returns the base backups and segments a database no
	// longer needs.
	ExpiredPITR(ctx context.Context, svc Service, now time.Time) ([]Backup, []WALSegment, error)
	// DeleteWALSegments forgets segments; their objects are the caller's.
	DeleteWALSegments(ctx context.Context, serviceID string, names []string) error
	// PITRLeftovers returns the databases with point-in-time recovery on or
	// with its backups left.
	PITRLeftovers(ctx context.Context) ([]Service, error)
	// CreateRestoredDatabase makes a database beside source that a
	// point-in-time restore fills before it runs.
	CreateRestoredDatabase(ctx context.Context, project, env, source string, req RestoreRequest, now time.Time) (Service, Backup, Change, error)
	// StartUpgrade begins moving a database to a newer version, or a practice
	// of it, by starting that version beside it.
	StartUpgrade(ctx context.Context, project, env, name, to string, practice bool, now time.Time) (Service, Change, error)
	// PractisedVersions are those a move to which was practised from version
	// from, not too long ago.
	PractisedVersions(ctx context.Context, serviceID, from string, now time.Time) ([]string, error)
	// StepUpgrade takes an upgrade from one status to the next, and reports
	// whether it was still at the first.
	StepUpgrade(ctx context.Context, serviceID string, number int, from UpgradeStatus, step UpgradeStep, now time.Time) (Change, bool, error)
	// DropUpgradeHelper removes the service that ran the newer version.
	DropUpgradeHelper(ctx context.Context, serviceID string, number int) (Change, error)
	// TakeUpgrade has the database run the newer version on the copied data,
	// or with back the older one on the data it had.
	TakeUpgrade(ctx context.Context, serviceID string, number int, back bool, now time.Time) (Service, Change, error)
	// ReturnUpgrade begins going back to the older version.
	ReturnUpgrade(ctx context.Context, project, env, name string, now time.Time) (Service, Change, error)
	// CleanUpgrade has the server delete the data upgrades left behind, and
	// UpgradeCleaned records that it did, or why it could not.
	CleanUpgrade(ctx context.Context, project, env, name string, now time.Time) (Service, Change, error)
	UpgradeCleaned(ctx context.Context, serviceID string, number int, failure string) (Change, error)
	// Upgrading lists the databases with an upgrade that is not over, or left
	// something to do on a server; an empty node is every server.
	Upgrading(ctx context.Context, nodeID string) ([]Service, error)
	// UpgradeLog lists what the bucket has of a database's log and base
	// backups, and LogAfresh forgets it and has point-in-time recovery start
	// again on the new data; with keep only the latter.
	UpgradeLog(ctx context.Context, serviceID string) ([]string, error)
	LogAfresh(ctx context.Context, serviceID string, number int, keep bool, now time.Time) (Change, error)
	// RetryUpgrade deploys the version again that an upgrade went back to,
	// when that did not start.
	RetryUpgrade(ctx context.Context, serviceID string, number int, now time.Time) (Service, Change, error)
	// PendPasswords writes down the passwords a database is about to be told
	// to take, so that they are known whatever happens next. ErrConflict: others
	// are written down already.
	PendPasswords(ctx context.Context, svc Service, secrets map[string]string) error
	// PasswordsPending lists the databases with such passwords.
	PasswordsPending(ctx context.Context) ([]Service, error)
	// ForgetPending forgets them, once the database's passwords are known.
	ForgetPending(ctx context.Context, serviceID string) error
	// SetDatabasePasswords records the passwords a database has now, and
	// deploys it and the services that use them.
	SetDatabasePasswords(ctx context.Context, project, env, name string, secrets map[string]string, now time.Time) (Service, Change, error)
	// PasswordsDue lists the restored databases whose data has older
	// passwords than their variables, and PasswordSettled takes one off.
	PasswordsDue(ctx context.Context) ([]Service, error)
	PasswordSettled(ctx context.Context, serviceID string) error
	// SwitchReferences points the services that refer to from at to.
	SwitchReferences(ctx context.Context, project, env, from, to string, now time.Time) ([]string, Change, error)
	// SetBuildGitHubDeployment records the GitHub deployment a build
	// reports to.
	SetBuildGitHubDeployment(ctx context.Context, serviceID string, number int, id int64) error

	// GitHubApp returns the GitHub App; ErrNotFound if there is none.
	GitHubApp(ctx context.Context) (GitHubApp, error)
	// SaveGitHubApp stores the GitHub App; ErrConflict if there is one.
	SaveGitHubApp(ctx context.Context, app GitHubApp) error
	// DeleteGitHubApp forgets the GitHub App and its installations.
	DeleteGitHubApp(ctx context.Context) error
	// SaveInstallation records or updates an installation of the app.
	SaveInstallation(ctx context.Context, inst Installation) error
	// DeleteInstallation forgets an installation.
	DeleteInstallation(ctx context.Context, id int64) error
	// ListInstallations returns the app's installations by account.
	ListInstallations(ctx context.Context) ([]Installation, error)
	// InstallationFor returns the installation on a GitHub account, by its
	// login without regard to case; ErrNotFound if there is none or it is
	// suspended.
	InstallationFor(ctx context.Context, account string) (Installation, error)

	// SaveRegistryLogin saves a sign-in for the registry of private images,
	// its password sealed, in place of the one for the same address.
	SaveRegistryLogin(ctx context.Context, l RegistryLogin, now time.Time) (RegistryLogin, error)
	// RegistryLogins lists the registry sign-ins, with their passwords.
	RegistryLogins(ctx context.Context) ([]RegistryLogin, error)
	// DeleteRegistryLogin forgets one, and returns its address.
	DeleteRegistryLogin(ctx context.Context, id string) (address string, err error)

	// AddGitConnection saves a connection to a git host, with its secrets
	// sealed; ErrConflict if the host (or Bitbucket workspace) has one.
	AddGitConnection(ctx context.Context, c GitConnection) (GitConnection, error)
	// GitConnections lists the git connections, with their secrets.
	GitConnections(ctx context.Context) ([]GitConnection, error)
	// GitConnection returns one; ErrNotFound if there is none.
	GitConnection(ctx context.Context, id string) (GitConnection, error)
	// GitConnectionFor returns the connection that covers a repository URL;
	// ErrNotFound if none does.
	GitConnectionFor(ctx context.Context, repository string) (GitConnection, error)
	// DeleteGitConnection forgets a connection and returns the webhooks
	// DokForge added through it.
	DeleteGitConnection(ctx context.Context, id string) ([]ConnectionHook, error)
	// ConnectionHook returns the webhook DokForge added to a repository
	// through a connection; ErrNotFound if there is none.
	ConnectionHook(ctx context.Context, connectionID, repository string) (ConnectionHook, error)
	// GitRepositories lists the repositories services and stacks are built
	// from, each once whatever its case.
	GitRepositories(ctx context.Context) ([]string, error)
	// SaveConnectionHook records a webhook DokForge added.
	SaveConnectionHook(ctx context.Context, h ConnectionHook) error

	// UpdateBuild records what a node reported about a build of one of its
	// services. A build that succeeds while it is the service's latest
	// deploys its image.
	UpdateBuild(ctx context.Context, nodeID, workloadName string, number int, upd BuildUpdate, now time.Time) (BuildOutcome, error)
}

// kindedError is an error of one of this package's kinds whose message is
// just the reason, so callers can show it without a "conflict:" prefix.
type kindedError struct {
	kind error
	err  error
}

func (e *kindedError) Error() string        { return e.err.Error() }
func (e *kindedError) Is(target error) bool { return target == e.kind }
func (e *kindedError) Unwrap() error        { return e.err }

func kindError(kind, err error) error { return &kindedError{kind: kind, err: err} }
