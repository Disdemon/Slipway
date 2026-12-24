package apidoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/types"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// File is where the reference is, from the repository's root.
const File = "internal/api/openapi.json"

const about = "Everything the dashboard and slip do goes through this API. Send a token with each request, as Authorization: Bearer. Make one in Settings or with slip tokens create. " +
	"A token can do what the member it belongs to can, or less if it was made so. " +
	"Bodies and answers are JSON. A field that a body does not know is an error, and the message says so when one is needed and missing. " +
	"When something is wrong, the answer has a status of 400 or more and an error that says what."

var partRe = regexp.MustCompile(`([a-z-]+|\{[a-z]+\})/\{([a-z]+)\}`)

// Build writes openapi.json for the repository at root.
func Build(root string) ([]byte, error) {
	src, err := load(root)
	if err != nil {
		return nil, err
	}
	found, err := src.routes()
	if err != nil {
		return nil, err
	}
	routes := map[string]route{}
	for _, r := range found {
		routes[r.Pattern] = r
	}
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	for p := range left {
		if _, ok := routes[p]; !ok {
			fail("%s is left out in routes.go, and is no route", p)
		}
	}

	all := &schemas{source: src, named: map[string]schema{}, names: map[string]string{}}
	paths, tags := map[string]map[string]any{}, []any{}
	ids, done := map[string]string{}, map[string]bool{}
	asked := map[string]bool{} // schemas that a body has
	for _, g := range groups {
		tag := map[string]any{"name": g.Title, "description": g.About, "x-slug": g.Slug}
		var order []string
		tags = append(tags, tag)
		for _, d := range g.Routes {
			method, path, _ := strings.Cut(d.Pattern, " ")
			pattern := method + " /api/v1" + path
			r, ok := routes[pattern]
			if !ok {
				pattern = d.Pattern
				if r, ok = routes[pattern]; !ok {
					// The deploy link's answers every method, to say so.
					r, ok = routes[path]
					pattern = path
				}
			}
			switch {
			case !ok:
				fail("%s is in routes.go, and is no route", d.Pattern)
				continue
			case done[pattern]:
				fail("%s is in routes.go twice", d.Pattern)
			case d.Summary == "" || strings.HasSuffix(d.Summary, "."):
				fail("%s: its summary is a line without a full stop", d.Pattern)
			}
			done[pattern] = true
			_, full, spaced := strings.Cut(pattern, " ")
			if !spaced {
				full = pattern
			}
			op, err := all.operation(r, d, full)
			if err != nil {
				fail("%s: %w", d.Pattern, err)
				continue
			}
			id := operationID(d.Summary)
			if other := ids[id]; other != "" {
				fail("%s and %s have the same summary", d.Pattern, other)
			}
			ids[id] = d.Pattern
			order = append(order, id)
			op["operationId"], op["tags"] = id, []string{g.Title}
			if paths[full] == nil {
				paths[full] = map[string]any{}
			}
			paths[full][strings.ToLower(method)] = op
			if b, ok := op["requestBody"]; ok {
				all.reach(b, asked)
			}
		}
		tag["x-order"] = order
	}
	for _, r := range found {
		if !done[r.Pattern] && left[r.Pattern] == "" {
			fail("%s is not in internal/api/apidoc/routes.go: say there what it is for", r.Pattern)
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	// Go does not say which fields of a body are needed, so neither does this.
	for name := range asked {
		delete(all.named[name], "required")
	}
	all.named["Error"] = schema{"type": "object", "required": []string{"error"}, "properties": map[string]any{
		"error": schema{"type": "string", "description": "What is wrong, for people."}}}

	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	err = enc.Encode(map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{"title": "Slipway API", "version": "v1", "description": about,
			"license": map[string]any{"name": "Apache-2.0", "identifier": "Apache-2.0"}},
		"servers":  []any{map[string]any{"url": "{dashboard}", "variables": map[string]any{"dashboard": map[string]any{"default": "https://slip.example.com", "description": "Your dashboard's address."}}}},
		"tags":     tags,
		"security": []any{map[string]any{"token": []any{}}},
		"paths":    paths,
		"components": map[string]any{"schemas": all.named, "securitySchemes": map[string]any{
			"token": map[string]any{"type": "http", "scheme": "bearer", "description": "An API token."}}},
	})
	return out.Bytes(), err
}

// numbers are the values in an address that are numbers.
var numbers = []string{"limit", "lines", "search_lines", "rows", "cols", "alert", "diagnosis"}

// operationID is a summary as a name: Show a job's runs is showJobRuns.
func operationID(summary string) string {
	var out strings.Builder
	for w := range strings.FieldsFuncSeq(summary, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '\''
	}) {
		w = strings.ReplaceAll(strings.TrimSuffix(strings.ToLower(w), "'s"), "'", "")
		if w == "a" || w == "an" || w == "the" {
			continue
		}
		if out.Len() > 0 {
			w = strings.ToUpper(w[:1]) + w[1:]
		}
		out.WriteString(w)
	}
	return out.String()
}

