package movein

import (
	"cmp"
	"context"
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

// Dokploy's API, read from its source at 0.32. Environments came with 0.25;
// before that a project had its apps itself.

type dokployItems struct {
	Applications []map[string]any `json:"applications"`
	Compose      []map[string]any `json:"compose"`
	Postgres     []map[string]any `json:"postgres"`
	MySQL        []map[string]any `json:"mysql"`
	MariaDB      []map[string]any `json:"mariadb"`
	Mongo        []map[string]any `json:"mongo"`
	Redis        []map[string]any `json:"redis"`
	LibSQL       []map[string]any `json:"libsql"`
}

type dokployProject struct {
	ID           string `json:"projectId"`
	Name         string `json:"name"`
	Env          string `json:"env"`
	Environments []struct {
		ID   string `json:"environmentId"`
		Name string `json:"name"`
		dokployItems
	} `json:"environments"`
	dokployItems
}

type dokployMount struct {
	Type       string `json:"type"`
	MountPath  string `json:"mountPath"`
	VolumeName string `json:"volumeName"`
	HostPath   string `json:"hostPath"`
	FilePath   string `json:"filePath"`
	Content    string `json:"content"`
}

type dokployDomain struct {
	Host         string `json:"host"`
	Path         string `json:"path"`
	Port         int    `json:"port"`
	InternalPath string `json:"internalPath"`
	StripPath    bool   `json:"stripPath"`
	ServiceName  string `json:"serviceName"`
	Enabled      *bool  `json:"enabled"`
	HTTPS        *bool  `json:"https"`
	// Certificate is letsencrypt, none or custom.
	Certificate string   `json:"certificateType"`
	EntryPoint  string   `json:"customEntrypoint"`
	Middlewares []string `json:"middlewares"`
	ForwardAuth bool     `json:"forwardAuthEnabled"`
}

// guard is what keeps visitors out at a domain there and does not come along.
func (d dokployDomain) guard() string {
	if d.ForwardAuth {
		return "a sign-in"
	}
	labels := map[string]string{"traefik.http.routers.x.rule": "Host(`x`)", "traefik.http.routers.x.entrypoints": d.EntryPoint,
		"traefik.http.routers.x.middlewares": strings.Join(d.Middlewares, ",")}
	return compose.Guarded(labels)["x"]
}

// dokploySource is where an app or a Compose file comes from.
type dokploySource struct {
	SourceType string `json:"sourceType"`
	BuildPath  string `json:"buildPath"`

	Owner      string `json:"owner"`
	Repository string `json:"repository"`
	Branch     string `json:"branch"`

	GitlabOwner      string `json:"gitlabOwner"`
	GitlabRepository string `json:"gitlabRepository"`
	GitlabBranch     string `json:"gitlabBranch"`
	GitlabBuildPath  string `json:"gitlabBuildPath"`
	GitlabPath       string `json:"gitlabPathNamespace"`
	Gitlab           *struct {
		URL string `json:"gitlabUrl"`
	} `json:"gitlab"`

	GiteaOwner      string `json:"giteaOwner"`
	GiteaRepository string `json:"giteaRepository"`
	GiteaBranch     string `json:"giteaBranch"`
	GiteaBuildPath  string `json:"giteaBuildPath"`
	Gitea           *struct {
		URL string `json:"giteaUrl"`
	} `json:"gitea"`

	BitbucketOwner      string `json:"bitbucketOwner"`
	BitbucketRepository string `json:"bitbucketRepository"`
	BitbucketSlug       string `json:"bitbucketRepositorySlug"`
	BitbucketBranch     string `json:"bitbucketBranch"`
	BitbucketBuildPath  string `json:"bitbucketBuildPath"`

	CustomURL    string `json:"customGitUrl"`
	CustomBranch string `json:"customGitBranch"`
	CustomPath   string `json:"customGitBuildPath"`
}

type dokployApp struct {
	dokploySource
	AppName      string            `json:"appName"`
	ExternalPort int               `json:"externalPort"`
	Env          string            `json:"env"`
	BuildArgs    string            `json:"buildArgs"`
	BuildSecrets string            `json:"buildSecrets"`
	WatchPaths   []string          `json:"watchPaths"`
	DockerImage  string            `json:"dockerImage"`
	Username     string            `json:"username"`
	BuildType    string            `json:"buildType"`
	Dockerfile   string            `json:"dockerfile"`
	ContextPath  string            `json:"dockerContextPath"`
	BuildStage   string            `json:"dockerBuildStage"`
	PublishDir   string            `json:"publishDirectory"`
	SPA          bool              `json:"isStaticSpa"`
	Command      string            `json:"command"`
	Args         []string          `json:"args"`
	Replicas     int               `json:"replicas"`
	MemoryLimit  any               `json:"memoryLimit"`
	MemoryKept   any               `json:"memoryReservation"`
	CPULimit     any               `json:"cpuLimit"`
	CPUKept      any               `json:"cpuReservation"`
	AutoDeploy   *bool             `json:"autoDeploy"`
	Mounts       []dokployMount    `json:"mounts"`
	Domains      []dokployDomain   `json:"domains"`
	Redirects    []struct{}        `json:"redirects"`
	Security     []dokploySecurity `json:"security"`
	Ports        []struct {
		Published int    `json:"publishedPort"`
		Target    int    `json:"targetPort"`
		Protocol  string `json:"protocol"`
	} `json:"ports"`
	HealthCheck *struct {
		Test []string `json:"Test"`
	} `json:"healthCheckSwarm"`
	Update *struct {
		Order string `json:"Order"`
	} `json:"updateConfigSwarm"`
	// Compose files. With Randomize, each name in one has the suffix behind
	// it, unless it is isolated: then it has a network of its own instead.
	ComposeFile string `json:"composeFile"`
	ComposePath string `json:"composePath"`
	Suffix      string `json:"suffix"`
	Randomize   bool   `json:"randomize"`
	Isolated    bool   `json:"isolatedDeployment"`
	// Databases:
	Backups []struct {
		Enabled *bool `json:"enabled"`
	} `json:"backups"`
	// Status of an app or a database, and of a Compose file: idle, running, done
	// or error. Idle is one that was stopped, or never deployed.
	Status        string `json:"applicationStatus"`
	ComposeStatus string `json:"composeStatus"`
	// Server is the one it runs on, when that is not Dokploy's own.
	Server *struct {
		Name string `json:"name"`
		IP   string `json:"ipAddress"`
	} `json:"server"`
	DatabaseName     string `json:"databaseName"`
	DatabaseUser     string `json:"databaseUser"`
	DatabasePassword string `json:"databasePassword"`
	RootPassword     string `json:"databaseRootPassword"`
	// The variables of what it is in.
	Environment *struct {
		Env     string `json:"env"`
		Project struct {
			Env string `json:"env"`
		} `json:"project"`
	} `json:"environment"`
}

type dokploySecurity struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// redacted is what a key that may only read gets for every secret.
const redacted = "[redacted]"

func readDokploy(ctx context.Context, c *client) (*Survey, error) {
	var projects []dokployProject
	if err := c.get(ctx, "/api/project.all", &projects); err != nil {
		if errors.Is(err, errNotFound) {
			return nil, errorf("There is no Dokploy at %s, or it is older than its API keys. Check the address, or update it.", c.base)
		}
		return nil, err
	}
	s := &Survey{}
	_ = c.get(ctx, "/api/settings.getDokployVersion", &s.Version)
	// Databases have schedules since 0.32.
	databaseSchedules := newer(s.Version, 0, 32)
	// Commands that Dokploy runs on its own server belong to no app. Any id does.
	var own []dokploySchedule
	if c.get(ctx, "/api/schedule.list?id=dokforge&scheduleType=dokploy-server", &own) == nil {
		var names []string
		for _, sc := range own {
			if sc.Enabled == nil || *sc.Enabled {
				names = append(names, sc.Name)
			}
		}
		if len(names) > 0 {
			s.Notes = append(s.Notes, "Dokploy runs commands of its own on the server on a schedule, and they end with it: "+strings.Join(names, ", ")+". Make them jobs of the server itself, or cron jobs of an app here.")
		}
	}
	type job struct {
		env  *Environment
		kind string
		id   string
		it   *Item
	}
	var jobs []job
	for _, p := range projects {
		out := &Project{ID: p.ID, Name: p.Name}
		s.Projects = append(s.Projects, out)
		add := func(id, name string, items dokployItems) {
			e := &Environment{ID: id, Name: name, Shared: map[string]string{}}
			out.Environments = append(out.Environments, e)
			for _, k := range []struct {
				kind string
				list []map[string]any
			}{{"application", items.Applications}, {"compose", items.Compose}, {"postgres", items.Postgres}, {"mysql", items.MySQL},
				{"mariadb", items.MariaDB}, {"mongo", items.Mongo}, {"redis", items.Redis}, {"libsql", items.LibSQL}} {
				for _, o := range k.list {
					id, _ := o[k.kind+"Id"].(string)
					name, _ := o["name"].(string)
					if id == "" {
						continue
					}
					it := &Item{ID: k.kind + ":" + id, Kind: KindDatabase, Name: cmp.Or(name, k.kind)}
					switch k.kind {
					case "application":
						it.Kind = KindApp
					case "compose":
						it.Kind = KindCompose
					}
					e.Items = append(e.Items, it)
					jobs = append(jobs, job{e, k.kind, id, it})
				}
			}
		}
		if len(p.Environments) == 0 {
			add(p.ID, state.DefaultEnvironment, p.dokployItems)
		}
		for _, e := range p.Environments {
			add(e.ID, e.Name, e.dokployItems)
		}
	}
	if len(jobs) > maxItems {
		return nil, errorf("There are %d apps there, more than DokForge reads at once.", len(jobs))
	}
	apps := make([]*dokployApp, len(jobs))
	schedules := make([][]dokploySchedule, len(jobs))
	err := each(len(jobs), func(i int) error {
		j := jobs[i]
		var a dokployApp
		err := c.get(ctx, "/api/"+j.kind+".one?"+j.kind+"Id="+url.QueryEscape(j.id), &a)
		if errors.Is(err, errNotFound) {
			j.it.Problem = "The key may not see it."
			return nil
		} else if err != nil {
			return err
		}
		apps[i] = &a
		switch j.kind {
		case "application", "compose":
			if err := c.get(ctx, "/api/schedule.list?id="+url.QueryEscape(j.id)+"&scheduleType="+j.kind, &schedules[i]); err != nil {
				if ctx.Err() != nil {
					return err
				}
				if !errors.Is(err, errNotFound) { // from before it had schedules
					j.it.note("Its schedules could not be read.")
				}
			}
		default:
			if databaseSchedules {
				_ = c.get(ctx, "/api/schedule.list?id="+url.QueryEscape(j.id)+"&scheduleType="+j.kind, &schedules[i])
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i, a := range apps {
		if a == nil {
			continue
		}
		if a.redacted() {
			return nil, errorf("This key gets no secrets, only %q in their place. Make one with full access, as an owner or admin of Dokploy.", redacted)
		}
		j := jobs[i]
		j.it.Hosts = []string{a.AppName}
		shared := map[string]map[string]string{"project": {}, "environment": {}}
		if a.Environment != nil {
			shared["project"] = varMap(parseEnv(a.Environment.Project.Env))
			shared["environment"] = varMap(parseEnv(a.Environment.Env))
			maps.Copy(j.env.Shared, shared["project"])
			maps.Copy(j.env.Shared, shared["environment"])
		}
		vars := func(text string) []variable { return dokployVars(j.it, parseEnv(text), shared, j.env.Shared) }
		switch j.kind {
		case "application":
			a.application(j.it, vars)
		case "compose":
			a.compose(j.it, vars)
		case "libsql":
			j.it.What = a.DockerImage
			j.it.Problem = "DokForge runs no libSQL databases, so its data stays there. Copy it yourself before you delete Dokploy."
		default:
			a.database(j.it, j.kind, vars)
		}
		if a.Status == "idle" || a.ComposeStatus == "idle" {
			j.it.stopped()
		}
		if a.Server != nil {
			j.it.Server, j.it.ServerIP = cmp.Or(a.Server.Name, a.Server.IP), a.Server.IP
		}
		if j.it.Kind == KindDatabase {
			for _, sc := range schedules[i] {
				if sc.Enabled == nil || *sc.Enabled {
					j.it.note("Dokploy runs %q in it on the schedule %s, which ends with Dokploy. Here an app's cron job can do that.", short(sc.Command), sc.Cron)
				}
			}
		} else if j.it.Problem == "" {
			for _, sc := range schedules[i] {
				if sc.Enabled != nil && !*sc.Enabled {
					j.it.note("The schedule %s is off there, so it was left out.", sc.Name)
					continue
				}
				j.it.schedule(Job{Name: sc.Name, Schedule: sc.Cron, Timezone: sc.Timezone, Command: sc.Command, Service: sc.Service})
			}
		}
	}
	return s, nil
}

// newer reports whether a version such as v0.32.2 is at least major.minor.
func newer(version string, major, minor int) bool {
	parts := strings.Split(strings.TrimPrefix(version, "v"), ".")
	if len(parts) < 2 {
		return false
	}
	a, err1 := strconv.Atoi(parts[0])
	b, err2 := strconv.Atoi(parts[1])
	return err1 == nil && err2 == nil && (a > major || a == major && b >= minor)
}

type dokploySchedule struct {
	Name     string `json:"name"`
	Cron     string `json:"cronExpression"`
	Command  string `json:"command"`
	Service  string `json:"serviceName"`
	Timezone string `json:"timezone"`
	Enabled  *bool  `json:"enabled"`
}

func (a *dokployApp) redacted() bool {
	return a.Env == redacted || a.DatabasePassword == redacted || a.ComposeFile == redacted || a.BuildArgs == redacted ||
		slices.ContainsFunc(a.Mounts, func(m dokployMount) bool { return m.Content == redacted })
}

var dokployRefRe = regexp.MustCompile(`\$\{\{\s*([^{}]*?)\s*\}\}`)

// dokployVars has references to shared variables lead to DokForge's, and
// writes out those to an app's own.
func dokployVars(it *Item, vars []variable, shared map[string]map[string]string, here map[string]string) []variable {
	own := varMap(vars)
	for i, v := range vars {
		vars[i].value = dokployRefRe.ReplaceAllStringFunc(v.value, func(ref string) string {
			name := dokployRefRe.FindStringSubmatch(ref)[1]
			scope, key, ok := strings.Cut(name, ".")
			if !ok {
				if val, ok := own[name]; ok && !strings.Contains(val, "${{") {
					return val
				}
			} else if val, ok := shared[scope][key]; ok {
				if here[key] == val && sharedNameRe.MatchString(key) {
					return reference(state.SharedName, key)
				}
				return val
			}
			it.note("%s refers to %s, which has no value there: set it by hand.", v.key, name)
			return ""
		})
	}
	return vars
}

var sharedNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// git is the repository an app or a file comes from, and its folder.
func (a *dokploySource) git(it *Item) (repo, branch, dir string) {
	host := func(base string, or string) string { return strings.TrimSuffix(cmp.Or(base, or), "/") }
	switch a.SourceType {
	case "github":
		repo, branch, dir = "https://github.com/"+a.Owner+"/"+a.Repository, a.Branch, a.BuildPath
	case "gitlab":
		base := "https://gitlab.com"
		if a.Gitlab != nil {
			base = host(a.Gitlab.URL, base)
		}
		repo, branch, dir = base+"/"+cmp.Or(a.GitlabPath, a.GitlabOwner+"/"+a.GitlabRepository), a.GitlabBranch, a.GitlabBuildPath
	case "gitea":
		base := "https://gitea.com"
		if a.Gitea != nil {
			base = host(a.Gitea.URL, base)
		}
		repo, branch, dir = base+"/"+a.GiteaOwner+"/"+a.GiteaRepository, a.GiteaBranch, a.GiteaBuildPath
	case "bitbucket":
		repo, branch, dir = "https://bitbucket.org/"+a.BitbucketOwner+"/"+cmp.Or(a.BitbucketSlug, a.BitbucketRepository), a.BitbucketBranch, a.BitbucketBuildPath
	case "git":
		var ssh bool
		repo, ssh = repository(a.CustomURL)
		branch, dir = a.CustomBranch, a.CustomPath
		if ssh {
			it.note("It is fetched with an SSH key there, and over https here.")
		}
	case "drop":
		it.Problem = "Its code was uploaded, so it is on that server only. Deploy it from its folder with dok up, or from a repository."
	case "azure-devops":
		it.Problem = "Its code is on Azure DevOps, which DokForge cannot fetch from yet."
	default:
		it.Problem = "DokForge does not know its source, " + a.SourceType + "."
	}
	return repo, branch, folder(dir)
}

func (a *dokployApp) limits(it *Item, spec *workload.Spec) {
	number := func(v any) int64 {
		switch v := v.(type) {
		case string:
			n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return n
		case float64:
			return int64(v)
		}
		return 0
	}
	spec.MemoryBytes, spec.MemoryReserved = number(a.MemoryLimit), number(a.MemoryKept)
	spec.CPUMillis, spec.CPUReserved = number(a.CPULimit)/1e6, number(a.CPUKept)/1e6
	checkLimits(it, spec)
}

// checkLimits drops limits nothing could run with.
func checkLimits(it *Item, spec *workload.Spec) {
	if spec.MemoryBytes != 0 && spec.MemoryBytes < 6<<20 || spec.CPUMillis < 0 || spec.MemoryBytes < 0 {
		spec.MemoryBytes, spec.CPUMillis = 0, 0
		it.note("Its limits make no sense, so it has none here.")
	}
	if spec.MemoryBytes > 0 {
		spec.MemoryReserved = min(spec.MemoryReserved, spec.MemoryBytes)
	}
	if spec.CPUMillis > 0 {
		spec.CPUReserved = min(spec.CPUReserved, spec.CPUMillis)
	}
}

func (a *dokployApp) addresses(it *Item) {
	var users []state.BasicAuthUser
	for _, s := range a.Security {
		users = append(users, state.BasicAuthUser{Username: s.Username, Password: s.Password})
	}
	for _, d := range a.Domains {
		if d.Enabled != nil && !*d.Enabled {
			it.note("The domain %s is off there, so it was left out.", d.Host)
			continue
		}
		if d.InternalPath != "" && d.InternalPath != "/" {
			it.note("%s leads to the path %s inside the app there, which DokForge does not do.", d.Host, d.InternalPath)
		}
		guard := d.guard()
		if guard == "" && d.HTTPS != nil && !*d.HTTPS {
			it.note("%s is open without HTTPS there. Here its visitors are sent on to HTTPS.", d.Host)
		} else if guard == "" && d.Certificate == "custom" {
			it.note("%s has a certificate of your own there. Here it gets one from Let's Encrypt.", d.Host)
		}
		it.address(Address{Host: d.Host, Path: d.Path, Strip: d.StripPath, Port: cmp.Or(d.Port, 3000), Service: d.ServiceName, Users: users, Guard: guard})
	}
	if len(a.Redirects) > 0 {
		it.note("Its redirects stay behind: add them to its domains here.")
	}
}

func (a *dokployApp) application(it *Item, vars func(string) []variable) {
	x := &app{replicas: a.Replicas, vars: vars(a.Env)}
	it.app = x
	it.Variables = len(x.vars)
	x.spec.StopFirst = a.Update != nil && a.Update.Order == compose.StopFirst
	if a.SourceType == "docker" {
		x.spec.Image, it.What = strings.TrimSpace(a.DockerImage), a.DockerImage
		if x.spec.Image == "" {
			it.Problem = "It has no image."
			return
		}
		if a.Username != "" {
			it.note("Its image needs a sign-in: save it here under Settings, Registries first.")
		}
	} else {
		repo, branch, dir := a.git(it)
		if it.Problem != "" {
			return
		}
		g := &state.GitSource{Repository: repo, Branch: branch, Context: dir, Watch: a.WatchPaths}
		x.git = g
		port := 0
		if len(a.Domains) > 0 {
			port = cmp.Or(a.Domains[0].Port, 3000)
		}
		switch a.BuildType {
		case "dockerfile", "":
			g.Builder = state.BuilderDockerfile
			// Its folder is what it copies from, unless another is named.
			file := path.Join(dir, folder(cmp.Or(a.Dockerfile, "Dockerfile")))
			g.Context = strings.TrimPrefix(path.Dir(file), ".")
			if a.ContextPath != "" {
				g.Context = folder(a.ContextPath)
			}
			within, ok := strings.CutPrefix(file, g.Context+"/")
			if g.Context != "" && !ok {
				within = path.Base(file)
				it.note("Its Dockerfile %s is outside the folder it builds, %s: move it in there.", file, g.Context)
			}
			g.Dockerfile = within
			if a.BuildStage != "" {
				it.note("It builds the stage %s of its Dockerfile there. Here that has to be the last one.", a.BuildStage)
			}
			for _, v := range slices.Concat(vars(a.BuildArgs), vars(a.BuildSecrets)) {
				v.build = true
				if i := slices.IndexFunc(x.vars, func(o variable) bool { return o.key == v.key }); i >= 0 {
					if x.vars[i].build = true; x.vars[i].value != v.value {
						it.note("%s has another value for its builds there. Here it has one.", v.key)
					}
					continue
				}
				v.buildOnly = true
				x.vars = append(x.vars, v)
			}
		default:
			for i := range x.vars {
				x.vars[i].build = true
			}
			title := map[string]string{"nixpacks": "Nixpacks", "heroku_buildpacks": "Heroku's buildpacks", "paketo_buildpacks": "Paketo's buildpacks"}[a.BuildType]
			settings := map[string]string{}
			if a.BuildType == "static" || a.PublishDir != "" {
				settings["RAILPACK_SPA_OUTPUT_DIR"] = cmp.Or(folder(a.PublishDir), ".")
				if a.BuildType == "static" {
					title = "nginx"
				}
			}
			it.railpack(title, port, settings)
		}
		it.What = describe(g)
		if a.AutoDeploy != nil && !*a.AutoDeploy {
			it.note("A push does not deploy it there. Here it does.")
		}
	}
	// Docker's Command is what a Compose file calls the entrypoint.
	x.spec.Entrypoint, x.spec.Command = strings.Fields(a.Command), a.Args
	a.limits(it, &x.spec)
	for _, p := range a.Ports {
		x.spec.Ports = append(x.spec.Ports, workload.Port{HostPort: p.Published, ContainerPort: p.Target, Protocol: cmp.Or(strings.ToLower(p.Protocol), "tcp")})
	}
	for _, m := range a.Mounts {
		switch {
		case m.MountPath == "":
		case m.Type == "volume":
			it.volume(cmp.Or(m.VolumeName, "data"), m.MountPath)
		case m.Type == "file":
			x.files = append(x.files, file{path.Clean("/" + m.MountPath), m.Content})
		default:
			it.serverFolder(m.HostPath, m.MountPath)
		}
	}
	if a.HealthCheck != nil && len(a.HealthCheck.Test) > 0 {
		if h := healthOf(strings.Join(a.HealthCheck.Test, " ")); h != nil {
			x.spec.Health = h
		} else {
			it.note("Its health check is a command. Here one opens a page or a port: set it in its settings.")
		}
	}
	a.addresses(it)
}

var healthURLRe = regexp.MustCompile(`https?://(?:localhost|127\.0\.0\.1|0\.0\.0\.0|\[::1\])(?::(\d+))?(/[^\s"'|)]*)?`)

// healthOf is the page a health check's command opens.
func healthOf(command string) *workload.HealthCheck {
	m := healthURLRe.FindStringSubmatch(command)
	if m == nil {
		return nil
	}
	port, _ := strconv.Atoi(cmp.Or(m[1], "80"))
	return &workload.HealthCheck{Path: cmp.Or(m[2], "/"), Port: port}
}

func (a *dokployApp) compose(it *Item, vars func(string) []variable) {
	env := vars(a.Env)
	it.Variables = len(env)
	c := &Compose{Variables: varMap(env)}
	it.Compose = c
	if a.Randomize && !a.Isolated && a.Suffix != "" {
		it.PartSuffix = "-" + a.Suffix
		if _, ok := c.Variables["COMPOSE_PREFIX"]; !ok {
			c.Variables["COMPOSE_PREFIX"] = a.Suffix
		}
		it.note("Dokploy adds %q to the names of its services. Here they have the names in the file, so change what names one of them with that.", it.PartSuffix)
	}
	if a.SourceType == "raw" {
		it.What = "Compose file"
		files := map[string]string{}
		for _, m := range a.Mounts {
			if m.Type == "file" {
				files[strings.TrimPrefix(path.Clean("/"+m.FilePath), "/")] = m.Content
			}
		}
		content, err := prepare(it, a.ComposeFile, c.Variables, func(source, _ string) map[string]string {
			// Beside the file's folder is one with the files made in Dokploy.
			dir, ok := strings.CutPrefix(path.Clean(source), "../files")
			if !ok {
				return nil
			}
			return under(files, strings.TrimPrefix(dir, "/"))
		})
		if err != nil {
			it.Problem = err.Error()
			return
		}
		c.Content = content
	} else {
		repo, branch, _ := a.git(it)
		if it.Problem != "" {
			return
		}
		c.Git = &state.StackGit{Repository: repo, Branch: branch, Path: folder(cmp.Or(a.ComposePath, "docker-compose.yml"))}
		it.What = describe(&state.GitSource{Repository: repo, Branch: branch}) + ", " + c.Git.Path
		if len(a.Mounts) > 0 {
			it.note("The files made for it in Dokploy stay behind: add them to its services here.")
		}
	}
	for _, m := range a.Mounts {
		if m.Type != "file" {
			it.note("%s is added to it in Dokploy, from %s. That stays behind: copy it before you delete Dokploy.", m.MountPath, cmp.Or(m.HostPath, m.VolumeName, "the server"))
		}
	}
	a.backups(it)
	a.addresses(it)
}

// under are the files in a folder, by their path in it; for a file itself,
// it alone.
func under(files map[string]string, dir string) map[string]string {
	out := map[string]string{}
	for p, content := range files {
		if p == dir {
			return map[string]string{"": content}
		}
		if rest, ok := strings.CutPrefix(p, dir+"/"); ok {
			out[rest] = content
		} else if dir == "" {
			out[p] = content
		}
	}
	return out
}

// backups says that those of Dokploy end with it.
func (a *dokployApp) backups(it *Item) {
	for _, b := range a.Backups {
		if b.Enabled == nil || *b.Enabled {
			it.note("Dokploy backs it up on a schedule, which ends with Dokploy. Turn on its backups here.")
			return
		}
	}
}

func (a *dokployApp) database(it *Item, kind string, vars func(string) []variable) {
	a.backups(it)
	env := vars(a.Env)
	it.Variables = len(env)
	spec := workload.Spec{}
	a.limits(it, &spec)
	if a.Command != "" || len(a.Args) > 0 {
		it.note("It starts with a command of its own there, which DokForge's databases do not.")
	}
	switch kind {
	case "postgres":
		it.setDatabase(state.EnginePostgres, a.DockerImage, spec, env,
			map[string]string{"POSTGRES_USER": a.DatabaseUser, "POSTGRES_DB": a.DatabaseName}, map[string]string{"POSTGRES_PASSWORD": a.DatabasePassword})
	case "mysql":
		it.setDatabase(state.EngineMySQL, a.DockerImage, spec, env,
			map[string]string{"MYSQL_USER": a.DatabaseUser, "MYSQL_DATABASE": a.DatabaseName},
			map[string]string{"MYSQL_PASSWORD": a.DatabasePassword, "MYSQL_ROOT_PASSWORD": a.RootPassword})
	case "mariadb":
		it.setDatabase(state.EngineMariaDB, a.DockerImage, spec, env,
			map[string]string{"MARIADB_USER": a.DatabaseUser, "MARIADB_DATABASE": a.DatabaseName},
			map[string]string{"MARIADB_PASSWORD": a.DatabasePassword, "MARIADB_ROOT_PASSWORD": a.RootPassword})
	case "mongo":
		it.setDatabase(state.EngineMongoDB, a.DockerImage, spec, env,
			map[string]string{"MONGO_INITDB_ROOT_USERNAME": a.DatabaseUser}, map[string]string{"MONGO_INITDB_ROOT_PASSWORD": a.DatabasePassword})
	case "redis":
		it.setDatabase(state.EngineRedis, a.DockerImage, spec, env, nil, map[string]string{"REDIS_PASSWORD": a.DatabasePassword})
	}
	if it.Engine != "" {
		it.Port = a.ExternalPort
	}
	// Dokploy knows better where an image of somebody else's keeps its data.
	own := it.app != nil && slices.ContainsFunc(a.Mounts, func(m dokployMount) bool { return m.Type == "volume" })
	if own {
		it.app.spec.Volumes, it.Data = nil, nil
	}
	for _, m := range a.Mounts {
		switch {
		case own && m.Type == "volume":
			it.volume(it.Name+"-data", m.MountPath)
		case m.Type == "volume" && strings.HasSuffix(m.VolumeName, "-data"): // what a copy of the database takes
		default:
			it.note("%s is added to it in Dokploy, from %s. That stays behind: a copy takes only what is in the database.", m.MountPath, cmp.Or(m.HostPath, m.FilePath, m.VolumeName, "the server"))
		}
	}
}
