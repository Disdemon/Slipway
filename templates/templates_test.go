package templates

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/manifest"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Every template loads: its files parse, it renders into a dokforge.toml
// DokForge runs without warnings, its images are pinned, and it makes every
// secret it names.
func TestEveryTemplateLoads(t *testing.T) {
	all, err := All()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 20 {
		t.Errorf("%d templates, want 20", len(all))
	}
	for _, tp := range all {
		if len(tp.Services) == 0 || tp.Inputs[0].Key != "domain" || tp.Check.Path == "" {
			t.Errorf("%s: %+v", tp.Name, tp)
		}
		// The main service is the template's own name, so the stack and
		// the canvas read the same.
		if !slices.Contains(tp.Services, tp.Name) {
			t.Errorf("%s has no service named %s: %v", tp.Name, tp.Name, tp.Services)
		}
		for _, s := range append(slices.Clone(tp.Services), tp.Databases...) {
			if s != tp.Name && !strings.HasPrefix(s, tp.Name+"-") {
				t.Errorf("%s: service %s is not named %s-...", tp.Name, s, tp.Name)
			}
		}
	}
}

func TestRender(t *testing.T) {
	tp, err := Get("directus")
	if err != nil {
		t.Fatal(err)
	}
	r, err := tp.Render(map[string]string{"domain": "cms.example.com", "admin_email": "me@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	f, err := manifest.Load([]byte(r.Content))
	if err != nil {
		t.Fatal(err)
	}
	if d := f.Services["directus"]; d.Domains[0] != "cms.example.com:8055" || d.Env["ADMIN_EMAIL"] != "me@example.com" ||
		d.Env["DB_HOST"] != "${{directus-db.DOKFORGE_PRIVATE_HOST}}" {
		t.Errorf("rendered %+v", d)
	}
	sec := r.Secrets["directus"]
	if !regexp.MustCompile(`^[A-Za-z0-9]{48}$`).MatchString(sec["SECRET"]) || len(sec["ADMIN_PASSWORD"]) != 24 {
		t.Errorf("secrets %v", sec)
	}
	if strings.Contains(r.Content, sec["SECRET"]) {
		t.Error("a generated secret is in the file")
	}
	if len(r.Shown) != 1 || r.Shown[0] != (Credential{"directus", "ADMIN_PASSWORD", sec["ADMIN_PASSWORD"]}) {
		t.Errorf("shown %+v", r.Shown)
	}
	if !strings.Contains(r.Notes, "sign in as me@example.com") {
		t.Errorf("notes %q", r.Notes)
	}
	again, _ := tp.Render(map[string]string{"domain": "cms.example.com", "admin_email": "me@example.com"})
	if again.Secrets["directus"]["SECRET"] == sec["SECRET"] {
		t.Error("two deploys got the same secret")
	}

	for _, c := range []struct {
		inputs map[string]string
		want   string
	}{
		{map[string]string{"admin_email": "me@example.com"}, "give domain"},
		{map[string]string{"domain": "CMS.example.com", "admin_email": "me@example.com"}, "lowercase"},
		{map[string]string{"domain": "cms.example.com", "admin_email": "nobody"}, "not an email"},
		{map[string]string{"domain": "cms.example.com", "admin_email": "a\"b@example.com"}, "not an email"},
		{map[string]string{"domain": "cms.example.com", "admin_email": "me@example.com", "port": "1"}, "no input port"},
	} {
		if _, err := tp.Render(c.inputs); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.inputs, err, c.want)
		}
	}
	if _, err := Get("nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get(nope) = %v", err)
	}
}

func TestGenerate(t *testing.T) {
	for spec, re := range map[string]string{
		"hex:16":    `^[0-9a-f]{32}$`,
		"base64:48": `^[A-Za-z0-9+/]{64}$`,
		"alnum:30":  `^[A-Za-z0-9]{30}$`,
		"uuid":      `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`,
	} {
		v, err := generate(spec)
		if err != nil || !regexp.MustCompile(re).MatchString(v) {
			t.Errorf("generate(%s) = %q, %v", spec, v, err)
		}
	}
	if _, err := generate("words:4"); err == nil {
		t.Error("generate(words:4) worked")
	}
}