// people are the names of the roles as the dashboard has them.
var people = map[string]string{"signed in": "Viewer", "view": "Viewer", "deploy": "Developer", "admin": "Admin"}

func (s *schemas) operation(r route, d described, path string) (map[string]any, error) {
	op := map[string]any{"summary": d.Summary}
	if d.More != "" {
		op["description"] = d.More
	}
	if r.Role == "" {
		op["security"] = []any{}
	} else {
		op["x-role"] = people[r.Role]
	}

	var params []any
	// The second of two {values} in a row is after the first.
	for rest := path; ; {
		m := partRe.FindStringSubmatchIndex(rest)
		if m == nil {
			break
		}
		key := strings.Trim(rest[m[2]:m[3]], "{}") + "/" + rest[m[4]:m[5]]
		text := parts[key]
		if text == "" {
			text = "Its ID, as in the list."
			if rest[m[4]:m[5]] != "id" {
				return nil, fmt.Errorf("say what %s is, in parts", key)
			}
		}
		typ := "string"
		if strings.HasSuffix(key, "/number") {
			typ = "integer"
		}
		params = append(params, map[string]any{"name": rest[m[4]:m[5]], "in": "path", "required": true, "description": text, "schema": schema{"type": typ}})
		rest = rest[m[4]-1:]
	}
	needed := must[r.Pattern]
	query := slices.Clone(r.Query)
	slices.SortStableFunc(query, func(a, b string) int {
		rank := func(n string) int {
			switch {
			case slices.Contains(needed, n):
				return 0
			case n == "environment":
				return 1
			}
			return 2
		}
		return rank(a) - rank(b)
	})
	for _, q := range query {
		text := queries[q+" "+d.Pattern]
		if text == "" {
			text = queries[q]
		}
		if text == "" {
			return nil, fmt.Errorf("say what ?%s= is, in queries", q)
		}
		p := map[string]any{"name": q, "in": "query", "description": text, "schema": schema{"type": "string"}}
		if slices.Contains(numbers, q) || q+" "+d.Pattern == "before GET /audit" || q+" "+d.Pattern == "before GET /audit/export" {
			p["schema"] = schema{"type": "integer"}
		}
		if slices.Contains(r.Many, q) {
			p["schema"] = schema{"type": "array", "items": schema{"type": "string"}}
		}
		if slices.Contains(needed, q) {
			p["required"] = true
		}
		params = append(params, p)
	}
	if len(params) > 0 {
		op["parameters"] = params
	}

	switch {
	case r.Body != nil:
		in, err := s.of(r.Body)
		if err != nil {
			return nil, err
		}
		media := map[string]any{"schema": in}
		if d.Example != "" {
			var v any
			if err := json.Unmarshal([]byte(d.Example), &v); err != nil {
				return nil, fmt.Errorf("its example: %w", err)
			}
			if err := s.fits(v, in); err != nil {
				return nil, fmt.Errorf("its example: %w", err)
			}
			media["example"] = json.RawMessage(d.Example)
		} else if v, ok := s.sample(in, 0).(map[string]any); ok && len(v) > 0 {
			media["example"] = v
		}
		delete(in, "required")
		op["requestBody"] = map[string]any{"required": !r.Optional, "content": map[string]any{"application/json": media}}
	case r.Upload:
		op["requestBody"] = map[string]any{"required": true, "content": map[string]any{"application/octet-stream": map[string]any{}}}
	case d.Example != "":
		return nil, errors.New("it has an example, and takes no body")
	}

	content := map[string]any{}
	switch {
	case r.Shape != nil:
		props := map[string]any{}
		for _, k := range slices.Sorted(maps.Keys(r.Shape)) {
			in, err := s.of(r.Shape[k])
			if err != nil {
				return nil, err
			}
			props[k] = in
		}
		content["application/json"] = map[string]any{"schema": schema{"type": "object", "required": slices.Sorted(maps.Keys(props)), "properties": props}}
	case r.Answer != nil:
		t := r.Answer
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem()
		}
		in, err := s.of(t)
		if err != nil {
			return nil, err
		}
		content["application/json"] = map[string]any{"schema": in}
	}
	if kind, _, _ := strings.Cut(r.Media, ";"); kind != "" && (kind != "text/html" || len(content) == 0) {
		content[kind] = map[string]any{}
	}
	status := r.Status
	if strings.HasSuffix(path, "/shell") {
		status = 101
	}
	if status == 0 {
		status = 200
	}
	good := map[string]any{"description": map[int]string{101: "The connection is a WebSocket from here on.", 200: "It worked.", 201: "It was made.", 202: "It has started.", 204: "It worked. The answer is empty."}[status]}
	if len(content) > 0 {
		good["content"] = content
	}
	op["responses"] = map[string]any{strconv.Itoa(status): good,
		"default": map[string]any{"description": "What is wrong.", "content": map[string]any{"application/json": map[string]any{"schema": schema{"$ref": "#/components/schemas/Error"}}}}}
	return op, nil
}

