package cron

import "strings"

// MaxOutput is how much of the end of a run's output is kept.
const MaxOutput = 256 << 10

const outputCut = "[earlier output cut]\n"

// TrimOutput keeps the end of a run's output, as text. Trimming it again
// changes nothing.
func TrimOutput(s string) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "\uFFFD")
	if len(s) <= MaxOutput {
		return s
	}
	s = s[len(s)-MaxOutput+len(outputCut):]
	if i := strings.IndexByte(s, '\n'); i >= 0 && i < 1024 {
		s = s[i+1:]
	}
	return outputCut + strings.ToValidUTF8(s, "")
}
