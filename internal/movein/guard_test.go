package movein

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// What keeps visitors out at a domain is either known or written down.
func TestDokployGuards(t *testing.T) {
	var a dokployApp
	if err := json.Unmarshal([]byte(`{"domains": [
		{"host": "open.example.com", "https": true, "certificateType": "letsencrypt", "middlewares": ["redirect-to-https@file", "compress"], "forwardAuthEnabled": false},
		{"host": "plain.example.com", "https": false, "certificateType": "none", "middlewares": null, "customEntrypoint": null},
		{"host": "own.example.com", "https": true, "certificateType": "custom"},
		{"host": "sso.example.com", "https": true, "forwardAuthEnabled": true},
		{"host": "auth.example.com", "https": true, "middlewares": ["my-auth@file"]},
		{"host": "vpn.example.com", "https": true, "customEntrypoint": "internal"},
		{"host": "off.example.com", "enabled": false}]}`), &a); err != nil {
		t.Fatal(err)
	}
	it := &Item{}
	a.addresses(it)
	want := map[string]string{"open.example.com": "", "plain.example.com": "", "own.example.com": "", "sso.example.com": "sign-in", "auth.example.com": "my-auth", "vpn.example.com": "internal"}
	if len(it.Addresses) != len(want) {
		t.Errorf("%+v", it.Addresses)
	}
	for _, x := range it.Addresses {
		if (x.Guard == "") != (want[x.Host] == "") || !strings.Contains(x.Guard, want[x.Host]) {
			t.Errorf("%s: %q", x.Host, x.Guard)
		}
	}
	notes := strings.Join(it.Notes, "\n")
	for _, w := range []string{"plain.example.com is open without HTTPS", "own.example.com has a certificate of your own", "off.example.com is off"} {
		if !strings.Contains(notes, w) {
			t.Errorf("no %q in:\n%s", w, notes)
		}
	}
}

func TestCoolifyGuards(t *testing.T) {
	labels := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	rule := "traefik.http.routers.https-0-x.rule=Host(`a.example.com`) && PathPrefix(`/`)\ntraefik.http.routers.https-0-x.middlewares=gzip,m\n"
	for _, c := range []struct {
		labels string
		authOn bool
		guard  string
	}{
		{"", false, ""},
		{rule + "traefik.http.middlewares.m.ipallowlist.sourcerange=10.0.0.0/8", false, "allowed addresses"},
		{rule + "traefik.http.middlewares.m.basicauth.users=a:b", false, "a password"},
		{rule + "traefik.http.middlewares.m.basicauth.users=a:b", true, ""}, // its own field, which comes along
	} {
		a := &coolifyApp{FQDN: "https://a.example.com", BuildPack: "dockerimage", Image: "app", Labels: labels(c.labels), AuthOn: c.authOn}
		it := &Item{}
		a.application(it, nil, coolifyStorages{})
		if len(it.Addresses) != 1 || (it.Addresses[0].Guard == "") != (c.guard == "") || !strings.Contains(it.Addresses[0].Guard, c.guard) {
			t.Errorf("%q: %+v", c.labels, it.Addresses)
		}
	}
}

// What is not read has to be named: it is gone once the old platform is.
func TestWhatStaysBehindIsNamed(t *testing.T) {
	check := func(it *Item, want ...string) {
		t.Helper()
		notes := strings.Join(it.Notes, "\n")
		for _, w := range want {
			if !strings.Contains(notes, w) {
				t.Errorf("no %q in:\n%s", w, notes)
			}
		}
	}
	vars := func(s string) []variable { return parseEnv(s) }
	read := func(s string) *dokployApp {
		t.Helper()
		var a dokployApp
		if err := json.Unmarshal([]byte(s), &a); err != nil {
			t.Fatal(err)
		}
		return &a
	}
	it := &Item{Name: "db"}
	read(`{"dockerImage": "postgres:17", "databaseName": "a", "databaseUser": "a", "databasePassword": "b", "backups": [{"enabled": true}], "mounts": [
		{"type": "volume", "volumeName": "db-abc-data", "mountPath": "/var/lib/postgresql/data"}, {"type": "bind", "hostPath": "/srv/dumps", "mountPath": "/dumps"}]}`).database(it, "postgres", vars)
	check(it, "ends with Dokploy", "/dumps is added to it in Dokploy, from /srv/dumps")
	if it.Engine != "postgres" || strings.Contains(strings.Join(it.Notes, " "), "db-abc-data") {
		t.Errorf("%+v", it)
	}

	// An image of somebody else's keeps its files where Dokploy says.
	it = &Item{Name: "vectors"}
	read(`{"dockerImage": "pgvector/pgvector:pg18", "databasePassword": "b", "mounts": [{"type": "volume", "volumeName": "v-data", "mountPath": "/var/lib/postgresql"}]}`).database(it, "postgres", vars)
	if it.app == nil || len(it.app.spec.Volumes) != 1 || it.app.spec.Volumes[0].Path != "/var/lib/postgresql" || len(it.Data) != 1 {
		t.Errorf("%+v %+v", it.app, it.Data)
	}

	it = &Item{Name: "stack"}
	read(`{"sourceType": "raw", "composeFile": "services:\n  a:\n    image: a\n    volumes: ['/srv/media:/media', '../files/conf:/conf', 'named:/data', '/var/run/docker.sock:/var/run/docker.sock']\nvolumes:\n  named:\n",
		"mounts": [{"type": "file", "filePath": "conf/a.ini", "content": "x"}, {"type": "bind", "hostPath": "/srv/x", "mountPath": "/x"}]}`).compose(it, vars)
	if !slices.Contains(it.Data, "/media") || !slices.Contains(it.Data, "/data") || slices.Contains(it.Data, "/conf") {
		t.Errorf("files that do not come along: %v", it.Data)
	}
	check(it, "/x is added to it in Dokploy, from /srv/x")
	if s := strings.Join(it.Notes, "\n"); strings.Contains(s, "docker.sock") || strings.Contains(s, "/conf") || strings.Contains(s, "named") {
		t.Errorf("notes of what comes along:\n%s", s)
	}

	// Randomize gives its services other names there, unless it is isolated.
	for more, want := range map[string]string{`"randomize": true`: "-ab12", `"randomize": true, "isolatedDeployment": true`: "", `"randomize": false`: ""} {
		it = &Item{Name: "stack"}
		read(`{"sourceType": "raw", "composeFile": "services:\n  a:\n    image: a\n", "suffix": "ab12", `+more+`}`).compose(it, vars)
		if it.PartSuffix != want || (it.Compose.Variables["COMPOSE_PREFIX"] == "ab12") != (want != "") || (len(it.Notes) > 0) != (want != "") {
			t.Errorf("%s: %q, %v, %q", more, it.PartSuffix, it.Compose.Variables, it.Notes)
		}
	}
}
