package build

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/docker"
)

// awayDocker does not answer before a moment.
type awayDocker struct {
	*fakeDocker
	back time.Time
}

var errNoDocker = errors.New("Cannot connect to the Docker daemon")

func (d awayDocker) ListContainers(ctx context.Context, l map[string]string) ([]docker.Container, error) {
	if time.Now().Before(d.back) {
		return nil, errNoDocker
	}
	return d.fakeDocker.ListContainers(ctx, l)
}

func (d awayDocker) Info(ctx context.Context) (docker.Info, error) {
	if time.Now().Before(d.back) {
		return docker.Info{}, errNoDocker
	}
	return d.fakeDocker.Info(ctx)
}

// slipd or Docker restarts while builds wait. They wait a little longer: each
// would fail for good, and need somebody to start it again.
func TestQueueOutlivesARestart(t *testing.T) {
	secrets := &agentv1.GetBuildSecretsResponse{GitToken: "ghp_x"}
	for name, away := range map[string]func(h *harness, back time.Time){
		"slipd is not connected": func(h *harness, back time.Time) {
			h.runner.Connected = func() bool { return !time.Now().Before(back) }
			h.runner.Secrets = func(context.Context, string, uint64) (*agentv1.GetBuildSecretsResponse, error) {
				if time.Now().Before(back) {
					return nil, errors.New("not connected to the control plane")
				}
				return secrets, nil
			}
		},
		"slipd goes while it is asked": func(h *harness, back time.Time) {
			h.runner.Secrets = func(context.Context, string, uint64) (*agentv1.GetBuildSecretsResponse, error) {
				if time.Now().Before(back) {
					return nil, status.Error(codes.Unavailable, "transport is closing")
				}
				return secrets, nil
			}
		},
		"Docker": func(h *harness, back time.Time) { h.runner.Docker = awayDocker{h.docker, back} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.runner.Interval, h.runner.RetryWait = 10*time.Millisecond, 10*time.Millisecond
			h.runner.Secrets = func(context.Context, string, uint64) (*agentv1.GetBuildSecretsResponse, error) { return secrets, nil }
			away(h, time.Now().Add(150*time.Millisecond))
			ds := &agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}}
			for i := range uint64(3) {
				j := job(i + 1)
				j.Private = true
				ds.Builds = append(ds.Builds, j)
			}
			h.set(ds)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			go h.runner.Run(ctx)
			for i := range uint64(3) {
				for h.status(t, i+1).GetState() != agentv1.BuildState_BUILD_STATE_SUCCEEDED {
					if ctx.Err() != nil || h.status(t, i+1).GetState() == agentv1.BuildState_BUILD_STATE_FAILED {
						t.Fatalf("build %d: %v", i+1, h.status(t, i+1))
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
		})
	}
}

// What slipd answers, and a Docker that says no, is not waited out.
func TestBuildFailsWithAnAnswer(t *testing.T) {
	h := newHarness(t)
	h.runner.RetryWait = time.Millisecond
	asked := 0
	h.runner.Secrets = func(context.Context, string, uint64) (*agentv1.GetBuildSecretsResponse, error) {
		asked++
		return nil, status.Error(codes.PermissionDenied, "not this server's build")
	}
	j := job(1)
	j.Private = true
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{j}})
	h.runner.Pass(t.Context())
	if st := h.status(t, 1); st.GetState() != agentv1.BuildState_BUILD_STATE_FAILED || !strings.Contains(st.GetMessage(), "not this server's build") || asked != 1 {
		t.Errorf("asked %d times: %v", asked, st)
	}

	h = newHarness(t)
	h.runner.RetryWait = time.Millisecond
	h.docker.createFails = errors.New("no space left on device")
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{job(1)}})
	h.runner.Pass(t.Context())
	if st := h.status(t, 1); st.GetState() != agentv1.BuildState_BUILD_STATE_FAILED || !strings.Contains(st.GetMessage(), "start BuildKit: no space left") {
		t.Errorf("%v", st)
	}

	// Nor does one wait for ever.
	h = newHarness(t)
	h.runner.RetryWait, h.runner.Patience = time.Millisecond, 20*time.Millisecond
	h.runner.Docker = awayDocker{h.docker, time.Now().Add(time.Hour)}
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{job(1)}})
	h.runner.Pass(t.Context())
	if st := h.status(t, 1); st.GetState() != agentv1.BuildState_BUILD_STATE_FAILED || !strings.Contains(st.GetLogTail(), "Docker does not answer. Waiting for it.") {
		t.Errorf("%v", st)
	}
}

// Docker restarts under a build, which ends BuildKit: it starts again, once.
func TestBuildAgainWhenCutOff(t *testing.T) {
	for _, stops := range []int{1, 2} {
		h := newHarness(t)
		h.runner.RetryWait = time.Millisecond
		build, runs := h.docker.buildctl, 0
		h.docker.buildctl = func(cmd []string, stdout, stderr io.Writer) int {
			if runs++; runs > stops {
				return build(cmd, stdout, stderr)
			}
			h.docker.mu.Lock()
			for id, c := range h.docker.containers {
				c.State = "exited"
				h.docker.containers[id] = c
			}
			h.docker.mu.Unlock()
			return 137
		}
		h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{job(1)}})
		h.runner.Pass(t.Context())
		want := agentv1.BuildState_BUILD_STATE_SUCCEEDED
		if stops == buildTries {
			want = agentv1.BuildState_BUILD_STATE_FAILED
		}
		if st := h.status(t, 1); st.GetState() != want || runs != 2 || !strings.Contains(st.GetLogTail(), "Docker ended this build") {
			t.Errorf("stopped %d times, ran %d times: %v", stops, runs, st)
		}
	}
	// A build that fails by itself fails at once.
	h := newHarness(t)
	runs := 0
	h.docker.buildctl = func([]string, io.Writer, io.Writer) int { runs++; return 1 }
	h.set(&agentv1.DesiredState{Builder: &agentv1.BuilderSettings{}, Builds: []*agentv1.Build{job(1)}})
	h.runner.Pass(t.Context())
	if st := h.status(t, 1); st.GetState() != agentv1.BuildState_BUILD_STATE_FAILED || runs != 1 {
		t.Errorf("ran %d times: %v", runs, st)
	}
}
