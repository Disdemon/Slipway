// Command import-dokploy converts Dokploy's app templates
// (https://github.com/Dokploy/templates, MIT) into DokForge community
// templates in catalogue/templates, with their logos. An app DokForge already
// has a template of keeps it, and gets only the logo. The rest are listed in
// a report with the reason. See docs/adr/0072-marketplace.md.
//
//	go run ./catalogue/cmd/import-dokploy -from ../templates/blueprints
package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Disdemon/DokForge/catalogue/internal/convert"
	"github.com/Disdemon/DokForge/templates"
)

// Source is the credit every converted template carries.
const Source = "Converted from Dokploy's templates (MIT), github.com/Dokploy/templates"

func main() {
	from := flag.String("from", "", "the blueprints folder of Dokploy's templates")
	out := flag.String("out", "catalogue/templates", "where to write the templates")
	verifiedDir := flag.String("verified", "templates", "the verified templates, which get logos")
	report := flag.String("report", "catalogue/import-report-dokploy.md", "where to write what was left out and why")
	digests := flag.String("digests", "catalogue/digests.json", "the versions that images without one were pinned to; those not in it are looked up")
	versions := flag.String("versions", "catalogue/versions.json", "the images that update-images replaced by newer ones since")
	flag.Parse()
	if *from == "" {
		fmt.Fprintln(os.Stderr, "usage: import-dokploy -from templates/blueprints [-out catalogue/templates]")
		os.Exit(2)
	}
	if err := run(*from, *out, *verifiedDir, *report, *digests, *versions); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(from, out, verifiedDir, report, digestFile, versionFile string) error {
	folders, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	newer, err := convert.ReadVersions(versionFile)
	if err != nil {
		return err
	}
	pins, err := convert.ReadPins(digestFile)
	if err != nil {
		return err
	}

	// What DokForge has already, but for what this wrote before.
	have := map[string]string{} // same() of its name -> its folder
	for _, dir := range []string{verifiedDir, out} {
		metas, _ := filepath.Glob(filepath.Join(dir, "*", "template.toml"))
		for _, p := range metas {
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if bytes.Contains(raw, []byte(Source)) {
				if err := os.RemoveAll(filepath.Dir(p)); err != nil {
					return err
				}
				continue
			}
			have[same(filepath.Base(filepath.Dir(p)))] = filepath.Dir(p)
		}
	}

	type app struct {
		name, dir string
		src       blueprint
		err       error
	}
	var apps []*app
	for _, f := range folders {
		if f.IsDir() {
			a := &app{name: f.Name(), dir: filepath.Join(from, f.Name())}
			a.src, a.err = read(a.dir)
			apps = append(apps, a)
		}
	}
	// Look the images up first: many at once, and each only once.
	var images []string
	for _, a := range apps {
		if a.err == nil && have[same(a.name)] == "" {
			images = append(images, a.src.images()...)
		}
	}
	pins.Look(images)

	written, logos := 0, map[string][]byte{} // by same(name)
	kinds := map[string]string{}
	var skipped []string
	for _, a := range apps {
		if a.err != nil {
			skipped = append(skipped, fmt.Sprintf("- %s: %v", a.name, a.err))
			continue
		}
		if ext, logo := convert.ReadLogo(filepath.Join(a.dir, a.src.Meta.Logo)); logo != nil && a.name != "9router" { // its logo is a screenshot
			logos[same(a.name)], kinds[same(a.name)] = logo, ext
		}
		if have[same(a.name)] != "" {
			skipped = append(skipped, fmt.Sprintf("- %s: DokForge has a template of it", a.name))
			continue
		}
		if now := renamed[a.name]; now != "" {
			skipped = append(skipped, fmt.Sprintf("- %s: it is called %s now", a.name, now))
			continue
		}
		if why := unfit[a.name]; why != "" {
			skipped = append(skipped, fmt.Sprintf("- %s: %s", a.name, why))
			continue
		}
		got, err := a.src.convert(cmp.Or(known[a.name], a.name), pins.Pin)
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("- %s: %v", a.name, err))
			continue
		}
		dir := filepath.Join(out, got.Name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		got.Files["dokforge.toml"] = newer.Lay(got.Name, got.Files["dokforge.toml"])
		for f, content := range got.Files {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(content), 0o644); err != nil {
				return err
			}
		}
		have[same(a.name)] = dir // by the name its logo is under
		written++
	}
	withLogo := 0
	for key, dir := range have {
		k := key
		if logos[k] == nil {
			// wordpress-with-mysql is WordPress.
			k = same(variantRe.ReplaceAllString(filepath.Base(dir), ""))
		}
		if logos[k] == nil {
			continue
		}
		for _, old := range templates.LogoFiles {
			_ = os.Remove(filepath.Join(dir, old))
		}
		if err := os.WriteFile(filepath.Join(dir, "logo"+kinds[k]), logos[k], 0o644); err != nil {
			return err
		}
		withLogo++
	}

	var r bytes.Buffer
	fmt.Fprintf(&r, "# Dokploy import report\n\nWritten by `go run ./catalogue/cmd/import-dokploy`. %d templates converted, %d left out:\n\n",
		written, len(skipped))
	r.WriteString(strings.Join(skipped, "\n") + "\n")
	if err := os.WriteFile(report, r.Bytes(), 0o644); err != nil {
		return err
	}
	if err := pins.Write(digestFile); err != nil {
		return err
	}
	fmt.Printf("%d converted, %d left out (see %s); %d templates have a logo\n", written, len(skipped), report, withLogo)
	return nil
}

// renamed are apps the source has under their old name as well.
var renamed = map[string]string{"hoarder": "karakeep", "stirling": "stirling-pdf"}

// unfit are those that convert, but are no app to pick from a list.
var unfit = map[string]string{
	"3dokploy":         "it is for another tool's servers",
	"java":             "it runs nothing until it has a program of your own",
	"reef-dev-cluster": "it is a test network for people who work on that project",
	"reef-keygen":      "it makes keys once, and is no app",
}

// known is what an app is called, where its folder says it another way.
var known = map[string]string{"affinepro": "affine"}

var variantRe = regexp.MustCompile(`-(with|without)-.*$`)

// same is a name without what two catalogues spell differently.
func same(name string) string {
	name = strings.NewReplacer("-with-", "-", "postgresql", "postgres").Replace(strings.ToLower(name))
	return strings.NewReplacer("-", "", "_", "", ".", "").Replace(name)
}

// read reads a blueprint's three files.
func read(dir string) (blueprint, error) {
	var b blueprint
	raw, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return b, errors.New("has no meta.json")
	}
	if err := json.Unmarshal(raw, &b.Meta); err != nil {
		return b, fmt.Errorf("meta.json: %w", err)
	}
	conf, err := os.ReadFile(filepath.Join(dir, "template.toml"))
	if err != nil {
		return b, errors.New("has no template.toml")
	}
	compose, err := os.ReadFile(filepath.Join(dir, "docker-compose.yml"))
	if err != nil {
		return b, errors.New("has no docker-compose.yml")
	}
	return b, b.load(conf, compose)
}
