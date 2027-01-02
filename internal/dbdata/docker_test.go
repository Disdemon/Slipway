package dbdata

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/state"
)

// TestInDocker works through each kind of database with its own client, run
// the way the agent does. It needs Docker, so it runs only with
// DOKFORGE_DOCKER_TESTS=1, as in CI.
func TestInDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run databases in Docker")
	}
	dc, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	for _, engine := range []string{state.EnginePostgres, state.EngineMySQL, state.EngineMariaDB, state.EngineMongoDB, state.EngineRedis} {
		t.Run(engine, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			t.Cleanup(cancel)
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
			// As DokForge starts one that counts its statements.
			svc := state.Service{Project: "p", Environment: "production", Name: "db", Database: &db, QueryStats: true}
			svc.Spec.Command = db.Command()
			command := svc.Workload().Command
			id, err := dc.CreateContainer(ctx, "dokforge-test-data-"+engine, docker.ContainerConfig{Image: db.Image(), Cmd: command, Env: env})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = dc.RemoveContainer(context.Background(), id) })
			if err := dc.StartContainer(ctx, id); err != nil {
				t.Fatal(err)
			}
			run := func(ctx context.Context, cmd []string, input string) (string, error) {
				x, err := dc.StartInteractive(ctx, id, docker.InteractiveOptions{Cmd: cmd})
				if err != nil {
					return "", err
				}
				defer x.Close()
				if _, err := io.WriteString(x, input); err != nil {
					return "", err
				}
				if err := x.CloseInput(); err != nil {
					return "", err
				}
				out, err := io.ReadAll(x)
				return string(out), err
			}
			sh := func(cmd string) error {
				var out bytes.Buffer
				code, err := dc.Exec(ctx, id, []string{"sh", "-c", cmd}, nil, &out, &out)
				if err == nil && code != 0 {
					err = fmt.Errorf("exit %d: %s", code, out.String())
				}
				return err
			}
			// A database starts twice the first time: over TCP it answers
			// only once it is up for good.
			ready := map[string]string{
				state.EnginePostgres: `pg_isready -h 127.0.0.1 -U app`,
				state.EngineMySQL:    `mysqladmin -h 127.0.0.1 --protocol=TCP -uroot -p"$MYSQL_ROOT_PASSWORD" ping`,
				state.EngineMariaDB:  `mariadb-admin -h 127.0.0.1 --protocol=TCP -uroot -p"$MARIADB_ROOT_PASSWORD" ping`,
				// Not 127.0.0.1, where the server answers that only sets MongoDB up.
				state.EngineMongoDB: `mongosh --quiet --host "$(hostname)" -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin --eval 'if (!db.hello().isWritablePrimary) throw new Error("not primary")'`,
				state.EngineRedis:   `REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli ping | grep PONG`,
			}[engine]
			for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(time.Second) {
				err := sh(ready)
				if err == nil {
					break
				}
				// MongoDB's image now and then starts the real server before the
				// port of the one that sets it up is free, and ends. DokForge
				// starts a database that ended again, and so does this.
				if strings.Contains(err.Error(), "is not running") {
					_ = dc.StartContainer(ctx, id)
				}
				if time.Now().After(deadline) {
					logs, _ := dc.Logs(ctx, id, docker.LogOptions{Tail: 60})
					t.Fatalf("never ready: %v\n%s", err, logs)
				}
			}
			switch engine {
			case state.EngineMongoDB:
				mongoScenario(t, run, sh)
			case state.EngineRedis:
				redisScenario(t, run, sh)
			default:
				sqlScenario(t, run, engine)
				bigResult(t, run, engine)
			}
			healthScenario(t, run, sh, engine)
		})
	}
}

