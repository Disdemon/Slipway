package state

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/workload"
)

// What changed in a service, and who changed it, for the project timeline.
// See docs/adr/0043-project-timeline.md.

// Actor is who made a change: a person (by email, with the API token's name
// if one was used), an AI plan, or DokForge itself, and the address the
// request came from.
type Actor struct {
	Name    string
	Address string
}

type actorKey struct{}

// WithActor returns a context whose changes are recorded as made by a.
func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

// ActorFrom returns who a context's changes are made by; empty is DokForge.
func ActorFrom(ctx context.Context) Actor {
	a, _ := ctx.Value(actorKey{}).(Actor)
	return a
}

// maxChanges caps the lines one change records.
const maxChanges = 20

// describeChange says what changed between a service as it was and as it is
// now, by name: a variable's or a secret's value never appears. A service
// that is new is "created".
func describeChange(old Service, found bool, now Service) []string {
	if !found {
		return []string{"created"}
	}
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	o, n := old.Spec, now.Spec
	if o.Image != n.Image && n.Image != "" {
		switch {
		case o.Image == "":
			add("image %s", n.Image)
		case imageRepo(o.Image) == imageRepo(n.Image):
			add("image %s → %s", imageTag(o.Image), imageTag(n.Image))
		default:
			add("image %s → %s", o.Image, n.Image)
		}
	}
	if o.Image == n.Image && o.Digest != n.Digest && n.Image != "" {
		if n.Digest == "" {
			add("image %s as it was before", n.Image)
		} else {
			add("newest %s (%s)", n.Image, shortDigest(n.Digest))
		}
	}
	if !slices.Equal(o.Command, n.Command) {
		add("command changed")
	}
	if !slices.Equal(o.Entrypoint, n.Entrypoint) {
		add("entrypoint changed")
	}
	if o.User != n.User {
		add("runs as %s → %s", userLabel(o.User), userLabel(n.User))
	}
	was, is := o.Container.Lines(), n.Container.Lines()
	for _, l := range is {
		if !slices.Contains(was, l) {
			add("container: %s", l)
		}
	}
	for _, l := range was {
		if !slices.Contains(is, l) {
			add("container: no longer %s", l)
		}
	}
	if a, b := onceLabel(o), onceLabel(n); a != b {
		add("%s", cmp.Or(b, "keeps running"))
	}
	if a, b := siteLabel(o), siteLabel(n); a != b {
		switch {
		case b == "":
			add("runs in a container again")
		case a == "":
			add("served without a container")
		default:
			add("website: %s", b)
		}
	}
	if a, b := traceLabel(o), traceLabel(n); a != b {
		add("%s", cmp.Or(b, "requests are no longer followed"))
	}
	if a, b := strings.Join(o.Normalized().WaitFor, ", "), strings.Join(n.Normalized().WaitFor, ", "); a != b {
		if b == "" {
			add("waits for no other service")
		} else {
			add("waits for %s", b)
		}
	}
	// A variable with the content of a config file is that file to people.
	var written []string
	notFiles := func(keys []string) []string {
		return slices.DeleteFunc(keys, func(k string) bool {
			path := fileOf(k, now, old)
			if path != "" && !slices.Contains(written, path) {
				written = append(written, path)
			}
			return path != ""
		})
	}
	for _, v := range []struct {
		what     string
		old, now map[string]string
	}{{"variable", o.Env, n.Env}, {"secret", old.Secrets, now.Secrets}} {
		set, removed := keyChanges(v.old, v.now)
		if set, removed = notFiles(set), notFiles(removed); len(set)+len(removed) > 0 {
			out = append(out, setRemoved(v.what, set, removed)...)
		}
	}
	for _, name := range scopeChanges(old.BuildVars, now.BuildVars) {
		switch now.BuildVars[name] {
		case ScopeBuild:
			add("%s reaches builds too", name)
		case ScopeBuildOnly:
			add("%s reaches builds only", name)
		default:
			add("%s no longer reaches builds", name)
		}
	}
	if !slices.Equal(o.Ports, n.Ports) {
		add("ports %s → %s", portList(o.Ports), portList(n.Ports))
	}
	if added, gone := diffNames(volumeNames(o.Volumes), volumeNames(n.Volumes)); len(added)+len(gone) > 0 {
		if len(added) > 0 {
			add("added volume %s", strings.Join(added, ", "))
		}
		if len(gone) > 0 {
			add("removed volume %s", strings.Join(gone, ", "))
		}
	} else if !slices.Equal(o.Volumes, n.Volumes) {
		add("volumes changed")
	}
	if added, gone := diffNames(filePaths(o.Files), filePaths(n.Files)); len(added)+len(gone) > 0 {
		if len(added) > 0 {
			add("added file %s", strings.Join(added, ", "))
		}
		if len(gone) > 0 {
			add("removed file %s", strings.Join(gone, ", "))
		}
	}
	for _, path := range written {
		if slices.Contains(filePaths(o.Files), path) && slices.Contains(filePaths(n.Files), path) {
			add("changed file %s", path)
		}
	}
	if o.StopFirst != n.StopFirst {
		if n.StopFirst {
			add("the old version stops before the new one starts")
		} else {
			add("the new version starts beside the old one")
		}
	}
	if o.MemoryBytes != n.MemoryBytes {
		add("memory %s → %s", memoryLabel(o.MemoryBytes), memoryLabel(n.MemoryBytes))
	}
	if o.CPUMillis != n.CPUMillis {
		add("CPU %s → %s", cpuLabel(o.CPUMillis), cpuLabel(n.CPUMillis))
	}
	if o.MemoryReserved != n.MemoryReserved {
		add("reserved memory %s → %s", reservedLabel(o.MemoryReserved, memoryLabel), reservedLabel(n.MemoryReserved, memoryLabel))
	}
	if o.CPUReserved != n.CPUReserved {
		add("reserved CPU %s → %s", reservedLabel(o.CPUReserved, cpuLabel), reservedLabel(n.CPUReserved, cpuLabel))
	}
	switch {
	case o.LeftAlone() != n.LeftAlone() && n.LeftAlone():
		add("automatic restarts off")
	case o.LeftAlone() != n.LeftAlone():
		add("automatic restarts on")
	case !healthEqual(o.Health, n.Health):
		add("health check changed")
	}
	switch {
	case o.PreDeploy == nil && n.PreDeploy != nil:
		add("added pre-deploy command")
	case o.PreDeploy != nil && n.PreDeploy == nil:
		add("removed pre-deploy command")
	case o.PreDeploy != nil && *o.PreDeploy != *n.PreDeploy:
		add("pre-deploy command changed")
	}
	if added, gone := diffNames(domainNames(old.Domains), domainNames(now.Domains)); len(added)+len(gone) > 0 {
		if len(added) > 0 {
			add("added domain %s", strings.Join(added, ", "))
		}
		if len(gone) > 0 {
			add("removed domain %s", strings.Join(gone, ", "))
		}
	} else if slices.ContainsFunc(old.Domains, func(o Domain) bool {
		return !slices.ContainsFunc(now.Domains, func(n Domain) bool {
			return n.Host == o.Host && n.Port == o.Port && n.Proxied == o.Proxied && n.NoCache == o.NoCache
		})
	}) {
		add("domain settings changed")
	}
	for _, d := range now.Domains {
		var had *EdgeRules
		if i := slices.IndexFunc(old.Domains, func(o Domain) bool { return o.Host == d.Host }); i >= 0 {
			had = old.Domains[i].Rules
		}
		out = append(out, describeRules(d.Host, had, d.Rules)...)
	}
	switch og, ng := old.Git, now.Git; {
	case og == nil && ng != nil:
		add("builds from %s", ng.Repository)
	case og != nil && ng == nil:
		add("no longer builds from %s", og.Repository)
	case og != nil && ng != nil:
		if og.Repository != ng.Repository {
			add("repository %s → %s", og.Repository, ng.Repository)
		}
		if og.Branch != ng.Branch {
			add("branch %s → %s", orDefault(og.Branch), orDefault(ng.Branch))
		}
		if og.Dockerfile != ng.Dockerfile || og.Context != ng.Context {
			add("build settings changed")
		}
		if !slices.Equal(og.Watch, ng.Watch) {
			add("watch paths changed")
		}
		if og.BuildTimeout() != ng.BuildTimeout() {
			add("build time limit %s → %s", workload.ShortDuration(og.BuildTimeout()), workload.ShortDuration(ng.BuildTimeout()))
		}
		switch {
		case !og.Waits() && ng.Waits():
			add("waits for CI")
		case og.Waits() && !ng.Waits():
			add("no longer waits for CI")
		case !sameCIGate(*og, *ng):
			if og.CITimeout() != ng.CITimeout() {
				add("CI wait limit %s → %s", og.CITimeout(), ng.CITimeout())
			}
			if og.CIMinWait() != ng.CIMinWait() {
				add("CI minimum wait %s → %s", og.CIMinWait(), ng.CIMinWait())
			}
		}
	}
	if od, nd := old.Database, now.Database; od != nil && nd != nil {
		if od.Version != nd.Version {
			add("version %s → %s", orDefault(od.Version), orDefault(nd.Version))
		}
		if od.Backup != nd.Backup {
			add("backups %s → %s", backupLabel(od.Backup), backupLabel(nd.Backup))
		}
	}
	if old.PinnedNode != now.PinnedNode {
		switch {
		case now.PinnedNode == "":
			add("no longer pinned to %s", old.PinnedNode)
		default:
			add("pinned to %s", now.PinnedNode)
		}
	}
	if len(out) == 0 && !maps.Equal(old.Resolved, now.Resolved) {
		add("resolved variables changed")
	}
	if len(out) > maxChanges {
		out = append(out[:maxChanges-1], fmt.Sprintf("and %d more changes", len(out)-maxChanges+1))
	}
	return out
}

