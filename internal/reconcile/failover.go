package reconcile

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/failover"
	"github.com/Disdemon/DokForge/internal/workload"
)

// A database with a second copy on another server: its image, which each
// server makes, and how a copy does. See docs/adr/0109-database-failover.md.

// imageMaker is what making an image takes beside Runtime. *docker.Client
// implements it.
type imageMaker interface {
	WaitContainer(ctx context.Context, id string) (int, error)
	RemoveContainerVolumes(ctx context.Context, id string) error
	CommitContainer(ctx context.Context, containerID, target string, entrypoint, cmd []string) error
}

// makeFailoverImage makes the image of a database's copies from the official
// one, in a container that installs what they need.
func (w *Workloads) makeFailoverImage(ctx context.Context, image, base string) error {
	maker, ok := w.Runtime.(imageMaker)
	if !ok {
		return errors.New("this server cannot make images")
	}
	exists, err := w.Runtime.ImageExists(ctx, workload.NormalizeImage(base))
	if err != nil {
		return err
	}
	if !exists {
		if err := w.pull(ctx, workload.NormalizeImage(base)); err != nil {
			return err
		}
	}
	w.Log.Info("making image", "image", image, "from", base)
	name := "dokforge-make-" + strings.NewReplacer("/", "-", ":", "-", ".", "-").Replace(image)
	// What a stopped agent left.
	if err := maker.RemoveContainerVolumes(ctx, name); err != nil {
		return err
	}
	id, err := w.Runtime.CreateContainer(ctx, name, docker.ContainerConfig{
		Image: workload.NormalizeImage(base), User: "root",
		Entrypoint: []string{"bash", "-c"}, Cmd: []string{failover.Recipe()},
	})
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if err := maker.RemoveContainerVolumes(ctx, id); err != nil {
			w.Log.Warn("remove the container an image was made in", "container", short(id), "err", err)
		}
	}()
	if err := w.Runtime.StartContainer(ctx, id); err != nil {
		return err
	}
	code, err := maker.WaitContainer(ctx, id)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("installing Patroni and etcd in %s failed (exit code %d): %s", base, code, w.lastLine(ctx, id))
	}
	return maker.CommitContainer(ctx, id, image, []string{"docker-entrypoint.sh"}, []string{"postgres"})
}

// lastLine is the last thing a container wrote that is not empty.
func (w *Workloads) lastLine(ctx context.Context, id string) string {
	r, ok := w.Runtime.(LogReader)
	if !ok {
		return ""
	}
	out, err := r.Logs(ctx, id, docker.LogOptions{Tail: 20})
	if err != nil {
		return ""
	}
	for _, line := range slices.Backward(strings.Split(out, "\n")) {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

// copyWait is how long a copy may take to say how it does: all of a server's
// workloads wait for the answer.
const copyWait = 2 * time.Second

// askCopy asks Patroni in a container how its copy of the database does.
func askCopy(ctx context.Context, address string) *agentv1.DatabaseCopy {
	if address == "" {
		return &agentv1.DatabaseCopy{Error: "its container has no address yet"}
	}
	return askPatroni(ctx, "http://"+net.JoinHostPort(address, strconv.Itoa(failover.StatusPort)))
}

func askPatroni(ctx context.Context, base string) *agentv1.DatabaseCopy {
	ctx, cancel := context.WithTimeout(ctx, copyWait)
	defer cancel()
	out := &agentv1.DatabaseCopy{}
	var self struct {
		State    string `json:"state"`
		Follows  string `json:"replication_state"` // of one that is not the main one
		Timeline uint32 `json:"timeline"`
	}
	if _, err := patroniGet(ctx, base+"/patroni", &self); err != nil {
		out.Error = "Patroni does not answer: " + err.Error()
		return out
	}
	out.State, out.Timeline = cmp.Or(self.Follows, self.State), self.Timeline
	// Only this one says that it holds the vote too.
	if code, err := patroniGet(ctx, base+"/primary", nil); err == nil && code == http.StatusOK {
		out.Main = true
	}
	var cluster struct {
		Members []struct {
			Name  string `json:"name"`
			Role  string `json:"role"`
			State string `json:"state"`
			Lag   any    `json:"lag"` // a number, or "unknown"
		} `json:"members"`
	}
	if code, err := patroniGet(ctx, base+"/cluster", &cluster); err != nil || code != http.StatusOK {
		return out // the keepers do not answer
	}
	for _, m := range cluster.Members {
		behind := int64(0)
		if m.Role != "leader" {
			lag, ok := m.Lag.(float64)
			if behind = -1; ok {
				behind = about(int64(lag))
			}
		}
		out.Members = append(out.Members, &agentv1.DatabaseMember{Name: m.Name, Role: m.Role, State: m.State, BehindBytes: behind})
	}
	slices.SortFunc(out.Members, func(a, b *agentv1.DatabaseMember) int { return cmp.Compare(a.GetName(), b.GetName()) })
	return out
}

// about rounds how far a copy is behind, so that a busy database does not
// make for a new report every time: 0 below 16 MB, else a power of two.
func about(n int64) int64 {
	if n < 16<<20 {
		return 0
	}
	return 1 << (bits.Len64(uint64(n)) - 1)
}

func patroniGet(ctx context.Context, url string, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) {
			err = op.Err
		}
		return 0, err
	}
	defer resp.Body.Close()
	if out == nil {
		return resp.StatusCode, nil
	}
	return resp.StatusCode, json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}
