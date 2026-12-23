package imageauth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestAddress(t *testing.T) {
	for in, want := range map[string]string{
		"ghcr.io":                         "ghcr.io",
		" https://GHCR.io/Acme/ ":         "ghcr.io/acme",
		"docker.io":                       "docker.io",
		"https://index.docker.io/v1/":     "docker.io",
		"hub.docker.com":                  "docker.io",
		"registry-1.docker.io/acme":       "docker.io/acme",
		"registry.acme.com:5000/a/b":      "registry.acme.com:5000/a/b",
		"localhost:5000":                  "localhost:5000",
		"registry.gitlab.com/acme/my-app": "registry.gitlab.com/acme/my-app",
		"us-docker.pkg.dev/project/repo":  "us-docker.pkg.dev/project/repo",
	} {
		if got, err := Address(in); err != nil || got != want {
			t.Errorf("%q: %q, %v; want %q", in, got, err, want)
		}
	}
	for in, want := range map[string]string{
		"":                    "is needed",
		"http://reg.acme.com": "https",
		"acme":                "docker.io/acme",
		"ghcr.io/acme/web:1":  "without a tag",
		"ghcr.io/a//b":        "without a tag",
		"user@ghcr.io":        "not the address",
		"ghcr.io?x=1":         "not the address",
		"123456789012.dkr.ecr.eu-west-1.amazonaws.com": "12 hours",
	} {
		if got, err := Address(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %q, %v; want an error with %q", in, got, err, want)
		}
	}
}

func TestFor(t *testing.T) {
	logins := []Login{{Address: "docker.io/acme"}, {Address: "ghcr.io"}, {Address: "ghcr.io/acme"}, {Address: "ghcr.io/acme/shop/web"}, {Address: "reg.acme.com:5000"}}
	for image, want := range map[string]string{
		"nginx":                              "",
		"library/nginx:1":                    "",
		"acme/web":                           "docker.io/acme",
		"docker.io/acme/web:1.2":             "docker.io/acme",
		"index.docker.io/acme/web":           "docker.io/acme",
		"acme2/web":                          "",
		"ghcr.io/other/web:1":                "ghcr.io",
		"ghcr.io/acme/web@sha256:abc":        "ghcr.io/acme",
		"ghcr.io/acme-two/web":               "ghcr.io",
		"ghcr.io/acme/shop/web:latest":       "ghcr.io/acme/shop/web",
		"ghcr.io/acme/shop/web-admin":        "ghcr.io/acme",
		"ghcr.io.evil.com/acme/web":          "",
		"reg.acme.com:5000/a/b:7@sha256:abc": "reg.acme.com:5000",
		"reg.acme.com/a/b":                   "",
	} {
		got, ok := For(logins, image)
		if got.Address != want || ok != (want != "") {
			t.Errorf("%s: %q, %v; want %q", image, got.Address, ok, want)
		}
	}
	if l, ok := For([]Login{{Address: "docker.io"}}, "postgres:17"); !ok || l.Address != "docker.io" {
		t.Errorf("Docker Hub itself: %+v", l)
	}
}

func TestPerHost(t *testing.T) {
	logins := []Login{{Address: "docker.io"}, {Address: "docker.io/acme"}, {Address: "ghcr.io/zeta"}, {Address: "ghcr.io/acme"}, {Address: "ghcr.io/beta"}}
	addresses := func(repo string) string {
		var out []string
		for _, l := range PerHost(logins, repo) {
			out = append(out, l.Address)
		}
		return strings.Join(out, " ")
	}
	for repo, want := range map[string]string{
		"https://github.com/Zeta/web.git": "docker.io ghcr.io/zeta",
		"https://github.com/none/web.git": "docker.io ghcr.io/acme",
		"upload":                          "docker.io ghcr.io/acme",
	} {
		if got := addresses(repo); got != want {
			t.Errorf("%s: %s, want %s", repo, got, want)
		}
	}
}

func TestDockerFormats(t *testing.T) {
	hub, gh := Login{"docker.io/acme", "bot", "p:w"}, Login{"ghcr.io/acme", "gh", "tok"}
	raw, err := base64.URLEncoding.DecodeString(hub.Header())
	if err != nil || string(raw) != `{"password":"p:w","serveraddress":"https://index.docker.io/v1/","username":"bot"}` {
		t.Errorf("header %s, %v", raw, err)
	}
	var cfg struct {
		Auths map[string]struct{ Auth string }
	}
	if err := json.Unmarshal(DockerConfig([]Login{hub, gh}), &cfg); err != nil {
		t.Fatal(err)
	}
	if a, _ := base64.StdEncoding.DecodeString(cfg.Auths["https://index.docker.io/v1/"].Auth); string(a) != "bot:p:w" {
		t.Errorf("Docker Hub: %s", a)
	}
	if a, _ := base64.StdEncoding.DecodeString(cfg.Auths["ghcr.io"].Auth); string(a) != "gh:tok" || len(cfg.Auths) != 2 {
		t.Errorf("GHCR: %s of %d", a, len(cfg.Auths))
	}
}

func TestDenied(t *testing.T) {
	for msg, want := range map[string]bool{
		"docker: not found: pull access denied for acme/web, repository does not exist or may require 'docker login'": true,
		"error from registry: denied":                                   true,
		"unauthorized: authentication required":                         true,
		"failed to resolve reference: unexpected status: 403 Forbidden": true,
		"manifest unknown":                                              false,
		"mkdir /var/lib/docker/tmp: permission denied":                  false,
		"dial tcp: lookup ghcr.io: no such host":                        false,
	} {
		if Denied(errors.New(msg)) != want {
			t.Errorf("%s: want %v", msg, want)
		}
	}
	if Denied(nil) {
		t.Error("no error is denied")
	}
}
