package ai

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// Redactor removes secrets from text before it reaches a model: the
// values it is given, and anything shaped like a credential.
type Redactor struct {
	secrets []string
}

// minSecretLen is the shortest value replaced wherever it appears; shorter
// ones would match ordinary text.
const minSecretLen = 6

// NewRedactor returns a Redactor for the given secret values.
func NewRedactor(secrets []string) *Redactor {
	r := &Redactor{}
	for _, s := range secrets {
		if s = strings.TrimSpace(s); len(s) >= minSecretLen {
			r.secrets = append(r.secrets, s)
		}
	}
	// Longest first, so a secret containing another is replaced whole.
	slices.SortFunc(r.secrets, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	r.secrets = slices.Compact(r.secrets)
	return r
}

type pattern struct {
	re   *regexp.Regexp
	with string
}

// shapes are credentials known by how they look, wherever they are.
var shapes = []pattern{
	// Private keys, whole.
	{regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`), "[redacted private key]"},
	// The password in a URL: scheme://user:password@host.
	{regexp.MustCompile(`(://[^:/@\s]*:)[^@\s/]+@`), "${1}[redacted]@"},
	// Well-known token shapes.
	{regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{10,}`), "[redacted]"},
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`), "[redacted]"},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9_.-]{20,}`), "[redacted]"},
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`), "[redacted]"},
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), "[redacted]"},
	{regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`), "[redacted]"},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), "[redacted]"},
}

// inOutput are credentials known by what stands before them, in logs and
// settings. Code says password = and token: too often about no secret at
// all for these.
var inOutput = []pattern{
	{regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{12,}`), "$1 [redacted]"},
	// key=value and key: value, where the key names a credential.
	{regexp.MustCompile(`(?i)\b([\w.-]*(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credentials?)[\w.-]*"?\s*[=:]\s*"?)([^\s"',;&]{3,})`), "${1}[redacted]"},
}

// inCode is a value written into code beside a name such as apiKey.
var inCode = []pattern{
	{regexp.MustCompile(`(?i)((?:password|passwd|secret|token|api_?key|access_?key|private_?key)\w*["']?\s*(?::=|[=:])\s*)("[^"\s$<{]{12,}"|'[^'\s$<{]{12,}')`), `${1}"[redacted]"`},
}

// Redact returns text with the secrets taken out.
func (r *Redactor) Redact(text string) string {
	return r.replace(text, shapes, inOutput)
}

// RedactCode is Redact for source code.
func (r *Redactor) RedactCode(text string) string {
	return r.replace(text, shapes, inCode)
}

func (r *Redactor) replace(text string, lists ...[]pattern) string {
	for _, s := range r.secrets {
		text = strings.ReplaceAll(text, s, "[secret]")
	}
	for _, list := range lists {
		for _, p := range list {
			text = p.re.ReplaceAllString(text, p.with)
		}
	}
	return text
}
