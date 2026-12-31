package backup

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/state"
)

// TestEnginesInDocker runs each database the way Slipway does, in Docker,
// and backs it up and restores it with the commands above. It needs
// Docker, so it runs only with SLIPWAY_DOCKER_TESTS=1, as in CI.
func TestEnginesInDocker(t *testing.T) {
	if os.Getenv("SLIPWAY_DOCKER_TESTS") != "1" {
		t.Skip("set SLIPWAY_DOCKER_TESTS=1 to run databases in Docker")
	}
	dc, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	type check struct {
		engine string
		// ready succeeds once the database takes writes.
		ready string
		// write stores a row, wipe loses it, and read prints it.
		write, wipe, read string
		want              string
	}
	mongo := `mongosh --quiet --host 127.0.0.1 -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin app --eval `
	maria := `mariadb -uroot -p"$MARIADB_ROOT_PASSWORD" "$MARIADB_DATABASE" -N -e `
	for _, c := range []check{{
		engine: state.EngineMongoDB,
		ready:  mongo + `'if (!db.hello().isWritablePrimary) throw new Error("not primary")'`,
		// A transaction works only in a replica set.
		write: mongo + `'const s = db.getMongo().startSession(); s.startTransaction(); s.getDatabase("app").pets.insertOne({ name: "rex" }); s.commitTransaction()'`,
		wipe:  mongo + `'db.pets.drop()'`,
		read:  mongo + `'db.pets.find().forEach(p => print(p.name))'`,
		want:  "rex",
	}, {
		engine: state.EngineMariaDB,
		// Over the network: the server its image sets the data up with, and then
		// stops, answers on the socket alone.
		ready: strings.Replace(maria, "mariadb ", "mariadb --protocol=tcp -h127.0.0.1 ", 1) + `'SELECT 1'`,
		write: maria + `'CREATE TABLE pets (name TEXT); INSERT INTO pets VALUES ("rex")'`,
		wipe:  maria + `'DROP TABLE pets'`,
		read:  maria + `'SELECT name FROM pets'`,
		want:  "rex",
	}} {
		t.Run(c.engine, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			db, err := state.Database{Engine: c.engine}.Normalized()
			if err != nil {
				t.Fatal(err)
			}
			if err := dc.PullImage(ctx, db.Image()); err != nil {
				t.Fatal(err)
			}
			var env []string
			for k, v := range db.DefaultEnv("db") {
				env = append(env, k+"="+v)
			}
			for _, k := range db.Secrets() {
				env = append(env, k+"=s3cretS3cretS3cretS3cretS3cret"+k[:2])
			}
			// Restarted when it exits, as Slipway's containers are: on its
			// first start MongoDB may find its port still taken by the
			// temporary server its image makes the root user with.
			id, err := dc.CreateContainer(ctx, "slipway-test-"+c.engine, docker.ContainerConfig{Image: db.Image(), Cmd: db.Command(), Env: env,
				HostConfig: docker.HostConfig{RestartPolicy: docker.RestartPolicy{Name: "unless-stopped"}}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = dc.RemoveContainer(context.Background(), id) })
			if err := dc.StartContainer(ctx, id); err != nil {
				t.Fatal(err)
			}
			// sh runs a shell command in the container and returns its
			// output.
			sh := func(cmd string) (string, error) {
				var out, errOut bytes.Buffer
				code, err := dc.Exec(ctx, id, []string{"sh", "-c", cmd}, nil, &out, &errOut)
				if err == nil && code != 0 {
					err = fmt.Errorf("exit %d: %s", code, strings.TrimSpace(errOut.String()+out.String()))
				}
				return strings.TrimSpace(out.String()), err
			}
			waitReady := func() {
				t.Helper()
				deadline := time.Now().Add(3 * time.Minute)
				for {
					_, err := sh(c.ready)
					if err == nil {
						return
					}
					if time.Now().After(deadline) {
						logs, _ := dc.Logs(ctx, id, docker.LogOptions{Tail: 80})
						t.Fatalf("never ready: %v\n%s", err, logs)
					}
					time.Sleep(time.Second)
				}
			}
			waitReady()
			if _, err := sh(c.write); err != nil {
				t.Fatalf("write: %v", err)
			}

			e := engines[c.engine]
			var dump, stderr bytes.Buffer
			code, err := dc.Exec(ctx, id, e.dump, nil, &dump, &stderr)
			if err != nil || code != 0 || dump.Len() == 0 {
				t.Fatalf("%s: exit %d, %v: %s", e.dumpName, code, err, stderr.String())
			}
			if _, err := sh(c.wipe); err != nil {
				t.Fatalf("wipe: %v", err)
			}
			if err := dc.CopyFile(ctx, id, e.restoreDir, e.restoreFile, int64(dump.Len()), bytes.NewReader(dump.Bytes())); err != nil {
				t.Fatal(err)
			}
			stderr.Reset()
			code, err = dc.Exec(ctx, id, e.restore, nil, &stderr, &stderr)
			if err != nil || code != 0 {
				t.Fatalf("%s: exit %d, %v: %s", e.restoreName, code, err, stderr.String())
			}
			if got, err := sh(c.read); err != nil || got != c.want {
				t.Fatalf("after the restore: %q, %v", got, err)
			}

			// It comes back after a restart, with its data.
			if err := dc.StopContainer(ctx, id, 30*time.Second); err != nil {
				t.Fatal(err)
			}
			if err := dc.StartContainer(ctx, id); err != nil {
				t.Fatal(err)
			}
			waitReady()
			if got, err := sh(c.read); err != nil || got != c.want {
				t.Fatalf("after a restart: %q, %v", got, err)
			}
		})
	}
}
