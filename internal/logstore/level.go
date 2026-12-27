package logstore

import (
	"encoding/json"
	"strings"
)

// How bad a line is.
const (
	LevelError = "error"
	LevelWarn  = "warn"
)

// LevelOf guesses how bad an entry is from how loggers write it: level=error,
// "level":"error", pino's "level":50, [ERROR], or the word at the start. A
// word further on, as in GET /error, is no level. A request is as bad as its
// answer. The dashboard colours lines by the same rules (levelOf in
// web/src/pages/LogLines.tsx).
func LevelOf(e Entry) string {
	if e.Stream == HTTP {
		var r struct {
			Status int `json:"status"`
		}
		_ = json.Unmarshal([]byte(e.Line), &r)
		switch {
		case r.Status >= 500:
			return LevelError
		case r.Status >= 400:
			return LevelWarn
		}
		return ""
	}
	if w, ok := levelField(e.Line); ok {
		return levelWord(w)
	}
	return levelWord(levelStart(e.Line))
}

// AtLeast reports whether an entry is as bad as a level, or worse.
func (e Entry) AtLeast(level string) bool {
	l := LevelOf(e)
	return l == LevelError || l != "" && level == LevelWarn
}

func levelWord(w string) string {
	switch strings.ToLower(w) {
	case "fatal", "panic", "critical", "crit", "error", "err", "exception", "50", "60":
		return LevelError
	case "warning", "warn", "40":
		return LevelWarn
	}
	return ""
}

func letter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }
func digit(c byte) bool  { return c >= '0' && c <= '9' }

// levelField finds level=, severity: and the like, and returns the word after
// it, or a number of two digits. Millions of lines go through it at a time.
func levelField(line string) (string, bool) {
	for i := 0; i < len(line); i++ {
		c := line[i] | 0x20
		if c != 'l' && c != 's' || i > 0 && (letter(line[i-1]) || digit(line[i-1]) || line[i-1] == '_') {
			continue
		}
		rest := ""
		for _, name := range [...]string{"level", "lvl", "severity"} {
			if len(line)-i > len(name) && strings.EqualFold(line[i:i+len(name)], name) {
				rest = line[i+len(name):]
				break
			}
		}
		if rest == "" {
			continue
		}
		rest = strings.TrimLeft(strings.TrimPrefix(rest, `"`), " \t")
		if rest == "" || rest[0] != '=' && rest[0] != ':' {
			continue
		}
		rest = strings.TrimPrefix(strings.TrimLeft(rest[1:], " \t"), `"`)
		n := 0
		for n < len(rest) && letter(rest[n]) {
			n++
		}
		if n == 0 {
			for n < len(rest) && digit(rest[n]) {
				n++
			}
			if n != 2 {
				continue
			}
		}
		if n > 0 && (n == len(rest) || !letter(rest[n]) && !digit(rest[n]) && rest[n] != '_') {
			return rest[:n], true
		}
	}
	return "", false
}

// levelStart is the first word of a line, past its time and one bracket. For
// TypeError: and such it is the error at its end.
func levelStart(line string) string {
	word := func(s string) string {
		n := 0
		for n < len(s) && (letter(s[n]) || digit(s[n]) || s[n] == '_') {
			n++
		}
		return s[:n]
	}
	line = strings.TrimLeft(line, " \t")
	first := word(strings.TrimLeft(strings.TrimPrefix(line, "Uncaught "), " \t"))
	if first != "" && first[0] >= 'A' && first[0] <= 'Z' {
		for _, end := range [...]string{"Error", "Exception"} {
			if strings.HasSuffix(first, end) {
				return end
			}
		}
	}
	line = strings.TrimLeft(line, " \t0123456789:.,TZ/+-")
	if line != "" && strings.IndexByte("[(<", line[0]) >= 0 {
		line = line[1:]
	}
	return word(line)
}
