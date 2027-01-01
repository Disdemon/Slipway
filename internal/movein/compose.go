package movein

import (
	"bytes"
	"errors"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/Disdemon/DokForge/internal/compose"
)

// serviceURLRe matches Coolify's variables of a service's address, with the
// port it answers at.
var serviceURLRe = regexp.MustCompile(`^(SERVICE_(?:URL|FQDN)_[A-Z0-9_]+?)(?:_\d+)?$`)

// prepare makes a pasted Compose file one that DokForge reads: files that the
// old platform kept beside it, which filesOf finds by a mount's source and
// target, move into the file, and variables without a value get theirs.
func prepare(it *Item, content string, vars map[string]string, filesOf func(source, target string) map[string]string) (string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return "", errors.New("Its Compose file cannot be read.") //nolint:staticcheck // shown as a sentence
	}
	root := doc.Content[0]
	services := valueOf(root, "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return "", errors.New("Its Compose file has no services.") //nolint:staticcheck // shown as a sentence
	}
	configs := map[string]string{}
	for i := 1; i < len(services.Content); i += 2 {
		svc := services.Content[i]
		if svc.Kind != yaml.MappingNode {
			continue
		}
		fillVariables(svc, vars)
		volumes := valueOf(svc, "volumes")
		if volumes == nil || volumes.Kind != yaml.SequenceNode {
			continue
		}
		var refs []*yaml.Node
		volumes.Content = slices.DeleteFunc(volumes.Content, func(v *yaml.Node) bool {
			source, target, inline := mountOf(v)
			if target == "" || !strings.HasPrefix(source, ".") && !strings.HasPrefix(source, "/") && !strings.HasPrefix(source, "~") {
				if strings.HasPrefix(target, "/") {
					it.keep(target)
				}
				return false
			}
			found := filesOf(source, target)
			if len(found) == 0 && inline != nil {
				found = map[string]string{"": *inline}
			}
			if len(found) == 0 && compose.OwnFolder(source, target) {
				it.keep(target) // it becomes a volume
			} else if len(found) == 0 && !strings.HasSuffix(target, "/docker.sock") {
				it.note("%s is %s on the server there, which stays behind: copy what is in it before you delete the old platform.", target, source)
			}
			for _, p := range slices.Sorted(maps.Keys(found)) {
				name := "moved-in-" + strconv.Itoa(len(configs)+1)
				configs[name] = found[p]
				refs = append(refs, mapping("source", name, "target", path.Join(target, p)))
			}
			return len(found) > 0
		})
		if len(refs) == 0 {
			continue
		}
		list := valueOf(svc, "configs")
		if list == nil || list.Kind != yaml.SequenceNode {
			list = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			svc.Content = append(svc.Content, scalar("configs"), list)
		}
		list.Content = append(list.Content, refs...)
	}
	if len(configs) > 0 {
		top := valueOf(root, "configs")
		if top == nil || top.Kind != yaml.MappingNode {
			top = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			root.Content = append(root.Content, scalar("configs"), top)
		}
		for _, name := range slices.Sorted(maps.Keys(configs)) {
			// A dollar sign starts a variable in a Compose file.
			top.Content = append(top.Content, scalar(name), mapping("content", strings.ReplaceAll(configs[name], "$", "$$")))
		}
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return "", errors.New("Its Compose file cannot be read.") //nolint:staticcheck // shown as a sentence
	}
	return out.String(), nil
}

func (it *Item) keep(target string) {
	if !slices.Contains(it.Data, target) {
		it.Data = append(it.Data, target)
	}
}

// fillVariables gives a service's variables that name no value the one the
// old platform had for them.
func fillVariables(svc *yaml.Node, vars map[string]string) {
	env := valueOf(svc, "environment")
	if env == nil {
		return
	}
	value := func(k string) (string, bool) {
		if _, ok := vars[k]; ok {
			return "${" + k + "}", true
		}
		if m := serviceURLRe.FindStringSubmatch(k); m != nil {
			if _, ok := vars[m[1]]; ok {
				return "${" + m[1] + "}", true
			}
		}
		return "", false
	}
	switch env.Kind {
	case yaml.SequenceNode:
		for _, n := range env.Content {
			if n.Kind == yaml.ScalarNode && !strings.Contains(n.Value, "=") {
				if v, ok := value(n.Value); ok {
					n.SetString(n.Value + "=" + v)
				}
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(env.Content); i += 2 {
			if n := env.Content[i+1]; n.Kind == yaml.ScalarNode && (n.Tag == "!!null" || n.Value == "") {
				if v, ok := value(env.Content[i].Value); ok {
					n.SetString(v)
				}
			}
		}
	}
}

// mountOf reads a mount in either of the forms Compose has, and the content
// Coolify allows in the long one.
func mountOf(n *yaml.Node) (source, target string, content *string) {
	if n.Kind == yaml.ScalarNode {
		// A default can have a colon: ${DIR:-./data}:/data.
		s, depth := n.Value, 0
		for i := 0; i < len(s); i++ {
			switch {
			case s[i] == '{':
				depth++
			case s[i] == '}':
				depth--
			case s[i] == ':' && depth == 0:
				target, _, _ = strings.Cut(s[i+1:], ":")
				return s[:i], target, nil
			}
		}
		return "", s, nil
	}
	if n.Kind != yaml.MappingNode {
		return "", "", nil
	}
	get := func(k string) string {
		if v := valueOf(n, k); v != nil {
			return v.Value
		}
		return ""
	}
	if v := valueOf(n, "content"); v != nil && v.Kind == yaml.ScalarNode {
		content = &v.Value
	}
	return get("source"), get("target"), content
}

func valueOf(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func scalar(s string) *yaml.Node {
	n := &yaml.Node{}
	n.SetString(s)
	return n
}

func mapping(pairs ...string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, p := range pairs {
		n.Content = append(n.Content, scalar(p))
	}
	return n
}
