package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/catalogue/internal/convert"
)

const testConf = `
[variables]
main_domain = "${domain}"
password = "${password}"
db_password = "${password:32}"
key = "${hash:64}"

[config]
env = [
  "HOST=${main_domain}",
  "SITE_URL=http://${main_domain}",
  "DB_PASSWORD=${db_password}",
  "DB_URL=postgres://shelf:${DB_PASSWORD}@db:5432/shelf",
  "SECRET_KEY=${key}",
  "ADMIN_EMAIL=${email}",
]

[[config.domains]]
serviceName = "web"
port = 3000
host = "${main_domain}"

[[config.domains]]
serviceName = "api"
port = 8000
host = "api.${main_domain}"

[[config.mounts]]
filePath = "/shelf.yml"
content = "url: http://${main_domain}\nraw: ${NOT_OURS}\n"
`

const testCompose = `
services:
  web:
    image: example/shelf:latest
    restart: unless-stopped
    ports: ["3000"]
    environment:
      - SITE_URL
      - DATABASE_URL=${DB_URL}
      - SECRET_KEY=${SECRET_KEY}
      - ADMIN_EMAIL=${ADMIN_EMAIL}
    volumes:
      - ../files/shelf.yml:/etc/shelf.yml
      - ../files/uploads:/uploads
    networks: [dokploy-network]
  api:
    image: example/shelf-api:2.1
  db:
    image: postgres:17
    environment:
      POSTGRES_USER: shelf
      POSTGRES_DB: shelf
      POSTGRES_PASSWORD: ${DB_PASSWORD}
    volumes: [db-data:/var/lib/postgresql/data]
volumes: {db-data: {}}
`

func testBlueprint(t *testing.T, conf, compose string) blueprint {
	t.Helper()
	var b blueprint
	b.Meta.Name, b.Meta.Description = "Shelf", "Shelf keeps your books. Deploy it on Dokploy in a click. It is v2.0 now."
	b.Meta.Links = map[string]string{"website": "https://shelf.example.com"}
	b.Meta.Tags = []string{"self-hosted", "Books"}
	if err := b.load([]byte(conf), []byte(compose)); err != nil {
		t.Fatal(err)
	}
	return b
}

func pinTest(image string) (string, error) {
	if convert.Floating(image) {
		return image + "@sha256:" + strings.Repeat("a", 64), nil
	}
	return image, nil
}

// What Dokploy fills in becomes inputs, generated secrets and references, its
// database one DokForge keeps, and its files config files.
func TestConvert(t *testing.T) {
	b := testBlueprint(t, testConf, testCompose)
	got, err := b.convert("shelf", pinTest)
	if err != nil {
		t.Fatal(err)
	}
	meta, file := got.Files["template.toml"], got.Files["dokforge.toml"]
	for _, want := range []string{
		`[services.shelf]`, `example/shelf:latest@sha256:aaaa`,
		`domains = ["{{domain}}:3000"]`, `domains = ["api.{{domain}}:8000"]`,
		`SITE_URL = "https://{{domain}}"`, `ADMIN_EMAIL = "{{admin_email}}"`,
		`DATABASE_URL = "postgres://shelf:${{shelf-db.POSTGRES_PASSWORD}}@${{shelf-db.DOKFORGE_PRIVATE_HOST}}:5432/shelf"`,
		`"/etc/shelf.yml" = `, `url: https://{{domain}}`, `raw: ${NOT_OURS}`,
		`shelf-uploads:/uploads`, `engine = "postgres"`,
	} {
		if !strings.Contains(file, want) {
			t.Errorf("no %s in\n%s", want, file)
		}
	}
	for _, want := range []string{`description = "Shelf keeps your books. It is v2.0 now."`, `category = "Media"`, `SECRET_KEY = "hex:32"`,
		`key = "admin_email"`, Source} {
		if !strings.Contains(meta, want) {
			t.Errorf("no %s in\n%s", want, meta)
		}
	}
	if strings.Contains(file+meta, "ZZ") || strings.Contains(file, "dokploy-network") {
		t.Errorf("leftovers in\n%s\n%s", file, meta)
	}
}

// A token is signed with the key another service keeps, services that mount
// one folder share a volume, and a file names services as DokForge does.
func TestConvertSignedAndShared(t *testing.T) {
	conf := strings.NewReplacer(`key = "${hash:64}"`, "key = \"${hash:64}\"\nclaims = \"\"\"{\"role\": \"anon\", \"exp\": ${timestamps:2030-01-01T00:00:00Z}}\"\"\"\ntoken = \"${jwt:key:claims}\"",
		`"SECRET_KEY=${key}",`, `"SECRET_KEY=${key}", "TOKEN=${token}",`, `raw: ${NOT_OURS}`, `address: api`).Replace(testConf)
	file := strings.Replace(testCompose, "    image: example/shelf-api:2.1\n", "    image: example/shelf-api:2.1\n    environment: [TOKEN]\n    volumes: [\"../files/uploads:/in\"]\n", 1)
	b := testBlueprint(t, conf, file)
	got, err := b.convert("shelf", pinTest)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"shelf-uploads:/uploads", "shelf-uploads:/in", "address: ${{shelf-api.DOKFORGE_PRIVATE_HOST}}"} {
		if !strings.Contains(got.Files["dokforge.toml"], want) {
			t.Errorf("no %s in\n%s", want, got.Files["dokforge.toml"])
		}
	}
	if want := `TOKEN = "jwt:shelf.SECRET_KEY {\"role\":\"anon\"}"`; !strings.Contains(got.Files["template.toml"], want) {
		t.Errorf("no %s in\n%s", want, got.Files["template.toml"])
	}
}

func TestConvertLeavesOut(t *testing.T) {
	for name, c := range map[string]struct{ conf, compose, want string }{
		"path":       {strings.Replace(testConf, `port = 8000`, "port = 8000\npath = \"/api\"\ninternalPath = \"/v2\"", 1), testCompose, "under another one"},
		"jwt":        {strings.Replace(testConf, `"${hash:64}"`, `"${jwt:32}"`, 1), testCompose, "needs a jwt"},
		"socket":     {testConf, strings.Replace(testCompose, "../files/uploads:/uploads", "/var/run/docker.sock:/var/run/docker.sock", 1), "bind mount"},
		"capability": {testConf, strings.Replace(testCompose, "    restart: unless-stopped\n", "    cap_add: [NET_ADMIN]\n", 1), "cap_add"},
		"file":       {testConf, strings.Replace(testCompose, "../files/uploads:/uploads", "../files/other.yml:/other.yml", 1), "a file the template does not have"},
		"loop":       {strings.Replace(testConf, `"${domain}"`, `"${key}${main_domain}"`, 1), testCompose, "refers to itself"},
	} {
		t.Run(name, func(t *testing.T) {
			b := testBlueprint(t, c.conf, c.compose)
			if _, err := b.convert("shelf", pinTest); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
	b := testBlueprint(t, testConf, testCompose)
	gone := errors.New("gone")
	if _, err := b.convert("shelf", func(string) (string, error) { return "", gone }); !errors.Is(err, gone) {
		t.Errorf("an image that cannot be pinned: %v", err)
	}
}

func TestFloating(t *testing.T) {
	for image, want := range map[string]bool{"a/b": true, "a/b:latest": true, "a/b:main-latest": true, "host:5000/b": true,
		"a/b:1": false, "a/b:latest@sha256:00": false} {
		if convert.Floating(image) != want {
			t.Errorf("%s: %v", image, !want)
		}
	}
}
