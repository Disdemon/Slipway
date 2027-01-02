package build

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

func tokenOnly(context.Context, string, uint64) (*agentv1.GetBuildSecretsResponse, error) {
	return &agentv1.GetBuildSecretsResponse{GitToken: "tok"}, nil
}

const (
	npmToken = "npm_s3cret,with a comma"
	pemKey   = "-----BEGIN KEY-----\nAAAAB3NzaC1yc2E\n-----END KEY-----"
)

func testVars(context.Context, string, uint64) (*agentv1.GetBuildSecretsResponse, error) {
	return &agentv1.GetBuildSecretsResponse{
		Variables: []*agentv1.BuildVariable{
			{Name: "API_URL", Value: "https://api.example.com/?a=1,b=2 c"},
			{Name: "KEY", Value: pemKey, Secret: true},
			{Name: "NPM_TOKEN", Value: npmToken, Secret: true},
		},
		VariablesKey: "allkey",
		SecretsKey:   "secretkey",
		Missing:      []string{"SENTRY_AUTH"},
	}, nil
}

func builds(h *harness) (cmds []string, envs [][]string) {
	for i, c := range h.docker.execs {
		if len(c) > 1 && c[1] == "build" {
			cmds = append(cmds, strings.Join(c, " "))
			envs = append(envs, h.docker.envs[i])
		}
	}
	return cmds, envs
}

var wantEnv = []string{
	"DOKFORGE_BUILD_VAR_0=https://api.example.com/?a=1,b=2 c",
	"DOKFORGE_BUILD_VAR_1=" + pemKey,
	"DOKFORGE_BUILD_VAR_2=" + npmToken,
}

// A build that echoes its secrets, in pieces, as BuildKit's progress may.
func echoingBuild(cmd []string, stdout, stderr io.Writer) int {
	fmt.Fprint(stderr, "#5 [2/3] RUN cat /run/secrets/NPM_TOKEN\n#5 0.1 npm_s3cr")
	fmt.Fprint(stderr, "et,with a comma\n#5 0.2 AAAAB3NzaC1yc2E\n")
	fmt.Fprint(stderr, "#5 0.3 again npm_s3cret,with a comma")
	fmt.Fprint(stdout, "TAR:"+outputName(cmd))
	return 0
}

func TestDockerfileBuildGetsItsVariables(t *testing.T) {
	h := newHarness(t)
	h.runner.Secrets = testVars
	h.docker.buildctl = echoingBuild
	j := job(1)
	j.Variables = true
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{j}})
	h.runner.Pass(context.Background())

	st := h.status(t, 1)
	// dokd deploys a build with variables only when told it had them.
	if st.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED || !st.GetVariables() {
		t.Fatalf("status %v %q, variables %v", st.GetState(), st.GetMessage(), st.GetVariables())
	}
	cmds, envs := builds(h)
	if len(cmds) != 1 {
		t.Fatalf("builds %q", cmds)
	}
	// A plain variable is an argument; a secret is a mount, its value only
	// in buildctl's environment.
	for _, want := range []string{
		"--opt build-arg:API_URL=https://api.example.com/?a=1,b=2 c",
		"--secret id=KEY,env=DOKFORGE_BUILD_VAR_1",
		"--secret id=NPM_TOKEN,env=DOKFORGE_BUILD_VAR_2",
		"--opt add-hosts=dokforge-secretkey.invalid=127.0.0.1",
	} {
		if !strings.Contains(cmds[0], want) {
			t.Errorf("command lacks %q: %s", want, cmds[0])
		}
	}
	for _, leak := range []string{"npm_s3cret", "AAAAB3NzaC1yc2E"} {
		if strings.Contains(cmds[0], leak) {
			t.Errorf("a secret is on the command line: %s", cmds[0])
		}
		if strings.Contains(st.GetLogTail(), leak) {
			t.Errorf("a secret is in the log:\n%s", st.GetLogTail())
		}
	}
	if !slices.Equal(envs[0], wantEnv) {
		t.Errorf("env %q", envs[0])
	}
	for _, want := range []string{
		"Build variables: API_URL\n", "Build secrets: KEY, NPM_TOKEN\n",
		"Marked for the build but not set: SENTRY_AUTH\n", "#5 0.1 ********\n", "#5 0.3 again ********",
	} {
		if !strings.Contains(st.GetLogTail(), want) {
			t.Errorf("log lacks %q:\n%s", want, st.GetLogTail())
		}
	}
}

func TestFailedBuildMasksItsSecrets(t *testing.T) {
	h := newHarness(t)
	h.runner.Secrets = testVars
	h.docker.buildctl = func(_ []string, _, stderr io.Writer) int {
		fmt.Fprintf(stderr, "error: failed to solve: bad token %s\n", npmToken)
		return 1
	}
	j := job(1)
	j.Variables = true
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{j}})
	h.runner.Pass(context.Background())
	st := h.status(t, 1)
	if st.GetState() != agentv1.BuildState_BUILD_STATE_FAILED || !strings.Contains(st.GetMessage(), "bad token ********") {
		t.Fatalf("status %v %q", st.GetState(), st.GetMessage())
	}
	if strings.Contains(st.GetMessage()+st.GetLogTail(), "npm_s3cret") {
		t.Fatalf("a secret is in the log:\n%s", st.GetLogTail())
	}
}

