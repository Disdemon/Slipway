package failover_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/failover"
	"github.com/Disdemon/DokForge/internal/reconcile"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestInDocker takes a database with data in it through all that happens to
// one with a second copy: it gets one, its main copy is killed, the copies
// change places, a keeper and a copy are lost for good and replaced, and it
// runs alone again. Every row it said was saved must be there at the end.
//
// One Docker network stands for the private network between the servers, and
// containers for the servers. It needs Docker and the docker command, so it
// runs only with DOKFORGE_FAILOVER_TESTS=1, as in a CI job of its own.
func TestInDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_FAILOVER_TESTS") != "1" {
		t.Skip("set DOKFORGE_FAILOVER_TESTS=1 to run databases in Docker")
	}
	for _, c := range []struct{ version, codename, volume string }{
		{"15", "bookworm", "/var/lib/postgresql/data"},
		{"18", "trixie", "/var/lib/postgresql"},
	} {
		t.Run(c.version, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
			defer cancel()
			dc, err := docker.NewFromEnv()
			if err != nil {
				t.Fatal(err)
			}
			image := failover.Image(c.version, c.codename)
			agent := &reconcile.Workloads{Runtime: dc, Log: slog.Default(), PullTimeout: 15 * time.Minute, Desired: func() reconcile.Desired { return reconcile.Desired{} }}
			if err := agent.EnsureImage(ctx, image, ""); err != nil {
				t.Fatal(err)
			}
			base, _ := failover.BaseImage(image)
			r := &rig{t: t, ctx: ctx, id: "dokforge-failover-" + c.version, inserted: map[int]bool{}}
			r.docker("network", "create", r.id)
			t.Cleanup(r.clean)
			c1 := failover.Cluster{Workload: "shop-db", Service: "db", Domain: "shop.internal", Image: image, KeeperImage: image,
				Copies: []int{1, 2}, ReplicationPassword: "replicationreplicationreplication", StatusPassword: "statusstatusstatus"}
			db := workload.Spec{Name: "shop-db", Image: base, Command: []string{"postgres", "-c", "work_mem=9MB", "-c", "max_connections=150"},
				Env:     map[string]string{"POSTGRES_USER": "app", "POSTGRES_PASSWORD": "secret", "POSTGRES_DB": "app"},
				Volumes: []workload.Volume{{Name: "shop-db-data", Path: c.volume}}}
			r.run(c1, db)
		})
	}
}

type rig struct {
	t        *testing.T
	ctx      context.Context
	id       string
	next     int
	inserted map[int]bool
	started  []string
}

func (r *rig) logf(format string, args ...any) {
	r.t.Helper()
	r.t.Logf(time.Now().Format("15:04:05 ")+format, args...)
}

func (r *rig) try(stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(r.ctx, "docker", args...)
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err != nil {
		err = fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(out.String()))
	}
	return strings.TrimSpace(out.String()), err
}

func (r *rig) docker(args ...string) string {
	r.t.Helper()
	out, err := r.try("", args...)
	if err != nil {
		r.fatal("%v", err)
	}
	return out
}

func (r *rig) fatal(format string, args ...any) {
	r.t.Helper()
	for _, name := range r.started {
		out, _ := r.try("", "logs", "--tail", "40", name)
		r.t.Logf("--- %s\n%s", name, out)
	}
	r.t.Fatalf(format, args...)
}

func (r *rig) clean() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	r.ctx = ctx
	for _, name := range r.started {
		_, _ = r.try("", "rm", "-f", "-v", name)
	}
	if out, err := r.try("", "volume", "ls", "-q", "--filter", "name="+r.id+"-"); err == nil && out != "" {
		_, _ = r.try("", append([]string{"volume", "rm", "-f"}, strings.Fields(out)...)...)
	}
	_, _ = r.try("", "network", "rm", r.id)
}

// start runs a workload on a pretend server, reached as service, as the
// agent does.
func (r *rig) start(server, service string, w workload.Spec) string {
	r.t.Helper()
	if err := w.Validate(); err != nil {
		r.fatal("%s: %v", w.Name, err)
	}
	name := r.id + "-" + server + "-" + w.Name
	_, _ = r.try("", "rm", "-f", "-v", name)
	args := []string{"create", "--name", name, "--network", r.id, "--network-alias", service + ".shop.internal"}
	for k, v := range w.Env {
		args = append(args, "-e", k+"="+v)
	}
	for _, v := range w.Volumes {
		args = append(args, "-v", r.id+"-"+server+"-"+v.Name+":"+v.Path)
	}
	cmd := w.Command
	if len(w.Entrypoint) > 0 {
		args = append(args, "--entrypoint", w.Entrypoint[0])
		cmd = append(append([]string{}, w.Entrypoint[1:]...), cmd...)
	}
	r.docker(append(append(args, w.Image), cmd...)...)
	for _, f := range w.Files {
		p := filepath.Join(r.t.TempDir(), "file")
		if err := os.WriteFile(p, []byte(w.Env[f.Variable]), 0o644); err != nil { //nolint:gosec // read by the container's user
			r.fatal("%v", err)
		}
		r.docker("cp", p, name+":"+f.Path)
	}
	r.docker("start", name)
	r.started = append(r.started, name)
	return name
}

