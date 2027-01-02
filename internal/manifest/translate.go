package manifest

import (
	"maps"
	"math"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Translate turns a file into the DokForge services it describes, sorted by
// name, with a warning for each one it cannot make. A service built from a
// folder is built from src's repository when the file is in one, or from
// the source uploaded for it, named by its digest in uploads.
func Translate(f *File, src compose.Source, uploads map[string]string) ([]compose.Plan, []string) {
	var plans []compose.Plan
	var warnings []string
	for _, name := range slices.Sorted(maps.Keys(f.Services)) {
		s := f.Services[name]
		p := compose.Plan{Name: name, From: name, Node: s.Node, NeedsSecrets: slices.Clone(s.Secrets), Replicas: s.Replicas,
			Spec: workload.Spec{Name: name, Image: s.Image, Command: slices.Clone(s.Command), Env: maps.Clone(s.Env),
				Entrypoint: slices.Clone(s.Entrypoint), User: s.User,
				CPUMillis: cpuMillis(s.CPUs), CPUReserved: cpuMillis(s.ReserveCPUs)}}
		p.Spec.Container, _ = s.container()
		p.Spec.MemoryBytes, _ = ParseMemory(s.Memory)
		p.Spec.MemoryReserved, _ = ParseMemory(s.ReserveMemory)
		p.BuildVars = buildVars(s)
		p.SleepAfter, _ = sleepAfter(s.SleepAfter)
		p.FixedReplicas = s.Replicas > 0
		if s.Autoscale != nil {
			p.Autoscale, _ = s.Autoscale.setting()
		}
		p.Domains, _ = domains(s.Domains, s.Proxied, s.NoCache)
		for host, rules := range s.DomainRules {
			for i := range p.Domains {
				if strings.EqualFold(p.Domains[i].Host, host) {
					p.Domains[i].Rules = rules.Rules()
				}
			}
		}
		ps, _ := ports(s.Ports)
		for _, port := range ps {
			p.Spec.Ports = append(p.Spec.Ports, workload.Port{HostIP: port.ip, HostPort: port.host,
				ContainerPort: port.container, Protocol: port.protocol})
		}
		vs, _ := volumes(s.Volumes)
		for _, v := range vs {
			p.Spec.Volumes = append(p.Spec.Volumes, workload.Volume{Name: v.name, Path: v.path, ReadOnly: v.readOnly})
		}
		if s.Files != nil {
			p.Spec.Files = []workload.File{} // an empty table takes them away
			for _, file := range slices.Sorted(maps.Keys(s.Files)) {
				p.Spec.Files = append(p.Spec.Files, workload.File{Path: file, Variable: s.Files[file]})
			}
		}
		if s.Health != nil {
			h, _ := health(s.Health)
			p.Spec.Health = &workload.HealthCheck{Path: h.path, Port: h.port, TimeoutSeconds: h.timeout, NoRestart: h.noRestart}
		}
		p.Spec.PreDeploy, _ = preDeploy(s)
		p.Spec.Once, _ = runOnce(s)
		p.KeepRunning = s.RunOnce != nil && !*s.RunOnce
		if s.Site != nil {
			if p.RunContainer = !*s.Site; *s.Site {
				p.Spec.Site = &workload.Site{Folder: s.SiteFolder, Fallback: s.SiteFallback}
			}
		}
		if s.Trace != nil {
			if p.NoTrace = !*s.Trace; *s.Trace {
				p.Spec.Trace = &workload.Trace{Language: s.TraceLanguage, Every: s.TraceEvery}
			}
		}
		p.Spec.WaitFor = slices.Clone(s.WaitFor)
		if s.StopFirst != nil {
			p.Spec.StopFirst, p.StartFirst = *s.StopFirst, !*s.StopFirst
		}
		switch {
		case s.Git != nil:
			p.Git = &state.GitSource{Repository: s.Git.Repository, Branch: s.Git.Branch, Context: s.Git.Context,
				Dockerfile: s.Dockerfile, Builder: s.Builder, Watch: slices.Clone(s.Watch),
				WaitForCI: s.WaitForCI, CITimeoutSeconds: ciSeconds(s.CITimeout), CIMinWaitSeconds: ciSeconds(s.CIMinWait)}
		case s.Build != "" && src.Repository != "":
			folder, _ := Folder(s.Build)
			ctx := path.Join(src.Dir, folder)
			if ctx == "." {
				ctx = ""
			}
			p.Git = &state.GitSource{Repository: src.Repository, Branch: src.Branch, Context: ctx,
				Dockerfile: s.Dockerfile, Builder: s.Builder, Watch: slices.Clone(s.Watch),
				WaitForCI: s.WaitForCI, CITimeoutSeconds: ciSeconds(s.CITimeout), CIMinWaitSeconds: ciSeconds(s.CIMinWait)}
		case s.Build != "" && uploads[name] != "":
			if s.WaitForCI != nil && *s.WaitForCI {
				warnings = append(warnings, name+": wait_for_ci is left out: uploaded source has no commit for CI to check")
			}
			p.Git = &state.GitSource{Repository: state.UploadRepository, Dockerfile: s.Dockerfile, Builder: s.Builder}
			p.Upload = uploads[name]
		case s.Build != "":
			warnings = append(warnings, name+": left out: it is built from the folder "+s.Build+
				", which dok up uploads; run it where dokforge.toml is, or keep the file in a git repository")
			continue
		}
		plans = append(plans, p)
	}
	for _, name := range slices.Sorted(maps.Keys(f.Databases)) {
		d := f.Databases[name]
		db, _ := state.Database{Engine: d.Engine, Version: d.Version, Backup: d.Backup, Keep: d.Keep}.Normalized()
		p := compose.Plan{Name: name, From: name, Database: &db, Node: d.Node,
			Spec: workload.Spec{Name: name, Env: maps.Clone(d.Env), CPUMillis: cpuMillis(d.CPUs), CPUReserved: cpuMillis(d.ReserveCPUs)}}
		p.Domains, _ = domains(d.Domains, nil, nil)
		p.Spec.MemoryBytes, _ = ParseMemory(d.Memory)
		p.Spec.MemoryReserved, _ = ParseMemory(d.ReserveMemory)
		plans = append(plans, p)
	}
	slices.SortFunc(plans, func(a, b compose.Plan) int { return strings.Compare(a.Name, b.Name) })
	return plans, warnings
}

// buildVars are the service's build variables, or nil when the file says
// nothing of them, which keeps what the service has.
func buildVars(s Service) map[string]state.BuildScope {
	if s.BuildEnv == nil && s.BuildOnly == nil {
		return nil
	}
	vars := map[string]state.BuildScope{}
	for _, name := range s.BuildEnv {
		vars[name] = state.ScopeBuild
	}
	for _, name := range s.BuildOnly {
		vars[name] = state.ScopeBuildOnly
	}
	return vars
}

func cpuMillis(cpus float64) int64 { return int64(math.Round(cpus * 1000)) }

// ciSeconds is a checked ci_timeout or ci_min_wait in seconds; 0 when not set.
func ciSeconds(v string) int {
	d, _ := time.ParseDuration(v)
	return int(d / time.Second)
}
