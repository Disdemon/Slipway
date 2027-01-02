package movein

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Coolify's API, read from its source at 4.7.

type coolifyApp struct {
	UUID          string `json:"uuid"`
	Name          string `json:"name"`
	EnvironmentID int    `json:"environment_id"`

	FQDN         string `json:"fqdn"`
	Repository   string `json:"git_repository"`
	Branch       string `json:"git_branch"`
	Commit       string `json:"git_commit_sha"`
	SourceType   string `json:"source_type"`
	PrivateKeyID int    `json:"private_key_id"`
	Image        string `json:"docker_registry_image_name"`
	Tag          string `json:"docker_registry_image_tag"`
	BuildPack    string `json:"build_pack"`
	Install      string `json:"install_command"`
	Build        string `json:"build_command"`
	Start        string `json:"start_command"`
	Exposes      string `json:"ports_exposes"`
	Mappings     string `json:"ports_mappings"`
	BaseDir      string `json:"base_directory"`
	PublishDir   string `json:"publish_directory"`
	Pasted       string `json:"dockerfile"`
	Dockerfile   string `json:"dockerfile_location"`
	Target       string `json:"dockerfile_target_build"`
	PreDeploy    string `json:"pre_deployment_command"`
	PostDeploy   string `json:"post_deployment_command"`
	Watch        string `json:"watch_paths"`
	Options      string `json:"custom_docker_run_options"`

	HealthOn   bool   `json:"health_check_enabled"`
	HealthPath string `json:"health_check_path"`
	HealthPort any    `json:"health_check_port"`

	Memory     string `json:"limits_memory"`
	MemoryKept string `json:"limits_memory_reservation"`
	CPUs       string `json:"limits_cpus"`

	AuthOn       bool   `json:"is_http_basic_auth_enabled"`
	AuthUser     string `json:"http_basic_auth_username"`
	AuthPassword string `json:"http_basic_auth_password"`
	// Labels are those of its proxy, as base64.
	Labels string `json:"custom_labels"`

	// Status is how it runs, and after a colon how healthy it is. One that was
	// stopped, or never deployed, has exited.
	Status string `json:"status"`

	ComposeFile    string `json:"docker_compose_location"`
	ComposeDomains string `json:"docker_compose_domains"`
	ComposeRaw     string `json:"docker_compose_raw"`

	// Services from its catalogue:
	Applications []struct {
		Name string `json:"name"`
		FQDN string `json:"fqdn"`
		URL  string `json:"url"`
	} `json:"applications"`

	// Databases:
	Type          string `json:"database_type"`
	DatabaseImage string `json:"image"`
	Public        bool   `json:"is_public"`
	PublicPort    int    `json:"public_port"`
	InternalURL   string `json:"internal_db_url"`
	Conf          string `json:"postgres_conf"`
	PostgresUser  string `json:"postgres_user"`
	PostgresPass  string `json:"postgres_password"`
	PostgresDB    string `json:"postgres_db"`
	MySQLUser     string `json:"mysql_user"`
	MySQLPass     string `json:"mysql_password"`
	MySQLRoot     string `json:"mysql_root_password"`
	MySQLDB       string `json:"mysql_database"`
	MariaUser     string `json:"mariadb_user"`
	MariaPass     string `json:"mariadb_password"`
	MariaRoot     string `json:"mariadb_root_password"`
	MariaDB       string `json:"mariadb_database"`
	MongoUser     string `json:"mongo_initdb_root_username"`
	MongoPass     string `json:"mongo_initdb_root_password"`
	MongoDB       string `json:"mongo_initdb_database"`
}

type coolifyVar struct {
	Key       string  `json:"key"`
	Value     *string `json:"value"`
	Real      *string `json:"real_value"`
	Preview   bool    `json:"is_preview"`
	Runtime   *bool   `json:"is_runtime"`
	Buildtime bool    `json:"is_buildtime"`
	ShownOnce bool    `json:"is_shown_once"`
}

