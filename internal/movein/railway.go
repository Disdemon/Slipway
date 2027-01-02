package movein

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Railway's API, read from its documentation and from the schema and source of
// its own command line tool in December 2026. It is GraphQL, so what only
// reads is sent with POST too. Never send a mutation. See
// docs/adr/0114-moving-in-from-railway.md.

const (
	railwayAPI  = "https://backboard.railway.com"
	railwayPath = "/graphql/v2"
	// railwayBatch is how many services' variables one request asks for: the
	// free plan allows a hundred requests an hour.
	railwayBatch = 10
	// railwayPort is where an app listens that nobody gave a port.
	railwayPort = 8080
)

const (
	railwayWorkspaces = `query { apiToken { workspaces { id name } } }`
	railwayProjects   = `query($workspace: String, $after: String) {
  projects(workspaceId: $workspace, first: 100, after: $after) { edges { node { id name deletedAt } } pageInfo { hasNextPage endCursor } }
}`
	railwayProject = `query($id: String!) {
  project(id: $id) {
    environments(first: 500, isEphemeral: false) { edges { node { id name canAccess deletedAt } } }
    buckets(first: 500) { edges { node { id name } } }
  }
}`
	railwayEnvironment = `query($id: String!, $project: String!) {
  environment(id: $id, projectId: $project) {
    serviceInstances(first: 500) { edges { node {
      serviceId serviceName deletedAt source { image repo } builder buildCommand startCommand preDeployCommand rootDirectory
      dockerfilePath watchPatterns healthcheckPath healthcheckTimeout cronSchedule numReplicas sleepApplication
      domains { serviceDomains { domain targetPort } customDomains { domain targetPort } }
      latestDeployment { meta }
    } } }
    deploymentTriggers(first: 500) { edges { node { serviceId repository branch checkSuites } } }
    volumeInstances(first: 500) { edges { node { serviceId mountPath isPendingDeletion deletedAt volume { name } } } }
    variables(first: 10000) { edges { node { name serviceId isSealed } } }
  }
}`
	// The settings the schema has no fields for. What it answers is described
	// nowhere, so nothing depends on it.
	railwayConfig = `query($id: String!) { environment(id: $id) { config(decryptVariables: false) } }`
)

type railwayList[T any] struct {
	Edges []struct {
		Node T `json:"node"`
	} `json:"edges"`
	PageInfo struct {
		HasNextPage bool   `json:"hasNextPage"`
		EndCursor   string `json:"endCursor"`
	} `json:"pageInfo"`
}

func (l railwayList[T]) all() []T {
	out := make([]T, 0, len(l.Edges))
	for _, e := range l.Edges {
		out = append(out, e.Node)
	}
	return out
}

type railwayDomain struct {
	Domain     string `json:"domain"`
	TargetPort int    `json:"targetPort"`
}

type railwayInstance struct {
	ServiceID   string  `json:"serviceId"`
	ServiceName string  `json:"serviceName"`
	DeletedAt   *string `json:"deletedAt"`
	Source      *struct {
		Image string `json:"image"`
		Repo  string `json:"repo"`
	} `json:"source"`
	Builder            string          `json:"builder"`
	BuildCommand       string          `json:"buildCommand"`
	StartCommand       string          `json:"startCommand"`
	PreDeployCommand   json.RawMessage `json:"preDeployCommand"`
	RootDirectory      string          `json:"rootDirectory"`
	DockerfilePath     string          `json:"dockerfilePath"`
	WatchPatterns      []string        `json:"watchPatterns"`
	HealthcheckPath    string          `json:"healthcheckPath"`
	HealthcheckTimeout int             `json:"healthcheckTimeout"`
	CronSchedule       string          `json:"cronSchedule"`
	NumReplicas        int             `json:"numReplicas"`
	SleepApplication   bool            `json:"sleepApplication"`
	Domains            struct {
		Service []railwayDomain `json:"serviceDomains"`
		Custom  []railwayDomain `json:"customDomains"`
	} `json:"domains"`
	LatestDeployment *struct {
		Meta json.RawMessage `json:"meta"`
	} `json:"latestDeployment"`
}