// A token is signed with the key another service gets.
func TestSignedToken(t *testing.T) {
	tpl := Template{Generate: map[string]map[string]string{"db": {"KEY": "alnum:32"}, "api": {"ANON": `jwt:db.KEY {"role":"anon"}`}}}
	now := time.Unix(1_800_000_000, 0)
	got, err := tpl.generateAll(now, nil)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(got["api"]["ANON"], ".")
	if len(parts) != 3 {
		t.Fatalf("token %q", got["api"]["ANON"])
	}
	mac := hmac.New(sha256.New, []byte(got["db"]["KEY"]))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) != parts[2] {
		t.Error("not signed with db.KEY")
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || string(body) != `{"exp":2115360000,"iat":1799999940,"role":"anon"}` {
		t.Errorf("claims %s %v", body, err)
	}
	// The usual example, so that others can read it too.
	if v, err := signedToken(`{"sub":"1"}`, "secret", time.Unix(60, 0)); err != nil || !strings.HasPrefix(v, "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.") {
		t.Errorf("%s %v", v, err)
	}
}

// A broken template is refused with what is wrong.
func TestBadTemplates(t *testing.T) {
	meta := "title = \"A\"\ndescription = \"B\"\ncategory = \"C\"\nwebsite = \"https://a.example\"\n[check]\npath = \"/\"\n"
	file := "[services.app]\nimage = \"nginx:1.27\"\ndomains = [\"{{domain}}\"]\n"
	for _, c := range []struct{ name, meta, file, want string }{
		{"ok", meta, file, ""},
		{"latest", meta, strings.Replace(file, "nginx:1.27", "nginx:latest", 1), "must name a version"},
		{"untagged", meta, strings.Replace(file, "nginx:1.27", "nginx", 1), "must name a version"},
		{"unknown input", meta, file + "env = { X = \"{{nope}}\" }\n", "{{nope}} is not one of its inputs"},
		{"unknown key", "colour = \"red\"\n" + meta, file, "unknown key colour"},
		{"secret not made", meta, file + "secrets = [\"KEY\"]\n", "needs secret KEY"},
		{"made, not named", meta + "[generate.app]\nKEY = \"hex:8\"\n", file, "not in the service's secrets"},
		{"bad generator", meta + "[generate.app]\nKEY = \"words:4\"\n", file + "secrets = [\"KEY\"]\n", "is not hex:N"},
		{"signed with nothing", meta + "[generate.app]\nKEY = \"jwt:app.OTHER {}\"\n", file + "secrets = [\"KEY\"]\n", "which is no key the template makes"},
		{"signed with itself", meta + "[generate.app]\nKEY = \"jwt:app.KEY {}\"\n", file + "secrets = [\"KEY\"]\n", "which is no key the template makes"},
		{"bad claims", meta + "[generate.app]\nA = \"hex:8\"\nKEY = \"jwt:app.A {x}\"\n", file + "secrets = [\"A\", \"KEY\"]\n", "are not JSON"},
		{"own end", meta + "[generate.app]\nA = \"hex:8\"\nKEY = 'jwt:app.A {\"exp\":1}'\n", file + "secrets = [\"A\", \"KEY\"]\n", "is set when it is made"},
		{"no check", strings.Replace(meta, "[check]\npath = \"/\"\n", "", 1), file, "needs [check]"},
		{"warning", meta, file + "ports = [\"bad\"]\n", "dokforge.toml"},
		{"project", meta, "project = \"x\"\n" + file, "names project"},
		{"show", "show = [\"app.KEY\"]\n" + meta, file, "show \"app.KEY\" is not"},
		{"volume", meta, file + "volumes = [\"data:/data\"]\n", "volume data must be named app-..."},
		{"own volume", meta, file + "volumes = [\"app-data:/data\"]\n", ""},
	} {
		fsys := fstest.MapFS{"app/template.toml": {Data: []byte(c.meta)}, "app/dokforge.toml": {Data: []byte(c.file)}}
		_, err := Load(fsys)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

// Renovate keeps every template's images up to date: its pattern must find
// each of them, or one would silently go stale.
func TestRenovateFindsEveryImage(t *testing.T) {
	b, err := os.ReadFile("../renovate.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		CustomManagers []struct {
			ManagerFilePatterns []string `json:"managerFilePatterns"`
			MatchStrings        []string `json:"matchStrings"`
		} `json:"customManagers"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil || len(cfg.CustomManagers) < 2 {
		t.Fatalf("renovate.json: %d managers, %v", len(cfg.CustomManagers), err)
	}
	re := regexp.MustCompile(cfg.CustomManagers[0].MatchStrings[0])
	all, _ := All()
	for _, tp := range all {
		var found []string
		for _, m := range re.FindAllStringSubmatch(tp.File, -1) {
			img := m[re.SubexpIndex("depName")] + ":" + m[re.SubexpIndex("currentValue")]
			if d := m[re.SubexpIndex("currentDigest")]; d != "" {
				img += "@" + d
			}
			found = append(found, img)
		}
		slices.Sort(found)
		want := slices.Sorted(slices.Values(tp.Images))
		if !slices.Equal(found, want) {
			t.Errorf("%s: Renovate finds %v, the template runs %v", tp.Name, found, want)
		}
	}

	// And what the agent runs on every server, pinned in Go: any constant
	// that names an image and its version.
	pinned := regexp.MustCompile(`(?m)^\s*(?:const )?\w*(?:Image|Base)\s*= "([\w./-]+:[\w.-]+)"`)
	watches := func(path, src, image string) bool {
		for _, m := range cfg.CustomManagers[1:] {
			re := regexp.MustCompile(m.MatchStrings[0])
			name := re.SubexpIndex("depName")
			if name >= 0 && slices.ContainsFunc(m.ManagerFilePatterns, func(p string) bool {
				return regexp.MustCompile(strings.Trim(p, "/")).MatchString(path)
			}) && slices.ContainsFunc(re.FindAllStringSubmatch(src, -1), func(w []string) bool {
				return w[name]+":"+w[re.SubexpIndex("currentValue")] == image
			}) {
				return true
			}
		}
		return false
	}
	found := 0
	err = fs.WalkDir(os.DirFS(".."), "internal", func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile("../" + path)
		if err != nil {
			return err
		}
		for _, m := range pinned.FindAllStringSubmatch(string(src), -1) {
			found++
			if !watches(path, string(src), m[1]) {
				t.Errorf("%s runs %s, which Renovate does not watch", path, m[1])
			}
		}
		return nil
	})
	if err != nil || found < 6 {
		t.Errorf("found %d pinned images in the Go sources: %v", found, err)
	}
}

// What the marketplace draws: each part, what it keeps and what it uses.
func TestParts(t *testing.T) {
	tp, err := Get("directus")
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Part{}
	for _, p := range tp.Parts {
		byName[p.Name] = p
	}
	app, db := byName["directus"], byName["directus-db"]
	if app.Port != 8055 || app.Image == "" || len(app.Volumes) == 0 || !slices.Contains(app.Uses, "directus-db") {
		t.Errorf("app: %+v", app)
	}
	if db.Engine != "postgres" || db.Image != "" || len(db.Uses) != 0 {
		t.Errorf("database: %+v", db)
	}
	for text, want := range map[string]bool{"db:5432": true, "@db/x": true, "${{db.X}}": true, "my-db": false, "db-2": false, "db_x": false, "odb": false, "": false} {
		if refersTo(text, "db") != want {
			t.Errorf("refersTo(%q) = %v", text, !want)
		}
	}
}

// A logo travels beside a template's files, and one that is not a picture is
// left out without losing the template.
func TestLogos(t *testing.T) {
	all, err := All()
	if err != nil {
		t.Fatal(err)
	}
	for _, tp := range all {
		if tp.LogoID == "" || len(tp.Logo.Data) == 0 {
			t.Errorf("%s has no logo", tp.Name)
		}
	}
	raw, err := BuildIndex(files, "x", "")
	if err != nil {
		t.Fatal(err)
	}
	var ix Index
	if err := json.Unmarshal(raw, &ix); err != nil {
		t.Fatal(err)
	}
	ix.Templates[1].Logo = "data:text/html;base64,PGh0bWw+"
	ix.Templates[2].Logo = "data:image/png;base64,PGh0bWw+"
	raw, err = json.Marshal(ix)
	if err != nil {
		t.Fatal(err)
	}
	res, err := LoadCatalogue("x", raw)
	if err != nil || len(res.Templates) != len(all) {
		t.Fatalf("%d templates, %v %v", len(res.Templates), res.Skipped, err)
	}
	for i, tp := range res.Templates {
		if want := i != 1 && i != 2; (tp.LogoID != "") != want || want && tp.LogoID != all[i].LogoID {
			t.Errorf("%s: logo %q", tp.Name, tp.LogoID)
		}
	}
}

func TestWaits(t *testing.T) {
	plan := func(name, value string) compose.Plan {
		return compose.Plan{Name: name, Spec: workload.Spec{Env: map[string]string{"V": value}}}
	}
	if err := waits([]compose.Plan{plan("app", "${{db.HOST}} ${{app.KEY}}"), plan("db", "x"), plan("worker", "${{app.KEY}} ${{db.HOST}}")}); err != nil {
		t.Error(err)
	}
	if err := waits([]compose.Plan{plan("app", "${{db.HOST}}"), plan("db", "${{worker.X}}"), plan("worker", "${{ app.KEY }}")}); !errors.Is(err, ErrWaits) {
		t.Errorf("a loop: %v", err)
	}
}
