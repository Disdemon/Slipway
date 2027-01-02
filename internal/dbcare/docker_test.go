package dbcare_test

import (
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/backup"
	"github.com/Disdemon/DokForge/internal/dbcare"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/state"
)

// TestCareInDocker changes passwords, makes look-only logins and moves data
// from an older version to a newer one, with real databases of both. It needs
// Docker, so it runs only with DOKFORGE_DOCKER_TESTS=1, as in CI.
func TestCareInDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run databases in Docker")
	}
	dc, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	// Not 127.0.0.1, where the server answers that only sets MongoDB up.
	mongo := `mongosh --quiet --host "$(hostname)" -u "$U" -p "$P" --authenticationDatabase admin app --eval `
	for _, c := range []struct {
		engine, from, to string
		// client runs statements as $U with $P, over the network.
		client      string
		ready, make string
		write, read string
	}{{
		engine: state.EnginePostgres, from: "15-alpine", to: "18",
		// Postgres asks for no password on 127.0.0.1.
		client: `PGPASSWORD="$P" psql -h "$(hostname)" -U "$U" -d app -v ON_ERROR_STOP=1 -Atc `, ready: `'SELECT 1'`,
		make: `"CREATE TABLE pets (id serial PRIMARY KEY, name text); INSERT INTO pets (name) VALUES ('rex'), ('tom');
			CREATE ROLE clerk LOGIN PASSWORD 'clerk'; ALTER TABLE pets OWNER TO clerk; CREATE EXTENSION pg_trgm; ALTER DATABASE app SET timezone = 'Asia/Tokyo'"
PGPASSWORD="$P" psql -h "$(hostname)" -U "$U" -d app -Atc 'CREATE DATABASE "Second one"'`,
		write: `"INSERT INTO pets (name) VALUES ('late')"`, read: `"SELECT string_agg(name, ',' ORDER BY id) FROM pets"`,
	}, {
		engine: state.EngineMySQL, from: "8.0", to: "8.4",
		client: `MYSQL_PWD="$P" mysql -h127.0.0.1 -u"$U" -N app -e `, ready: `'SELECT 1'`,
		make: `"CREATE TABLE pets (id int AUTO_INCREMENT PRIMARY KEY, name text); INSERT INTO pets (name) VALUES ('rex'), ('tom');
			CREATE VIEW names AS SELECT name FROM pets"`,
		write: `"INSERT INTO pets (name) VALUES ('late')"`, read: `"SELECT group_concat(name ORDER BY id) FROM pets"`,
	}, {
		engine: state.EngineMariaDB, from: "10.11", to: "11.8",
		client: `MYSQL_PWD="$P" mariadb -h127.0.0.1 -u"$U" -N app -e `, ready: `'SELECT 1'`,
		make: `"CREATE TABLE pets (id int AUTO_INCREMENT PRIMARY KEY, name text); INSERT INTO pets (name) VALUES ('rex'), ('tom');
			CREATE VIEW names AS SELECT name FROM pets"`,
		write: `"INSERT INTO pets (name) VALUES ('late')"`, read: `"SELECT group_concat(name ORDER BY id) FROM pets"`,
	}, {
		engine: state.EngineRedis, from: "7.2-alpine", to: "8.2",
		client: `REDISCLI_AUTH="$P" redis-cli -e `, ready: `ping`, make: `rpush pets rex tom`, write: `rpush pets late`, read: `lrange pets 0 -1 | paste -sd,`,
	}, {
		engine: state.EngineMongoDB, from: "8",
		client: mongo, ready: `'if (!db.hello().isWritablePrimary) throw new Error("not primary")'`,
		make: `'db.pets.insertMany([{ name: "rex" }, { name: "tom" }])'`, write: `'db.pets.insertOne({ name: "late" })'`,
		read: `'print(db.pets.find().toArray().map((p) => p.name).join(","))'`,
	}} {
		t.Run(c.engine, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
			t.Cleanup(cancel)
			secrets := state.Database{Engine: c.engine}.NewPasswords()
			start := func(name, version string) string {
				t.Helper()
				db, err := state.Database{Engine: c.engine, Version: version}.Normalized()
				if err != nil {
					t.Fatal(err)
				}
				env := []string{}
				for k, v := range db.DefaultEnv("db") {
					env = append(env, k+"="+v)
				}
				for _, k := range db.Secrets() {
					v := secrets[k]
					if v == "" {
						v = strings.Repeat("ab", 32) // Mongo's own key
					}
					env = append(env, k+"="+v)
				}
				if err := dc.PullImage(ctx, db.Image()); err != nil {
					t.Fatal(err)
				}
				id, err := dc.CreateContainer(ctx, "dokforge-test-care-"+name+"-"+c.engine, docker.ContainerConfig{Image: db.Image(), Cmd: db.Command(), Env: env,
					HostConfig: docker.HostConfig{RestartPolicy: docker.RestartPolicy{Name: "unless-stopped"}}})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = dc.RemoveContainer(context.Background(), id) })
				if err := dc.StartContainer(ctx, id); err != nil {
					t.Fatal(err)
				}
				return id
			}
			// tell runs a command the way dokd does: in a session, with its
			// input on standard input.
			tell := func(id string, cmd dbcare.Command) (int, string) {
				t.Helper()
				x, err := dc.StartInteractive(ctx, id, docker.InteractiveOptions{Cmd: cmd.Args})
				if err != nil {
					t.Fatal(err)
				}
				defer x.Close()
				if _, err := io.WriteString(x, cmd.Input); err != nil {
					t.Fatal(err)
				}
				if err := x.CloseInput(); err != nil {
					t.Fatal(err)
				}
				out, err := io.ReadAll(x)
				if err != nil {
					t.Fatal(err)
				}
				code, err := x.Wait(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return code, strings.TrimSpace(string(out))
			}
			must := func(what, id string, cmd dbcare.Command) string {
				t.Helper()
				code, out := tell(id, cmd)
				if code != 0 {
					t.Fatalf("%s: exit %d: %s", what, code, out)
				}
				return out
			}
			as := func(id, user, password, what string) (int, string) {
				t.Helper()
				return tell(id, dbcare.Command{Args: []string{"sh", "-c", "IFS= read -r U; IFS= read -r P; exec 2>&1; " + c.client + what}, Input: user + "\n" + password + "\n"})
			}
			key := state.Database{Engine: c.engine}.PasswordSecret()
			awaken := func(id string) {
				t.Helper()
				for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(time.Second) {
					code, out := as(id, user(c.engine), secrets[key], c.ready)
					if code == 0 {
						return
					}
					if time.Now().After(deadline) {
						logs, _ := dc.Logs(ctx, id, docker.LogOptions{Tail: 60})
						t.Fatalf("never ready: %s\n%s", out, logs)
					}
				}
			}
			old := start("old", c.from)
			awaken(old)
			if code, out := as(old, user(c.engine), secrets[key], c.make); code != 0 {
				t.Fatalf("exit %d: %s", code, out)
			}

			// A new password holds, the old one does not, and the way back works.
			fresh := state.Database{Engine: c.engine}.NewPasswords()
			if cmd, ok := dbcare.SetPasswords(c.engine, user(c.engine), fresh); ok {
				must("change the password", old, cmd)
				if code, out := as(old, user(c.engine), fresh[key], c.read); code != 0 || !strings.Contains(out, "rex") {
					t.Errorf("with the new password: exit %d: %s", code, out)
				}
				if code, _ := as(old, user(c.engine), secrets[key], c.read); code == 0 {
					t.Error("the old password still works")
				}
				back, _ := dbcare.SetPasswords(c.engine, user(c.engine), secrets)
				must("change it back", old, dbcare.SignedIn(back, fresh))
				if code, out := as(old, user(c.engine), secrets[key], c.read); code != 0 {
					t.Errorf("changed back: exit %d: %s", code, out)
				}
			}

			if dbcare.HasLogins(c.engine) {
				const pw = "l00kOnly"
				must("add a login", old, dbcare.AddLogin(c.engine, "app", "anna_readonly", pw))
				if code, out := as(old, "anna_readonly", pw, c.read); code != 0 || !strings.Contains(out, "rex") {
					t.Errorf("a look-only login reads: exit %d: %s", code, out)
				}
				if code, out := as(old, "anna_readonly", pw, c.write); code == 0 {
					t.Errorf("a look-only login wrote: %s", out)
				}
				has := func() bool {
					return slices.Contains(dbcare.ParseLogins(must("list logins", old, dbcare.ListLogins(c.engine)), "app"), dbcare.Login{Name: "anna_readonly", LookOnly: true})
				}
				if !has() {
					t.Error("the login is not listed")
				}
				if c.engine == state.EngineMongoDB {
					must("remove a login", old, dbcare.RemoveLogin(c.engine, "anna_readonly"))
					if code, _ := as(old, "anna_readonly", pw, c.read); code == 0 || has() {
						t.Error("the login is still there")
					}
				}
			}
			if !dbcare.CanUpgrade(c.engine) {
				return
			}

			next := start("next", c.to)
			awaken(next)
			seen, err := dc.InspectContainer(ctx, old)
			if err != nil {
				t.Fatal(err)
			}
			port := state.Database{Engine: c.engine}.Port()
			writes := dbcare.ParseWrites(must("pause writes", old, dbcare.Pause(c.engine)))
			if code, out := as(old, user(c.engine), secrets[key], c.write); code == 0 && !strings.Contains(out, "NOREPLICAS") {
				t.Errorf("wrote although paused: %s", out)
			}
			// Twice: a second try finds what the first one left.
			for range 2 {
				must("copy", next, dbcare.Copy(c.engine, seen.IP("bridge"), port))
			}
			count, input, ok := backup.CountCommand(c.engine)
			if !ok {
				t.Fatal("cannot be counted")
			}
			here, err := backup.ParseCounts(must("count", old, dbcare.Command{Args: count, Input: input}))
			if err != nil {
				t.Fatal(err)
			}
			there, err := backup.ParseCounts(must("count the copy", next, dbcare.Command{Args: count, Input: input}))
			if err != nil {
				t.Fatal(err)
			}
			if err := backup.SameCounts(c.engine, here, there, true); err != nil || here.GetRows() == 0 {
				t.Errorf("counts %v and %v: %v", here, there, err)
			}
			if now := dbcare.ParseWrites(must("look for writes", old, dbcare.Writes(c.engine))); now != writes || now == "" {
				t.Errorf("writes %q, then %q", writes, now)
			}
			if code, out := as(next, user(c.engine), secrets[key], c.read); code != 0 || !strings.Contains(out, "rex,tom") {
				t.Errorf("the copy has: exit %d: %s", code, out)
			}
			if dbcare.HasLogins(c.engine) {
				if code, out := as(next, "anna_readonly", "l00kOnly", c.read); code != 0 {
					t.Errorf("the look-only login did not come along: exit %d: %s", code, out)
				}
				must("remove a login", next, dbcare.RemoveLogin(c.engine, "anna_readonly"))
				if code, _ := as(next, "anna_readonly", "l00kOnly", c.read); code == 0 {
					t.Error("the removed login still works")
				}
			}
			for name, id := range map[string]string{"the copy": next, "the old one, resumed": old} {
				if id == old {
					must("resume writes", old, dbcare.Resume(c.engine))
				}
				if code, out := as(id, user(c.engine), secrets[key], c.write); code != 0 {
					t.Errorf("%s takes no writes: exit %d: %s", name, code, out)
				}
			}
			// With nothing at the address it says so, and does not hang.
			if code, out := tell(next, dbcare.Copy(c.engine, "127.0.0.1", 1)); code != dbcare.Unread && code != dbcare.Unwritten {
				t.Errorf("nothing at the address: exit %d: %s", code, out)
			}
		})
	}
}

func user(engine string) string {
	if engine == state.EngineRedis {
		return "default"
	}
	return "app"
}
