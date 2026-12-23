package state

import (
	"strings"
	"testing"
)

func TestBuildDoing(t *testing.T) {
	start := "Building github.com/acme/shop at 0123\n#1 [internal] load build definition from Dockerfile\n#1 DONE 0.1s\n"
	install := start + "#5 [build 1/6] FROM docker.io/library/node:22-alpine@sha256:abc\n#5 resolve docker.io/library/node:22 done\n#5 sha256:aa 3.1MB / 40MB 0.4s\n"
	npm := install + "#5 DONE 3.0s\n#8 [build 4/6] RUN --mount=type=cache,target=/root/.npm npm ci --omit=dev\n#8 1.204 added 212 packages\n"
	for _, tt := range []struct {
		name, log, doing string
		step, steps      int
	}{
		{"nothing yet", "", "", 0, 0},
		{"started", "Building github.com/acme/shop at 0123\n", "Getting ready", 0, 0},
		{"uploaded", "Building uploaded source ab\nFetching the uploaded source\n", "Getting the code", 0, 0},
		{"definition", "#1 [internal] load build definition from Dockerfile\n", "Getting ready", 0, 0},
		{"base image", install, "Getting node:22-alpine", 1, 6},
		{"a command and its output", npm, "npm ci --omit=dev", 4, 6},
		{"two at once: the one that spoke last", npm + "#9 [assets 2/3] COPY . .\n#8 2.0 more\n", "npm ci --omit=dev", 4, 6},
		{"the next has begun", npm + "#8 DONE 9s\n#9 [build 5/6] COPY . .\n", "Copying files", 5, 6},
		{"between steps", npm + "#8 DONE 9s\n", "npm ci --omit=dev", 4, 6},
		{"only one stage", "#4 [2/3] RUN make\n", "make", 2, 3},
		{"exporting", npm + "#12 exporting to docker image format\n#12 exporting layers 1.0s\n", "Packing the image", 0, 0},
		{"pushing", npm + "\nPushing 10.90.0.1:5000/shop:1\n", "Storing the image", 0, 0},
		{"named by a frontend", "#7 [install] bun install\n#7 0.2 ok\n", "bun install", 0, 0},
		{"its name is cut off", "#8 1.2 added\n#8 1.3 more\n", "", 0, 0},
		{"a stage that is none", "#8 [a b] echo 1/2\n", "echo 1/2", 0, 0},
	} {
		if doing, step, steps := buildDoing(tt.log); doing != tt.doing || step != tt.step || steps != tt.steps {
			t.Errorf("%s: %q %d/%d, want %q %d/%d", tt.name, doing, step, steps, tt.doing, tt.step, tt.steps)
		}
	}
	doing, _, _ := buildDoing("#4 [2/3] RUN echo \x1b[31m" + strings.Repeat("é", 200) + "\n")
	if n := len([]rune(doing)); n != maxDoing || strings.ContainsRune(doing, '\x1b') || !strings.HasSuffix(doing, "é…") {
		t.Errorf("a long command became %q", doing)
	}
}