func (r *rig) until(what string, wait time.Duration, ok func() error) time.Duration {
	r.t.Helper()
	began := time.Now()
	for {
		err := ok()
		if err == nil {
			took := time.Since(began).Round(100 * time.Millisecond)
			r.logf("%s after %s", what, took)
			return took
		}
		if time.Since(began) > wait || r.ctx.Err() != nil {
			r.fatal("%s: not within %s: %v", what, wait, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// sql asks the database under the name apps use, or host.
func (r *rig) sql(client, host, query string) (string, error) {
	return r.try("", "exec", "-e", "PGPASSWORD=secret", "-e", "PGCONNECT_TIMEOUT=4", client, "timeout", "12",
		"psql", "-X", "-h", host+".shop.internal", "-U", "app", "-d", "app", "-v", "ON_ERROR_STOP=1", "-Atqc", query)
}

// write saves one more row, and notes it once the database said it did.
func (r *rig) write(client string) error {
	r.next++
	n := r.next
	_, err := r.sql(client, "db", "INSERT INTO kept VALUES ("+strconv.Itoa(n)+")")
	if err == nil {
		r.inserted[n] = true
	}
	return err
}

func (r *rig) check(client, when string) {
	r.t.Helper()
	out, err := r.sql(client, "db", "SELECT n FROM kept")
	if err != nil {
		r.fatal("%s: %v", when, err)
	}
	have := map[string]bool{}
	for _, l := range strings.Fields(out) {
		have[l] = true
	}
	for n := range r.inserted {
		if !have[strconv.Itoa(n)] {
			r.fatal("%s: row %d is gone, which the database had said was saved", when, n)
		}
	}
	r.logf("%s: all %d rows are there", when, len(r.inserted))
}

// members are what the copy in a container says of all.
func (r *rig) members(container string) (map[string][2]string, error) {
	ip, err := r.try("", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", container)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Get("http://" + ip + ":" + strconv.Itoa(failover.StatusPort) + "/cluster")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var c struct {
		Members []struct{ Name, Role, State string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&c); err != nil {
		return nil, err
	}
	out := map[string][2]string{}
	for _, m := range c.Members {
		out[m.Name] = [2]string{m.Role, m.State}
	}
	return out, nil
}

func (r *rig) inStep(container, leader, second string) func() error {
	return func() error {
		m, err := r.members(container)
		if err != nil {
			return err
		}
		if m[leader][0] != "leader" || m[second] != [2]string{"sync_standby", "streaming"} {
			return fmt.Errorf("%v", m)
		}
		return nil
	}
}

func (r *rig) order(container string, command []string, input string) {
	r.t.Helper()
	if out, err := r.try(input, append([]string{"exec", "-i", container}, command...)...); err != nil {
		r.fatal("%v", err)
	} else if out != "" {
		r.logf("%s", out)
	}
}

func (r *rig) copy(c failover.Cluster, db workload.Spec, server string, n int) string {
	r.t.Helper()
	w, err := c.Copy(db, n)
	if err != nil {
		r.fatal("%v", err)
	}
	return r.start(server, failover.CopyName(c.Service, n), w)
}

func (r *rig) run(c failover.Cluster, db workload.Spec) {
	t := r.t
	t.Helper()
	// The database as it was, with data and settings of its own.
	plain := r.start("s1", "db", db)
	r.until("the database answers", 2*time.Minute, func() error {
		_, err := r.sql(plain, "db", "CREATE TABLE IF NOT EXISTS kept (n int PRIMARY KEY)")
		return err
	})
	for range 20 {
		if err := r.write(plain); err != nil {
			r.fatal("%v", err)
		}
	}
	look := r.docker(append([]string{"exec", plain}, failover.Look...)...)
	if base, _ := failover.BaseImage(c.Image); !strings.HasSuffix(look, "\n0") || !strings.HasSuffix(base, "-"+strings.Fields(look)[0]) {
		r.fatal("look: %q", look)
	}

	var keepers [failover.Keepers]string
	for n := range keepers {
		keepers[n] = r.start("s"+strconv.Itoa(n+1), failover.KeeperName("db", n+1), c.Keeper(n+1, 1, false))
	}
	r.until("the keepers agree", 2*time.Minute, func() error {
		_, err := r.try("", append([]string{"exec", keepers[0]}, failover.KeepersReady...)...)
		return err
	})
	r.order(plain, failover.Prepare, failover.PrepareSQL(c.ReplicationPassword))
	r.order(plain, failover.Prepare, failover.PrepareSQL(c.ReplicationPassword)) // a second time does no harm

	// It starts again as the first copy.
	r.docker("stop", plain)
	r.docker("rm", plain)
	one := r.copy(c, db, "s1", 1)
	proxy := r.start("s4", "db", c.Proxy(false))
	client := keepers[2] // has psql, and is not one of the copies
	r.until("the database is back as the first copy", 2*time.Minute, func() error { return r.write(client) })
	r.check(client, "as the first copy")
	for setting, want := range map[string]string{"work_mem": "9MB", "max_connections": "150"} {
		if got, err := r.sql(client, "db", "SHOW "+setting); err != nil || got != want {
			r.fatal("%s is %q, %v; want %s", setting, got, err, want)
		}
	}
	two := r.copy(c, db, "s2", 2)
	r.until("the second copy is in step", 4*time.Minute, r.inStep(one, "db-copy-1", "db-copy-2"))
	if err := r.write(client); err != nil {
		r.fatal("%v", err)
	}

	// Its server is lost.
	r.docker("kill", one)
	took := r.until("writes go on after the main copy was killed", 2*time.Minute, func() error { return r.write(client) })
	if took > 75*time.Second {
		t.Errorf("it took %s to take over", took)
	}
	r.check(client, "after the main copy was killed")
	r.docker("start", one)
	r.until("the old main copy follows the new one", 3*time.Minute, r.inStep(two, "db-copy-2", "db-copy-1"))

	// By hand, back to the first.
	r.order(two, failover.Switch("db-copy-2", "db-copy-1"), "")
	r.until("writes go on after changing places", time.Minute, func() error { return r.write(client) })
	r.until("the copies changed places", 2*time.Minute, r.inStep(one, "db-copy-1", "db-copy-2"))
	r.check(client, "after changing places")

	// A server with a copy and a vote is gone for good.
	r.docker("rm", "-f", "-v", two)
	r.docker("rm", "-f", "-v", keepers[1])
	r.until("the main copy goes on alone", 2*time.Minute, func() error { return r.write(client) })
	c.Copies = []int{1, 3}
	r.docker("rm", "-f", proxy)
	r.start("s4", "db", c.Proxy(false))
	fourth := r.start("s5", failover.KeeperName("db", 2), c.Keeper(2, 2, true))
	r.until("the new keeper has its vote", 2*time.Minute, func() error {
		_, err := r.try("", append([]string{"exec", fourth}, failover.KeepersReady...)...)
		return err
	})
	three := r.copy(c, db, "s5", 3)
	r.until("the new second copy is in step", 4*time.Minute, r.inStep(one, "db-copy-1", "db-copy-3"))
	r.until("writes go on with the new second copy", time.Minute, func() error { return r.write(client) })
	r.check(client, "with a new second copy")
	r.order(one, failover.Again("shop-db", "db-copy-3"), "")
	time.Sleep(5 * time.Second)
	r.until("the second copy was made again", 4*time.Minute, r.inStep(one, "db-copy-1", "db-copy-3"))

	// Off again, while the other copy cannot be told to stop: it must not
	// take over when the main one goes.
	r.order(one, failover.Pause, "")
	r.docker("stop", one)
	r.docker("rm", one)
	time.Sleep(45 * time.Second)
	if m, err := r.members(three); err != nil || m["db-copy-3"][0] == "leader" {
		r.fatal("the other copy took over: %v, %v", m, err)
	}
	alone := r.start("s1", "db-alone", failover.Off(db))
	r.until("the database runs alone", 2*time.Minute, func() error {
		_, err := r.sql(alone, "db-alone", "INSERT INTO kept VALUES (1000000)")
		return err
	})
	out, err := r.sql(alone, "db-alone", "SELECT count(*) FROM kept WHERE n < 1000000")
	if err != nil || out != strconv.Itoa(len(r.inserted)) {
		r.logf("%s rows, %d were said to be saved", out, len(r.inserted))
		if n, _ := strconv.Atoi(out); err != nil || n < len(r.inserted) {
			r.fatal("alone: %s rows, %v", out, err)
		}
	}
	for query, want := range map[string]string{
		"SELECT count(*) FROM pg_replication_slots": "0", "SHOW synchronous_standby_names": "",
		"SELECT pg_is_in_recovery()": "f", "SHOW work_mem": "9MB", "SHOW max_connections": "150",
	} {
		if got, err := r.sql(alone, "db-alone", query); err != nil || got != want {
			r.fatal("alone, %s: %q, %v; want %q", query, got, err, want)
		}
	}
}
