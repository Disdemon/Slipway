package eject

import (
	"cmp"
	"fmt"
	"regexp"
	"strings"

	"github.com/Disdemon/DokForge/internal/state"
)

// site writes a domain's block of the Caddyfile: its redirects, basic auth
// and headers as DokForge's edge applied them (ADR-053), then the services of
// its paths (ADR-079) and its own.
func (e *ejector) site(b *strings.Builder, name string, d state.Domain, port int) {
	fmt.Fprintf(b, "%s {\n", d.Host)
	r := d.Rules
	if r.Empty() {
		fmt.Fprintf(b, "\treverse_proxy %s:%d\n}\n\n", name, port)
		return
	}
	// route keeps the order they are written in: redirects win over the
	// password.
	b.WriteString("\troute {\n")
	for _, h := range r.Headers {
		switch h.Action {
		case state.HeaderSet:
			fmt.Fprintf(b, "\t\theader >%s %s\n", h.Name, caddyQuote(h.Value))
		case state.HeaderAdd:
			fmt.Fprintf(b, "\t\theader +%s %s\n", h.Name, caddyQuote(h.Value))
		case state.HeaderRemove:
			fmt.Fprintf(b, "\t\theader -%s\n", h.Name)
		}
	}
	for i, x := range r.Redirects {
		matcher, to := redirectParts(i+1, x)
		if matcher != "" {
			fmt.Fprintf(b, "\t\t@r%d %s\n", i+1, matcher)
			fmt.Fprintf(b, "\t\tredir @r%d %s %d\n", i+1, caddyTarget(to), x.Status)
		} else {
			fmt.Fprintf(b, "\t\tredir * %s %d\n", caddyTarget(to), x.Status)
		}
	}
	if len(r.BasicAuth) > 0 {
		b.WriteString("\t\tbasic_auth {\n")
		for _, u := range r.BasicAuth {
			variable := fmt.Sprintf("DOKFORGE_BASIC_AUTH_%d", len(e.passwords)+1)
			e.passwords = append(e.passwords, variable)
			fmt.Fprintf(b, "\t\t\t# %s: set %s in .env\n\t\t\t%s {$%s}\n", u.Username, variable, caddyQuote(u.Username), variable)
			e.note("%s: set the password of basic auth user %s: %s in .env", d.Host, u.Username, variable)
		}
		b.WriteString("\t\t}\n")
	}
	for i, p := range r.Paths {
		to := cmp.Or(p.Service, name)
		if _, ok := e.byName[to]; !ok {
			e.note("%s%s led to %s, which is not in these files: it goes to %s now", d.Host, p.Path, to, name)
			continue
		}
		fmt.Fprintf(b, "\t\t@p%d path %s %s\n\t\thandle @p%d {\n", i+1, caddyQuote(p.Path), caddyQuote(p.Path+"/*"), i+1)
		if p.Strip {
			fmt.Fprintf(b, "\t\t\turi strip_prefix %s\n", caddyQuote(p.Path))
		}
		fmt.Fprintf(b, "\t\t\treverse_proxy %s:%d\n\t\t}\n", to, p.Port)
	}
	fmt.Fprintf(b, "\t\treverse_proxy %s:%d\n\t}\n}\n\n", name, port)
}

// redirectParts are a redirect's Caddyfile matcher, "" for every path, and
// where it goes, with Caddy's placeholders for what is carried over.
func redirectParts(n int, x state.Redirect) (matcher, to string) {
	base, carry := strings.CutSuffix(x.To, "/*")
	prefix, wild := strings.CutSuffix(x.From, "/*")
	escape := strings.NewReplacer("{", `\{`, "}", `\}`)
	if carry && base == "" {
		// A path that starts // would otherwise name another host.
		base = "https://{hostport}"
	} else if carry {
		base = escape.Replace(base)
	} else {
		to = escape.Replace(x.To)
		if !strings.Contains(x.To, "?") && !strings.Contains(x.To, "#") {
			to += "{?query}"
		}
	}
	switch {
	case x.From == "/*":
		if carry {
			to = base + "{uri}"
		}
	case wild:
		matcher = fmt.Sprintf("path_regexp r%d %s", n, caddyQuote(`(?i)^`+regexp.QuoteMeta(prefix)+`(/.*)?$`))
		if carry {
			to = base + fmt.Sprintf("{re.r%d.1}{?query}", n)
		}
	default:
		matcher = "path " + caddyQuote(x.From)
	}
	return matcher, to
}

// caddyQuote quotes a value for the Caddyfile, keeping braces from being
// read as placeholders.
func caddyQuote(v string) string {
	return `"` + strings.NewReplacer(`"`, `\"`, "{", `\{`, "}", `\}`).Replace(v) + `"`
}

// caddyTarget quotes where a redirect goes, whose braces are already what
// they should be.
func caddyTarget(to string) string {
	return `"` + strings.ReplaceAll(to, `"`, `\"`) + `"`
}
