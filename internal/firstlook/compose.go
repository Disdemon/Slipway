package firstlook

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/Disdemon/DokForge/internal/compose"
)

// ComposeFile is what a Compose file says of the app its repository holds.
type ComposeFile struct {
	// Port and Variables are the app's; empty when it is not clear which of
	// the services that is.
	Port      int
	Variables []Variable
	// Databases are the engines of the databases it runs.
	Databases []string
}

// requiredRe matches a variable that Compose refuses to go without.
var requiredRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*):?\?[^}]*\}`)

var databaseImages = map[string]string{
	"postgres": "postgres", "mysql": "mysql", "mariadb": "mariadb", "mongo": "mongodb", "redis": "redis", "valkey/valkey": "redis",
}

// ReadCompose reads a Compose file for its app's port and variables.
func ReadCompose(content []byte) ComposeFile {
	f, err := compose.Load(requiredRe.ReplaceAll(content, []byte("$${$1:-}")), nil)
	if err != nil {
		return ComposeFile{}
	}
	var out ComposeFile
	var apps, built []compose.Service
	for _, s := range f.Services {
		engine := databaseImages[imageName(s.Image)]
		switch {
		case s.Off || len(s.Profiles) > 0:
		case engine != "":
			if !slices.Contains(out.Databases, engine) {
				out.Databases = append(out.Databases, engine)
			}
		default:
			apps = append(apps, s)
			if s.Build != nil && path.Clean(s.Build.Context) == "." {
				built = append(built, s)
			}
		}
	}
	slices.Sort(out.Databases)
	if len(built) > 0 {
		apps = built
	}
	if len(apps) != 1 {
		return out
	}
	app := apps[0]
	for _, p := range app.Ports {
		if out.Port == 0 && p.Protocol != "udp" {
			out.Port = p.Container
		}
	}
	for _, k := range slices.Sorted(maps.Keys(app.Environment)) {
		if len(out.Variables) == maxVariables || strings.HasPrefix(k, "DOKFORGE_") || !lineRe.MatchString(k+"=") {
			continue
		}
		v := variable(k, app.Environment[k], "")
		// The other services of the file are not there to connect to.
		if v.Value != "" && slices.ContainsFunc(f.Services, func(o compose.Service) bool { return o.Name != app.Name && hostOf(v.Value) == o.Name }) {
			v.Value, v.Example = "", v.Value
		}
		out.Variables = append(out.Variables, v)
	}
	offerStorage(out.Variables)
	return out
}

// hostOf is the host in an address, or what stands before a port.
func hostOf(s string) string {
	if _, rest, ok := strings.Cut(s, "://"); ok {
		s = rest
	}
	s, _, _ = strings.Cut(s, "/")
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	s, _, _ = strings.Cut(s, ":")
	return s
}

// imageName is an image without its tag and, if that is Docker Hub, its
// registry.
func imageName(image string) string {
	image, _, _ = strings.Cut(image, "@")
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		image = image[:i]
	}
	return strings.TrimPrefix(strings.TrimPrefix(image, "docker.io/"), "library/")
}
