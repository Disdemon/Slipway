package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/pathfilter"
	"github.com/Disdemon/DokForge/internal/workload"
)

// GitSource is where a service built from git gets its image. See
// docs/adr/0007-builds-from-git.md.
type GitSource struct {
	// Repository is an https URL; normalized to end in .git.
	Repository string `json:"repository"`
	// Branch defaults to main.
	Branch string `json:"branch,omitempty"`
	// Dockerfile is a path inside Context; Dockerfile by default.
	Dockerfile string `json:"dockerfile,omitempty"`
	// Context is a directory in the repository; empty means the root.
	Context string `json:"context,omitempty"`
	// Builder is "dockerfile", "railpack", or empty for the Dockerfile if
	// there is one and Railpack if not. See
	// docs/adr/0018-zero-config-builds.md.
	Builder string `json:"builder,omitempty"`
	// Watch are the paths a push must change to build the service, as globs
	// from the repository's root, "!" for ones that do not count; empty
	// builds on every push. See docs/adr/0050-watch-paths.md.
	Watch []string `json:"watch,omitempty"`
	// WaitForCI, when true, holds a pushed commit's build until every check
	// the git host reports on it has succeeded, and CITimeoutSeconds is how
	// long it may take, an hour if zero. Nil on the way in keeps what the
	// service has. See docs/adr/0052-wait-for-ci.md.
	WaitForCI        *bool `json:"wait_for_ci,omitempty"`
	CITimeoutSeconds int   `json:"ci_timeout_seconds,omitempty"`
	// CIMinWaitSeconds is how long after a push passing checks are first
	// believed, two minutes if zero.
	CIMinWaitSeconds int `json:"ci_min_wait_seconds,omitempty"`
	// TimeoutSeconds is how long a build may take, an hour if zero. Zero on
	// the way in keeps what the service has. See
	// docs/adr/0128-ending-builds.md.
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
}

// SameBuild reports whether two sources build the same thing: they may watch
// different paths.
func (g GitSource) SameBuild(o GitSource) bool {
	return g.Repository == o.Repository && g.Branch == o.Branch && g.Dockerfile == o.Dockerfile &&
		g.Context == o.Context && g.Builder == o.Builder
}

// Builders a git source can name.
const (
	BuilderDockerfile = "dockerfile"
	BuilderRailpack   = "railpack"
)

// BuildWith is the builder the agent uses. A Dockerfile path other than
// the default means that Dockerfile, so a missing one fails the build
// rather than turning into a Railpack build.
func (g GitSource) BuildWith() string {
	if g.Builder == "" && g.Dockerfile != "" && g.Dockerfile != "Dockerfile" {
		return BuilderDockerfile
	}
	return g.Builder
}

var (
	branchRe   = regexp.MustCompile(`^[A-Za-z0-9._/+-]{1,200}$`)
	repoPathRe = regexp.MustCompile(`^[A-Za-z0-9._/@+~-]{1,500}$`)
)

// Normalized checks a source and fills in its defaults.
func (g GitSource) Normalized() (GitSource, error) {
	repo := strings.TrimSpace(g.Repository)
	if repo == UploadRepository {
		// The upload is the build context: it has no branch, and no
		// directory to build in.
		g.Repository, g.Branch, g.Context, g.Watch = UploadRepository, "", "", nil
		g.WaitForCI, g.CITimeoutSeconds, g.CIMinWaitSeconds = nil, 0, 0
		return g.normalizedBuild()
	}
	u, err := url.Parse(repo)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		strings.Trim(u.Path, "/") == "" || strings.ContainsAny(repo, " \t\r\n#?") {
		return g, fmt.Errorf("repository %q must be an https URL such as https://github.com/you/app", g.Repository)
	}
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(u.Path, ".git") {
		u.Path += ".git"
	}
	g.Repository = u.String()

	if g.Branch == "" {
		g.Branch = "main"
	}
	g.Branch = strings.TrimPrefix(g.Branch, "refs/heads/")
	if !branchRe.MatchString(g.Branch) || strings.Contains(g.Branch, "..") || strings.HasPrefix(g.Branch, "-") ||
		strings.HasPrefix(g.Branch, "/") || strings.HasSuffix(g.Branch, "/") || strings.HasSuffix(g.Branch, ".lock") {
		return g, fmt.Errorf("branch %q is not a valid branch name", g.Branch)
	}

	return g.normalizedBuild()
}