// bigResult asks for far more than is read: the answer is cut, soon.
func bigResult(t *testing.T, run Run, engine string) {
	start := time.Now()
	res, err := Query(context.Background(), run, engine,
		"SELECT x.b, REPEAT('x', 2000) FROM loose x, loose y, loose z, loose u", false)
	if err != nil || len(res) != 1 || !res[0].Truncated || len(res[0].Rows) != MaxResultRows {
		t.Errorf("a big result: %d results, %v", len(res), err)
	}
	if d := time.Since(start); d > Timeout {
		t.Errorf("a big result took %s", d)
	}
	slow := "SELECT SLEEP(60)"
	if engine == "postgres" {
		slow = "SELECT pg_sleep(60)"
	}
	start = time.Now()
	_, _ = Query(context.Background(), run, engine, slow, false)
	if d := time.Since(start); d > Timeout+10*time.Second {
		t.Errorf("a slow query ran for %s", d)
	}
	if engine == "postgres" {
		return
	}
	// MySQL's own limit is not for this one, so DokForge stops it. MariaDB's is,
	// and wakes a sleep without an error.
	start = time.Now()
	_, err = Query(context.Background(), run, engine, "DO SLEEP(60)", true)
	if d := time.Since(start); err == nil && engine == "mysql" || d > Timeout+10*time.Second {
		t.Errorf("a slow statement ran for %s: %v", d, err)
	}
	res, err = Query(context.Background(), run, engine, "SELECT COUNT(*) FROM information_schema.processlist WHERE info LIKE 'DO SLEEP%'", false)
	if err != nil || len(res) != 1 || len(res[0].Rows) != 1 || *res[0].Rows[0][0] != "0" {
		t.Errorf("a stopped statement still runs: %+v, %v", res, err)
	}
}

// healthScenario has something slow run, and finds it again.
func healthScenario(t *testing.T, run Run, sh func(string) error, engine string) {
	ctx := context.Background()
	want := "SLEEP"
	var err error
	switch engine {
	case state.EnginePostgres:
		want = "FROM loose x, loose y"
		_, err = Query(ctx, run, engine, "SELECT count(*) FROM loose x, loose y", false)
	case state.EngineMongoDB:
		want = "find pets {$where, age}"
		err = sh(`mongosh --quiet -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin app --eval '
			db.pets.find({ $where: "sleep(20) || true", age: { $gte: 0 } }).toArray()'`)
	case state.EngineRedis:
		want = "DEL"
		err = sh(`REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli CONFIG SET slowlog-log-slower-than 0 && REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli DEL cart:991`)
	default:
		_, err = Query(ctx, run, engine, "SELECT SLEEP(1) FROM loose LIMIT 1", false)
	}
	if err != nil {
		t.Fatal(err)
	}
	h, err := ReadHealth(ctx, run, engine)
	if err != nil {
		t.Fatal(err)
	}
	if h.Version == "" || h.Up == nil || h.Bytes == nil || *h.Bytes <= 0 || h.Connections == nil || h.MaxConnections == nil || *h.MaxConnections <= 0 {
		t.Errorf("health %+v", h)
	}
	if engine != state.EngineRedis && (len(h.Largest) == 0 || h.Largest[0].Bytes == nil) {
		t.Errorf("largest %+v", h.Largest)
	}
	if !h.Queries.On || !slices.ContainsFunc(h.Queries.List, func(q QueryStat) bool {
		return strings.Contains(q.Text, want) && q.Calls > 0 && q.TotalMS >= 0 && q.MaxMS >= q.MeanMS*0.99
	}) {
		t.Errorf("no %q among the statements: %+v", want, h.Queries)
	}
	for _, q := range h.Queries.List {
		if strings.Contains(q.Text, "pg_stat") || strings.Contains(q.Text, "dokforge") || strings.Contains(q.Text, "991") {
			t.Errorf("not the app's, or has values: %q", q.Text)
		}
	}
}

