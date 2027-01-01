package state

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestPublicTLSInDocker starts each database the way a public one runs,
// with its TLS on from a certificate DokForge made, and connects to it over
// TLS, trusting that certificate, and in plain text, as services in its
// environment do. It needs Docker, so it runs only with
// DOKFORGE_DOCKER_TESTS=1, as in CI.
func TestPublicTLSInDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run databases in Docker")
	}
	dc, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	const ca = "/tmp/dokforge-tls.crt"
	mongo := `mongosh --quiet --host 127.0.0.1 -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin app `
	for _, c := range []struct {
		engine string
		// plain succeeds without TLS once the database is ready; tls
		// prints want only over TLS.
		plain, tls, want string
	}{{
		engine: EnginePostgres,
		plain:  `PGPASSWORD="$POSTGRES_PASSWORD" psql "host=127.0.0.1 user=app dbname=app sslmode=disable" -tAc 'SELECT 1'`,
		tls:    `PGPASSWORD="$POSTGRES_PASSWORD" psql "host=127.0.0.1 user=app dbname=app sslmode=verify-ca sslrootcert=` + ca + `" -tAc 'SELECT ssl FROM pg_stat_ssl WHERE pid = pg_backend_pid()'`,
		want:   "t",
	}, {
		engine: EngineMySQL,
		// caching_sha2_password takes a password over plain text only
		// encrypted with the server's RSA key, as drivers ask for it.
		plain: `mysql -h127.0.0.1 -uapp -p"$MYSQL_PASSWORD" --ssl-mode=DISABLED --get-server-public-key -N -e 'SELECT 1'`,
		tls:   `mysql -h127.0.0.1 -uapp -p"$MYSQL_PASSWORD" --ssl-mode=VERIFY_CA --ssl-ca=` + ca + ` -N -e 'SELECT @@ssl_cert'`,
		want:  ca,
	}, {
		engine: EngineMariaDB,
		plain:  `mariadb -h127.0.0.1 -uapp -p"$MARIADB_PASSWORD" --skip-ssl -N -e 'SELECT 1'`,
		tls:    `mariadb -h127.0.0.1 -uapp -p"$MARIADB_PASSWORD" --ssl --ssl-ca=` + ca + ` --disable-ssl-verify-server-cert -N -e "SHOW SESSION STATUS LIKE 'Ssl_version'" | cut -f2 | cut -c1-3`,
		want:   "TLS",
	}, {
		engine: EngineMongoDB,
		// The image first runs a server of its own, without the replica set,
		// to make the user. It takes writes too, and then goes away.
		plain: mongo + `--eval 'const h = db.hello(); if (!h.isWritablePrimary || h.setName !== "rs0") throw new Error("not primary")'`,
		tls:   mongo + `--tls --tlsCAFile ` + ca + ` --tlsAllowInvalidHostnames --eval 'print(db.hello().isWritablePrimary)'`,
		want:  "true",
	}, {
		engine: EngineRedis,
		plain:  `REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli -h 127.0.0.1 PING`,
		tls:    `REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli -h 127.0.0.1 -p 6380 --tls --cacert ` + ca + ` PING`,
		want:   "PONG",
	}} {
		t.Run(c.engine, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			d, err := Database{Engine: c.engine}.Normalized()
			if err != nil {
				t.Fatal(err)
			}
			cert, key, err := newDatabaseCert("db.shop.internal", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			spec, err := databaseSpec(d, workload.Spec{Name: "db"}, "db-data")
			if err != nil {
				t.Fatal(err)
			}
			svc := Service{Project: "shop", Environment: DefaultEnvironment, Name: "db", Spec: spec, Database: &d,
				Public: &PublicAccess{Port: PublicPortMin, Cert: cert, key: key}}
			svc.Resolved = map[string]string{}
			for k, v := range spec.Env {
				if !strings.Contains(v, "${{") {
					svc.Resolved[k] = v
				}
			}
			for _, k := range d.Secrets() {
				svc.Resolved[k] = "s3cretS3cretS3cretS3cretS3cret" + k[:2]
			}
			w := svc.Workload()
			var env []string
			for k, v := range w.Env {
				env = append(env, k+"="+v)
			}
			if err := dc.PullImage(ctx, w.Image); err != nil {
				t.Fatal(err)
			}
			id, err := dc.CreateContainer(ctx, "dokforge-tls-test-"+c.engine, docker.ContainerConfig{Image: w.Image, Cmd: w.Command, Env: env})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = dc.RemoveContainer(context.Background(), id) })
			if err := dc.StartContainer(ctx, id); err != nil {
				t.Fatal(err)
			}
			sh := func(cmd string) (string, error) {
				var out, errOut bytes.Buffer
				code, err := dc.Exec(ctx, id, []string{"sh", "-c", cmd}, nil, &out, &errOut)
				if err == nil && code != 0 {
					err = fmt.Errorf("exit %d: %s", code, strings.TrimSpace(errOut.String()+out.String()))
				}
				return strings.TrimSpace(out.String()), err
			}
			deadline := time.Now().Add(3 * time.Minute)
			for {
				_, err := sh(c.plain)
				if err == nil {
					break
				}
				if time.Now().After(deadline) {
					logs, _ := dc.Logs(ctx, id, docker.LogOptions{Tail: 80})
					t.Fatalf("never ready in plain text: %v\n%s", err, logs)
				}
				time.Sleep(time.Second)
			}
			got, err := sh(c.tls)
			if err != nil || got != c.want {
				logs, _ := dc.Logs(ctx, id, docker.LogOptions{Tail: 40})
				t.Fatalf("over TLS: %q, %v\n%s", got, err, logs)
			}
		})
	}
}