func TestRailpackTakesEveryVariableAsASecret(t *testing.T) {
	h := newHarness(t)
	h.runner.Arch = "amd64"
	h.runner.Secrets = testVars
	h.docker.prepared = "railpack"
	h.docker.plan = `{"deploy":{"variables":{"PORT":"80"}}}`
	j := autoJob(1)
	j.Private, j.Variables = false, true
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{j}})
	h.runner.Pass(context.Background())
	if st := h.status(t, 1); st.GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED {
		t.Fatalf("status %v %q", st.GetState(), st.GetMessage())
	}
	cmds, envs := builds(h)
	if len(cmds) != 2 {
		t.Fatalf("builds %q", cmds)
	}
	secrets := " --secret id=API_URL,env=DOKFORGE_BUILD_VAR_0 --secret id=KEY,env=DOKFORGE_BUILD_VAR_1 --secret id=NPM_TOKEN,env=DOKFORGE_BUILD_VAR_2"
	for i, c := range cmds {
		if !strings.HasSuffix(c, secrets) || strings.Contains(c, "api.example.com") || strings.Contains(c, "npm_s3cret") {
			t.Errorf("build %d: %s", i, c)
		}
		if !slices.Equal(envs[i], wantEnv) {
			t.Errorf("build %d env %q", i, envs[i])
		}
	}
	if !strings.Contains(cmds[0], "--opt build-arg:DOKFORGE_VARIABLES=allkey") || !strings.Contains(cmds[1], "--opt build-arg:secrets-hash=allkey") {
		t.Errorf("the variables are not in the cache key: %q", cmds)
	}
}

func TestPrepareDockerfileTakesVariablesAsSecrets(t *testing.T) {
	df, err := prepareDockerfile("amd64", []string{"A", "B_2"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"RUN --mount=type=secret,id=A,env=A,required=true --mount=type=secret,id=B_2,env=B_2,required=true mkdir /out",
		"railpack prepare /app --env A --env B_2 --plan-out",
	} {
		if !strings.Contains(df, want) {
			t.Errorf("Dockerfile lacks %q:\n%s", want, df)
		}
	}
}

func TestBuildVariableNamesAreChecked(t *testing.T) {
	for _, name := range []string{"", "A B", "A,src=/etc/passwd", "1A", "A\nRUN x"} {
		if _, err := varsOf(&agentv1.GetBuildSecretsResponse{Variables: []*agentv1.BuildVariable{{Name: name}}}); err == nil {
			t.Errorf("%q was accepted", name)
		}
	}
}

func TestLogTailMasksLongLines(t *testing.T) {
	l := newLogTail(MaxLogTail)
	l.hide([]string{"hunter22"})
	// One line longer than is held back, with the secret across the cut.
	line := strings.Repeat("x", maxPending) + "hunter22" + strings.Repeat("y", 100)
	for i := 0; i < len(line); i += 7 {
		_, _ = l.Write([]byte(line[i:min(i+7, len(line))]))
	}
	l.flush()
	if tail, _ := l.snapshot(); strings.Contains(tail, "hunter22") || !strings.Contains(tail, masked) {
		t.Fatalf("the secret is in the log: ...%s", tail[len(tail)-200:])
	}
}

// The integration test trusts search to find a secret wherever it falls.
func TestSearch(t *testing.T) {
	long := strings.Repeat("x", 64<<10) + "needle" + strings.Repeat("y", 100)
	for name, r := range map[string]io.Reader{
		"whole":        strings.NewReader(long),
		"byte by byte": iotest.OneByteReader(strings.NewReader(long)),
	} {
		found := map[string]bool{}
		if err := search(r, []string{"needle", "absent"}, found); err != nil {
			t.Fatal(err)
		}
		if !found["needle"] || found["absent"] {
			t.Errorf("%s: found %v", name, found)
		}
	}
}

// A secret inside a variable is masked by itself, as the password of a
// database URL is.
func TestMaskedCoversReferencedSecrets(t *testing.T) {
	v, err := varsOf(&agentv1.GetBuildSecretsResponse{
		Variables: []*agentv1.BuildVariable{{Name: "DATABASE_URL", Value: "postgres://app:hunter22@db/app", Secret: true}},
		Mask:      []string{"hunter22", "abc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := v.masked(); !slices.Equal(got, []string{"postgres://app:hunter22@db/app", "hunter22"}) {
		t.Fatalf("masked %q", got)
	}
	for _, e := range v.env() {
		if strings.HasSuffix(e, "=hunter22") {
			t.Fatalf("the build is given what is only to be masked: %q", v.env())
		}
	}
}
