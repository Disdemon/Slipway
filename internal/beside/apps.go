package beside

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/Disdemon/DokForge/internal/docker"
)

// The other platform's apps and databases, whose data DokForge copies on the
// server itself: nothing has to be opened to the internet for it.

// ErrNotFound is that the other platform runs no such app here.
var ErrNotFound = errors.New("not on this server")

// App is one of the other platform's: what it calls it, and the service of its
// Compose file.
type App struct{ Name, Part string }

func (a App) String() string {
	if a.Part != "" {
		return a.Part + " of " + a.Name
	}
	return a.Name
}

// partName is how DokForge names a service of a Compose file, which need not
// be how the file does.
func partName(s string) string {
	return strings.Trim(partRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

var partRe = regexp.MustCompile(`[^a-z0-9]+`)

func (a App) key() string { return a.Name + "/" + a.Part }

// is reports whether a container is the app's.
func (a App) is(c docker.Container) bool {
	if preview(c) {
		return false
	}
	if service := c.Labels[swarmService]; service != "" {
		if a.Part == "" {
			// On a swarm, Coolify makes a stack for each app, with one service.
			one, ok := strings.CutPrefix(service, a.Name+"_")
			return service == a.Name || ok && a.started(one)
		}
		part, ok := strings.CutPrefix(service, a.Name+"_")
		return ok && partName(part) == partName(a.Part)
	}
	if a.Part != "" {
		return c.Labels[composeProject] == a.Name && partName(c.Labels[composeService]) == partName(a.Part)
	}
	if alone(c) {
		return c.Labels[composeProject] == a.Name
	}
	return a.started(c.Name())
}

// started reports whether a name is what Coolify calls an app once it started.
func (a App) started(name string) bool {
	rest, ok := strings.CutPrefix(name, a.Name)
	return ok && startedRe.MatchString(rest)
}

// startedRe is what Coolify adds to an app's name: when it started it, as
// 170412093015 or, since 4.4, as 20270104T170412.
var startedRe = regexp.MustCompile(`^(-[0-9-]+(T[0-9]+)?)?$`)

// preview reports whether a container is of a pull request's preview at
// Coolify. Before 4.7 it was in the same Compose project as the app itself.
func preview(c docker.Container) bool {
	n := c.Labels["coolify.pullRequestId"]
	return n != "" && n != "0"
}

// unknown is something that runs and may well be the app, although it does not
// have the names DokForge knows the app by; empty if nothing does.
func (a App) unknown(list []docker.Container) string {
	if a.Part == "" {
		for _, c := range list {
			stack := strings.HasPrefix(c.Labels[swarmService], a.Name+"_")
			if c.Running() && !preview(c) && (stack || c.Labels["coolify.managed"] != "" &&
				(strings.Contains(c.Name(), a.Name) || c.Labels[composeProject] == a.Name || c.Labels["coolify.name"] == a.Name)) {
				return c.Name()
			}
		}
		return ""
	}
	// Dokploy can add the same to the name of each service of a Compose file.
	found, added := "", ""
	var parts []string
	for _, c := range list {
		part, ok := strings.CutPrefix(c.Labels[swarmService], a.Name+"_")
		if c.Labels[swarmService] == "" {
			part, ok = c.Labels[composeService], c.Labels[composeProject] == a.Name
		}
		if !ok || preview(c) {
			continue
		}
		parts = append(parts, partName(part))
		if more, ok := strings.CutPrefix(partName(part), partName(a.Part)+"-"); ok && c.Running() {
			found, added = c.Name(), "-"+more
		}
	}
	if slices.ContainsFunc(parts, func(p string) bool { return !strings.HasSuffix(p, added) }) {
		return "" // it is another service, such as web-worker beside web
	}
	return found
}

// alone reports whether a container is all there is of an app or database of
// Coolify's. It writes a Compose file for each, named after the app, with one
// service that is called what the container is: that can be a name its owner
// chose.
func alone(c docker.Container) bool {
	return c.Labels["coolify.managed"] != "" && !preview(c) && c.Labels[composeService] != "" && c.Labels[composeService] == c.Name() &&
		(c.Labels["coolify.name"] != "" || c.Labels[composeService] == c.Labels[composeProject])
}

// find is the app's newest container, one that runs before one that does not.
func (m *Manager) find(ctx context.Context, a App) (docker.Container, error) {
	list, err := m.Docker.ListAllContainers(ctx)
	if err != nil {
		return docker.Container{}, err
	}
	list = slices.DeleteFunc(list, func(c docker.Container) bool { return !a.is(c) })
	if a.Name == "" || len(list) == 0 {
		return docker.Container{}, ErrNotFound
	}
	return slices.MinFunc(list, func(x, y docker.Container) int {
		if x.Running() != y.Running() {
			if x.Running() {
				return -1
			}
			return 1
		}
		return cmp.Compare(y.Created, x.Created)
	}), nil
}

// Reach lets a container of DokForge's reach an app of the other platform. It
// returns the app's address and the network the container was put on, which
// Leave takes it off again.
func (m *Manager) Reach(ctx context.Context, a App, container string) (address, network string, err error) {
	old, err := m.find(ctx, a)
	if errors.Is(err, ErrNotFound) || err == nil && !old.Running() {
		return "", "", fmt.Errorf("%s does not run at %s on this server. Start it there, then try again", a, m.Title())
	}
	if err != nil {
		return "", "", err
	}
	d, err := m.Docker.InspectContainer(ctx, old.ID)
	if err != nil {
		return "", "", err
	}
	var names []string
	for n, ep := range d.NetworkSettings.Networks {
		if joinable(n) && ep.IPAddress != "" {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return "", "", fmt.Errorf("%s is on no network at %s that others can join", a, m.Title())
	}
	slices.Sort(names)
	mine, err := m.Docker.InspectContainer(ctx, container)
	if err != nil {
		return "", "", err
	}
	for _, n := range names {
		if _, on := mine.NetworkSettings.Networks[n]; !on {
			if e := m.Docker.ConnectNetwork(ctx, n, container, nil); e != nil {
				err = errors.Join(err, e)
				continue
			}
		}
		return d.NetworkSettings.Networks[n].IPAddress, n, nil
	}
	return "", "", err
}

// Leave takes a container of DokForge's off the other platform's network.
func (m *Manager) Leave(ctx context.Context, container, network string) error {
	if !joinable(network) || strings.HasPrefix(network, "dokforge") {
		return fmt.Errorf("%s is not a network of %s", network, m.Title())
	}
	return m.Docker.DisconnectNetwork(ctx, network, container)
}

// Folders are where an app's files are, by the paths it has them at. They are
// remembered: an app that was stopped at the other platform may have no
// container left, but its files are still there.
func (m *Manager) Folders(ctx context.Context, a App) (map[string]docker.Mount, error) {
	c, err := m.find(ctx, a)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	// A service of a swarm of several servers may have moved to another one.
	// What it left behind here is old.
	if id := c.Labels["com.docker.swarm.service.id"]; err == nil && !c.Running() && id != "" {
		if err := m.hereNow(ctx, a, id); err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err == nil {
		seen := map[string]docker.Mount{}
		for _, x := range c.Mounts {
			switch {
			case x.Type == "volume" && x.Name != "":
				seen[x.Destination] = docker.Mount{Type: "volume", Source: x.Name}
			case x.Type == "bind" && x.Source != "":
				seen[x.Destination] = docker.Mount{Type: "bind", Source: x.Source}
			}
		}
		if m.state.Folders == nil {
			m.state.Folders = map[string]map[string]docker.Mount{}
		}
		m.state.Folders[a.key()] = seen
		if err := m.save(); err != nil {
			return nil, err
		}
	}
	if known, ok := m.state.Folders[a.key()]; ok {
		return maps.Clone(known), nil
	}
	// A swarm takes the container of an app that is stopped away, and its
	// service still says which folders it has.
	known, err := m.serviceFolders(ctx, a)
	if err != nil {
		return nil, err
	}
	if known == nil {
		return nil, fmt.Errorf("%s has no container at %s on this server, so nothing says where its files are. Start it there once, then try again", a, m.Title())
	}
	return known, nil
}

// hereNow is an error if a service of the swarm runs on another server.
func (m *Manager) hereNow(ctx context.Context, a App, service string) error {
	away, err := m.Docker.SwarmServiceAway(ctx, service)
	if err == nil && away {
		err = fmt.Errorf("%s runs on another server of %s now, and its files are there. Have it run on this one, then try again", a, m.Title())
	}
	return err
}

// serviceFolders are the folders of an app that the swarm runs as a service;
// nil if it runs none.
func (m *Manager) serviceFolders(ctx context.Context, a App) (map[string]docker.Mount, error) {
	list, err := m.Docker.SwarmServices(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range list {
		if a.Name == "" || !a.is(docker.Container{Labels: map[string]string{swarmService: s.Spec.Name}}) {
			continue
		}
		if err := m.hereNow(ctx, a, s.ID); err != nil {
			return nil, err
		}
		out := map[string]docker.Mount{}
		for _, x := range s.Spec.TaskTemplate.ContainerSpec.Mounts {
			if (x.Type == "volume" || x.Type == "bind") && x.Source != "" {
				out[x.Target] = docker.Mount{Type: x.Type, Source: x.Source}
			}
		}
		return out, nil
	}
	return nil, nil
}

// Same reports whether two names are of one app. DokForge's name for a part of a
// Compose file need not be the file's, and Coolify adds to an app's name when it
// started it.
func (a App) Same(b App) bool {
	if a.Part != "" || b.Part != "" {
		return a.Name == b.Name && partName(a.Part) == partName(b.Part)
	}
	named := func(a, b App) bool { return a.is(docker.Container{Names: []string{"/" + b.Name}}) }
	return named(a, b) || named(b, a)
}
