// Package imageauth decides which saved sign-in an image is pulled with. See
// docs/adr/0071-registry-sign-ins.md.
package imageauth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/workload"
)

// DockerHub is the address of Docker Hub's sign-in, and dockerHubServer the
// name Docker itself gives it.
const (
	DockerHub       = "docker.io"
	dockerHubServer = "https://index.docker.io/v1/"
)

// Login is a sign-in for the images under an address: a registry such as
// ghcr.io, or a part of one such as ghcr.io/acme.
type Login struct {
	Address  string
	Username string
	Password string
}

var (
	hostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*(:[0-9]{1,5})?$`)
	partRe = regexp.MustCompile(`^[a-z0-9]+([._-]+[a-z0-9]+)*$`)
	ecrRe  = regexp.MustCompile(`\.dkr[.-]ecr[a-z-]*\.[a-z0-9-]+\.(amazonaws\.com|on\.aws)`)
)

// hubNames are other names of Docker Hub.
var hubNames = []string{DockerHub, "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com", "hub.docker.com", "www.docker.com", "docker.com"}

// isHost reports whether the first part of an image's name is a registry, as
// Docker reads it.
func isHost(s string) bool { return strings.ContainsAny(s, ".:") || s == "localhost" }

// Address checks the address a sign-in is for and returns it as Match
// compares it.
func Address(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.HasPrefix(s, "http://") {
		return "", errors.New("the registry must be reached over https")
	}
	s = strings.Trim(strings.TrimPrefix(s, "https://"), "/")
	if s == "" {
		return "", errors.New("the registry's address is needed, such as ghcr.io")
	}
	host, path, _ := strings.Cut(s, "/")
	if !isHost(host) {
		return "", fmt.Errorf("%q does not start with a registry; for an account on Docker Hub, write %s/%s", s, DockerHub, s)
	}
	if !hostRe.MatchString(host) {
		return "", fmt.Errorf("%q is not the address of a registry, such as ghcr.io", host)
	}
	if ecrRe.MatchString(host) {
		return "", errors.New("Amazon ECR's passwords stop working after 12 hours, so a saved one is of no use; DokForge cannot renew them")
	}
	if slices.Contains(hubNames, host) {
		host = DockerHub
		// What Docker's own config calls it: https://index.docker.io/v1/.
		if path == "v1" || path == "v2" {
			path = ""
		}
	}
	if path == "" {
		return host, nil
	}
	for _, p := range strings.Split(path, "/") {
		if !partRe.MatchString(p) {
			return "", fmt.Errorf("%q is not a registry, or a part of one: write it without a tag, such as ghcr.io/acme", s)
		}
	}
	return host + "/" + path, nil
}

// Host is the registry of an address or an image, by the name images use.
func Host(image string) string {
	host, _, _ := strings.Cut(Repository(image), "/")
	return host
}

// Repository is an image's full name without its tag and digest: nginx:1 is
// docker.io/library/nginx.
func Repository(image string) string {
	image = workload.ImageRepository(image)
	host, rest, ok := strings.Cut(image, "/")
	if !ok || !isHost(host) {
		host, rest = DockerHub, image
	}
	host = strings.ToLower(host)
	if slices.Contains(hubNames, host) {
		host = DockerHub
		if !strings.Contains(rest, "/") {
			rest = "library/" + rest
		}
	}
	return host + "/" + rest
}

// Covers reports whether an address, as Address returns it, has an image.
func Covers(address, image string) bool {
	return strings.HasPrefix(Repository(image)+"/", address+"/")
}

// For returns the sign-in for an image: of those that cover it, the one with
// the longest address.
func For(logins []Login, image string) (Login, bool) {
	var best Login
	for _, l := range logins {
		if Covers(l.Address, image) && len(l.Address) > len(best.Address) {
			best = l
		}
	}
	return best, best.Address != ""
}

// Header is the X-Registry-Auth header that has Docker pull with a sign-in.
func (l Login) Header() string {
	host := l.server()
	raw, _ := json.Marshal(map[string]string{"username": l.Username, "password": l.Password, "serveraddress": host})
	return base64.URLEncoding.EncodeToString(raw)
}

func (l Login) server() string {
	host, _, _ := strings.Cut(l.Address, "/")
	if host == DockerHub {
		return dockerHubServer
	}
	return host
}

// PerHost picks one sign-in for each registry: builds sign in by registry
// only. That is the one for the whole registry; without it the one whose
// address names the owner of the repository being built, such as acme in
// https://github.com/acme/web.git; without that the first by address.
func PerHost(logins []Login, repository string) []Login {
	owner := ""
	if _, rest, ok := strings.Cut(repository, "://"); ok {
		if parts := strings.Split(strings.ToLower(rest), "/"); len(parts) > 2 {
			owner = parts[1]
		}
	}
	rank := func(l Login) int {
		_, path, _ := strings.Cut(l.Address, "/")
		first, _, _ := strings.Cut(path, "/")
		switch {
		case path == "":
			return 0
		case owner != "" && first == owner:
			return 1
		}
		return 2
	}
	best := map[string]Login{}
	for _, l := range logins {
		host, _, _ := strings.Cut(l.Address, "/")
		b, ok := best[host]
		if !ok || rank(l) < rank(b) || rank(l) == rank(b) && l.Address < b.Address {
			best[host] = l
		}
	}
	out := make([]Login, 0, len(best))
	for _, l := range best {
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b Login) int { return strings.Compare(a.Address, b.Address) })
	return out
}

// DockerConfig is the config.json that signs Docker's tools in to each
// registry.
func DockerConfig(logins []Login) []byte {
	type auth struct {
		Auth string `json:"auth"`
	}
	auths := map[string]auth{}
	for _, l := range logins {
		auths[l.server()] = auth{base64.StdEncoding.EncodeToString([]byte(l.Username + ":" + l.Password))}
	}
	raw, _ := json.Marshal(map[string]any{"auths": auths})
	return raw
}

// Denied reports whether a pull's error says the registry did not let it: a
// private image, a wrong sign-in, or an image that does not exist, which
// registries do not tell apart.
func Denied(err error) bool {
	if err == nil {
		return false
	}
	// Docker may not write to its own disk either.
	msg := strings.ReplaceAll(strings.ToLower(err.Error()), "permission denied", "")
	for _, s := range []string{"denied", "unauthorized", "forbidden", "authentication required", "authorization failed", "insufficient_scope", "no basic auth credentials", "incorrect username or password"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// FromProto and Proto convert the sign-ins dokd sends its agents.
func FromProto(in []*agentv1.RegistryLogin) []Login {
	out := make([]Login, 0, len(in))
	for _, l := range in {
		out = append(out, Login{Address: l.GetAddress(), Username: l.GetUsername(), Password: l.GetPassword()})
	}
	return out
}

// Proto converts a sign-in for an agent.
func (l Login) Proto() *agentv1.RegistryLogin {
	return &agentv1.RegistryLogin{Address: l.Address, Username: l.Username, Password: l.Password}
}
