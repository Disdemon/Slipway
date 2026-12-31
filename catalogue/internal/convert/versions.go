package convert

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Versions are the images that moved on since they were imported: by app,
// what the import gives and what its template has now. An import lays them over
// what it wrote, so that it does not take an app back. Command update-images
// writes them. See docs/adr/0123-templates-between-releases.md.
type Versions map[string]map[string]string

// ReadVersions reads them, if there are any.
func ReadVersions(file string) (Versions, error) {
	v := Versions{}
	raw, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return v, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &v)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return v, nil
}

// Write keeps them for the next time.
func (v Versions) Write(file string) error {
	raw, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(raw, '\n'), 0o644)
}

// Lay puts the images an app has now into the stack an import wrote.
func (v Versions) Lay(app, stack string) string {
	for was, now := range v[app] {
		stack = ReplaceImage(stack, was, now)
	}
	return stack
}

// Move notes that an app's image was replaced.
func (v Versions) Move(app, was, now string) {
	if v[app] == nil {
		v[app] = map[string]string{}
	}
	for from, to := range v[app] {
		if to == was {
			v[app][from] = now
			return
		}
	}
	v[app][was] = now
}

// ReplaceImage has a stack run another image wherever it runs this one.
func ReplaceImage(stack, was, now string) string {
	return strings.ReplaceAll(stack, `image = "`+was+`"`, `image = "`+now+`"`)
}

var stackImageRe = regexp.MustCompile(`(?m)^\s*image = "([^"{}]+)"`)

// Images are the images a stack runs, each once.
func Images(stack string) []string {
	var out []string
	for _, m := range stackImageRe.FindAllStringSubmatch(stack, -1) {
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

// SplitTag takes an image apart: acme/web, 1.2 and sha256:....
func SplitTag(image string) (repo, tag, digest string) {
	image, digest, _ = strings.Cut(image, "@")
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		return image[:i], image[i+1:], digest
	}
	return image, "", digest
}

// A tag that names a version: v, 1.2.3 and -alpine. The build number that
// linuxserver.io adds, as in -ls40, counts as a part of the version.
var versionTagRe = regexp.MustCompile(`^(\D*)(\d+(?:\.\d+)+)(.*?)(?:-ls(\d+))?$`)

type versionTag struct {
	before, after string
	built         bool
	parts         []int
}

func readTag(tag string) (versionTag, bool) {
	m := versionTagRe.FindStringSubmatch(tag)
	if m == nil {
		return versionTag{}, false
	}
	t := versionTag{before: m[1], after: m[3], built: m[4] != ""}
	numbers := strings.Split(m[2], ".")
	if t.built {
		numbers = append(numbers, m[4])
	}
	for _, s := range numbers {
		n, err := strconv.Atoi(s)
		if err != nil || len(s) > 9 {
			return versionTag{}, false
		}
		t.parts = append(t.parts, n)
	}
	return t, true
}

// databases keep their data in a form a newer one may not read.
var databases = []string{"postgres", "postgresql", "postgis", "pgvector", "timescaledb", "timescaledb-ha", "mysql", "mysql-server", "mariadb", "mongo", "mongodb",
	"percona", "couchdb", "neo4j", "influxdb", "cassandra", "scylla", "elasticsearch", "elasticsearch-wolfi", "opensearch", "clickhouse-server", "arangodb", "rethinkdb", "meilisearch"}

// IsDatabase reports whether an image is a database's.
func IsDatabase(image string) bool {
	repo, _, _ := SplitTag(image)
	return slices.Contains(databases, repo[strings.LastIndex(repo, "/")+1:])
}

// NewestTag picks the newest of tags that is the same kind of version as tag:
// the same words around it, as many numbers, and the same first number unless
// that is a year. patch allows only the last number to change. It returns tag
// itself when there is nothing newer.
func NewestTag(tag string, tags []string, patch bool) string {
	now, ok := readTag(tag)
	if !ok {
		return tag
	}
	best, bestTag := now, tag
	for _, s := range tags {
		t, ok := readTag(s)
		if !ok || t.before != now.before || t.after != now.after || t.built != now.built || len(t.parts) != len(now.parts) {
			continue
		}
		numbers := len(t.parts)
		if t.built {
			numbers--
		}
		same := 1
		if patch {
			same = numbers - 1
		} else if year := now.parts[0]; year >= 2000 && year < 2100 && t.parts[0] < 2100 {
			same = 0
		}
		// 1.20260101 beside 1.4 is a date, not the version after it.
		if !slices.Equal(t.parts[:same], now.parts[:same]) || !patch && same == 1 && t.parts[1] >= 1000 && now.parts[1] < 1000 {
			continue
		}
		if slices.Compare(t.parts, best.parts) > 0 {
			best, bestTag = t, s
		}
	}
	return bestTag
}

// Change is an image replaced by a newer one.
type Change struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Newer works out which images of an app have a newer one. tags gives the tags
// of an image, and digest what a tag stands for now. Images that have the same
// version, as the parts of one app do, move together or not at all. The notes
// say what could not be looked up. A database without a version stays.
func Newer(images []string, tags func(image string) ([]string, error), digest func(image string) (string, error)) (changes []Change, notes []string) {
	groups := map[string][]string{}
	var order []string
	for _, image := range images {
		repo, tag, _ := SplitTag(image)
		key := tag
		if _, ok := readTag(tag); !ok || IsDatabase(image) {
			key = repo + ":" + tag // on its own
		}
		if groups[key] == nil {
			order = append(order, key)
		}
		groups[key] = append(groups[key], image)
	}
next:
	for _, key := range order {
		group := groups[key]
		_, tag, _ := SplitTag(group[0])
		if IsDatabase(group[0]) && !strings.ContainsAny(tag, "0123456789") {
			continue // the newest may be one that cannot read its data
		}
		now := tag
		if _, ok := readTag(tag); ok {
			var all []string
			for i, image := range group {
				have, err := tags(image)
				if err != nil {
					notes = append(notes, fmt.Sprintf("%s: %v", image, err))
					continue next
				}
				if i == 0 {
					all = slices.Clone(have)
				} else {
					all = slices.DeleteFunc(all, func(t string) bool { return !slices.Contains(have, t) })
				}
			}
			now = NewestTag(tag, all, IsDatabase(group[0]))
		}
		var moved []Change
		for _, image := range group {
			repo, _, pinned := SplitTag(image)
			to := repo
			if now != "" {
				to += ":" + now
			}
			if pinned != "" {
				d, err := digest(to)
				if err != nil {
					notes = append(notes, fmt.Sprintf("%s: %v", image, err))
					continue next
				}
				to += "@" + d
			}
			if to != image {
				moved = append(moved, Change{From: image, To: to})
			}
		}
		changes = append(changes, moved...)
	}
	return changes, notes
}
