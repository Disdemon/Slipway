package main

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// What dok up leaves out of the source it sends. See
// docs/adr/0020-dokforge-toml.md.

const (
	dokforgeIgnore = ".dokforgeignore"
	gitIgnore      = ".gitignore"
)

// ignores are the ignore files that count in a folder, outermost first. As
// for git, the last pattern that matches decides.
type ignores []ignoreFile

type ignoreFile struct {
	// base is the file's folder, relative to the top and ending in a slash,
	// or empty.
	base string
	// own is true for a .dokforgeignore.
	own   bool
	rules ignoreRules
}

// in adds the ignore file of a folder inside the last one. A .dokforgeignore
// is used instead of the .gitignore files in its folder and above it.
func (ig ignores) in(dir, rel string) (ignores, error) {
	base := rel + "/"
	if rel == "" {
		base = ""
	}
	out := append(ignores(nil), ig...)
	for _, name := range []string{dokforgeIgnore, gitIgnore} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if name == dokforgeIgnore {
			out = out[:0]
			for _, f := range ig {
				if f.own {
					out = append(out, f)
				}
			}
		}
		return append(out, ignoreFile{base: base, own: name == dokforgeIgnore, rules: parseIgnore(string(b))}), nil
	}
	return out, nil
}

// why says what left a path out.
type why int

const (
	sent why = iota
	// ignored by a rule.
	ignored
	// secretFile is a .env file, and modulesFolder a node_modules folder,
	// that no .dokforgeignore decided on.
	secretFile
	modulesFolder
)

// leftOut reports whether a path, relative to the top, stays behind. A .env
// file is only sent when a .dokforgeignore names it with a !, as it often
// holds secrets.
func (ig ignores) leftOut(rel string, dir bool) why {
	var last *ignoreRule
	own := false
	for _, f := range ig {
		name, ok := strings.CutPrefix(rel, f.base)
		if !ok {
			continue
		}
		if r := f.rules.last(name, dir); r != nil {
			last, own = r, f.own
		}
	}
	name := strings.ToLower(path.Base(rel))
	switch {
	case !dir && strings.HasPrefix(name, ".env"):
		switch {
		case last != nil && own && !last.negate:
			return ignored
		case last != nil && own && last.env:
			return sent
		}
		return secretFile
	case last != nil && !last.negate:
		return ignored
	case last == nil && dir && name == "node_modules":
		return modulesFolder
	}
	return sent
}

// ignoreRules are the patterns of one ignore file, as git reads them: the
// last that matches decides, ! keeps, a trailing / is for folders, and a /
// elsewhere anchors to the file's folder.
type ignoreRules []ignoreRule

type ignoreRule struct {
	re        *regexp.Regexp
	negate    bool
	directory bool
	// env is true when the pattern names .env files.
	env bool
}

func parseIgnore(content string) ignoreRules {
	var rules ignoreRules
	// Windows editors like to start a file with a byte order mark.
	content = strings.TrimPrefix(content, "\ufeff")
	for _, line := range strings.Split(content, "\n") {
		line = trimSpaces(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var r ignoreRule
		if strings.HasPrefix(line, "!") {
			r.negate, line = true, line[1:]
		}
		if strings.HasSuffix(line, "/") {
			r.directory, line = true, strings.TrimSuffix(line, "/")
		}
		anchored := strings.Contains(line, "/")
		line = strings.TrimPrefix(line, "/")
		if line == "" {
			continue
		}
		r.env = strings.HasPrefix(path.Base(line), ".env")
		re := globRegexp(line)
		if !anchored {
			re = "(?:.*/)?" + re
		}
		var err error
		if r.re, err = regexp.Compile("(?s)^" + re + "$"); err != nil {
			continue // such as the range [z-a], which matches nothing
		}
		rules = append(rules, r)
	}
	return rules
}

// trimSpaces drops the spaces a line ends in, unless a backslash keeps them.
func trimSpaces(line string) string {
	for strings.HasSuffix(line, " ") {
		cut := strings.TrimSuffix(line, " ")
		if slashes := len(cut) - len(strings.TrimRight(cut, `\`)); slashes%2 == 1 {
			break
		}
		line = cut
	}
	return line
}

// globRegexp turns a gitignore pattern into a regular expression: * and ?
// stay within a path segment, and a segment of ** crosses them.
func globRegexp(pattern string) string {
	var b strings.Builder
	segments := strings.Split(pattern, "/")
	for i, seg := range segments {
		last := i == len(segments)-1
		if seg == "**" {
			if last {
				b.WriteString(".+")
			} else {
				b.WriteString("(?:.*/)?")
			}
			continue
		}
		globSegment(&b, seg)
		if !last {
			b.WriteByte('/')
		}
	}
	return b.String()
}

func globSegment(b *strings.Builder, seg string) {
	for i := 0; i < len(seg); i++ {
		switch c := seg[i]; c {
		case '*':
			b.WriteString("[^/]*")
		case '?':
			b.WriteString("[^/]")
		case '\\':
			if i+1 < len(seg) {
				i++
			}
			b.WriteString(regexp.QuoteMeta(seg[i : i+1]))
		case '[':
			class, n := globClass(seg[i:])
			if n == 0 {
				b.WriteString(`[^\x00-\x{10FFFF}]`) // never ends, so matches nothing
				return
			}
			b.WriteString(class)
			i += n - 1
		default:
			// Byte by byte would break up letters such as é.
			j := i + 1
			for j < len(seg) && !strings.ContainsRune(`*?\[`, rune(seg[j])) {
				j++
			}
			b.WriteString(regexp.QuoteMeta(seg[i:j]))
			i = j - 1
		}
	}
}

// globClass reads a class such as [a-z] or [!0-9] at the start of s, and
// returns it as a regular expression with its length, or 0 if it never ends.
func globClass(s string) (string, int) {
	var b strings.Builder
	i := 1
	b.WriteByte('[')
	if i < len(s) && (s[i] == '!' || s[i] == '^') {
		b.WriteString("^/")
		i++
	}
	for first := true; i < len(s); first = false {
		switch c := s[i]; {
		case c == ']' && !first:
			b.WriteByte(']')
			return b.String(), i + 1
		case strings.HasPrefix(s[i:], "[:"):
			if end := strings.Index(s[i:], ":]"); end > 0 {
				b.WriteString(s[i : i+end+2])
				i += end + 2
				continue
			}
			b.WriteString(`\[`)
		case c == '\\' && i+1 < len(s):
			i++
			b.WriteString(regexp.QuoteMeta(s[i : i+1]))
		case c == '-':
			b.WriteByte('-')
		case c == '[' || c == ']' || c == '^' || c == '\\' || c == '&' || c == '~':
			b.WriteString(`\` + string(c))
		default:
			b.WriteByte(c)
		}
		i++
	}
	return "", 0
}

// last is the last rule that matches a path, relative to the file's folder.
func (rules ignoreRules) last(name string, dir bool) *ignoreRule {
	for i := len(rules) - 1; i >= 0; i-- {
		if r := &rules[i]; (dir || !r.directory) && r.re.MatchString(name) {
			return r
		}
	}
	return nil
}
