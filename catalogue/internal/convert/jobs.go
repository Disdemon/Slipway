package convert

import (
	_ "embed" // fixes.yaml
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Jobs takes the services that run once, such as a database migration, out
// of a Compose file, and returns the command of each by the service that
// waits for it, which runs it before it deploys (docs/adr/0048). One that
// cannot run that way, as it has an image, settings or volumes of its own,
// stays a service that runs once (docs/adr/0078). after is what inOrder
// returns.
func Jobs(root *yaml.Node) (commands map[string]string, after map[string][]string) {
	services := MapValue(root, "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return nil, nil
	}
	after = inOrder(services)
	type svc struct {
		name string
		body *yaml.Node
	}
	var all []svc
	waits := map[string][]string{} // job -> the services that wait for it to end
	for i := 0; i+1 < len(services.Content); i += 2 {
		s := svc{services.Content[i].Value, services.Content[i+1]}
		if s.body.Kind != yaml.MappingNode {
			continue
		}
		all = append(all, s)
		if n := MapValue(s.body, "depends_on"); n != nil && n.Kind == yaml.MappingNode {
			for j := 0; j+1 < len(n.Content); j += 2 {
				if c := MapValue(n.Content[j+1], "condition"); c != nil && c.Value == "service_completed_successfully" {
					waits[n.Content[j].Value] = append(waits[n.Content[j].Value], s.name)
				}
			}
		}
	}
	out := map[string]string{}
	for _, job := range all {
		restart := MapValue(job.body, "restart")
		owner := slices.IndexFunc(all, func(s svc) bool {
			return s.name != job.name && slices.Contains(waits[job.name], s.name) && text(s.body, "image") == text(job.body, "image") && text(s.body, "image") != ""
		})
		if owner < 0 {
			// One that nobody waits for, and that is started again only when
			// it failed, is a job if its name says so.
			if restart == nil || !strings.HasPrefix(restart.Value, "on-failure") || len(waits[job.name]) > 0 {
				continue
			}
			if !jobRe.MatchString(job.name) {
				DeleteKey(job.body, "restart") // long-running, with a policy DokForge does not need
			} else {
				job.body.Content = append(job.body.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "x-dokforge-run-once"},
					&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
			}
			continue
		}
		o := all[owner]
		if !within(job.body, o.body, "environment") || !within(job.body, o.body, "volumes") {
			continue
		}
		command, err := commandLine(MapValue(job.body, "command"))
		if err != nil || MapValue(job.body, "entrypoint") != nil || out[o.name] != "" {
			continue
		}
		// It runs in the other's folder now.
		if dir := MapValue(job.body, "working_dir"); dir != nil && !strings.ContainsAny(dir.Value, " '\"$`;&|") {
			if at := MapValue(o.body, "working_dir"); at == nil || at.Value != dir.Value {
				command = "cd " + dir.Value + " && " + command
			}
		}
		out[o.name] = command
		DeleteKey(services, job.name)
		// The service that runs it now needs what it needed, and others
		// that waited for it wait for that service.
		if n := MapValue(job.body, "depends_on"); n != nil && n.Kind == yaml.MappingNode {
			for j := 0; j+1 < len(n.Content); j += 2 {
				if c := MapValue(n.Content[j+1], "condition"); c != nil {
					waitFor(o.body, n.Content[j].Value, c.Value)
				}
			}
		}
		for _, s := range all {
			if n := MapValue(s.body, "depends_on"); n != nil && n.Kind == yaml.MappingNode && MapValue(n, job.name) != nil {
				DeleteKey(n, job.name)
				if s.name != o.name && !needs(services, o.name, s.name, nil) {
					waitFor(s.body, o.name, "service_healthy")
					after[s.name] = append(after[s.name], o.name)
				}
			}
		}
	}
	return out, after
}

// waitFor makes a service wait for another, unless it does already.
func waitFor(body *yaml.Node, name, condition string) {
	word := func(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }
	n := MapValue(body, "depends_on")
	if n == nil {
		n = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		body.Content = append(body.Content, word("depends_on"), n)
	}
	if n.Kind == yaml.MappingNode && MapValue(n, name) == nil {
		n.Content = append(n.Content, word(name), &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{word("condition"), word(condition)}})
	}
}

// needs reports whether a service waits for another, itself or through
// others.
func needs(services *yaml.Node, name, other string, seen []string) bool {
	return slices.ContainsFunc(items(MapValue(services, name), "depends_on"), func(on string) bool {
		return on == other || !slices.Contains(seen, on) && needs(services, on, other, append(seen, name))
	})
}

// inOrder makes a plain depends_on wait until what it names runs, or is done.
// Compose starts the two in that order at once; a server deploys one service
// after another, so a proxy that went first would wait in vain for the app
// behind it. One that is never started again, and is a job by its name, is
// done when it stops. It returns what each service waits for because of this.
func inOrder(services *yaml.Node) map[string][]string {
	after := map[string][]string{}
	word := func(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }
	for i := 1; i < len(services.Content); i += 2 {
		n := MapValue(services.Content[i], "depends_on")
		if n == nil {
			continue
		}
		if n.Kind == yaml.SequenceNode {
			var on []*yaml.Node
			for _, name := range n.Content {
				on = append(on, word(name.Value), &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"})
			}
			*n = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: on}
		}
		if n.Kind != yaml.MappingNode {
			continue
		}
		for j := 0; j+1 < len(n.Content); j += 2 {
			name, how := n.Content[j].Value, n.Content[j+1]
			body := MapValue(services, name)
			if c := MapValue(how, "condition"); body == nil || how.Kind != yaml.MappingNode || c != nil && c.Value != "service_started" {
				continue
			}
			DeleteKey(how, "condition")
			until := "service_healthy"
			if r := text(body, "restart"); (r == "no" || r == "false") && jobRe.MatchString(name) && MapValue(body, "ports") == nil {
				until = "service_completed_successfully"
			}
			how.Content = append(how.Content, word("condition"), word(until))
			from := services.Content[i-1].Value
			after[from] = append(after[from], name)
		}
	}
	return after
}