// normalizedBuild checks the watch paths, Dockerfile, context and builder.
func (g GitSource) normalizedBuild() (GitSource, error) {
	var err error
	if g.Watch, err = pathfilter.Normalize(g.Watch); err != nil {
		return g, err
	}
	if g, err = g.normalizedCI(); err != nil {
		return g, err
	}
	if g, err = g.normalizedBuildTimeout(); err != nil {
		return g, err
	}
	if g.Dockerfile == "" {
		g.Dockerfile = "Dockerfile"
	}
	if g.Dockerfile, err = repoPath(g.Dockerfile, "dockerfile"); err != nil {
		return g, err
	}
	if g.Dockerfile == "" {
		return g, errors.New("dockerfile must be a file path")
	}
	if g.Context, err = repoPath(g.Context, "context"); err != nil {
		return g, err
	}
	switch g.Builder = strings.ToLower(strings.TrimSpace(g.Builder)); g.Builder {
	case "auto":
		g.Builder = ""
	case "", BuilderDockerfile, BuilderRailpack:
	default:
		return g, fmt.Errorf("builder %q must be auto, dockerfile or railpack", g.Builder)
	}
	return g, nil
}

// repoPath cleans a relative path inside the repository; "" and "." mean
// the root.
func repoPath(p, what string) (string, error) {
	if p == "" {
		return "", nil
	}
	clean := path.Clean(strings.TrimPrefix(p, "./"))
	if clean == "." {
		return "", nil
	}
	if !repoPathRe.MatchString(clean) || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%s %q must be a relative path inside the repository", what, p)
	}
	return clean, nil
}