// sample is a value to fill in, with the fields that are always there: in a
// body, those are the ones that matter.
func (s *schemas) sample(in schema, depth int) any {
	in = s.deref(in)
	kind, _ := in["type"].(string)
	if list, ok := in["type"].([]string); ok {
		kind = list[0]
	}
	switch kind {
	case "string":
		if vals, ok := in["enum"].([]string); ok {
			return vals[0]
		}
		if in["format"] == "date-time" {
			return "2026-12-11T10:00:00Z"
		}
		return "..."
	case "integer", "number":
		return 0
	case "boolean":
		// Not true: nobody should force something because an example does.
		return false
	case "array":
		if items, ok := in["items"].(schema); ok && depth < 3 {
			return []any{s.sample(items, depth+1)}
		}
		return []any{}
	case "object":
		out := map[string]any{}
		props, _ := in["properties"].(map[string]any)
		needed, _ := in["required"].([]string)
		for _, k := range needed {
			if depth < 3 {
				out[k] = s.sample(props[k].(schema), depth+1)
			}
		}
		return out
	}
	return nil
}

// deref follows a reference.
func (s *schemas) deref(in schema) schema {
	if list, ok := in["anyOf"].([]any); ok {
		in = list[0].(schema)
	}
	if ref, ok := in["$ref"].(string); ok {
		return s.named[strings.TrimPrefix(ref, "#/components/schemas/")]
	}
	return in
}

// fits checks that a schema has the fields of an example.
func (s *schemas) fits(v any, in schema) error {
	in = s.deref(in)
	switch v := v.(type) {
	case map[string]any:
		props, _ := in["properties"].(map[string]any)
		for k, x := range v {
			if props == nil {
				if err := s.fits(x, in["additionalProperties"].(schema)); err != nil {
					return err
				}
				continue
			}
			p, ok := props[k].(schema)
			if !ok {
				return fmt.Errorf("there is no field %s", k)
			}
			if err := s.fits(x, p); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		}
	case []any:
		items, ok := in["items"].(schema)
		if !ok {
			return errors.New("it is no list")
		}
		for _, x := range v {
			if err := s.fits(x, items); err != nil {
				return err
			}
		}
	}
	return nil
}

// reach adds the named schemas that v refers to.
func (s *schemas) reach(v any, to map[string]bool) {
	switch v := v.(type) {
	case map[string]any:
		if ref, ok := v["$ref"].(string); ok {
			name := strings.TrimPrefix(ref, "#/components/schemas/")
			if !to[name] {
				to[name] = true
				s.reach(s.named[name], to)
			}
		}
		for _, x := range v {
			s.reach(x, to)
		}
	case []any:
		for _, x := range v {
			s.reach(x, to)
		}
	}
}
