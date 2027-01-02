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

// matchSegments matches a path's segments against a pattern's, "**" standing
// for any number of them and, at the end, for at least one. It takes time in
// proportion to the two lengths multiplied: trying each way in turn would
// take exponentially longer with every "**".
func matchSegments(pattern, file []string) bool {
	// reached[j] says the pattern so far matches the first j segments.
	reached, next := make([]bool, len(file)+1), make([]bool, len(file)+1)
	reached[0] = true
	for i, segment := range pattern {
		clear(next)
		switch {
		case segment != "**":
			for j, name := range file {
				if reached[j] {
					next[j+1], _ = path.Match(segment, name)
				}
			}
		case i+1 < len(pattern) && pattern[i+1] == "**":
			continue // the last of a run stands for them all
		default:
			last := i == len(pattern)-1
			before := false // the pattern so far matches fewer segments
			for j := range next {
				next[j] = before || reached[j] && !last
				before = before || reached[j]
			}
		}
		reached, next = next, reached
	}
	return reached[len(file)]
}

// skipMarkers skip a deploy when the pushed commit's message has one: the
// first three are about deploys, the others are what CI systems use.
var skipMarkers = []string{"[skip deploy]", "[deploy skip]", "[skip dokforge]", "[skip ci]", "[ci skip]", "[no ci]"}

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