// scopeChanges lists the variables whose scope differs.
func scopeChanges(old, now map[string]BuildScope) []string {
	var out []string
	for name := range now {
		if old[name] != now[name] {
			out = append(out, name)
		}
	}
	for name := range old {
		if _, ok := now[name]; !ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// keyChanges lists the keys set (added or changed) and removed between two
// maps.
func keyChanges(old, now map[string]string) (set, removed []string) {
	for k, v := range now {
		if ov, ok := old[k]; !ok || ov != v {
			set = append(set, k)
		}
	}
	for k := range old {
		if _, ok := now[k]; !ok {
			removed = append(removed, k)
		}
	}
	slices.Sort(set)
	slices.Sort(removed)
	return set, removed
}

func setRemoved(noun string, set, removed []string) []string {
	var out []string
	if len(set) > 0 {
		out = append(out, "set "+noun+" "+strings.Join(trimList(set), ", "))
	}
	if len(removed) > 0 {
		out = append(out, "removed "+noun+" "+strings.Join(trimList(removed), ", "))
	}
	return out
}

// trimList keeps the first 8 names of a list and counts the rest.
func trimList(names []string) []string {
	if len(names) <= 8 {
		return names
	}
	return append(slices.Clone(names[:8]), fmt.Sprintf("and %d more", len(names)-8))
}

func diffNames(old, now []string) (added, gone []string) {
	for _, n := range now {
		if !slices.Contains(old, n) {
			added = append(added, n)
		}
	}
	for _, o := range old {
		if !slices.Contains(now, o) {
			gone = append(gone, o)
		}
	}
	return added, gone
}

func userLabel(user string) string { return cmp.Or(user, "the image's user") }

func volumeNames(vs []workload.Volume) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = v.Name
	}
	return out
}

