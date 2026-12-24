// Package firstlook reads what a repository says about how to run it: the
// port its Dockerfile names and the variables in its example file. It only
// helps to fill in a form, so whatever it cannot read it leaves out. See
// docs/adr/0089-first-ten-minutes.md.
package firstlook

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Dockerfile is what the last stage of a Dockerfile says. Ports are the TCP
// ports it exposes, the likely one first. Base is the image it starts from,
// when it exposes none itself: that image may name one.
type Dockerfile struct {
	Ports []int
	Base  string
}

// stage is one FROM of a Dockerfile.
type stage struct {
	name  string
	base  string
	ports []int
	vars  map[string]string
}

var (
	heredocRe = regexp.MustCompile(`<<-?\s*["']?([A-Za-z_][A-Za-z0-9_]*)["']?`)
	escapeRe  = regexp.MustCompile("(?i)^#\\s*escape\\s*=\\s*([\\\\`])\\s*$")
	expandRe  = regexp.MustCompile(`\$(?:([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)(?::?-([^}]*))?\})`)
	pairRe    = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)=("(?:[^"\\]|\\.)*"|'[^']*'|\S*)`)
)

// ReadDockerfile reads a Dockerfile's FROM, ARG, ENV and EXPOSE lines.
func ReadDockerfile(content []byte) Dockerfile {
	global := map[string]string{}
	var stages []*stage
	var cur *stage
	for _, line := range instructions(string(content)) {
		word, rest, _ := strings.Cut(line, " ")
		rest = strings.TrimSpace(rest)
		vars := global
		if cur != nil {
			vars = cur.vars
		}
		switch strings.ToUpper(word) {
		case "FROM":
			cur = from(expand(rest, global), stages)
			stages = append(stages, cur)
		case "ARG":
			for _, a := range strings.Fields(rest) {
				name, value, given := strings.Cut(a, "=")
				if !given && cur != nil {
					value, given = global[name], true
				}
				if _, set := vars[name]; given && (!set || cur == nil) {
					vars[name] = expand(unquote(value), vars)
				}
			}
		case "ENV":
			name, value, _ := strings.Cut(rest, " ")
			if !strings.Contains(name, "=") {
				vars[name] = expand(unquote(strings.TrimSpace(value)), vars)
				continue
			}
			for _, m := range pairRe.FindAllStringSubmatch(rest, -1) {
				vars[m[1]] = expand(unquote(m[2]), vars)
			}
		case "EXPOSE":
			if cur == nil {
				continue
			}
			for _, p := range strings.Fields(expand(rest, vars)) {
				if n := tcpPort(p); n > 0 && !slices.Contains(cur.ports, n) {
					cur.ports = append(cur.ports, n)
				}
			}
		}
	}
	if cur == nil {
		return Dockerfile{}
	}
	if len(cur.ports) > 0 {
		return Dockerfile{Ports: likelyFirst(cur.ports)}
	}
	return Dockerfile{Base: cur.base}
}

// from starts a stage: from an image, or from an earlier stage, whose ports
// and variables it then has.
func from(rest string, stages []*stage) *stage {
	words := slices.DeleteFunc(strings.Fields(rest), func(w string) bool { return strings.HasPrefix(w, "--") })
	s := &stage{vars: map[string]string{}}
	if len(words) == 0 {
		return s
	}
	s.base = words[0]
	if len(words) >= 3 && strings.EqualFold(words[1], "as") {
		s.name = strings.ToLower(words[2])
	}
	for _, o := range stages {
		if o.name != "" && o.name == strings.ToLower(words[0]) {
			s.base, s.ports = o.base, slices.Clone(o.ports)
			for k, v := range o.vars {
				s.vars[k] = v
			}
		}
	}
	return s
}

// instructions are a Dockerfile's instructions, each on one line, without
// comments and the content of here-documents.
func instructions(content string) []string {
	var out []string
	escape, line, until, start := `\`, "", "", true
	for _, l := range strings.Split(content, "\n") {
		l = strings.TrimSpace(l)
		if until != "" {
			if l == until {
				until = ""
			}
			continue
		}
		if start {
			if m := escapeRe.FindStringSubmatch(l); m != nil {
				escape = m[1]
			}
			start = strings.HasPrefix(l, "#")
		}
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if more, ok := strings.CutSuffix(l, escape); ok {
			line += more + " "
			continue
		}
		line += l
		if m := heredocRe.FindStringSubmatch(line); m != nil && !strings.HasPrefix(strings.ToUpper(line), "ENV") {
			until = m[1]
		}
		out, line = append(out, line), ""
	}
	if line != "" {
		out = append(out, strings.TrimSpace(line))
	}
	return out
}

func expand(s string, vars map[string]string) string {
	return expandRe.ReplaceAllStringFunc(s, func(m string) string {
		g := expandRe.FindStringSubmatch(m)
		if v := vars[g[1]+g[2]]; v != "" {
			return v
		}
		return g[3]
	})
}

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

// tcpPort reads a port as EXPOSE and an image write it: 80, 80/tcp or the
// first of 8000-8010. It is 0 for anything else.
func tcpPort(s string) int {
	s, proto, _ := strings.Cut(strings.ToLower(s), "/")
	if proto != "" && proto != "tcp" {
		return 0
	}
	s, _, _ = strings.Cut(s, "-")
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0
	}
	return n
}

// notWeb are ports that images expose next to the one people visit: SSH,
// HTTPS with a certificate of their own, debuggers and metrics.
var notWeb = []int{22, 443, 2019, 2222, 5005, 8443, 9090, 9229}

// ReadPorts reads the ports of an image, written as EXPOSE takes them, the
// likely one first.
func ReadPorts(exposed []string) []int {
	var out []int
	for _, p := range exposed {
		if n := tcpPort(p); n > 0 {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return likelyFirst(slices.Compact(out))
}

// likelyFirst puts the port a web app most likely answers visitors on first.
func likelyFirst(ports []int) []int {
	out := slices.Clone(ports)
	rank := func(p int) int {
		switch {
		case p == 80:
			return 0
		case slices.Contains(notWeb, p):
			return 2
		}
		return 1
	}
	slices.SortStableFunc(out, func(a, b int) int { return rank(a) - rank(b) })
	return out
}