// GitHubRepo returns the owner and name of a github.com repository.
func (g GitSource) GitHubRepo() (owner, name string, ok bool) {
	u, err := url.Parse(g.Repository)
	if err != nil || u.Host != "github.com" {
		return "", "", false
	}
	parts := strings.Split(strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// BuildStatus is where a build has got to.
type BuildStatus string

const (
	// BuildWaiting is held until the commit's CI passes; BuildCIFailed ended
	// so: it did not pass, or did not finish in time. Neither was built.
	BuildWaiting   BuildStatus = "waiting"
	BuildCIFailed  BuildStatus = "ci_failed"
	BuildQueued    BuildStatus = "queued"
	BuildRunning   BuildStatus = "running"
	BuildSucceeded BuildStatus = "succeeded"
	BuildFailed    BuildStatus = "failed"
	BuildCanceled  BuildStatus = "canceled"
)

// Active reports whether the build is still to finish.
func (s BuildStatus) Active() bool { return s == BuildWaiting || s == BuildQueued || s == BuildRunning }

// Build triggers.
const (
	TriggerChange = "change"
	TriggerPush   = "push"
	TriggerManual = "manual"
	// TriggerPreview builds a preview's service at its pull request's head.
	TriggerPreview = "preview"
	// TriggerLink is the service's deploy link.
	TriggerLink = "link"
)

// BuildSummary is a build as a service view shows its latest.
type BuildSummary struct {
	Number  int         `json:"number"`
	Status  BuildStatus `json:"status,omitempty"`
	Commit  string      `json:"commit,omitempty"`
	Message string      `json:"message,omitempty"`
	// CIURL links to the check that holds or failed the build.
	CIURL string `json:"ci_url,omitempty"`
	// Site is the website of files only that the build came to, if it did:
	// the edge proxy can serve it without a container.
	Site *workload.FoundSite `json:"site,omitempty"`
	// Progress is set in a service's view while the build runs.
	Progress *BuildProgress `json:"progress,omitempty"`
}

// Build is one build of a service.
type Build struct {
	BuildSummary
	Source  GitSource `json:"source"`
	Trigger string    `json:"trigger"`
	Title   string    `json:"title,omitempty"`
	Image   string    `json:"image"`
	// Deploy is the deploy the build made, if it made one.
	Deploy int `json:"deploy,omitempty"`
	// GitHubDeployment is the GitHub deployment the build reports to, if
	// any; see ADR-011.
	GitHubDeployment int64 `json:"github_deployment,omitempty"`
	// Log is the end of the build log; only GetBuild fills it in.
	Log        string     `json:"log,omitempty"`
	LogSize    int64      `json:"log_size"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// BuildRequest is a build to queue.
type BuildRequest struct {
	// Commit is a full SHA.
	Commit  string
	Trigger string
	// Title is the first line of the commit message, if known.
	Title string
	// Offline are the servers that are not connected: another builds, if one
	// can.
	Offline []string
}

// BuildJob is a build as a builder runs it.
type BuildJob struct {
	Workload string
	Number   int
	Source   GitSource
	Commit   string
	Image    string
	// Private is true when the service has a git token.
	Private bool
	// Variables is true when the build has variables to fetch.
	Variables bool
	// StartCommand is true when the service does not start with its image's
	// own command.
	StartCommand bool
}

// BuildUpdate is what a node reported about a build.
type BuildUpdate struct {
	Status  BuildStatus
	Message string
	Log     string
	LogSize int64
	// Variables is true when the builder gave the build its variables.
	Variables bool
	// Site is the website the build came to, if it did.
	Site *workload.FoundSite
}

// BuildOutcome is what recording a build update did.
type BuildOutcome struct {
	// Settled is true when the update finished the build.
	Settled bool
	Build   Build
	// Service is the service after the update; on a deploy, with the new
	// deploy.
	Service Service
	// Deployed is true when the build made a deploy; NotDeployed says why
	// a successful build did not.
	Deployed    bool
	NotDeployed string
	Change      Change
}

// BuilderSettings are the limits of a builder node; 0 means half the
// server's cores or memory.
type BuilderSettings struct {
	CPUMillis   int64 `json:"cpu_millis,omitempty"`
	MemoryBytes int64 `json:"memory_bytes,omitempty"`
}

var commitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// UploadRepository is the repository of a service built from source
// uploaded with dok up rather than fetched from git. It has no branch, and
// its builds' commits are the uploaded archives' digests. See
// docs/adr/0020-dokforge-toml.md.
const UploadRepository = "upload"

// Uploaded reports whether the source is uploaded rather than a repository.
func (g GitSource) Uploaded() bool { return g.Repository == UploadRepository }

var digestRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidDigest reports whether d is the hex SHA-256 of an uploaded source.
func ValidDigest(d string) bool { return digestRe.MatchString(d) }

// ValidCommit reports whether c is a full, lowercase commit SHA.
func ValidCommit(c string) bool { return commitRe.MatchString(c) }

const buildCols = `b.number, b.status, b.commit, b.message, b.source, b.trigger, b.title, b.image,
	coalesce(b.deploy, 0), b.log_size, b.created_at, b.started_at, b.finished_at, coalesce(b.github_deployment, 0), b.ci_url, b.site`

func scanBuild(row pgx.Row, withLog bool) (Build, error) {
	var b Build
	var status string
	var source, site []byte
	dest := []any{&b.Number, &status, &b.Commit, &b.Message, &source, &b.Trigger, &b.Title, &b.Image,
		&b.Deploy, &b.LogSize, &b.CreatedAt, &b.StartedAt, &b.FinishedAt, &b.GitHubDeployment, &b.CIURL, &site}
	if withLog {
		dest = append(dest, &b.Log)
	}
	if err := row.Scan(dest...); err != nil {
		return b, err
	}
	b.Status = BuildStatus(status)
	if site != nil {
		if err := json.Unmarshal(site, &b.Site); err != nil {
			return b, err
		}
	}
	return b, json.Unmarshal(source, &b.Source)
}

// serviceID looks up a service's ID by project and name.
func serviceID(ctx context.Context, q querier, project, env, name string) (string, error) {
	var id string
	err := q.QueryRow(ctx,
		`SELECT s.id FROM services s JOIN environments e ON e.id = s.environment_id JOIN projects p ON p.id = s.project_id`+
			whereService, project, environmentName(env), name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", kindError(ErrNotFound, fmt.Errorf("service %s does not exist", serviceLabel(project, env, name)))
	}
	return id, err
}

// GetService implements Store.
func (s *PostgresStore) GetService(ctx context.Context, project, env, name string) (Service, error) {
	return s.getService(ctx, s.pool, project, env, name, false)
}

// GitToken implements Store.
//
// Git hosts write a repository's name in a push as its owner does, which may
// be in other letters than the service has it.
func (s *PostgresStore) GitToken(ctx context.Context, serviceID, repository string) (string, error) {
	var token, projectID string
	err := s.pool.QueryRow(ctx,
		`SELECT CASE WHEN lower(git->>'repository') = lower($2) THEN coalesce(git_token, '') ELSE '' END, project_id
		 FROM services WHERE id = $1`, serviceID, repository).Scan(&token, &projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return s.keys.openString(projectScope(projectID), labelGitToken, token)
}

// Webhook implements Store.
func (s *PostgresStore) Webhook(ctx context.Context, serviceID string) (id, secret string, err error) {
	var projectID string
	err = s.pool.QueryRow(ctx, "SELECT coalesce(webhook_id, ''), coalesce(webhook_secret, ''), project_id FROM services WHERE id = $1",
		serviceID).Scan(&id, &secret, &projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	secret, err = s.keys.openString(projectScope(projectID), labelWebhookSecret, secret)
	return id, secret, err
}

// ServiceByWebhook implements Store.
func (s *PostgresStore) ServiceByWebhook(ctx context.Context, webhookID string) (Service, string, error) {
	var secret, projectID string
	err := s.pool.QueryRow(ctx, "SELECT coalesce(webhook_secret, ''), project_id FROM services WHERE webhook_id = $1 AND git IS NOT NULL",
		webhookID).Scan(&secret, &projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Service{}, "", ErrNotFound
	}
	if err != nil {
		return Service{}, "", err
	}
	if secret, err = s.keys.openString(projectScope(projectID), labelWebhookSecret, secret); err != nil {
		return Service{}, "", err
	}
	svc, err := s.scanService(s.pool.QueryRow(ctx, serviceSelect+" WHERE s.webhook_id = $1", webhookID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Service{}, "", ErrNotFound
	}
	return svc, secret, err
}

// active are the statuses of a build that is not done.
var active = []string{string(BuildWaiting), string(BuildQueued), string(BuildRunning)}

// cancelBuilds ends a service's builds that have one of the statuses, saying
// why, and adds them and the builders that had them to change, whose
// generations the caller raises. With below, only builds older than that one.
func cancelBuilds(ctx context.Context, tx pgx.Tx, svc Service, statuses []string, below int, why string, now time.Time, change *Change) error {
	rows, err := tx.Query(ctx,
		`UPDATE builds b SET status = 'canceled', message = $2, finished_at = $3
		 WHERE b.service_id = $1 AND b.status = ANY($4) AND ($5 = 0 OR b.number < $5)
		 RETURNING coalesce(b.node_id, ''), `+buildCols,
		svc.ID, why, now, statuses, below)
	if err != nil {
		return err
	}
	_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
		var node string
		b, err := scanBuild(after{row, []any{&node}}, false)
		if err != nil {
			return struct{}{}, err
		}
		if node != "" {
			change.Nodes = appendNode(change.Nodes, node)
		}
		change.Ended = append(change.Ended, EndedBuild{Service: svc, Build: b})
		return struct{}{}, nil
	})
	return err
}

// QueueBuild implements Store.
func (s *PostgresStore) QueueBuild(ctx context.Context, serviceID string, req BuildRequest, now time.Time) (Build, Change, error) {
	if !ValidCommit(req.Commit) && !ValidDigest(req.Commit) {
		return Build{}, Change{}, kindError(ErrInvalid, fmt.Errorf("commit %q must be a full SHA", req.Commit))
	}
	switch req.Trigger {
	case TriggerChange, TriggerPush, TriggerManual, TriggerPreview, TriggerLink:
	default:
		return Build{}, Change{}, fmt.Errorf("state: unknown build trigger %q", req.Trigger)
	}
	var b Build
	var change Change
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		svc, err := s.scanService(tx.QueryRow(ctx, serviceSelect+" WHERE s.id = $1 FOR UPDATE OF s", serviceID))
		if errors.Is(err, pgx.ErrNoRows) {
			return kindError(ErrNotFound, errors.New("the service no longer exists"))
		}
		if err != nil {
			return err
		}
		if b, err = s.queueBuildTx(ctx, tx, svc, req, now, &change); err != nil {
			return err
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return b, change, err
}

// queueBuildTx queues a build of svc, ending any under way, and returns it.
// It adds those and the builders to tell to change, whose generations the
// caller raises.
func (s *PostgresStore) queueBuildTx(ctx context.Context, tx pgx.Tx, svc Service, req BuildRequest, now time.Time, change *Change) (Build, error) {
	var b Build
	if svc.Git == nil {
		return b, kindError(ErrInvalid, fmt.Errorf("%s/%s is not built from git", svc.Project, svc.Name))
	}
	if svc.NodeID == "" {
		return b, kindError(ErrInvalid, fmt.Errorf("%s/%s is not placed on a server yet", svc.Project, svc.Name))
	}
	builder, err := chooseBuilder(ctx, tx, svc.NodeID, req.Offline)
	if err != nil {
		return b, err
	}
	var number int
	if err := tx.QueryRow(ctx, "SELECT coalesce(max(number), 0) + 1 FROM builds WHERE service_id = $1", svc.ID).Scan(&number); err != nil {
		return b, err
	}
	// A pushed commit that is to wait for CI replaces only one still waiting:
	// what builds now already passed, or was asked for by hand.
	held := svc.Git.Waits() && !svc.Git.Uploaded() && (req.Trigger == TriggerPush || req.Trigger == TriggerPreview)
	replaced := active
	if held {
		replaced = []string{string(BuildWaiting)}
	}
	if err := cancelBuilds(ctx, tx, svc, replaced, 0, fmt.Sprintf("superseded by build #%d", number), now, change); err != nil {
		return b, err
	}
	source, err := json.Marshal(svc.Git)
	if err != nil {
		return b, err
	}
	title := req.Title
	if i := strings.IndexByte(title, '\n'); i >= 0 {
		title = title[:i]
	}
	if r := []rune(title); len(r) > 200 {
		title = string(r[:200]) + "…"
	}
	b = Build{
		BuildSummary: BuildSummary{Number: number, Status: BuildQueued, Commit: req.Commit},
		Source:       *svc.Git,
		Trigger:      req.Trigger,
		Title:        strings.TrimSpace(title),
		Image:        workload.BuiltImage(svc.WorkloadName(), number, req.Commit),
		CreatedAt:    now,
	}
	// A held build gets its builder when CI passes.
	node := &builder
	var nextAt *time.Time
	if held {
		b.Status, node, nextAt = BuildWaiting, nil, &now
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO builds (service_id, number, source, commit, branch, trigger, title, image, status, created_at, node_id, variables, held, ci_next_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
		svc.ID, number, source, b.Commit, svc.Git.Branch, b.Trigger, b.Title, b.Image, string(b.Status), now, node,
		len(svc.BuildVars) > 0, held, nextAt); err != nil {
		return b, err
	}
	if !held {
		change.Nodes = appendNode(change.Nodes, builder)
	}
	return b, nil
}

// ListBuilds implements Store.
func (s *PostgresStore) ListBuilds(ctx context.Context, project, env, name string, limit int) ([]Build, error) {
	id, err := serviceID(ctx, s.pool, project, env, name)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, "SELECT "+buildCols+" FROM builds b WHERE b.service_id = $1 ORDER BY b.number DESC LIMIT $2", id, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Build, error) { return scanBuild(row, false) })
}

// GetBuild implements Store.
func (s *PostgresStore) GetBuild(ctx context.Context, project, env, name string, number int) (Build, error) {
	id, err := serviceID(ctx, s.pool, project, env, name)
	if err != nil {
		return Build{}, err
	}
	b, err := scanBuild(s.pool.QueryRow(ctx, "SELECT "+buildCols+", b.log FROM builds b WHERE b.service_id = $1 AND b.number = $2", id, number), true)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, kindError(ErrNotFound, fmt.Errorf("%s has no build #%d", serviceLabel(project, env, name), number))
	}
	return b, err
}

// BuildForDeploy implements Store.
func (s *PostgresStore) BuildForDeploy(ctx context.Context, serviceID string, deploy int) (Build, error) {
	b, err := scanBuild(s.pool.QueryRow(ctx, "SELECT "+buildCols+" FROM builds b WHERE b.service_id = $1 AND b.deploy = $2", serviceID, deploy), false)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	}
	return b, err
}

// SupersededBuilds implements Store: those of the superseded deploys since the
// last one before it that came to an end.
func (s *PostgresStore) SupersededBuilds(ctx context.Context, serviceID string, deploy int) ([]Build, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+buildCols+` FROM builds b JOIN deploys d ON d.service_id = b.service_id AND d.number = b.deploy
		WHERE b.service_id = $1 AND d.status = 'superseded' AND d.number < $2 AND d.number >
			(SELECT coalesce(max(number), 0) FROM deploys WHERE service_id = $1 AND number < $2 AND status <> 'superseded')
		ORDER BY b.number`, serviceID, deploy)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Build, error) { return scanBuild(row, false) })
}

// workloadMatch selects the service a node runs under a workload name.
const workloadMatch = "s.node_id = $1 AND s.workload = $2"

// buildMatch selects the service of a build that a builder runs, by the
// builder, the workload name and the build number.
const buildMatch = "s.workload = $2 AND s.id IN (SELECT service_id FROM builds WHERE node_id = $1 AND number = $3)"

// chooseBuilder picks the builder for a service's build: the service's own
// node if it is one, or else the builder with the fewest builds waiting. One
// that is offline builds only when no other can. A service's own node that is
// not on the mesh builds even so: it could not get the image from elsewhere.
func chooseBuilder(ctx context.Context, tx pgx.Tx, serviceNode string, offline []string) (string, error) {
	if offline == nil {
		offline = []string{} // not NULL
	}
	var id string
	err := tx.QueryRow(ctx,
		`SELECT n.id FROM nodes n
		 WHERE n.builder
		 ORDER BY n.id = ANY($2) AND NOT (n.id = $1 AND (n.mesh_index IS NULL OR n.mesh_key = '')),
		   n.id = $1 DESC,
		   (SELECT count(*) FROM builds b WHERE b.node_id = n.id AND b.status IN ('queued', 'running')),
		   n.enrolled_at, n.id
		 LIMIT 1`, serviceNode, offline).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", kindError(ErrInvalid, errors.New("no server builds images yet; choose one on the Servers page, or with: dok nodes builder <server>"))
	}
	return id, err
}

// MaxJobsSent is how many builds, and how many backups, a server is given at
// once. It works through them one by one, and gets more as they end.
const MaxJobsSent = 50

// ActiveBuilds implements Store.
func (s *PostgresStore) ActiveBuilds(ctx context.Context, nodeID string) ([]BuildJob, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT s.workload, b.number, b.source, b.commit, b.image, s.git_token IS NOT NULL OR `+appCovers+` OR `+connectionCovers+`, b.variables,
		   coalesce(jsonb_typeof(s.spec->'command') = 'array' AND jsonb_array_length(s.spec->'command') > 0, false)
		     OR coalesce(jsonb_typeof(s.spec->'entrypoint') = 'array' AND jsonb_array_length(s.spec->'entrypoint') > 0, false)
		 FROM builds b JOIN services s ON s.id = b.service_id
		 WHERE b.node_id = $1 AND b.status IN ('queued', 'running')
		 ORDER BY b.status <> 'running', b.created_at, b.service_id, b.number LIMIT $2`, nodeID, MaxJobsSent)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BuildJob, error) {
		var j BuildJob
		var source []byte
		if err := row.Scan(&j.Workload, &j.Number, &source, &j.Commit, &j.Image, &j.Private, &j.Variables, &j.StartCommand); err != nil {
			return j, err
		}
		return j, json.Unmarshal(source, &j.Source)
	})
}

