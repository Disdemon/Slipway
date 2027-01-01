package backup

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/state"
)

// TestEnginesInDocker runs each database the way DokForge does, in Docker,
// and backs it up and restores it with the commands above. It needs
// Docker, so it runs only with DOKFORGE_DOCKER_TESTS=1, as in CI.
func TestEnginesInDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run databases in Docker")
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
	// Not 127.0.0.1, where the server answers that only sets MongoDB up.
	mongo := `mongosh --quiet --host "$(hostname)" -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin app --eval `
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
			id, sh, waitReady := startEngine(t, ctx, dc, c.engine, c.ready)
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

// startEngine starts a database as DokForge does. sh runs a shell command in
// its container and returns its output.
func startEngine(t *testing.T, ctx context.Context, dc *docker.Client, engine, ready string) (id string, sh func(string) (string, error), waitReady func()) {
	t.Helper()
	db, err := state.Database{Engine: engine}.Normalized()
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
	// Restarted when it exits, as DokForge's containers are: on its
	// first start MongoDB may find its port still taken by the
	// temporary server its image makes the root user with.
	id, err = dc.CreateContainer(ctx, "dokforge-test-"+engine, docker.ContainerConfig{Image: db.Image(), Cmd: db.Command(), Env: env,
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
	sh = func(cmd string) (string, error) {
		var out, errOut bytes.Buffer
		code, err := dc.Exec(ctx, id, []string{"sh", "-c", cmd}, nil, &out, &errOut)
		if err == nil && code != 0 {
			err = fmt.Errorf("exit %d: %s", code, strings.TrimSpace(errOut.String()+out.String()))
		}
		return strings.TrimSpace(out.String()), err
	}
	waitReady = func() {
		t.Helper()
		deadline := time.Now().Add(3 * time.Minute)
		for {
			_, err := sh(ready)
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
	return id, sh, waitReady
}

// TestEveryDatabaseInDocker backs up a server with three databases, one with a
// name that needs care, loses them, and restores them.
func TestEveryDatabaseInDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run databases in Docker")
	}
	dc, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	const pg = `PGPASSWORD="$POSTGRES_PASSWORD" psql -X -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -U "$POSTGRES_USER" -d `
	const my = `mysql --protocol=tcp -h127.0.0.1 -uroot -p"$MYSQL_ROOT_PASSWORD" -N -e `
	const maria = `mariadb --protocol=tcp -h127.0.0.1 -uroot -p"$MARIADB_ROOT_PASSWORD" -N -e `
	myWrite := "'CREATE DATABASE stats; CREATE DATABASE `it is-here`; CREATE TABLE stats.t (n INT); CREATE TABLE `it is-here`.t (n INT); " +
		"INSERT INTO stats.t VALUES (1), (2); INSERT INTO `it is-here`.t VALUES (7)'"
	myWipe := "'DROP DATABASE stats; DROP DATABASE `it is-here`'"
	myRead := "'SELECT (SELECT COUNT(*) FROM stats.t), (SELECT n FROM `it is-here`.t)'"
	for _, c := range []struct {
		engine, ready, write, wipe, read, want string
	}{{
		engine: state.EnginePostgres, ready: pg + `"$POSTGRES_DB" -c 'SELECT 1'`,
		// A user that may read one of them, and is gone when it is restored.
		write: pg + `"$POSTGRES_DB" -c 'CREATE DATABASE stats' -c 'CREATE DATABASE "it is-here"' -c 'CREATE ROLE anna' && ` +
			pg + `stats -c 'CREATE TABLE t AS SELECT generate_series(1, 2) n' -c 'GRANT SELECT ON t TO anna' && ` + pg + `'it is-here' -c 'CREATE TABLE t AS SELECT 7 n'`,
		wipe: pg + `"$POSTGRES_DB" -c 'DROP DATABASE stats' -c 'DROP DATABASE "it is-here"' -c 'DROP ROLE anna'`,
		read: pg + `stats -c 'SELECT count(*) FROM t' && ` + pg + `'it is-here' -c 'SELECT n FROM t'`, want: "2 7",
	}, {
		engine: state.EngineMySQL, ready: my + `'SELECT 1'`, write: my + myWrite, wipe: my + myWipe, read: my + myRead, want: "2 7",
	}, {
		engine: state.EngineMariaDB, ready: maria + `'SELECT 1'`, write: maria + myWrite, wipe: maria + myWipe, read: maria + myRead, want: "2 7",
	}} {
		t.Run(c.engine, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			id, sh, waitReady := startEngine(t, ctx, dc, c.engine, c.ready)
			waitReady()
			if _, err := sh(c.write); err != nil {
				t.Fatalf("write: %v", err)
			}
			r := &Runner{Docker: dc, TempDir: t.TempDir()}
			r.defaults()
			f, err := os.CreateTemp(r.TempDir, "test-*")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			names, note, err := r.dump(ctx, id, c.engine, f)
			if err != nil || len(names) != 3 || note != "" {
				t.Fatalf("dump: %q %q %v", names, note, err)
			}
			before, err := r.count(ctx, id, c.engine)
			if err != nil || before.GetObjects() != 2 || before.GetRows() != 3 {
				t.Fatalf("counted %v, %v", before, err)
			}
			if _, err := sh(c.wipe); err != nil {
				t.Fatalf("wipe: %v", err)
			}
			plain, err := os.CreateTemp(r.TempDir, "test-*")
			if err != nil {
				t.Fatal(err)
			}
			defer plain.Close()
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			zr, err := gzip.NewReader(f)
			if err != nil {
				t.Fatal(err)
			}
			size, err := io.Copy(plain, zr)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := plain.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			note, err = r.load(ctx, id, c.engine, plain, size)
			if err != nil || (note != "") != (c.engine == state.EnginePostgres) {
				t.Fatalf("restore: %q %v", note, err)
			}
			got, err := sh(c.read)
			if err != nil || strings.Join(strings.Fields(got), " ") != c.want {
				t.Fatalf("after the restore: %q, %v", got, err)
			}
			if after, err := r.count(ctx, id, c.engine); err != nil || after.GetObjects() != 2 || after.GetRows() != 3 {
				t.Fatalf("counted %v, %v", after, err)
			}
		})
	}
}
