package dbdata

import (
	"regexp"
	"strings"
)

var dollarRe = regexp.MustCompile(`^\$(?:[A-Za-z_\x80-\xff][A-Za-z0-9_\x80-\xff]*)?\$`)

// split takes SQL apart into its statements, without their semicolons. It
// knows strings, quoted names and comments. A backslash outside those would
// be a command to the client, not to the database, so it is refused.
func split(sql string, my bool) ([]string, error) {
	if strings.ContainsRune(sql, 0) {
		return nil, invalidf("the query has a zero byte in it")
	}
	var out []string
	start := 0
	// real is set once the statement has more than spaces and comments.
	real := false
	end := func(i int) {
		if s := strings.TrimSpace(sql[start:i]); real && s != "" {
			out = append(out, s)
		}
		start, real = i+1, false
	}
	unclosed := func(what string) error { return invalidf("the query ends inside a %s", what) }
	for i := 0; i < len(sql); i++ {
		rest := sql[i:]
		switch c := sql[i]; {
		case c == ';':
			end(i)
		case c == '\\':
			return nil, invalidf("commands that start with \\ are for the database's console, not for a query")
		case strings.HasPrefix(rest, "--") && (!my || len(rest) == 2 || strings.ContainsRune(" \t\r\n", rune(rest[2]))),
			my && c == '#':
			n := strings.IndexByte(rest, '\n')
			if n < 0 {
				i = len(sql)
				break
			}
			i += n
		case strings.HasPrefix(rest, "/*"):
			// MySQL runs what is in /*! … */.
			if my && strings.HasPrefix(rest, "/*!") {
				real = true
			}
			n, ok := commentEnd(rest, !my)
			if !ok {
				return nil, unclosed("comment")
			}
			i += n - 1
		case c == '\'' || c == '"' || my && c == '`':
			real = true
			// PostgreSQL takes backslashes only in E'…'.
			escapes := my && c != '`' || !my && c == '\'' && i > 0 && (sql[i-1] == 'e' || sql[i-1] == 'E') && (i == 1 || !wordByte(sql[i-2]))
			n, ok := quoteEnd(rest, c, escapes)
			if !ok {
				return nil, unclosed("quote")
			}
			i += n - 1
		case !my && c == '$' && (i == 0 || !wordByte(sql[i-1])) && dollarRe.MatchString(rest):
			real = true
			tag := dollarRe.FindString(rest)
			n := strings.Index(rest[len(tag):], tag)
			if n < 0 {
				return nil, unclosed("quote")
			}
			i += len(tag) + n + len(tag) - 1
		case !strings.ContainsRune(" \t\r\n\f", rune(c)):
			real = true
		}
	}
	end(len(sql))
	if len(out) == 0 {
		return nil, invalidf("write a query first")
	}
	return out, nil
}

func wordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// quoteEnd is the length of the quoted text s starts with. A doubled quote
// is a quote, which reads as two texts one after the other, all the same.
func quoteEnd(s string, q byte, escapes bool) (int, bool) {
	for i := 1; i < len(s); i++ {
		switch {
		case escapes && s[i] == '\\':
			i++
		case s[i] == q:
			if i+1 < len(s) && s[i+1] == q {
				i++
				continue
			}
			return i + 1, true
		}
	}
	return 0, false
}

func commentEnd(s string, nested bool) (int, bool) {
	depth := 1
	for i := 2; i < len(s); i++ {
		switch {
		case nested && strings.HasPrefix(s[i:], "/*"):
			depth++
			i++
		case strings.HasPrefix(s[i:], "*/"):
			depth--
			i++
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return 0, false
}