func domainNames(ds []Domain) []string {
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = d.Host
	}
	return out
}

func portList(ps []workload.Port) string {
	if len(ps) == 0 {
		return "none"
	}
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = fmt.Sprintf("%d:%d", p.HostPort, p.ContainerPort)
		if p.Protocol == "udp" {
			out[i] += "/udp"
		}
	}
	return strings.Join(out, ", ")
}

func healthEqual(a, b *workload.HealthCheck) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

// imageRepo is an image reference without its tag or digest.
func imageRepo(ref string) string { return workload.ImageRepository(ref) }

// shortDigest is enough of a digest to tell versions apart.
func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	return d[:min(len(d), 12)]
}

// imageTag is what follows an image's repository: its tag or digest.
func imageTag(ref string) string {
	t := strings.TrimPrefix(ref[len(imageRepo(ref)):], ":")
	if t == "" {
		return "latest"
	}
	if len(t) > 19 && strings.HasPrefix(t, "@sha256:") {
		return t[:19]
	}
	return t
}

func memoryLabel(b int64) string {
	switch {
	case b == 0:
		return "no limit"
	case b%(1<<30) == 0:
		return fmt.Sprintf("%d GiB", b>>30)
	default:
		return fmt.Sprintf("%d MiB", b>>20)
	}
}

func reservedLabel(v int64, label func(int64) string) string {
	if v == 0 {
		return "none"
	}
	return label(v)
}

func cpuLabel(m int64) string {
	if m == 0 {
		return "no limit"
	}
	return fmt.Sprintf("%g cores", float64(m)/1000)
}

func backupLabel(s string) string {
	if s == "" {
		return "off"
	}
	return s
}

func orDefault(s string) string {
	if s == "" {
		return "default"
	}
	return s
}

// recordConfigChange records a change to a service that made no deploy.
func recordConfigChange(ctx context.Context, tx pgx.Tx, serviceID string, changes []string, now time.Time) error {
	if len(changes) == 0 {
		return nil
	}
	raw, err := json.Marshal(changes)
	if err != nil {
		return err
	}
	a := ActorFrom(ctx)
	_, err = tx.Exec(ctx,
		"INSERT INTO config_changes (service_id, changes, actor, actor_address, created_at) VALUES ($1, $2, $3, $4, $5)",
		serviceID, raw, a.Name, a.Address, now)
	return err
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
