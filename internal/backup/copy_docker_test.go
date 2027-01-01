package backup

import (
	"bytes"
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

// TestCopyInDocker copies a database that an older image runs by itself, as
// other platforms do, into one of DokForge's. It needs Docker, so it runs only
// with DOKFORGE_DOCKER_TESTS=1, as in CI.
func TestCopyInDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run databases in Docker")
	}
	dc, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	const pw = `o"l\d#Pass word`
	// MySQL's own entrypoint fails on a password with a quote or a backslash.
	const mysqlPW = `old#Pass $word`
	mongo := func(user, pass string) string {
		// Not 127.0.0.1, where the server answers that only sets MongoDB up.
		return `mongosh --quiet --host "$(hostname)" -u "$` + user + `" -p "$` + pass + `" --authenticationDatabase admin app --eval `
	}("MONGO_INITDB_ROOT_USERNAME", "MONGO_INITDB_ROOT_PASSWORD")
	psql := `PGPASSWORD="$POSTGRES_PASSWORD" psql -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc `
	mysql := `mysql -h127.0.0.1 -uroot -p"$MYSQL_ROOT_PASSWORD" "$MYSQL_DATABASE" -N -e `
	maria := `mariadb -h127.0.0.1 -uroot -p"$MARIADB_ROOT_PASSWORD" "$MARIADB_DATABASE" -N -e `
	redis := `REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli `
	for _, c := range []struct {
		engine, image string
		env, cmd      []string
		src           Source
		// ready works once the database takes writes; other is a row that is
		// only here.
		ready, write, other, read string
		// more adds another database to the old one, and a user; readMore
		// reads it here, and said is what has to be said of it then.
		more, readMore string
		// hold has a transaction open on the table here, as an app that
		// already runs may, for longer than the copy waits.
		hold string
		said []string
	}{{
		engine: state.EnginePostgres, image: "postgres:16-alpine",
		env: []string{"POSTGRES_USER=shop", "POSTGRES_DB=shopdb", "POSTGRES_PASSWORD=" + pw}, src: Source{Port: 5432, Username: "shop", Database: "shopdb"},
		ready: psql + `'SELECT 1'`, write: psql + `"CREATE TABLE pets (name TEXT); INSERT INTO pets VALUES ('rex')"`,
		other: psql + `"CREATE TABLE pets (name TEXT); INSERT INTO pets VALUES ('tom')"`, read: psql + `'SELECT name FROM pets'`,
		more:     psql + `"CREATE ROLE anna LOGIN" && ` + psql + `"CREATE DATABASE \"stats-2\"" && PGPASSWORD="$POSTGRES_PASSWORD" psql -h 127.0.0.1 -U "$POSTGRES_USER" -d stats-2 -Atc "CREATE EXTENSION pg_trgm; CREATE TABLE seen (name TEXT); INSERT INTO seen VALUES ('bella')"`,
		hold:     psql + `'SELECT name FROM pets; SELECT pg_sleep(900)'`,
		readMore: `PGPASSWORD="$POSTGRES_PASSWORD" psql -U "$POSTGRES_USER" -d stats-2 -Atc 'SELECT name FROM seen'`, said: []string{"came along too: stats-2.", "anna"},
	}, {
		engine: state.EngineMySQL, image: "mysql:8.0",
		env: []string{"MYSQL_USER=shop", "MYSQL_DATABASE=shopdb", "MYSQL_PASSWORD=x", "MYSQL_ROOT_PASSWORD=" + mysqlPW}, src: Source{Port: 3306, Username: "root", Database: "shopdb"},
		ready: mysql + `'SELECT 1'`, write: mysql + `'CREATE TABLE pets (name TEXT); INSERT INTO pets VALUES ("rex")'`,
		other: mysql + `'CREATE TABLE pets (name TEXT); INSERT INTO pets VALUES ("tom")'`, read: mysql + `'SELECT name FROM pets' 2>/dev/null`,
		more:     mysql + "'CREATE USER anna; CREATE DATABASE `stats-2` COLLATE utf8mb4_bin; CREATE TABLE `stats-2`.seen (name TEXT); INSERT INTO `stats-2`.seen VALUES (\"bella\")'",
		hold:     mysql + `'START TRANSACTION; SELECT name FROM pets; SELECT SLEEP(900)'`,
		readMore: mysql + "'SELECT name FROM `stats-2`.seen' 2>/dev/null", said: []string{"came along too: stats-2.", "anna"},
	}, {
		engine: state.EngineMariaDB, image: "mariadb:10.11",
		env: []string{"MARIADB_USER=shop", "MARIADB_DATABASE=shopdb", "MARIADB_PASSWORD=x", "MARIADB_ROOT_PASSWORD=" + pw}, src: Source{Port: 3306, Username: "root", Database: "shopdb"},
		ready: maria + `'SELECT 1'`, write: maria + `'CREATE TABLE pets (name TEXT); INSERT INTO pets VALUES ("rex")'`,
		other: maria + `'CREATE TABLE pets (name TEXT); INSERT INTO pets VALUES ("tom")'`, read: maria + `'SELECT name FROM pets'`,
		more:     maria + "'CREATE USER anna; CREATE DATABASE `stats-2` COLLATE utf8mb4_bin; CREATE TABLE `stats-2`.seen (name TEXT); INSERT INTO `stats-2`.seen VALUES (\"bella\")'",
		hold:     maria + `'START TRANSACTION; SELECT name FROM pets; SELECT SLEEP(900)'`,
		readMore: maria + "'SELECT name FROM `stats-2`.seen'", said: []string{"came along too: stats-2.", "anna"},
	}, {
		engine: state.EngineMongoDB, image: "mongo:7",
		env: []string{"MONGO_INITDB_ROOT_USERNAME=shop", "MONGO_INITDB_ROOT_PASSWORD=" + pw}, src: Source{Port: 27017, Username: "shop"},
		ready: mongo + `'if (!db.hello().isWritablePrimary) throw new Error("not primary")'`, write: mongo + `'db.pets.insertOne({ name: "rex" })'`,
		other: mongo + `'db.pets.insertOne({ name: "tom" })'`, read: mongo + `'db.pets.find().forEach(p => print(p.name))'`,
		more:     mongo + `'db.getSiblingDB("stats-2").seen.insertOne({ name: "bella" }); db.getSiblingDB("admin").notes.insertOne({ name: "kept" }); db.createUser({ user: "anna", pwd: "x", roles: [] })'`,
		readMore: mongo + `'print(db.getSiblingDB("admin").notes.findOne().name === "kept" && db.getSiblingDB("stats-2").seen.findOne().name)'`, said: []string{"anna of app"},
	}, {
		engine: state.EngineRedis, image: "redis:7.2-alpine",
		env: []string{"REDIS_PASSWORD=" + pw}, cmd: []string{"sh", "-c", `exec redis-server --requirepass "$REDIS_PASSWORD"`}, src: Source{Port: 6379},
		ready: redis + `ping | grep -q PONG`, write: redis + `set pet rex`, other: redis + `set pet tom`, read: redis + `get pet`,
		more: redis + `acl setuser anna on nopass`, readMore: `echo bella`, said: []string{"anna"},
	}} {
		t.Run(c.engine, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			t.Cleanup(cancel)
			db, err := state.Database{Engine: c.engine}.Normalized()
			if err != nil {
				t.Fatal(err)
			}
			env := []string{}
			for k, v := range db.DefaultEnv("db") {
				if k == "POSTGRES_DB" || strings.HasSuffix(k, "_DATABASE") {
					v = "shopdb" // as a database that was moved in has it
				}
				env = append(env, k+"="+v)
			}
			for _, k := range db.Secrets() {
				env = append(env, k+"=s3cretS3cretS3cretS3cretS3cret"+k[:2])
			}
			start := func(name, image string, cmd, env []string) string {
				t.Helper()
				if err := dc.PullImage(ctx, image); err != nil {
					t.Fatal(err)
				}
				id, err := dc.CreateContainer(ctx, "dokforge-test-copy-"+name+"-"+c.engine, docker.ContainerConfig{Image: image, Cmd: cmd, Env: env,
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
			sh := func(id, cmd string) (string, error) {
				var out, errOut bytes.Buffer
				code, err := dc.Exec(ctx, id, []string{"sh", "-c", cmd}, nil, &out, &errOut)
				if err == nil && code != 0 {
					err = fmt.Errorf("exit %d: %s", code, strings.TrimSpace(errOut.String()+out.String()))
				}
				return strings.TrimSpace(out.String()), err
			}
			old, own := start("old", c.image, c.cmd, c.env), start("new", db.Image(), db.Command(), env)
			for _, id := range []string{old, own} {
				for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(time.Second) {
					_, err := sh(id, c.ready)
					if err == nil {
						break
					}
					if time.Now().After(deadline) {
						logs, _ := dc.Logs(ctx, id, docker.LogOptions{Tail: 60})
						t.Fatalf("never ready: %v\n%s", err, logs)
					}
				}
			}
			for _, x := range []struct{ id, cmd string }{{old, c.write}, {old, c.more}, {own, c.other}} {
				if _, err := sh(x.id, x.cmd); err != nil {
					t.Fatal(err)
				}
			}
			// The old one's address, as the new one sees it.
			seen, err := dc.InspectContainer(ctx, old)
			if err != nil {
				t.Fatal(err)
			}
			run := func(src Source) (int, string) {
				t.Helper()
				cmd, input, err := CopyCommand(c.engine, src)
				if err != nil {
					t.Fatal(err)
				}
				x, err := dc.StartInteractive(ctx, own, docker.InteractiveOptions{Cmd: cmd})
				if err != nil {
					t.Fatal(err)
				}
				defer x.Close()
				if _, err := io.WriteString(x, input); err != nil {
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
				return code, string(out)
			}
			src := c.src
			src.Host, src.Password = seen.IP("bridge"), "wrong"
			if code, out := run(src); code != CopyUnread {
				t.Errorf("with a wrong password: exit %d: %s", code, out)
			}
			if got, err := sh(own, c.read); err != nil || got != "tom" {
				t.Errorf("a failed copy changed something: %q %v", got, err)
			}
			src.Password = pw
			if c.engine == state.EngineMySQL {
				src.Password = mysqlPW
			}
			if src.Database != "" {
				code, out := run(src)
				notes, _ := CopySaid(out)
				if code != 0 || !strings.Contains(strings.Join(notes, " "), "others, which stay there: stats-2.") {
					t.Fatalf("one by name: exit %d: %s", code, out)
				}
				if got, err := sh(own, c.readMore); err == nil {
					t.Errorf("one by name: the other came along: %q", got)
				}
			}
			// The second time, all are there already.
			src.Database = ""
			for range 2 {
				held := make(chan error, 1)
				if c.hold != "" {
					go func() {
						_, err := sh(own, c.hold)
						held <- err
					}()
					time.Sleep(3 * time.Second)
				}
				code, out := run(src)
				if code != 0 {
					t.Fatalf("exit %d: %s", code, out)
				}
				if c.hold != "" {
					select {
					case err := <-held:
						if err == nil {
							t.Error("nothing ended the session that held the copy up")
						}
					case <-time.After(20 * time.Second):
						t.Error("the session that held the copy up is still there")
					}
				}
				if got, err := sh(own, c.read); err != nil || got != "rex" {
					t.Errorf("after the copy: %q %v", got, err)
				}
				if got, err := sh(own, c.readMore); err != nil || got != "bella" {
					t.Errorf("the other database: %q %v", got, err)
				}
				notes, _ := CopySaid(out)
				for _, want := range c.said {
					if !strings.Contains(strings.Join(notes, " "), want) {
						t.Errorf("it does not say %q: %q", want, out)
					}
				}
			}
			// It takes writes again, and nothing secret is left.
			if _, err := sh(own, c.ready); err != nil {
				t.Error(err)
			}
			if left, _ := sh(own, `ls /tmp | grep dokforge-copy`); left != "" {
				t.Errorf("left behind: %s", left)
			}
		})
	}
}
