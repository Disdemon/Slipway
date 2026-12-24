package firstlook

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestReadCompose(t *testing.T) {
	got := ReadCompose([]byte(`
services:
  umami:
    image: ghcr.io/umami-software/umami:latest
    ports: ["3000:3000"]
    environment:
      DATABASE_URL: postgresql://umami:umami@db:5432/umami
      APP_SECRET: ${APP_SECRET:?Set it}
      TWO_FACTOR_ENCRYPTION_KEY: replace-me-with-a-64-character-hex-string
      WORKER: http://worker:80/x
      TITLE: ${TITLE:-Umami}
  worker:
    image: acme/worker
    profiles: [extra]
  db:
    image: docker.io/library/postgres:15-alpine
  cache:
    image: valkey/valkey
`))
	var vars []string
	for _, v := range got.Variables {
		vars = append(vars, fmt.Sprintf("%s=%s %s %t %t", v.Key, v.Value, v.Database, v.Secret, v.Generate))
	}
	if got.Port != 3000 || !slices.Equal(got.Databases, []string{"postgres", "redis"}) || !slices.Equal(vars, []string{
		"APP_SECRET=  true true", "DATABASE_URL= postgres true false", "TITLE=Umami  false false",
		"TWO_FACTOR_ENCRYPTION_KEY=  true true", "WORKER=  false false"}) {
		t.Errorf("%+v\n%s", got, strings.Join(vars, "\n"))
	}
	// Of several, the one built from the repository is its app; with none,
	// no guess is made.
	got = ReadCompose([]byte("services:\n  a: {image: a}\n  b: {build: ., ports: [\"80:8080\"]}\n  c: {build: ./c}\n"))
	if got.Port != 8080 {
		t.Errorf("built: %+v", got)
	}
	for _, file := range []string{"services:\n  a: {image: a, ports: [\"1:1\"]}\n  b: {image: b}\n", "", "nonsense", "services: 3"} {
		if got := ReadCompose([]byte(file)); got.Port != 0 || got.Variables != nil {
			t.Errorf("%q: %+v", file, got)
		}
	}
}