type railwayEnv struct {
	Instances railwayList[railwayInstance] `json:"serviceInstances"`
	Triggers  railwayList[struct {
		ServiceID   string `json:"serviceId"`
		Repository  string `json:"repository"`
		Branch      string `json:"branch"`
		CheckSuites bool   `json:"checkSuites"`
	}] `json:"deploymentTriggers"`
	Volumes railwayList[struct {
		ServiceID       string  `json:"serviceId"`
		MountPath       string  `json:"mountPath"`
		PendingDeletion bool    `json:"isPendingDeletion"`
		DeletedAt       *string `json:"deletedAt"`
		Volume          struct {
			Name string `json:"name"`
		} `json:"volume"`
	}] `json:"volumeInstances"`
	Variables railwayList[struct {
		Name      string `json:"name"`
		ServiceID string `json:"serviceId"`
		Sealed    bool   `json:"isSealed"`
	}] `json:"variables"`
}

// railwaySettings are those only the environment's config has.
type railwaySettings struct {
	Source struct {
		Branch string `json:"branch"`
	} `json:"source"`
	Deploy struct {
		Regions map[string]*struct {
			Replicas int `json:"numReplicas"`
		} `json:"multiRegionConfig"`
		Registry json.RawMessage `json:"registryCredentials"`
		Limits   struct {
			Containers struct {
				CPU    float64 `json:"cpu"`
				Memory float64 `json:"memoryBytes"`
			} `json:"containers"`
		} `json:"limitOverride"`
	} `json:"deploy"`
	Parent string `json:"parentServiceId"`
	Role   string `json:"clusterRole"`
}

type railwayProxy struct {
	Domain    string  `json:"domain"`
	Inside    int     `json:"applicationPort"`
	Outside   int     `json:"proxyPort"`
	DeletedAt *string `json:"deletedAt"`
}

// railwayService is a service of one environment, with all that is known.
type railwayService struct {
	railwayInstance
	set railwaySettings
	it  *Item
	// raw are its variables with their references, and real the values they
	// come down to, with those Railway gives it.
	raw, real map[string]string
	sealed    []string
	proxies   []railwayProxy
	engine    string
	image     string
	port      int
	// has are the variables it will have here, and lost those that cannot be
	// made, by what they refer to.
	has  map[string]bool
	lost map[string]string
}

// ask sends a query and reads its answer.
func (c *client) ask(ctx context.Context, query string, vars map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	var said struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := c.send(ctx, railwayPath, body, &said); err != nil {
		return err
	}
	if len(said.Errors) > 0 {
		m := short(said.Errors[0].Message)
		if strings.Contains(strings.ToLower(m), "not authorized") {
			return errNotAllowed
		}
		return errorf("%s could not answer: %s", c.title, m)
	}
	if err := json.Unmarshal(said.Data, out); err != nil {
		return errorf("%s answered something DokForge does not understand. Look for a newer version of DokForge.", c.title)
	}
	return nil
}

var errNotAllowed = &Error{"Railway does not let this token read everything. Make an account token, or one of the workspace. A project token is not enough."}

