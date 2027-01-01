package compose

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

const withFiles = `
services:
  proxy:
    image: nginx:1.27
    environment: {A: "1"}
    volumes:
      - ./nginx.conf:/etc/nginx/nginx.conf:ro
      - ./logo.png:/logo.png
      - ./site:/usr/share/nginx/html
      - ../../secret:/secret
      - /etc/localtime:/etc/localtime
    configs:
      - inline
      - source: beside
        target: /etc/app/b.yml
        mode: 0440
      - gone
configs:
  inline:
    content: "price $$5"
  beside:
    file: ./b.yml
`

func TestFiles(t *testing.T) {
	f, err := Load([]byte(withFiles), map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	repo := map[string]string{"deploy/nginx.conf": "events {}\n", "deploy/b.yml": "b: 1\n", "deploy/logo.png": "\x89PNG\x00"}
	plans, warnings := Translate(f, Source{Repository: "https://github.com/acme/shop.git", Dir: "deploy", ReadFile: func(name string) ([]byte, error) {
		if c, ok := repo[name]; ok {
			return []byte(c), nil
		}
		return nil, errors.New("no such file")
	}})
	spec := plans[0].Spec
	want := []workload.File{{Path: "/etc/nginx/nginx.conf", Variable: "FILE_ETC_NGINX_NGINX_CONF"},
		{Path: "/inline", Variable: "FILE_INLINE"}, {Path: "/etc/app/b.yml", Variable: "FILE_ETC_APP_B_YML"}}
	if !reflect.DeepEqual(spec.Files, want) || !slices.Equal(spec.Volumes, []workload.Volume{{Name: "secret", Path: "/secret"}}) {
		t.Errorf("files %+v, volumes %+v", spec.Files, spec.Volumes)
	}
	if env := (map[string]string{"A": "1", "FILE_ETC_NGINX_NGINX_CONF": "events {}\n", "FILE_INLINE": "price $5", "FILE_ETC_APP_B_YML": "b: 1\n"}); !reflect.DeepEqual(spec.Env, env) {
		t.Errorf("env %v", spec.Env)
	}
	got := strings.Join(warnings, "\n")
	for _, w := range []string{"./logo.png:/logo.png is a bind mount that was left out: it is not a text file", "./site:/usr/share/nginx/html is a bind mount that was left out: it could not be read",
		"/secret is the folder ../../secret of the server in the file. Here it is a volume, secret", "/etc/localtime:/etc/localtime is a bind mount that was left out: it is outside",
		"configs.mode is not supported", "config gone was left out: it is not among"} {
		if !strings.Contains(got, w) {
			t.Errorf("no warning %q in:\n%s", w, got)
		}
	}

	// A pasted file has nothing beside it.
	plans, warnings = Translate(f, Source{})
	if len(plans[0].Spec.Files) != 1 || !strings.Contains(strings.Join(warnings, "\n"), "if it is a file, add it to the service's config files") {
		t.Errorf("pasted: %+v\n%s", plans[0].Spec.Files, strings.Join(warnings, "\n"))
	}
}

// A folder of the server is a volume here if it is the app's own: what the app
// writes to it would be gone with the next deploy. What belongs to the server,
// single files and what the repository brings are not.
func TestFoldersBecomeVolumes(t *testing.T) {
	for _, c := range []struct {
		source, target string
		pasted, git    string // the volume it becomes, in a pasted file and in a repository
	}{
		{"./data", "/app/data", "data", "data"}, {"./db-data", "/var/lib/x", "db-data", "db-data"}, {"./conf", "/conf", "conf", ""},
		{"./conf.d", "/etc/nginx/conf.d", "conf-d", ""}, {"../files/wiki", "/wiki", "wiki", "wiki"}, {"/srv/media", "/media", "media", "media"},
		{"~/notes", "/notes", "notes", "notes"}, {"/etc/dokploy/compose/x/files/y", "/y", "y", "y"}, {"/data", "/data", "data", "data"},
		{".", "/app", "", ""}, {"~", "/home", "", ""}, {"./app.yml", "/app.yml", "", ""}, {"./Caddyfile", "/etc/caddy/Caddyfile", "", ""},
		{"/var/run/docker.sock", "/var/run/docker.sock", "", ""}, {"/etc/localtime", "/etc/localtime", "", ""}, {"/", "/rootfs", "", ""},
		{"/var/lib/docker/containers", "/logs", "", ""}, {"/var/log", "/logs", "", ""}, {"/home", "/srv/files", "", ""},
		{"./initdb", "/docker-entrypoint-initdb.d", "", ""}, {"/etc/letsencrypt/live", "/certs", "", ""},
	} {
		f, err := Load([]byte("services:\n  a:\n    image: a\n    volumes: ['"+c.source+":"+c.target+"']\n"), map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		for want, src := range map[string]Source{"pasted " + c.pasted: {}, "git " + c.git: {Repository: "https://example.com/a.git",
			ReadFile: func(string) ([]byte, error) { return nil, errors.New("no such file") }}} {
			_, want, _ := strings.Cut(want, " ")
			plans, _ := Translate(f, src)
			got := ""
			for _, v := range plans[0].Spec.Volumes {
				got += v.Name
			}
			if got != want {
				t.Errorf("%s:%s, in a repository %v: volume %q, want %q", c.source, c.target, src.ReadFile != nil, got, want)
			}
		}
	}
	// Two with one name, and one that the file has itself.
	f, err := Load([]byte("services:\n  a:\n    image: a\n    volumes: ['./data:/a', './x/data:/b', 'data:/c']\nvolumes: {data: {}}\n"), map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	plans, _ := Translate(f, Source{})
	if got := plans[0].Spec.Volumes; len(got) != 3 || got[0].Name != "data-2" || got[1].Name != "data-2-2" || got[2].Name != "data" {
		t.Errorf("volumes %+v", got)
	}
	// What is there already keeps what it has at each path, and gets no volume
	// where it had none.
	plans, warnings := Translate(f, Source{Volume: func(service, at string) (string, bool) {
		return map[string]string{"/a": "first"}[at], service == "a"
	}})
	if got := plans[0].Spec.Volumes; len(got) != 2 || got[0].Name != "first" || got[1].Name != "data" {
		t.Errorf("volumes of one that is there %+v", got)
	}
	if !slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, "./x/data:/b is a bind mount") }) {
		t.Errorf("no word of the one left out: %v", warnings)
	}
}
