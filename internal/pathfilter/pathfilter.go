// Package pathfilter decides what a push leaves alone: the paths a service
// watches, and the markers in a commit message that skip a deploy. See
// docs/adr/0050-watch-paths.md.
package pathfilter

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// Limits on a service's watch paths.
const (
	MaxPatterns   = 50
	maxPatternLen = 200
)

// Normalize checks watch paths and tidies them: a leading "./" or "/" is
// dropped and "dir/" means "dir/**". An empty list is nil, which watches
// everything.
func Normalize(patterns []string) ([]string, error) {
	var out []string
	for _, raw := range patterns {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		p, not := strings.CutPrefix(p, "!")
		p = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(p), "./"), "/")
		if strings.HasSuffix(p, "/") {
			p += "**"
		}
		if err := check(p); err != nil {
			return nil, fmt.Errorf("watch path %q: %w", raw, err)
		}
		if not {
			p = "!" + p
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if len(out) > MaxPatterns {
		return nil, fmt.Errorf("a service watches at most %d paths, not %d", MaxPatterns, len(out))
	}
	return out, nil
}

func check(p string) error {
	switch {
	case p == "":
		return errors.New("it names no path")
	case len(p) > maxPatternLen:
		return fmt.Errorf("it is longer than %d characters", maxPatternLen)
	case strings.ContainsAny(p, "\\\x00\r\n"):
		return errors.New("write paths with /, on one line")
	}
	for _, s := range strings.Split(p, "/") {
		if s == "" || s == "." || s == ".." {
			return errors.New("it must be a path inside the repository, from its root")
		}
		if _, err := path.Match(s, ""); err != nil {
			return errors.New("it is not a valid glob")
		}
	}
	return nil
}

// Matches reports whether a change to files is one a service watching
// patterns builds: at least one file is watched. With no patterns every
// change is.
//
// A file is watched when it matches a pattern, or there are only "!"
// patterns, and it matches no "!" pattern. Patterns are relative to the
// repository's root: "*" and "?" stay within one directory, "**" crosses
// directories, and a pattern without them also names everything under it.
func Matches(patterns, files []string) bool {
	if len(patterns) == 0 {
		return true
	}
	return slices.ContainsFunc(files, func(f string) bool { return watched(patterns, f) })
}

func watched(patterns []string, file string) bool {
	included, only := false, true
	for _, p := range patterns {
		if not, ok := strings.CutPrefix(p, "!"); ok {
			if match(not, file) {
				return false
			}
			continue
		}
		only = false
		included = included || match(p, file)
	}
	return included || only
}

func match(pattern, file string) bool {
	if !strings.ContainsAny(pattern, "*?[") && strings.HasPrefix(file, pattern+"/") {
		return true
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(file, "/"))
}

func matchSegments(pattern, file []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			for len(pattern) > 0 && pattern[0] == "**" {
				pattern = pattern[1:]
			}
			if len(pattern) == 0 {
				return len(file) > 0
			}
			for i := range file {
				if matchSegments(pattern, file[i:]) {
					return true
				}
			}
			return false
		}
		if len(file) == 0 {
			return false
		}
		if ok, _ := path.Match(pattern[0], file[0]); !ok {
			return false
		}
		pattern, file = pattern[1:], file[1:]
	}
	return len(file) == 0
}

// skipMarkers skip a deploy when the pushed commit's message has one: the
// first three are about deploys, the others are what CI systems use.
var skipMarkers = []string{"[skip deploy]", "[deploy skip]", "[skip slipway]", "[skip ci]", "[ci skip]", "[no ci]"}

// SkipMarker returns the marker in a commit message that skips the deploy, or
// "". Case does not matter.
func SkipMarker(message string) string {
	lower := strings.ToLower(message)
	for _, m := range skipMarkers {
		if strings.Contains(lower, m) {
			return m
		}
	}
	return ""
}