// BuildToken implements Store.
func (s *PostgresStore) BuildToken(ctx context.Context, nodeID, workloadName string, number int) (token, repository string, err error) {
	var projectID string
	err = s.pool.QueryRow(ctx,
		`SELECT CASE WHEN s.git->>'repository' = b.source->>'repository' THEN coalesce(s.git_token, '') ELSE '' END,
		   b.source->>'repository', s.project_id FROM builds b JOIN services s ON s.id = b.service_id JOIN projects p ON p.id = s.project_id
		 WHERE b.node_id = $1 AND s.workload = $2 AND b.number = $3 AND b.status IN ('queued', 'running')`,
		nodeID, workloadName, number).Scan(&token, &repository, &projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	token, err = s.keys.openString(projectScope(projectID), labelGitToken, token)
	return token, repository, err
}

// BuildUpload implements Store.
func (s *PostgresStore) BuildUpload(ctx context.Context, nodeID, workloadName string, number int) (string, error) {
	var digest string
	err := s.pool.QueryRow(ctx,
		`SELECT b.commit FROM builds b JOIN services s ON s.id = b.service_id
		 WHERE b.node_id = $1 AND s.workload = $2 AND b.number = $3 AND b.status IN ('queued', 'running')
		   AND b.source->>'repository' = $4`,
		nodeID, workloadName, number, UploadRepository).Scan(&digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return digest, err
}

// BuildGitHubDeployment implements Store.
func (s *PostgresStore) BuildGitHubDeployment(ctx context.Context, serviceID string, number int) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, "SELECT coalesce(github_deployment, 0) FROM builds WHERE service_id = $1 AND number = $2", serviceID, number).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

// SetBuildGitHubDeployment implements Store.
func (s *PostgresStore) SetBuildGitHubDeployment(ctx context.Context, serviceID string, number int, id int64) error {
	_, err := s.pool.Exec(ctx, "UPDATE builds SET github_deployment = $3 WHERE service_id = $1 AND number = $2", serviceID, number, id)
	return err
}

// oldBuilderMessage fails a build that ran without its variables.
const oldBuilderMessage = "the server's agent is too old to give a build its variables, so it built without them: upgrade it, then deploy again"

// noLongerBuilt is why a build of a service that now runs an image ends.
const noLongerBuilt = "the service runs an image now, and is no longer built"

// UpdateBuild implements Store.
func (s *PostgresStore) UpdateBuild(ctx context.Context, nodeID, workloadName string, number int, upd BuildUpdate, now time.Time) (BuildOutcome, error) {
	var out BuildOutcome
	if upd.Status == BuildQueued {
		return out, nil // nothing to record
	}
	if upd.Status != BuildRunning && upd.Status != BuildSucceeded && upd.Status != BuildFailed {
		return out, fmt.Errorf("state: a node cannot report a build as %q", upd.Status)
	}
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		svc, err := s.scanService(tx.QueryRow(ctx, serviceSelect+" WHERE "+buildMatch+" FOR UPDATE OF s", nodeID, workloadName, number))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // not this node's, or gone
		}
		if err != nil {
			return err
		}
		out.Service = svc
		var status string
		var variables bool
		err = tx.QueryRow(ctx, "SELECT status, variables FROM builds WHERE service_id = $1 AND number = $2 FOR UPDATE",
			svc.ID, number).Scan(&status, &variables)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !BuildStatus(status).Active()) {
			return nil // canceled, or settled already
		}
		if err != nil {
			return err
		}

		if upd.Status == BuildRunning {
			// A log that got shorter is that of a new try: the agent was
			// restarted. Its time counts anew, as it does there.
			_, err := tx.Exec(ctx,
				`UPDATE builds SET status = 'running', log = $4, log_size = $5, message = '',
				   started_at = CASE WHEN started_at IS NULL OR $5 < log_size THEN $3 ELSE started_at END
				 WHERE service_id = $1 AND number = $2`,
				svc.ID, number, now, upd.Log, upd.LogSize)
			if err != nil {
				return err
			}
			out.Build, err = scanBuild(tx.QueryRow(ctx, "SELECT "+buildCols+" FROM builds b WHERE b.service_id = $1 AND b.number = $2", svc.ID, number), false)
			return err
		}

		// An agent from before build variables builds without them, and
		// says nothing: its image must not be deployed.
		if upd.Status == BuildSucceeded && variables && !upd.Variables {
			upd.Status, upd.Message = BuildFailed, oldBuilderMessage
		}
		out.Settled = true
		var site []byte
		if upd.Status == BuildSucceeded && upd.Site != nil {
			if site, err = json.Marshal(upd.Site); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx,
			`UPDATE builds SET status = $3, message = $4, log = $5, log_size = $6,
			   started_at = coalesce(started_at, $7), finished_at = $7, site = $8
			 WHERE service_id = $1 AND number = $2`,
			svc.ID, number, string(upd.Status), upd.Message, upd.Log, upd.LogSize, now, site); err != nil {
			return err
		}
		build, err := scanBuild(tx.QueryRow(ctx, "SELECT "+buildCols+" FROM builds b WHERE b.service_id = $1 AND b.number = $2", svc.ID, number), false)
		if err != nil {
			return err
		}
		out.Build = build
		// The build leaves the node's desired state either way.
		out.Change.Nodes = []string{nodeID}
		if upd.Status == BuildFailed {
			return bumpNodes(ctx, tx, out.Change.Nodes)
		}
		// A newer commit still waiting for CI, or refused by it, does not
		// stand in the way of one that was let through.
		var newer int
		if err := tx.QueryRow(ctx, "SELECT coalesce(max(number), 0) FROM builds WHERE service_id = $1 AND number > $2 AND NOT held",
			svc.ID, number).Scan(&newer); err != nil {
			return err
		}
		if newer != 0 {
			out.NotDeployed = fmt.Sprintf("build #%d is newer", newer)
		} else if svc.Git == nil {
			out.NotDeployed = noLongerBuilt
		} else if err := s.deployBuild(ctx, tx, svc, build, now, &out); err != nil {
			return err
		}
		if out.NotDeployed != "" {
			if _, err := tx.Exec(ctx, "UPDATE builds SET message = $3 WHERE service_id = $1 AND number = $2",
				svc.ID, number, "not deployed: "+out.NotDeployed); err != nil {
				return err
			}
			out.Build.Message = "not deployed: " + out.NotDeployed
			return bumpNodes(ctx, tx, out.Change.Nodes)
		}
		return nil
	})
	return out, err
}

