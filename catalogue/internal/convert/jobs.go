package convert

import (
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Jobs takes the services that run once, such as a database migration, out
// of a Compose file, and returns the command of each by the service that
// waits for it, which runs it before it deploys (docs/adr/0048). Slipway
// restarts what stops, so one that cannot run that way is an error: it must
// run the same image, with no settings or volumes of its own.
func Jobs(root *yaml.Node) (map[string]string, error) {
	services := MapValue(root, "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return nil, nil
	}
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
		once := restart != nil && (restart.Value == "no" || restart.Value == "false" || strings.HasPrefix(restart.Value, "on-failure"))
		if !once && len(waits[job.name]) == 0 {
			continue
		}
		owner := slices.IndexFunc(all, func(s svc) bool {
			return s.name != job.name && slices.Contains(waits[job.name], s.name) && text(s.body, "image") == text(job.body, "image") && text(s.body, "image") != ""
		})
		if owner < 0 {
			if len(waits[job.name]) == 0 {
				DeleteKey(job.body, "restart") // long-running, with a policy Slipway does not need
				continue
			}
			return nil, fmt.Errorf("%s runs once and stops, with another image than what waits for it", job.name)
		}
		o := all[owner]
		for _, k := range []string{"environment", "volumes"} {
			for _, item := range items(job.body, k) {
				if !slices.Contains(items(o.body, k), item) {
					return nil, fmt.Errorf("%s runs once and stops, with %s of its own (%s)", job.name, k, item)
				}
			}
		}
		command, err := commandLine(MapValue(job.body, "command"))
		if err != nil || MapValue(job.body, "entrypoint") != nil || out[o.name] != "" {
			return nil, fmt.Errorf("%s runs once and stops, and its command cannot run before %s deploys", job.name, o.name)
		}
		out[o.name] = command
		DeleteKey(services, job.name)
		for _, s := range all {
			if n := MapValue(s.body, "depends_on"); n != nil && n.Kind == yaml.MappingNode {
				DeleteKey(n, job.name)
			}
		}
	}
	return out, nil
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

// fixes are the addresses of an app's own parts that it only finds because
// Compose calls them what the app expects, by app and service.
var fixes = map[string]map[string][][2]string{
	"immich":     {"immich": {{"DB_HOSTNAME", "database"}, {"REDIS_HOSTNAME", "redis"}, {"IMMICH_MACHINE_LEARNING_URL", "http://immich-machine-learning:3003"}}},
	"linkwarden": {"linkwarden": {{"MEILI_HOST", "http://meilisearch:7700"}}},
}

// Fix writes them into the app's Compose file.
func Fix(app string, root *yaml.Node) {
	services := MapValue(root, "services")
	for name, vars := range fixes[app] {
		env := MapValue(MapValue(services, name), "environment")
		if env == nil {
			continue
		}
		for _, v := range vars {
			if env.Kind == yaml.SequenceNode {
				env.Content = append(env.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v[0] + "=" + v[1]})
			} else {
				env.Content = append(env.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v[0]}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v[1]})
			}
		}
	}
}
