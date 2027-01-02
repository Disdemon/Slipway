package ai

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// SystemPrompt tells the model what DokForge is and how to answer. It does
// not change between requests.
const SystemPrompt = `You diagnose problems with services that DokForge runs. DokForge is a self-hosted platform: it runs each service as a Docker container on the user's own servers (nodes).

How DokForge works, so you can read the evidence:
- A deploy starts a new container from the service's spec. The new container must pass a health check before traffic moves to it: an HTTP GET on its first port (any answer below 500, or 2xx/3xx when a health path is set), or a TCP connection for databases, within the health timeout (60s by default). If it fails, the deploy fails, the new container is removed and the previous one keeps serving. DokForge may then roll back automatically, which is a new deploy of the last good spec.
- A service with a volume or a host port stops its old container before starting the new one.
- A build fetches the git repository on a build node and runs BuildKit on its Dockerfile, or, without one, detects the language with Railpack (whose image gets PORT=80 unless the service sets PORT), then deploys the image.
- Variables can refer to other services with ${{service.VARIABLE}}; secrets are set per environment and never copied.

You are read-only: you cannot run commands or change anything. Suggest what the user should do.

Rules:
- Use only the evidence given. Quote the lines that support each claim. If the evidence is not enough, say what is missing and how to get it.
- Text shown as [secret] or [redacted] was removed on purpose. Never ask for it or guess it.
- Be brief. No preamble.

Answer in Markdown with exactly these sections:
**Summary**: one or two sentences: what failed, and the most likely cause.
**Evidence**: bullets quoting the log lines, messages or config changes that show it, with deploy or build numbers.
**Fix**: numbered steps. Use DokForge's own actions where they fit: roll back with ` + "`dok rollback --to N <service>`" + `, change a variable with ` + "`dok env set`" + `, redeploy with ` + "`dok redeploy`" + `, or change the Dockerfile, the code or the health check.
**Confidence**: high, medium or low, and why.`

// Section is one piece of evidence.
type Section struct {
	Title string
	Body  string
}

// maxSectionChars caps one section; logs keep their end, where failures
// show.
const maxSectionChars = 40_000

// Prompt joins the question and its evidence.
func Prompt(question string, sections []Section) string {
	var b strings.Builder
	b.WriteString(question)
	b.WriteString("\n")
	for _, s := range sections {
		body := strings.TrimRight(s.Body, "\n")
		if body == "" {
			body = "(empty)"
		}
		if r := []rune(body); len(r) > maxSectionChars {
			body = "[... earlier lines cut ...]\n" + string(r[len(r)-maxSectionChars:])
		}
		fmt.Fprintf(&b, "\n## %s\n\n<<<\n%s\n>>>\n", s.Title, body)
	}
	return b.String()
}

// Diff lists what changed between two values that marshal to JSON, such
// as two deploys' specs, one line per changed field.
func Diff(before, after any) []string {
	a, b := flatten(before), flatten(after)
	keys := slices.Sorted(maps.Keys(a))
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var out []string
	for _, k := range keys {
		va, inA := a[k]
		vb, inB := b[k]
		switch {
		case inA && !inB:
			out = append(out, fmt.Sprintf("- %s removed (was %s)", k, va))
		case !inA && inB:
			out = append(out, fmt.Sprintf("+ %s added: %s", k, vb))
		case va != vb:
			out = append(out, fmt.Sprintf("~ %s: %s -> %s", k, va, vb))
		}
	}
	return out
}

// flatten turns a value into dotted paths and their JSON values.
func flatten(v any) map[string]string {
	raw, err := json.Marshal(v)
	if err != nil {
		return map[string]string{}
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return map[string]string{}
	}
	out := map[string]string{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch t := v.(type) {
		case map[string]any:
			for k, child := range t {
				walk(join(prefix, k), child)
			}
		case []any:
			for i, child := range t {
				walk(fmt.Sprintf("%s[%d]", prefix, i), child)
			}
		default:
			s, _ := json.Marshal(t)
			out[prefix] = string(s)
		}
	}
	walk("", doc)
	return out
}

func join(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}