// deployBuild makes a deploy of the service's current spec with the build's
// image. A deploy that cannot be placed leaves the build succeeded but not
// deployed.
func (s *PostgresStore) deployBuild(ctx context.Context, tx pgx.Tx, svc Service, b Build, now time.Time, out *BuildOutcome) error {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	spec := svc.Spec
	spec.Image = b.Image
	deployed, change, err := s.putServiceTx(ctx, sp, svc.Project, svc.Environment, spec, settingsOf(svc), now,
		deployMeta{force: true, message: fmt.Sprintf("build #%d", b.Number), fromBuild: true})
	if err != nil {
		_ = sp.Rollback(ctx)
		if errors.Is(err, ErrInvalid) {
			out.NotDeployed = err.Error()
			return nil
		}
		return err
	}
	if _, err := sp.Exec(ctx, "UPDATE builds SET deploy = $3 WHERE service_id = $1 AND number = $2",
		svc.ID, b.Number, deployed.Deploy.Number); err != nil {
		_ = sp.Rollback(ctx)
		return err
	}
	if err := sp.Commit(ctx); err != nil {
		return err
	}
	out.Deployed = true
	out.Build.Deploy = deployed.Deploy.Number
	out.Service = deployed
	for _, n := range change.Nodes {
		if n != out.Change.Nodes[0] {
			out.Change.Nodes = append(out.Change.Nodes, n)
		}
	}
	return nil
}