type coolifyStorages struct {
	Persistent []struct {
		Name      string `json:"name"`
		MountPath string `json:"mount_path"`
		HostPath  string `json:"host_path"`
	} `json:"persistent_storages"`
	Files []struct {
		Path        string `json:"fs_path"`
		MountPath   string `json:"mount_path"`
		Content     string `json:"content"`
		IsDirectory bool   `json:"is_directory"`
		IsHostFile  bool   `json:"is_host_file"`
	} `json:"file_storages"`
}

type coolifyTask struct {
	Name      string `json:"name"`
	Command   string `json:"command"`
	Frequency string `json:"frequency"`
	Container string `json:"container"`
	Timeout   int    `json:"timeout"`
	Enabled   *bool  `json:"enabled"`
}

func readCoolify(ctx context.Context, c *client) (*Survey, error) {
	var projects []struct {
		UUID string `json:"uuid"`
		Name string `json:"name"`
	}
	if err := c.get(ctx, "/api/v1/projects", &projects); err != nil {
		if errors.Is(err, errNotFound) {
			return nil, errorf("There is no Coolify at %s. Check the address.", c.base)
		}
		return nil, err
	}
	s := &Survey{Version: coolifyVersion(ctx, c)}
	lists := make([][]coolifyApp, 3)
	kinds := []string{"applications", "services", "databases"}
	if err := each(3, func(i int) error { return c.get(ctx, "/api/v1/"+kinds[i], &lists[i]) }); err != nil {
		if errors.Is(err, errNotFound) {
			return nil, errorf("This Coolify's API does not list its apps. Update it, and try again.")
		}
		return nil, err
	}
	environments := map[int]*Environment{}
	shared := map[*Environment]map[string]map[string]string{}
	found := make([]*Project, len(projects))
	team := coolifyShared(ctx, c, "/api/v1/team/envs")
	perProject := make([][]*Environment, len(projects))
	ids := make([][]int, len(projects))
	values := make([][]map[string]map[string]string, len(projects))
	if err := each(len(projects), func(i int) error {
		p := projects[i]
		found[i] = &Project{ID: p.UUID, Name: p.Name}
		var envs []struct {
			ID   int    `json:"id"`
			UUID string `json:"uuid"`
			Name string `json:"name"`
		}
		if err := c.get(ctx, "/api/v1/projects/"+url.PathEscape(p.UUID)+"/environments", &envs); err != nil && !errors.Is(err, errNotFound) {
			return err
		}
		own := coolifyShared(ctx, c, "/api/v1/projects/"+url.PathEscape(p.UUID)+"/envs")
		for _, e := range envs {
			env := &Environment{ID: cmp.Or(e.UUID, strconv.Itoa(e.ID)), Name: e.Name, Shared: map[string]string{}}
			at := coolifyShared(ctx, c, "/api/v1/projects/"+url.PathEscape(p.UUID)+"/environments/"+url.PathEscape(cmp.Or(e.UUID, e.Name))+"/envs")
			for _, m := range []map[string]string{team, own, at} {
				maps.Copy(env.Shared, m)
			}
			perProject[i] = append(perProject[i], env)
			ids[i] = append(ids[i], e.ID)
			values[i] = append(values[i], map[string]map[string]string{"team": team, "project": own, "environment": at})
		}
		return nil
	}); err != nil {
		return nil, err
	}
	for i := range projects {
		found[i].Environments = perProject[i]
		for j, e := range perProject[i] {
			environments[ids[i][j]], shared[e] = e, values[i][j]
		}
	}
	s.Projects = found

	type job struct {
		kind string
		a    coolifyApp
		it   *Item
		env  *Environment
		vars []coolifyVar
		st   coolifyStorages
		t    []coolifyTask
	}
	var jobs []*job
	for i, list := range lists {
		for _, a := range list {
			env := environments[a.EnvironmentID]
			if env == nil || a.UUID == "" {
				continue
			}
			it := &Item{ID: kinds[i] + ":" + a.UUID, Kind: KindApp, Name: cmp.Or(a.Name, a.UUID), Hosts: []string{a.UUID}}
			switch {
			case i == 1 || a.BuildPack == "dockercompose":
				it.Kind = KindCompose
			case i == 2:
				it.Kind = KindDatabase
			}
			env.Items = append(env.Items, it)
			jobs = append(jobs, &job{kind: kinds[i], a: a, it: it, env: env})
		}
	}
	if len(jobs) > maxItems {
		return nil, errorf("There are %d apps there, more than DokForge reads at once.", len(jobs))
	}
	if err := each(len(jobs), func(i int) error {
		j := jobs[i]
		at := "/api/v1/" + j.kind + "/" + url.PathEscape(j.a.UUID)
		if j.kind == "services" {
			if err := c.get(ctx, at, &j.a); err != nil && !errors.Is(err, errNotFound) {
				return err
			}
		}
		asks := []func() error{
			func() error { return c.get(ctx, at+"/envs", &j.vars) },
			func() error { return c.get(ctx, at+"/storages", &j.st) },
		}
		if j.kind != "databases" {
			asks = append(asks, func() error { return c.get(ctx, at+"/scheduled-tasks", &j.t) })
		}
		for _, ask := range asks {
			if err := ask(); err != nil && !errors.Is(err, errNotFound) {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	for _, j := range jobs {
		// Without the right to read secrets, their fields are not there.
		hidden := slices.ContainsFunc(j.vars, func(v coolifyVar) bool { return v.Value == nil && v.Real == nil && !v.ShownOnce })
		if hidden || j.kind == "services" && j.a.ComposeRaw == "" ||
			j.kind == "databases" && strings.Contains(j.a.Type, "postgres") && j.a.PostgresPass == "" {
			return nil, errorf("This key gets no secrets. Make one with the permissions read and read:sensitive, as an admin of the team.")
		}
		vars := coolifyVars(j.it, j.vars, shared[j.env], j.env.Shared)
		j.it.Variables = len(vars)
		switch {
		case j.kind == "databases":
			j.a.database(j.it, vars)
		case j.it.Kind == KindCompose:
			j.a.compose(j.it, vars, j.st)
		default:
			j.a.application(j.it, vars, j.st)
		}
		if strings.HasPrefix(j.a.Status, "exited") {
			j.it.stopped()
		}
		if j.it.Problem == "" {
			for _, t := range j.t {
				if t.Enabled != nil && !*t.Enabled {
					j.it.note("The schedule %s is off there, so it was left out.", t.Name)
					continue
				}
				sv := strings.TrimSuffix(t.Container, "-"+j.a.UUID)
				if j.it.Kind != KindCompose {
					sv = ""
				}
				j.it.schedule(Job{Name: t.Name, Schedule: t.Frequency, Command: t.Command, TimeoutSeconds: t.Timeout, Service: sv})
			}
		}
	}
	return s, nil
}

// coolifyVersion is the version it says it has: as text, not JSON.
func coolifyVersion(ctx context.Context, c *client) string {
	var raw json.RawMessage
	if err := c.get(ctx, "/api/v1/version", &raw); err != nil {
		return ""
	}
	return strings.Trim(string(raw), `"`)
}

func coolifyShared(ctx context.Context, c *client, at string) map[string]string {
	var vars []coolifyVar
	out := map[string]string{}
	if err := c.get(ctx, at, &vars); err != nil {
		return out // from before the API had them
	}
	for _, v := range vars {
		if v.Value != nil && sharedNameRe.MatchString(v.Key) {
			out[v.Key] = *v.Value
		}
	}
	return out
}

var coolifyRefRe = regexp.MustCompile(`\{\{\s*(team|project|environment|server)\.([A-Za-z0-9_-]+)\s*\}\}`)

func coolifyVars(it *Item, in []coolifyVar, shared map[string]map[string]string, here map[string]string) []variable {
	var out []variable
	for _, v := range in {
		if v.Preview {
			continue
		}
		if v.Value == nil && v.Real == nil {
			it.note("%s is locked there, so its value cannot be read: set it by hand.", v.Key)
			continue
		}
		value := ""
		if v.Value != nil {
			value = *v.Value
		} else {
			value = *v.Real
		}
		value = coolifyRefRe.ReplaceAllStringFunc(value, func(ref string) string {
			m := coolifyRefRe.FindStringSubmatch(ref)
			if val, ok := shared[m[1]][m[2]]; ok {
				if here[m[2]] == val {
					return reference(state.SharedName, m[2])
				}
				return val
			}
			if strings.TrimSpace(*v.Value) == ref && v.Real != nil && *v.Real != ref {
				return strings.Trim(*v.Real, "'")
			}
			it.note("%s refers to %s.%s, which could not be read: set it by hand.", v.Key, m[1], m[2])
			return ""
		})
		runtime := v.Runtime == nil || *v.Runtime
		out = append(out, variable{key: v.Key, value: value, build: v.Buildtime, buildOnly: v.Buildtime && !runtime})
	}
	return out
}

// memory reads Docker's notation, where 0 is no limit.
func memory(s string) int64 {
	s = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "B"))
	s = strings.TrimSuffix(s, "b")
	if s == "" {
		return 0
	}
	unit := map[byte]float64{'k': 1 << 10, 'm': 1 << 20, 'g': 1 << 30, 't': 1 << 40}[s[len(s)-1]]
	if unit != 0 {
		s = s[:len(s)-1]
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return int64(n * cmp.Or(unit, 1))
}

func (a *coolifyApp) limits(it *Item, spec *workload.Spec) {
	cpus, _ := strconv.ParseFloat(strings.TrimSpace(a.CPUs), 64)
	spec.MemoryBytes, spec.MemoryReserved, spec.CPUMillis = memory(a.Memory), memory(a.MemoryKept), int64(cpus*1000)
	checkLimits(it, spec)
}

// urls adds the addresses in a comma-separated list, served at port unless
// they name one.
func (it *Item) urls(list, service string, port int, users []state.BasicAuthUser) {
	for _, s := range strings.Split(list, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !strings.Contains(s, "://") {
			s = "https://" + s
		}
		u, err := url.Parse(s)
		if err != nil {
			continue
		}
		at := port
		if p, err := strconv.Atoi(u.Port()); err == nil {
			at = p
		}
		// Coolify strips a path from what the app is asked for, unless told not to.
		it.address(Address{Host: u.Hostname(), Path: u.Path, Strip: true, Port: at, Service: service, Users: users})
	}
}

func (a *coolifyApp) git(it *Item) (string, string) {
	repo, ssh := repository(a.Repository)
	if !strings.Contains(repo, "://") {
		base := "https://github.com/"
		if strings.Contains(a.SourceType, "Gitlab") {
			base = "https://gitlab.com/"
		}
		repo = base + strings.Trim(repo, "/")
	}
	if ssh || a.PrivateKeyID > 0 {
		it.note("It is fetched with an SSH key there, and over https here.")
	}
	return repo, a.Branch
}

func (a *coolifyApp) application(it *Item, vars []variable, st coolifyStorages) {
	x := &app{replicas: 1, vars: vars}
	it.app = x
	port, _ := strconv.Atoi(strings.TrimSpace(strings.Split(a.Exposes, ",")[0]))
	port = cmp.Or(port, 80)
	switch {
	case a.BuildPack == "dockerimage":
		x.spec.Image = a.Image
		if tag, ok := strings.CutPrefix(a.Tag, "sha256-"); ok {
			x.spec.Image += "@sha256:" + tag
		} else if a.Tag != "" {
			sep := ":"
			if strings.HasPrefix(a.Tag, "sha256:") {
				sep = "@"
			}
			x.spec.Image += sep + a.Tag
		}
		if it.What = x.spec.Image; a.Image == "" {
			it.Problem = "It has no image."
			return
		}
	case a.Pasted != "":
		it.What = "A pasted Dockerfile"
		it.Problem = "Its Dockerfile was pasted there, and DokForge builds from a repository or a folder: put it in one."
		return
	default:
		repo, branch := a.git(it)
		g := &state.GitSource{Repository: repo, Branch: branch, Context: folder(a.BaseDir)}
		x.git = g
		for _, w := range strings.Split(a.Watch, "\n") {
			if w = strings.TrimSpace(w); w != "" {
				g.Watch = append(g.Watch, w)
			}
		}
		if a.BuildPack == "dockerfile" {
			g.Builder = state.BuilderDockerfile
			g.Dockerfile = folder(cmp.Or(a.Dockerfile, "Dockerfile"))
			if a.Target != "" {
				it.note("It builds the stage %s of its Dockerfile there. Here that has to be the last one.", a.Target)
			}
		} else {
			settings := map[string]string{"RAILPACK_INSTALL_CMD": a.Install, "RAILPACK_BUILD_CMD": a.Build, "RAILPACK_START_CMD": a.Start}
			title := map[string]string{"nixpacks": "Nixpacks", "static": "nginx"}[a.BuildPack]
			if dir := folder(a.PublishDir); a.BuildPack == "static" || dir != "" {
				settings["RAILPACK_SPA_OUTPUT_DIR"] = cmp.Or(dir, ".")
			}
			it.railpack(title, port, settings)
		}
		it.What = describe(g)
		if a.Commit != "" && a.Commit != "HEAD" {
			it.note("It stays at the commit %s there. Here it follows its branch.", a.Commit[:min(len(a.Commit), 12)])
		}
	}
	a.limits(it, &x.spec)
	for _, m := range strings.Split(a.Mappings, ",") {
		parts := strings.Split(strings.TrimSpace(m), ":")
		if len(parts) < 2 {
			continue
		}
		target, proto, _ := strings.Cut(parts[len(parts)-1], "/")
		host, err1 := strconv.Atoi(parts[len(parts)-2])
		container, err2 := strconv.Atoi(target)
		if err1 != nil || err2 != nil {
			it.note("The published port %s was left out.", m)
			continue
		}
		p := workload.Port{HostPort: host, ContainerPort: container, Protocol: cmp.Or(proto, "tcp")}
		if len(parts) == 3 {
			p.HostIP = parts[0]
		}
		x.spec.Ports = append(x.spec.Ports, p)
	}
	for _, m := range st.Persistent {
		if m.HostPath != "" {
			it.serverFolder(m.HostPath, m.MountPath)
			continue
		}
		it.volume(strings.TrimPrefix(m.Name, a.UUID+"-"), m.MountPath)
	}
	for _, f := range st.Files {
		if f.IsDirectory {
			it.serverFolder(f.Path, f.MountPath)
			continue
		}
		if f.IsHostFile {
			it.note("%s is the file %s of the server there, which stays behind: add it to its config files here.", f.MountPath, f.Path)
			continue
		}
		x.files = append(x.files, file{path.Clean("/" + f.MountPath), f.Content})
	}
	if a.HealthOn {
		h := &workload.HealthCheck{Path: cmp.Or(a.HealthPath, "/"), Port: port}
		switch p := a.HealthPort.(type) {
		case string:
			if n, err := strconv.Atoi(p); err == nil {
				h.Port = n
			}
		case float64:
			h.Port = int(p)
		}
		x.spec.Health = h
	}
	if a.PreDeploy != "" {
		x.spec.PreDeploy = &workload.PreDeploy{Command: a.PreDeploy}
	}
	if a.PostDeploy != "" {
		it.note("It runs %q after each deploy there. Here a command can run before it.", a.PostDeploy)
	}
	if a.Options != "" {
		it.note("Its own Docker options were left out: %s", a.Options)
	}
	var users []state.BasicAuthUser
	if a.AuthOn {
		users = append(users, state.BasicAuthUser{Username: a.AuthUser, Password: a.AuthPassword})
	}
	from := len(it.Addresses)
	it.urls(a.FQDN, "", port, users)
	guarded := a.guarded()
	for i := from; i < len(it.Addresses); i++ {
		it.Addresses[i].Guard = guarded[it.Addresses[i].Host]
	}
}

var basicAuthRe = regexp.MustCompile(`(?i)\.basicauth\..*`)

// guarded are its hosts that not everyone may open, by the labels someone can
// add to in Coolify. The password it has a field for comes along.
func (a *coolifyApp) guarded() map[string]string {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(a.Labels))
	if err != nil {
		raw = []byte(a.Labels)
	}
	labels := map[string]string{}
	for _, l := range strings.Split(string(raw), "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(l), "=")
		if a.AuthOn && strings.Contains(strings.ToLower(k), ".basicauth.") {
			k, v = basicAuthRe.ReplaceAllString(k, ".compress"), "true"
		}
		labels[k] = v
	}
	return compose.Guarded(labels)
}

func (a *coolifyApp) compose(it *Item, vars []variable, st coolifyStorages) {
	c := &Compose{Variables: varMap(vars)}
	it.Compose = c
	git := a.BuildPack == "dockercompose" && a.ComposeFile != "" && a.Repository != "" && a.Repository != "coollabsio/coolify"
	if git {
		repo, branch := a.git(it)
		c.Git = &state.StackGit{Repository: repo, Branch: branch, Path: folder(path.Join("/", a.BaseDir, a.ComposeFile))}
		it.What = describe(&state.GitSource{Repository: repo, Branch: branch}) + ", " + c.Git.Path
	} else {
		it.What = "Compose file"
		files := map[string]string{}
		for _, f := range st.Files {
			if !f.IsDirectory && !f.IsHostFile {
				files[f.MountPath] = f.Content
			}
		}
		content, err := prepare(it, a.ComposeRaw, c.Variables, func(_, target string) map[string]string {
			if content, ok := files[target]; ok {
				return map[string]string{"": content}
			}
			return nil
		})
		if err != nil {
			it.Problem = err.Error()
			return
		}
		c.Content = content
	}
	var domains map[string]struct {
		Domain string `json:"domain"`
	}
	if a.ComposeDomains != "" && json.Unmarshal([]byte(a.ComposeDomains), &domains) == nil {
		for _, name := range slices.Sorted(maps.Keys(domains)) {
			it.urls(domains[name].Domain, name, 0, nil)
		}
	}
	for _, x := range a.Applications {
		it.urls(cmp.Or(x.URL, x.FQDN), x.Name, 0, nil)
	}
}

func (a *coolifyApp) database(it *Item, vars []variable) {
	spec := workload.Spec{}
	a.limits(it, &spec)
	if a.Conf != "" {
		it.note("It has settings of its own in postgresql.conf there, which stay behind.")
	}
	switch kind := strings.TrimPrefix(a.Type, "standalone-"); kind {
	case "postgresql":
		it.setDatabase(state.EnginePostgres, a.DatabaseImage, spec, vars,
			map[string]string{"POSTGRES_USER": a.PostgresUser, "POSTGRES_DB": a.PostgresDB}, map[string]string{"POSTGRES_PASSWORD": a.PostgresPass})
	case "mysql":
		it.setDatabase(state.EngineMySQL, a.DatabaseImage, spec, vars, map[string]string{"MYSQL_USER": a.MySQLUser, "MYSQL_DATABASE": a.MySQLDB},
			map[string]string{"MYSQL_PASSWORD": a.MySQLPass, "MYSQL_ROOT_PASSWORD": a.MySQLRoot})
	case "mariadb":
		it.setDatabase(state.EngineMariaDB, a.DatabaseImage, spec, vars, map[string]string{"MARIADB_USER": a.MariaUser, "MARIADB_DATABASE": a.MariaDB},
			map[string]string{"MARIADB_PASSWORD": a.MariaPass, "MARIADB_ROOT_PASSWORD": a.MariaRoot})
	case "mongodb":
		it.setDatabase(state.EngineMongoDB, a.DatabaseImage, spec, vars, map[string]string{"MONGO_INITDB_ROOT_USERNAME": a.MongoUser, "MONGO_INITDB_DATABASE": a.MongoDB},
			map[string]string{"MONGO_INITDB_ROOT_PASSWORD": a.MongoPass})
	case "redis":
		pass := varMap(vars)["REDIS_PASSWORD"]
		if u, err := url.Parse(a.InternalURL); pass == "" && err == nil && u.User != nil {
			pass, _ = u.User.Password()
		}
		if user := varMap(vars)["REDIS_USERNAME"]; user != "" && user != "default" {
			it.note("Its user is %s there and default here.", user)
		}
		vars = slices.DeleteFunc(vars, func(v variable) bool { return v.key == "REDIS_USERNAME" })
		it.setDatabase(state.EngineRedis, a.DatabaseImage, spec, vars, nil, map[string]string{"REDIS_PASSWORD": pass})
	default:
		it.What = a.DatabaseImage
		it.Problem = "DokForge runs no " + kind + " databases, so its data stays there. Copy it yourself before you delete Coolify."
	}
	if it.Engine != "" && a.Public {
		it.Port = a.PublicPort
	}
}