var jobRe = regexp.MustCompile(`(?i)(^|[-_])(init|setup|perms|permissions|token|seeder|migrat[a-z]*|create[a-z]*)($|[-_])`)

// within reports whether all a service lists under a key, another does too.
func within(body, other *yaml.Node, key string) bool {
	theirs := items(other, key)
	return !slices.ContainsFunc(items(body, key), func(item string) bool { return !slices.Contains(theirs, item) })
}

func text(body *yaml.Node, key string) string {
	if n := MapValue(body, key); n != nil {
		return n.Value
	}
	return ""
}

// items lists the names of a service's variables, or its volumes.
func items(body *yaml.Node, key string) []string {
	n := MapValue(body, key)
	if n == nil {
		return nil
	}
	var out []string
	for i, v := range n.Content {
		switch {
		case n.Kind == yaml.MappingNode && i%2 == 0:
			out = append(out, v.Value)
		case n.Kind == yaml.SequenceNode && key == "environment":
			name, _, _ := strings.Cut(v.Value, "=")
			out = append(out, name)
		case n.Kind == yaml.SequenceNode:
			out = append(out, v.Value)
		}
	}
	return out
}

// commandLine writes a Compose command as one line.
func commandLine(n *yaml.Node) (string, error) {
	line := ""
	switch {
	case n == nil:
		return "", fmt.Errorf("it has no command")
	case n.Kind == yaml.ScalarNode:
		line = n.Value
	default:
		var args []string
		for _, a := range n.Content {
			args = append(args, a.Value)
		}
		if len(args) == 3 && strings.HasSuffix(args[0], "sh") && args[1] == "-c" {
			line = args[2]
			break
		}
		for i, a := range args {
			if a == "" || strings.ContainsAny(a, " \t\n'\"\\$&|;<>()*?`#~") {
				args[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
			}
		}
		line = strings.Join(args, " ")
	}
	line = strings.TrimSpace(strings.ReplaceAll(line, "$$", "\x00"))
	if line == "" || strings.Contains(line, "$") {
		return "", fmt.Errorf("it needs a variable of the file")
	}
	return strings.ReplaceAll(line, "\x00", "$"), nil
}

// fixesFile is what to lay over each app's Compose file.
//
//go:embed fixes.yaml
var fixesFile []byte

// Fix lays what is known to be missing or wrong over an app's Compose file.
// Two catalogues may have an app of one name with other services: only one
// with an image is added.
func Fix(app string, root *yaml.Node) {
	var doc yaml.Node
	if err := yaml.Unmarshal(fixesFile, &doc); err != nil {
		panic(err) // it is part of this program
	}
	services, over := MapValue(root, "services"), MapValue(doc.Content[0], app)
	if services == nil || over == nil {
		return
	}
	for i := len(over.Content) - 2; i >= 0; i -= 2 {
		if MapValue(services, over.Content[i].Value) == nil && MapValue(over.Content[i+1], "image") == nil {
			over.Content = slices.Delete(over.Content, i, i+2)
		}
	}
	overlay(services, over)
}

// overlay lays one map over another. The variables and depends_on of a
// service can be a list in one and a map in the other.
func overlay(base, over *yaml.Node) {
	for i := 0; i+1 < len(over.Content); i += 2 {
		key, v := over.Content[i], over.Content[i+1]
		had := MapValue(base, key.Value)
		switch {
		case v.Tag == "!!null":
			DeleteKey(base, key.Value)
		case had == nil:
			base.Content = append(base.Content, key, v)
		case key.Value == "environment":
			vars := map[string]*yaml.Node{}
			var names []string
			for j := 0; j < len(v.Content); j++ {
				name := v.Content[j].Value
				var value *yaml.Node
				if v.Kind == yaml.MappingNode {
					j++
					value = v.Content[j]
				} else {
					n, text, _ := strings.Cut(name, "=")
					name, value = n, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: text}
				}
				vars[name], names = value, append(names, name)
			}
			for _, name := range names {
				setVariable(had, name, vars[name])
			}
		case key.Value == "depends_on":
			for _, name := range v.Content {
				if had.Kind == yaml.MappingNode && MapValue(had, name.Value) == nil {
					had.Content = append(had.Content, name, &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"})
				} else if had.Kind == yaml.SequenceNode {
					had.Content = append(had.Content, name)
				}
			}
		case had.Kind == yaml.MappingNode && v.Kind == yaml.MappingNode:
			overlay(had, v)
		default:
			*had = *v
		}
	}
}

// setVariable sets a variable of a service, or takes it out for null.
func setVariable(env *yaml.Node, name string, v *yaml.Node) {
	if env.Kind == yaml.MappingNode {
		DeleteKey(env, name)
	} else {
		env.Content = slices.DeleteFunc(env.Content, func(n *yaml.Node) bool {
			k, _, _ := strings.Cut(n.Value, "=")
			return k == name
		})
	}
	switch {
	case v.Tag == "!!null":
	case env.Kind == yaml.MappingNode:
		env.Content = append(env.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, v)
	default:
		env.Content = append(env.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name + "=" + v.Value})
	}
}