// SetBuilder implements Store.
func (s *PostgresStore) SetBuilder(ctx context.Context, nodeID string, settings *BuilderSettings) (Node, Change, error) {
	if settings != nil {
		if settings.CPUMillis != 0 && settings.CPUMillis < 100 {
			return Node{}, Change{}, kindError(ErrInvalid, errors.New("a builder needs at least 0.1 CPU"))
		}
		if settings.MemoryBytes != 0 && settings.MemoryBytes < 256<<20 {
			return Node{}, Change{}, kindError(ErrInvalid, errors.New("a builder needs at least 256 MiB of memory"))
		}
	}
	var node Node
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		var cpu, mem int64
		on := settings != nil
		if on {
			cpu, mem = settings.CPUMillis, settings.MemoryBytes
		} else {
			rows, err := tx.Query(ctx, `SELECT p.name || '/' || s.name FROM builds b JOIN services s ON s.id = b.service_id
				JOIN projects p ON p.id = s.project_id
				WHERE b.node_id = $1 AND b.status IN ('queued', 'running') ORDER BY 1`, nodeID)
			if err != nil {
				return err
			}
			names, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			if len(names) > 0 {
				return kindError(ErrConflict, fmt.Errorf("server %s is building %s; cancel the builds or wait for them to finish",
					nodeID, strings.Join(names, ", ")))
			}
		}
		tag, err := tx.Exec(ctx,
			"UPDATE nodes SET builder = $2, build_cpu_millis = $3, build_memory_bytes = $4, generation = generation + 1 WHERE id = $1",
			nodeID, on, cpu, mem)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return kindError(ErrNotFound, fmt.Errorf("server %s does not exist", nodeID))
		}
		change, err = s.placeWaiting(ctx, tx)
		if err != nil {
			return err
		}
		if !slices.Contains(change.Nodes, nodeID) {
			change.Nodes = append(change.Nodes, nodeID)
		}
		node, err = scanNode(tx.QueryRow(ctx, "SELECT "+nodeCols+" FROM nodes WHERE id = $1", nodeID))
		return err
	})
	return node, change, err
}

