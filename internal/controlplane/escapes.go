package controlplane

import (
	"regexp"
	"strings"
)

// escapes are what programs send a terminal besides text: colours and cursor
// moves, window titles and links, and character sets.
var escapes = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[()][0-9A-Za-z])`)

// unescape takes those out whole: without their first character alone, which
// does not print, "[32m" would be left for everybody to read.
func unescape(s string) string {
	if !strings.Contains(s, "\x1b") {
		return s
	}
	return escapes.ReplaceAllString(s, "")
}
