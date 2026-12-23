package compose

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/workload"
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
	if !reflect.DeepEqual(spec.Files, want) || len(spec.Volumes) != 0 {
		t.Errorf("files %+v, volumes %+v", spec.Files, spec.Volumes)
	}
	if env := (map[string]string{"A": "1", "FILE_ETC_NGINX_NGINX_CONF": "events {}\n", "FILE_INLINE": "price $5", "FILE_ETC_APP_B_YML": "b: 1\n"}); !reflect.DeepEqual(spec.Env, env) {
		t.Errorf("env %v", spec.Env)
	}
	got := strings.Join(warnings, "\n")
	for _, w := range []string{"./logo.png:/logo.png is a bind mount that was left out: it is not a text file", "./site:/usr/share/nginx/html is a bind mount that was left out: it could not be read",
		"../../secret:/secret is a bind mount that was left out: it is outside the repository", "/etc/localtime:/etc/localtime is a bind mount that was left out: it is outside",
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