func gitEqual(a, b *GitSource) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.SameBuild(*b) && slices.Equal(a.Watch, b.Watch) && sameCIGate(*a, *b) && a.BuildTimeout() == b.BuildTimeout()
}

// BuildNodes implements Store.
func (s *PostgresStore) BuildNodes(ctx context.Context, images []string) (map[string]string, error) {
	out := map[string]string{}
	if len(images) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT ON (image) image, node_id FROM `+builtImages+`
		 WHERE image = ANY($1)
		 ORDER BY image, finished_at DESC NULLS LAST`, images)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var image, node string
		if err := rows.Scan(&image, &node); err != nil {
			return nil, err
		}
		out[image] = node
	}
	return out, rows.Err()
}

// builtImages is every image DokForge built and where: by the builds there
// are, and by what was kept of the removed ones.
const builtImages = `(SELECT image, node_id, finished_at FROM builds WHERE status = 'succeeded' AND node_id IS NOT NULL
	UNION ALL SELECT image, node_id, NULL FROM orphaned_images) b`

// keepSharedImages remembers where the images of services about to be
// removed were built, for those another service runs. where picks the
// services' builds by arg.
func keepSharedImages(ctx context.Context, tx pgx.Tx, where string, arg any) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO orphaned_images (image, node_id)
		 SELECT DISTINCT ON (b.image) b.image, b.node_id FROM builds b
		 WHERE `+where+` AND b.status = 'succeeded' AND b.node_id IS NOT NULL
		   AND EXISTS (SELECT 1 FROM services s WHERE s.id <> b.service_id AND s.spec->>'image' = b.image)
		 ORDER BY b.image, b.finished_at DESC
		 ON CONFLICT (image) DO NOTHING`, arg)
	return err
}

// WorkloadNames implements Store.
func (s *PostgresStore) WorkloadNames(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, "SELECT workload FROM services ORDER BY 1")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// RegistryKeep implements Store. An image is kept while any service runs it,
// not only the one that built it: a preview can run its base environment's.
func (s *PostgresStore) RegistryKeep(ctx context.Context, nodeID string) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT b.image FROM `+builtImages+`
		 WHERE b.node_id = $1 AND EXISTS (SELECT 1 FROM services s WHERE s.spec->>'image' = b.image) ORDER BY 1`, nodeID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
