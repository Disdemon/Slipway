package compose

import (
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/Disdemon/DokForge/internal/workload"
)

// values are the texts of a list, or of one value.
func values(n *yaml.Node) []string {
	n = deref(n)
	if n == nil {
		return nil
	}
	if n.Kind == yaml.ScalarNode {
		return []string{strings.TrimSpace(n.Value)}
	}
	var out []string
	if n.Kind == yaml.SequenceNode {
		for _, v := range n.Content {
			if v = deref(v); v != nil && v.Kind == yaml.ScalarNode {
				out = append(out, strings.TrimSpace(v.Value))
			}
		}
	}
	return out
}

// loadContainer reads one of the keys that become a service's container
// settings, and says what of it DokForge leaves out.
func loadContainer(key string, v *yaml.Node, c *workload.Container, unsupported func(key, why string)) {
	// ok says whether DokForge takes a setting, and warns if not.
	ok := func(only workload.Container) bool {
		err := only.Validate()
		if err != nil {
			unsupported(key, "was left out: "+err.Error())
		}
		return err == nil
	}
	switch key {
	case "working_dir":
		if dir := strings.TrimSpace(v.Value); ok(workload.Container{WorkDir: dir}) {
			c.WorkDir = dir
		}
	case "hostname":
		if name := strings.TrimSpace(v.Value); ok(workload.Container{Hostname: name}) {
			c.Hostname = name
		}
	case "extra_hosts":
		add := func(name, addr string) {
			addr = strings.Trim(strings.TrimSpace(addr), "[]")
			if !ok(workload.Container{Hosts: map[string]string{name: addr}}) {
				return
			}
			if c.Hosts == nil {
				c.Hosts = map[string]string{}
			}
			c.Hosts[name] = addr
		}
		for _, line := range values(v) {
			if i := strings.IndexAny(line, "=:"); i > 0 {
				add(strings.TrimSpace(line[:i]), line[i+1:])
			}
		}
		for name, addr := range pairs(v) {
			add(name, addr.Value)
		}
	case "ulimits":
		for name, n := range pairs(v) {
			text := n.Value
			if n.Kind == yaml.MappingNode {
				var soft, hard string
				for k, x := range pairs(n) {
					switch k {
					case "soft":
						soft = x.Value
					case "hard":
						hard = x.Value
					}
				}
				text = soft + ":" + hard
			}
			l, err := workload.ParseLimit(text)
			if err != nil || !workload.KnownLimit(name) {
				unsupported("ulimits", name+" is not supported")
				continue
			}
			if !ok(workload.Container{Limits: map[string]workload.Limit{name: l}}) {
				continue
			}
			if c.Limits == nil {
				c.Limits = map[string]workload.Limit{}
			}
			c.Limits[name] = l
		}
	case "security_opt":
		for _, opt := range values(v) {
			name, value, _ := strings.Cut(strings.Replace(opt, "=", ":", 1), ":")
			on, err := strconv.ParseBool(value)
			switch {
			case name == "no-new-privileges" && (value == "" || err == nil && on):
				c.NoNewPrivileges = true
			case name == "no-new-privileges" && err == nil:
			default:
				unsupported("security_opt", opt+" is not supported")
			}
		}
	case "cap_drop":
		for _, name := range values(v) {
			// Taking what no container has changes nothing.
			if strings.EqualFold(name, "ALL") || workload.DefaultCapability(name) {
				c.DropCapabilities = append(c.DropCapabilities, name)
			}
		}
	case "cap_add":
		for _, name := range values(v) {
			if !workload.DefaultCapability(name) {
				unsupported("cap_add", name+" is not supported: it gives the app rights over its server")
				continue
			}
			c.KeepCapabilities = append(c.KeepCapabilities, name)
		}
	case "dns":
		for _, addr := range values(v) {
			if a, err := netip.ParseAddr(addr); err != nil || a.IsPrivate() || a.IsLoopback() {
				unsupported("dns", addr+" is not supported")
				return
			}
		}
		unsupported("dns", "is not used: the app looks names up as its server does")
	case "links":
		for _, link := range values(v) {
			if to, alias, two := strings.Cut(link, ":"); two && ServiceName(alias) != ServiceName(to) {
				unsupported("links", link+" is not supported: other services are reached by their own names")
			}
		}
	}
}

// settleCapabilities forgets the capabilities a service adds that it has
// anyway, as it drops none or not those.
func settleCapabilities(c *workload.Container) {
	if c == nil || len(c.KeepCapabilities) == 0 {
		return
	}
	if slices.ContainsFunc(c.DropCapabilities, func(name string) bool { return strings.EqualFold(name, "ALL") }) {
		return
	}
	kept := *c.Clone()
	c.DropCapabilities = slices.DeleteFunc(kept.DropCapabilities, func(name string) bool { return slices.Contains(kept.KeepCapabilities, name) })
	c.KeepCapabilities = nil
}