func readRailway(ctx context.Context, c *client) (*Survey, error) {
	var who struct {
		Token struct {
			Workspaces []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"workspaces"`
		} `json:"apiToken"`
	}
	if err := c.ask(ctx, railwayWorkspaces, nil, &who); err != nil {
		return nil, err
	}
	s := &Survey{}
	seen := map[string]bool{}
	for _, w := range who.Token.Workspaces {
		for after := any(nil); ; {
			var got struct {
				Projects railwayList[struct {
					ID        string  `json:"id"`
					Name      string  `json:"name"`
					DeletedAt *string `json:"deletedAt"`
				}] `json:"projects"`
			}
			if err := c.ask(ctx, railwayProjects, map[string]any{"workspace": w.ID, "after": after}, &got); err != nil {
				return nil, err
			}
			for _, p := range got.Projects.all() {
				if p.DeletedAt == nil && !seen[p.ID] {
					seen[p.ID] = true
					s.Projects = append(s.Projects, &Project{ID: p.ID, Name: p.Name})
				}
			}
			if !got.Projects.PageInfo.HasNextPage || got.Projects.PageInfo.EndCursor == "" {
				break
			}
			after = got.Projects.PageInfo.EndCursor
		}
	}
	err := each(len(s.Projects), func(i int) error { return readRailwayProject(ctx, c, s.Projects[i]) })
	if err != nil {
		return nil, err
	}
	items := 0
	for _, p := range s.Projects {
		for _, e := range p.Environments {
			items += len(e.Items)
		}
	}
	if items > maxItems {
		return nil, errorf("There are %d apps there, more than DokForge reads at once.", items)
	}
	return s, nil
}

func readRailwayProject(ctx context.Context, c *client, p *Project) error {
	type named struct {
		ID        string  `json:"id"`
		Name      string  `json:"name"`
		CanAccess bool    `json:"canAccess"`
		DeletedAt *string `json:"deletedAt"`
	}
	var got struct {
		Project struct {
			Environments railwayList[named] `json:"environments"`
			Buckets      railwayList[named] `json:"buckets"`
		} `json:"project"`
	}
	if err := c.ask(ctx, railwayProject, map[string]any{"id": p.ID}, &got); err != nil {
		return err
	}
	buckets := got.Project.Buckets.all()
	envs := slices.DeleteFunc(got.Project.Environments.all(), func(e named) bool { return e.DeletedAt != nil })
	p.Environments = make([]*Environment, len(envs))
	return each(len(envs), func(i int) error {
		e := &Environment{ID: envs[i].ID, Name: envs[i].Name, Shared: map[string]string{}}
		p.Environments[i] = e
		if !envs[i].CanAccess {
			e.Items = []*Item{{ID: "environment:" + e.ID, Kind: KindApp, Name: e.Name, Problem: "The token may not see this environment."}}
			return nil
		}
		if err := readRailwayEnvironment(ctx, c, p.ID, e); err != nil {
			return err
		}
		if len(e.Items) == 0 {
			return nil // a bucket alone is nothing to move
		}
		for _, b := range buckets {
			e.Items = append(e.Items, &Item{ID: "bucket:" + b.ID, Kind: KindBucket, Name: b.Name, What: "storage bucket",
				Problem: "Its files stay at Railway, and the apps here use it there too: what you upload or delete while you try changes the real files. The guide says how to bring them over."})
		}
		return nil
	})
}

func readRailwayEnvironment(ctx context.Context, c *client, project string, e *Environment) error {
	var got struct {
		Environment railwayEnv `json:"environment"`
	}
	if err := c.ask(ctx, railwayEnvironment, map[string]any{"id": e.ID, "project": project}, &got); err != nil {
		return err
	}
	env := got.Environment
	settings := struct {
		Environment struct {
			Config struct {
				Services map[string]json.RawMessage `json:"services"`
			} `json:"config"`
		} `json:"environment"`
	}{}
	if err := c.ask(ctx, railwayConfig, map[string]any{"id": e.ID}, &settings); err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	var services []*railwayService
	at := map[string]*railwayService{}
	for _, in := range env.Instances.all() {
		if in.DeletedAt != nil || in.ServiceID == "" {
			continue
		}
		s := &railwayService{railwayInstance: in, raw: map[string]string{}, real: map[string]string{}, has: map[string]bool{}, lost: map[string]string{},
			it: &Item{ID: in.ServiceID, Kind: KindApp, Name: cmp.Or(in.ServiceName, "app")}}
		_ = json.Unmarshal(settings.Environment.Config.Services[in.ServiceID], &s.set)
		s.fromDeployment()
		services, at[in.ServiceID] = append(services, s), s
		e.Items = append(e.Items, s.it)
	}
	sealed := map[string]bool{}
	for _, v := range env.Variables.all() {
		switch s := at[v.ServiceID]; {
		case !v.Sealed:
		case v.ServiceID == "":
			sealed[v.Name] = true
		case s != nil:
			s.sealed = append(s.sealed, v.Name)
		}
	}
	if err := readRailwayVariables(ctx, c, project, e, services, sealed); err != nil {
		return err
	}

	for _, s := range services {
		s.look(at)
	}
	r := &railwayRefs{at: at, byName: map[string]*railwayService{}, shared: e.Shared, sealed: sealed}
	for _, s := range services {
		r.byName[strings.ToLower(s.ServiceName)] = s
	}
	r.leaveOut(services)
	for _, s := range services {
		if s.it.Problem != "" {
			continue
		}
		vars := r.variables(s)
		s.it.Variables = len(vars)
		if s.engine != "" {
			s.database(vars)
			continue
		}
		var branch, repo string
		var trigger, checks bool
		for _, t := range env.Triggers.all() {
			if t.ServiceID == s.ServiceID {
				trigger, repo, branch, checks = true, t.Repository, t.Branch, t.CheckSuites
			}
		}
		s.application(vars, cmp.Or(repo, s.repo()), cmp.Or(branch, s.set.Source.Branch), trigger, checks)
		for _, v := range env.Volumes.all() {
			if v.ServiceID == s.ServiceID && v.DeletedAt == nil && !v.PendingDeletion && s.it.Problem == "" {
				s.it.volume(cmp.Or(v.Volume.Name, "data"), v.MountPath)
			}
		}
	}
	return nil
}

func (s *railwayService) repo() string {
	if s.Source == nil {
		return ""
	}
	return s.Source.Repo
}

// fromDeployment fills in what a railway.json in the repository says, which
// only the last deploy knows, where it can be found.
func (s *railwayService) fromDeployment() {
	if s.LatestDeployment == nil {
		return
	}
	var meta struct {
		Manifest struct {
			Build struct {
				Command    string `json:"buildCommand"`
				Dockerfile string `json:"dockerfilePath"`
			} `json:"build"`
			Deploy struct {
				Start         string          `json:"startCommand"`
				PreDeploy     json.RawMessage `json:"preDeployCommand"`
				HealthPath    string          `json:"healthcheckPath"`
				HealthTimeout int             `json:"healthcheckTimeout"`
				Cron          string          `json:"cronSchedule"`
			} `json:"deploy"`
		} `json:"serviceManifest"`
	}
	if json.Unmarshal(s.LatestDeployment.Meta, &meta) != nil {
		return
	}
	b, d := meta.Manifest.Build, meta.Manifest.Deploy
	s.BuildCommand = cmp.Or(s.BuildCommand, b.Command)
	s.DockerfilePath = cmp.Or(s.DockerfilePath, b.Dockerfile)
	s.StartCommand = cmp.Or(s.StartCommand, d.Start)
	s.HealthcheckPath = cmp.Or(s.HealthcheckPath, d.HealthPath)
	s.HealthcheckTimeout = cmp.Or(s.HealthcheckTimeout, d.HealthTimeout)
	s.CronSchedule = cmp.Or(s.CronSchedule, d.Cron)
	if commandText(s.PreDeployCommand) == "" {
		s.PreDeployCommand = d.PreDeploy
	}
}

// commandText is a command that is text or a list of it.
func commandText(raw json.RawMessage) string {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return strings.TrimSpace(one)
	}
	var several []string
	if json.Unmarshal(raw, &several) != nil {
		return ""
	}
	return strings.TrimSpace(strings.Join(several, " && "))
}

// readRailwayVariables reads the variables of the environment and its
// services, with their references and without.
func readRailwayVariables(ctx context.Context, c *client, project string, e *Environment, services []*railwayService, sealed map[string]bool) error {
	batches := slices.Collect(slices.Chunk(services, railwayBatch))
	if len(batches) == 0 {
		return nil
	}
	return each(len(batches), func(n int) error {
		var q, head strings.Builder
		vars := map[string]any{"project": project, "environment": e.ID}
		if n == 0 {
			q.WriteString("  shared: variables(projectId: $project, environmentId: $environment, unrendered: true)\n")
			q.WriteString("  sharedReal: variables(projectId: $project, environmentId: $environment)\n")
		}
		for i, s := range batches[n] {
			fmt.Fprintf(&head, ", $s%d: String!", i)
			vars[fmt.Sprintf("s%d", i)] = s.ServiceID
			fmt.Fprintf(&q, "  raw%[1]d: variables(projectId: $project, environmentId: $environment, serviceId: $s%[1]d, unrendered: true)\n", i)
			fmt.Fprintf(&q, "  real%[1]d: variablesForServiceDeployment(projectId: $project, environmentId: $environment, serviceId: $s%[1]d)\n", i)
			fmt.Fprintf(&q, "  tcp%[1]d: tcpProxies(environmentId: $environment, serviceId: $s%[1]d) { domain applicationPort proxyPort deletedAt }\n", i)
		}
		got := map[string]json.RawMessage{}
		if err := c.ask(ctx, "query($project: String!, $environment: String!"+head.String()+") {\n"+q.String()+"}", vars, &got); err != nil {
			return err
		}
		if n == 0 {
			real, _ := railwayValues(got["sharedReal"])
			raw, _ := railwayValues(got["shared"])
			for k, v := range raw {
				if strings.Contains(v, "${{") {
					v = real[k]
				}
				if !sealed[k] && !strings.HasPrefix(k, "RAILWAY_") && sharedNameRe.MatchString(k) {
					e.Shared[k] = v
				}
			}
		}
		for i, s := range batches[n] {
			raw, hidden := railwayValues(got[fmt.Sprintf("raw%d", i)])
			real, hiddenToo := railwayValues(got[fmt.Sprintf("real%d", i)])
			s.sealed = append(append(s.sealed, hidden...), hiddenToo...)
			s.raw, s.real = raw, real
			_ = json.Unmarshal(got[fmt.Sprintf("tcp%d", i)], &s.proxies)
			s.proxies = slices.DeleteFunc(s.proxies, func(p railwayProxy) bool { return p.DeletedAt != nil })
			slices.Sort(s.sealed)
			s.sealed = slices.DeleteFunc(slices.Compact(s.sealed), func(k string) bool { return strings.HasPrefix(k, "RAILWAY_") })
			for _, k := range s.sealed {
				delete(s.raw, k)
				delete(s.real, k)
			}
		}
		return nil
	})
}

// railwayValues are the variables of an answer, and the names of those it does
// not show.
func railwayValues(raw json.RawMessage) (map[string]string, []string) {
	var all map[string]*string
	_ = json.Unmarshal(raw, &all)
	out := map[string]string{}
	var hidden []string
	for k, v := range all {
		if v == nil {
			hidden = append(hidden, k)
		} else {
			out[k] = *v
		}
	}
	return out, hidden
}

// railwayOwners are who makes the images of Railway's own databases.
var railwayOwners = []string{"ghcr.io/railwayapp-templates/", "ghcr.io/railwayapp/", "ghcr.io/railway/"}

// railwayEngine is the engine an image runs and the official image of its
// version, or nothing for an image that is no plain database.
func railwayEngine(image string) (engine, official string) {
	ref, _, _ := strings.Cut(strings.TrimSpace(image), "@")
	repo, tag := ref, ""
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		repo, tag = ref[:i], ref[i+1:]
	}
	name := path.Base(repo)
	names := map[string]string{"postgres": state.EnginePostgres, "mysql": state.EngineMySQL, "mariadb": state.EngineMariaDB, "mongo": state.EngineMongoDB, "redis": state.EngineRedis}
	short := strings.TrimPrefix(strings.TrimPrefix(repo, "docker.io/"), "library/")
	if slices.ContainsFunc(railwayOwners, func(o string) bool { return strings.HasPrefix(repo, o) }) {
		names["postgres-ssl"], names["mongodb"] = state.EnginePostgres, state.EngineMongoDB
		if strings.Contains(repo, "postgres") && strings.Contains(name, "patroni") {
			names[name] = state.EnginePostgres
		}
	} else if short != name && short != "bitnami/redis" {
		return "", ""
	}
	if engine = names[name]; engine == "" {
		return "", ""
	}
	official = map[string]string{state.EngineMongoDB: "mongo"}[engine]
	return engine, strings.TrimSuffix(cmp.Or(official, engine)+":"+tag, ":")
}

// host is the name the others reach it by.
func (s *railwayService) host() string {
	return cmp.Or(s.real["RAILWAY_PRIVATE_DOMAIN"], compose.ServiceName(s.ServiceName)+".railway.internal")
}

// railwayDropped are variables that only mean something in Railway's images.
var railwayDropped = map[string]bool{"PGDATA": true, "SSL_CERT_DAYS": true, "LOG_TO_STDOUT": true}

// look finds out what it is, before anything refers to it.
func (s *railwayService) look(at map[string]*railwayService) {
	it := s.it
	it.Hosts = append(it.Hosts, s.host(), byID+s.ServiceID)
	image := ""
	if s.Source != nil {
		image = strings.TrimSpace(s.Source.Image)
	}
	switch root := at[s.set.Parent]; {
	case s.set.Role == "replica" || s.set.Role == "internal" || s.set.Role == "edge":
		it.What = image
		it.Problem = "It is a part of a database that runs on several servers there. The database itself comes along as one, and can get a second copy here."
		if root != nil && root != s && s.set.Role == "edge" {
			root.it.Hosts = append(root.it.Hosts, s.host())
		}
		return
	case strings.Contains(image, "/function-"):
		it.What = "function"
		it.Problem = "It is a function, whose code is only at Railway. Put the code in a repository and deploy that."
		return
	case image == "" && s.repo() == "":
		it.What = "uploaded code"
		it.Problem = "It has no repository or image: its code was uploaded. Deploy it here from a repository."
		return
	}
	s.engine, s.image = railwayEngine(image)
	it.What = image
	for k := range s.raw {
		if !strings.HasPrefix(k, "RAILWAY_") && !(s.engine != "" && railwayDropped[k]) {
			s.has[k] = true
		}
	}
	if s.engine != "" {
		it.Kind = KindDatabase
		for _, k := range railwayPasswords[s.engine] {
			// One that is sealed gets a new value here, which works as well.
			s.has[k] = true
			if i := slices.Index(s.sealed, k); i >= 0 {
				s.sealed = slices.Delete(s.sealed, i, i+1)
				it.note("Its password is sealed, so it gets a new one here. Type in the old one when you copy its data.")
			}
		}
		return
	}
	for _, d := range slices.Concat(s.Domains.Custom, s.Domains.Service) {
		s.port = cmp.Or(s.port, d.TargetPort)
	}
	if n, err := strconv.Atoi(s.real["PORT"]); err == nil {
		s.port = cmp.Or(s.port, n)
	}
	if image == "" {
		s.port = cmp.Or(s.port, railwayPort)
	}
	if !s.has["PORT"] && s.port > 0 && !slices.Contains(s.sealed, "PORT") {
		// Railway tells every app where to listen.
		s.raw["PORT"], s.real["PORT"], s.has["PORT"] = strconv.Itoa(s.port), strconv.Itoa(s.port), true
	}
}

// railwayRefs turns references of Railway's into DokForge's.
type railwayRefs struct {
	at     map[string]*railwayService
	byName map[string]*railwayService
	shared map[string]string
	sealed map[string]bool
}

// railwayGiven are variables Railway gives a service that DokForge has too.
var railwayGiven = map[string]string{"RAILWAY_PRIVATE_DOMAIN": state.VarPrivateHost, "RAILWAY_TCP_PROXY_DOMAIN": state.VarPrivateHost,
	"RAILWAY_SERVICE_NAME": state.VarService, "RAILWAY_PROJECT_NAME": state.VarProject, "RAILWAY_ENVIRONMENT_NAME": state.VarEnvironment}

// reference is DokForge's for one of Railway's, if there is one, and whether it
// leads to a sealed variable.
func (r *railwayRefs) reference(s *railwayService, name string) (ref string, sealed, ok bool) {
	target, key := s, name
	if i := strings.LastIndex(name, "."); i >= 0 {
		scope := strings.ToLower(strings.Trim(strings.TrimSpace(name[:i]), `"'`))
		key = strings.TrimSpace(name[i+1:])
		if scope == "shared" {
			if _, there := r.shared[key]; there {
				return reference(state.SharedName, key), false, true
			}
			return "", r.sealed[key], false
		}
		if target = r.byName[scope]; target == nil {
			return "", false, false
		}
	}
	if root := r.at[target.set.Parent]; target.set.Role == "edge" && root != nil {
		target = root // what stands before a cluster does not come along
	}
	if target.it.Problem != "" {
		return "", slices.Contains(target.sealed, key), false
	}
	if target.has[key] {
		return refer(target.ServiceID, key), false, true
	}
	if slices.Contains(target.sealed, key) {
		return "", true, false
	}
	if given := railwayGiven[key]; given != "" {
		return refer(target.ServiceID, given), false, true
	}
	if key == "RAILWAY_TCP_PROXY_PORT" || key == "RAILWAY_TCP_APPLICATION_PORT" {
		// Inside the project, the way goes straight to the database.
		if len(target.proxies) > 0 {
			return strconv.Itoa(target.proxies[0].Inside), false, true
		}
	}
	return target.real[key], false, target.real[key] != ""
}

// leaveOut finds the variables that cannot come along: their value has one in
// it that is sealed or gone. What refers to those cannot either.
func (r *railwayRefs) leaveOut(services []*railwayService) {
	for again := true; again; {
		again = false
		for _, s := range services {
			for k := range s.raw {
				for _, m := range dokployRefRe.FindAllStringSubmatch(s.raw[k], -1) {
					if !s.has[k] {
						break
					}
					switch _, sealed, ok := r.reference(s, m[1]); {
					case sealed:
						s.sealed = append(s.sealed, k)
					case !ok && s.real[k] == "":
						s.lost[k] = m[1]
					default:
						continue
					}
					delete(s.has, k)
					again = true
				}
			}
		}
	}
}

var railwayAddressRe = regexp.MustCompile(`(?i)[a-z0-9-]+(\.[a-z0-9-]+)*\.(up\.railway\.app|proxy\.rlwy\.net)\b`)

// variables are a service's, with its references led here.
func (r *railwayRefs) variables(s *railwayService) []variable {
	var out []variable
	for _, k := range slices.Sorted(maps.Keys(s.lost)) {
		s.it.note("%s refers to %s, which has no value there: set it by hand.", k, s.lost[k])
	}
	for _, k := range slices.Sorted(maps.Keys(s.raw)) {
		if !s.has[k] {
			continue
		}
		v := variable{key: k, instead: s.real[k]}
		failed := false
		v.value = dokployRefRe.ReplaceAllStringFunc(s.raw[k], func(ref string) string {
			name := dokployRefRe.FindStringSubmatch(ref)[1]
			to, _, ok := r.reference(s, name)
			failed = failed || !ok
			return to
		})
		if failed {
			v.value = v.instead
		}
		if m := railwayAddressRe.FindString(v.value); m != "" && s.engine == "" {
			s.it.note("%s still leads to %s, at Railway: change it before you switch.", k, m)
		}
		out = append(out, v)
	}
	slices.Sort(s.sealed)
	s.it.Sealed = slices.Compact(s.sealed)
	if n := len(s.it.Sealed); n > 0 {
		s.it.note("Railway shows sealed variables to nobody, so type %s in here: %s.", map[bool]string{true: "this one", false: "these"}[n == 1], strings.Join(s.it.Sealed, ", "))
	}
	return out
}

// railwayPasswords are the secrets of each engine.
var railwayPasswords = map[string][]string{
	state.EnginePostgres: {"POSTGRES_PASSWORD"},
	state.EngineMySQL:    {"MYSQL_ROOT_PASSWORD", "MYSQL_PASSWORD"},
	state.EngineMariaDB:  {"MARIADB_ROOT_PASSWORD", "MARIADB_PASSWORD"},
	state.EngineMongoDB:  {"MONGO_INITDB_ROOT_PASSWORD"},
	state.EngineRedis:    {"REDIS_PASSWORD"},
}

func (s *railwayService) database(vars []variable) {
	it := s.it
	passwords := map[string]string{}
	for _, k := range railwayPasswords[s.engine] {
		if v := s.real[k]; v != "" && s.has[k] {
			passwords[k] = v
		}
	}
	instead := map[string]string{}
	for i, v := range vars {
		// The same password under another name is no variable to read.
		for _, k := range slices.Sorted(maps.Keys(passwords)) {
			if pw := passwords[k]; v.key != k && len(pw) >= minPassword {
				vars[i].value = strings.ReplaceAll(vars[i].value, pw, refer(s.ServiceID, k))
			}
		}
		instead[v.key] = v.instead
	}
	spec := workload.Spec{}
	s.limits(&spec)
	old := it.What
	it.setDatabase(s.engine, s.image, spec, vars, nil, passwords)
	it.What = old
	if it.database == nil {
		it.app.spec.Image = old
		return
	}
	it.What = s.image
	it.database.instead = instead
	for _, p := range s.proxies {
		it.OpenAt, it.Port = p.Domain, p.Outside
	}
	if s.set.Role == "root" {
		it.note("It runs on several servers there, and as one database here. Give it a second copy once its data is here.")
	}
}

func (s *railwayService) limits(spec *workload.Spec) {
	l := s.set.Deploy.Limits.Containers
	spec.MemoryBytes, spec.CPUMillis = int64(l.Memory), int64(l.CPU*1000)
	checkLimits(s.it, spec)
}

// shell runs a command as Railway does: in place of what the image starts.
func shell(command string) []string { return []string{"/bin/sh", "-c", command} }

func (s *railwayService) application(vars []variable, repo, branch string, trigger, checks bool) {
	it := s.it
	a := &app{vars: vars, replicas: s.NumReplicas}
	it.app = a
	regions := 0
	for _, r := range s.set.Deploy.Regions {
		if r != nil {
			regions += r.Replicas
		}
	}
	a.replicas = cmp.Or(regions, a.replicas)
	if repo == "" {
		a.spec.Image = it.What
		if registry := string(s.set.Deploy.Registry); registry != "" && registry != "null" {
			it.note("Its image needs a sign-in: save it here under Settings, Registries first.")
		}
	} else {
		s.build(repo, branch, trigger, checks)
	}
	if s.StartCommand != "" {
		a.spec.Entrypoint = shell(s.StartCommand)
	}
	if c := commandText(s.PreDeployCommand); c != "" {
		a.spec.PreDeploy = &workload.PreDeploy{Command: c}
	}
	if s.HealthcheckPath != "" {
		a.spec.Health = &workload.HealthCheck{Path: "/" + strings.TrimLeft(s.HealthcheckPath, "/"), Port: s.port, TimeoutSeconds: min(s.HealthcheckTimeout, 600)}
	}
	s.limits(&a.spec)
	for _, p := range s.proxies {
		it.note("It is open to other servers there, at %s:%d. Give it a server port in its settings here if something needs that.", p.Domain, p.Outside)
	}
	if s.SleepApplication {
		it.note("It sleeps there while nobody uses it. Here it stays awake until you turn that on in its settings.")
	}
	if s.CronSchedule != "" {
		s.schedule()
		return
	}
	for _, d := range s.Domains.Custom {
		it.address(Address{Host: d.Domain, Port: cmp.Or(d.TargetPort, s.port)})
	}
	for _, d := range s.Domains.Service {
		it.note("Its address %s belongs to Railway, so it stays there.", d.Domain)
		it.Public, it.PublicPort = len(it.Addresses) == 0, cmp.Or(d.TargetPort, s.port)
	}
}

// schedule makes one that starts on a schedule and ends an app that does
// nothing by itself, with a cron job that runs its command.
func (s *railwayService) schedule() {
	it := s.it
	it.app.spec.Once, it.app.spec.Health, it.app.replicas = &workload.Once{}, nil, 1
	it.app.spec.Entrypoint = shell("echo 'This runs as a cron job: see its Cron jobs tab.'")
	if s.StartCommand == "" {
		it.note("It starts on the schedule %s there, with a command that only its image knows. Add a cron job with that command here.", s.CronSchedule)
		return
	}
	it.note("It runs on a schedule. Here that is a cron job, turned off until you switch, so that it does not run in two places.")
	it.schedule(Job{Name: it.Name, Schedule: s.CronSchedule, Timezone: "UTC", Command: s.StartCommand})
}

func (s *railwayService) build(repo, branch string, trigger, checks bool) {
	it, a := s.it, s.it.app
	if !strings.Contains(repo, "://") {
		repo = "https://github.com/" + repo
	}
	g := &state.GitSource{Repository: repo, Branch: branch, Context: folder(s.RootDirectory)}
	a.git = g
	for i := range a.vars {
		a.vars[i].build = true
	}
	for _, w := range s.WatchPatterns {
		g.Watch = append(g.Watch, railwayWatch(w))
	}
	if checks {
		g.WaitForCI = &checks
	}
	if !trigger {
		it.note("A push does not deploy it there. Here it does.")
	}
	if file := cmp.Or(s.DockerfilePath, s.real["RAILWAY_DOCKERFILE_PATH"]); file != "" {
		// It is named from the root folder of the service.
		g.Builder, g.Dockerfile = state.BuilderDockerfile, folder(file)
	} else {
		with := map[string]string{"NIXPACKS": "Nixpacks", "HEROKU": "Heroku's buildpacks", "PAKETO": "Paketo's buildpacks"}[s.Builder]
		it.railpack("", 0, map[string]string{"RAILPACK_BUILD_CMD": s.BuildCommand, "RAILPACK_START_CMD": s.StartCommand})
		g.Builder = "" // its Dockerfile, if it has one
		if with != "" {
			it.note("Without a Dockerfile it is built with Railpack here, not with %s: look at its first build.", with)
		}
	}
	it.What = describe(g)
}

// railwayWatch is a pattern as .gitignore files have them, as DokForge's globs.
func railwayWatch(p string) string {
	p, not := strings.CutPrefix(strings.TrimSpace(p), "!")
	if rooted, ok := strings.CutPrefix(p, "/"); ok {
		p = rooted
	} else if !strings.Contains(strings.TrimSuffix(p, "/"), "/") {
		p = "**/" + p
	}
	if strings.HasSuffix(p, "/") {
		p += "**"
	}
	if not {
		return "!" + p
	}
	return p
}
