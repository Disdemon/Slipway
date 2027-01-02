package state

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// BuildProgress is what a running build does now, read from the end of its
// log (docs/adr/0076-readable-and-alive.md).
type BuildProgress struct {
	StartedAt time.Time `json:"started_at"`
	// Doing is the command or step it is at, in a few words; "" if the log
	// does not say.
	Doing string `json:"doing,omitempty"`
	// Step of Steps counts the instructions of the Dockerfile's stage it is
	// at. Several stages may build at once, so it is no share of the whole.
	Step  int `json:"step,omitempty"`
	Steps int `json:"steps,omitempty"`
}

// maxDoing is how long, in characters, BuildProgress.Doing gets.
const maxDoing = 80

var (
	// BuildKit's plain log prefixes each line with the number of its step:
	// "#8 [build 3/6] RUN npm ci" first, then "#8 1.204 added 212 packages".
	buildLineRe  = regexp.MustCompile(`^#(\d+) (.+)$`)
	buildStageRe = regexp.MustCompile(`^\[(?:.* )?(\d+)/(\d+)\] (.+)$`)
	buildNamedRe = regexp.MustCompile(`^\[([^\]]+)\] (.+)$`)
	buildTimedRe = regexp.MustCompile(`^\d+\.\d+ `)
	buildFlagRe  = regexp.MustCompile(`^(--[a-z]+(=\S+)? +)+`)
)

// buildDoing says what a build is at, from the end of its log: serviceSelect
// reads the last 32 KiB.
func buildDoing(log string) (doing string, step, steps int) {
	lines := strings.Split(log, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		m := buildLineRe.FindStringSubmatch(line)
		if m == nil {
			// DokForge's own lines, between BuildKit's.
			switch {
			case strings.HasPrefix(line, "Pushing "):
				return "Storing the image", 0, 0
			case strings.HasPrefix(line, "Fetching "):
				return "Getting the code", 0, 0
			case strings.HasPrefix(line, "Pulling "), strings.HasPrefix(line, "Building "), strings.HasPrefix(line, "Signing in "):
				return "Getting ready", 0, 0
			}
			continue
		}
		// A step that is over says nothing of what runs now, unless
		// nothing else does.
		if m[2] == "CACHED" || strings.HasPrefix(m[2], "DONE ") {
			continue
		}
		if doing, step, steps = buildStep(stepName(lines[:i+1], m[1])); doing != "" {
			return doing, step, steps
		}
	}
	return "", 0, 0
}

// stepName is the first line of a numbered step, which names it, or "" if the
// end of the log starts after it.
func stepName(lines []string, id string) string {
	for _, l := range lines {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(l), "#"+id+" "); ok {
			if buildTimedRe.MatchString(rest) || rest == "CACHED" || strings.HasPrefix(rest, "DONE ") || strings.HasPrefix(rest, "sha256:") ||
				strings.HasPrefix(rest, "extracting ") || strings.HasPrefix(rest, "resolve ") {
				return ""
			}
			return rest
		}
	}
	return ""
}

// buildStep turns a step's name into words.
func buildStep(name string) (doing string, step, steps int) {
	if strings.HasPrefix(name, "exporting ") {
		return "Packing the image", 0, 0
	}
	if m := buildStageRe.FindStringSubmatch(name); m != nil {
		step, _ = strconv.Atoi(m[1])
		steps, _ = strconv.Atoi(m[2])
		name = m[3]
	} else if m := buildNamedRe.FindStringSubmatch(name); m != nil {
		if m[1] == "internal" || m[1] == "auth" {
			return "Getting ready", 0, 0
		}
		name = m[2]
	}
	word, rest, _ := strings.Cut(name, " ")
	switch word {
	case "":
		return "", 0, 0
	case "FROM":
		image, _, _ := strings.Cut(buildFlagRe.ReplaceAllString(rest, ""), "@")
		image = strings.TrimPrefix(strings.TrimPrefix(image, "docker.io/"), "library/")
		doing = "Getting " + image
	case "RUN":
		doing = buildFlagRe.ReplaceAllString(strings.TrimSpace(rest), "")
	case "COPY", "ADD":
		doing = "Copying files"
	case "WORKDIR":
		doing = "Getting ready"
	default:
		doing = name
	}
	return shortDoing(doing), step, steps
}

func shortDoing(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " ")
	if r := []rune(s); len(r) > maxDoing {
		return string(r[:maxDoing-1]) + "…"
	}
	return s
}