func mongoScenario(t *testing.T, run Run, sh func(string) error) {
	ctx := context.Background()
	if err := sh(`mongosh --quiet -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin app --eval '
		db.pets.insertMany(Array.from({ length: 60 }, (_, i) => ({ name: "pet \"" + i + "\"", age: i, tags: ["a"], nothing: null })));
		db.pets.insertOne({ name: "z".repeat(5000), extra: { deep: true }, at: new Date(0) })'`); err != nil {
		t.Fatal(err)
	}
	tables, err := Tables(ctx, run, "mongodb")
	if err != nil || len(tables) != 1 || tables[0].Schema != "app" || tables[0].Name != "pets" || tables[0].Rows == nil || *tables[0].Rows != 61 {
		t.Fatalf("collections %+v, %v", tables, err)
	}
	p, err := Rows(ctx, run, "mongodb", PageRequest{Schema: "app", Table: "pets", Sort: "age", Desc: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Rows) != PageRows || *p.Total != 61 || p.Next != "50" || p.Editable || p.Columns[0].Name != "_id" || len(*p.Rows[0][0]) != 24 ||
		*p.Rows[0][1] != `pet "59"` || *p.Rows[0][3] != `["a"]` || p.Rows[0][4] != nil {
		t.Errorf("page %+v", p)
	}
	p, err = Rows(ctx, run, "mongodb", PageRequest{Schema: "app", Table: "pets", Filter: &Filter{Value: `{"extra.deep": true}`}})
	if err != nil || len(p.Rows) != 1 || len(p.Cut) != 1 || *p.Rows[0][2] != `{"deep":true}` {
		t.Errorf("filtered %+v, %v", p, err)
	}
	var e *Error
	if _, err = Rows(ctx, run, "mongodb", PageRequest{Schema: "app", Table: "pets", Filter: &Filter{Value: `{"$nope": 1}`}}); !errors.As(err, &e) {
		t.Errorf("a bad operator: %v", err)
	}
	if _, err = Rows(ctx, run, "mongodb", PageRequest{Schema: "app", Table: "pets", Filter: &Filter{Value: `}); db.dropDatabase(); ({`}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a script: %v", err)
	}
}

func redisScenario(t *testing.T, run Run, sh func(string) error) {
	ctx := context.Background()
	if err := sh(`export REDISCLI_AUTH="$REDIS_PASSWORD"
		redis-cli SET 'user:1 "x"' "héllo" EX 900; redis-cli HSET cart:1 apples 3; redis-cli RPUSH jobs a b; redis-cli SADD tags t
		redis-cli ZADD scores 1.5 ann; redis-cli XADD events '*' kind start; redis-cli SETRANGE bytes 0 "$(printf '\377\001')"
		redis-cli -n 2 EVAL "for i = 1, 300 do redis.call('SET', 'k' .. i, i) end" 0`); err != nil {
		t.Fatal(err)
	}
	tables, err := Tables(ctx, run, "redis")
	if err != nil || len(tables) != 2 || tables[0].Name != "db0" || *tables[0].Rows != 7 || tables[1].Name != "db2" || *tables[1].Rows != 300 {
		t.Fatalf("databases %+v, %v", tables, err)
	}
	p, err := Rows(ctx, run, "redis", PageRequest{Table: "db0"})
	if err != nil || len(p.Rows) != 7 || p.Next != "" || *p.Total != 7 {
		t.Fatalf("keys %+v, %v", p, err)
	}
	got := map[string]string{}
	for _, r := range p.Rows {
		got[*r[0]] = *r[1] + " " + *r[3] + " " + *r[4]
	}
	for k, want := range map[string]string{`user:1 "x"`: "string 6 héllo", "cart:1": `hash 1 {"apples": "3"}`, "jobs": `list 2 ["a","b"]`,
		"tags": `set 1 ["t"]`, "scores": `zset 1 ["ann","1.5"]`} {
		if got[k] != want {
			t.Errorf("%s: %q, want %q", k, got[k], want)
		}
	}
	if !strings.HasPrefix(got["events"], "stream 1 ") {
		t.Errorf("events: %q", got["events"])
	}
	seen := 0
	for r := (PageRequest{Table: "db2"}); ; r.After = p.Next {
		if p, err = Rows(ctx, run, "redis", r); err != nil {
			t.Fatal(err)
		}
		seen += len(p.Rows)
		if p.Next == "" {
			break
		}
	}
	if seen != 300 {
		t.Errorf("read %d of 300 keys", seen)
	}
	if p, err = Rows(ctx, run, "redis", PageRequest{Table: "db2", Filter: &Filter{Value: "k30?"}}); err != nil || len(p.Rows) != 0 && p.Total != nil {
		t.Errorf("a pattern: %+v, %v", p, err)
	}
}
