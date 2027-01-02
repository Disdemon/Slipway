package dbdata

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/pgtest"
)

func TestPostgresHealth(t *testing.T) {
	ctx := context.Background()
	app, err := pgx.Connect(ctx, pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close(ctx)
	cfg := app.Config().Copy()
	cfg.Database = "postgres"
	main, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer main.Close(ctx)
	run := func(ctx context.Context, cmd []string, input string) (string, error) {
		if cmd[7] == "postgres" {
			return fakePsql(main)(ctx, cmd, input)
		}
		return fakePsql(app)(ctx, cmd, input)
	}
	if _, err := app.Exec(ctx, `CREATE TABLE orders (id int, email text); INSERT INTO orders SELECT i, 'x' FROM generate_series(1, 2000) i; ANALYZE orders`); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := app.Exec(ctx, "/* orders */ SELECT count(*) FROM orders WHERE email = 'ann@example.com'"); err != nil {
			t.Fatal(err)
		}
	}
	// Somebody forgot to end a transaction.
	left, err := pgx.ConnectConfig(ctx, app.Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer left.Close(ctx)
	if _, err := left.Exec(ctx, "BEGIN; SELECT 1; SELECT pg_sleep(0)"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Exec(ctx, "SELECT pg_sleep(1.2)"); err != nil {
		t.Fatal(err)
	}

	h, err := ReadHealth(ctx, run, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h.Version, "17") || h.Up == nil || h.Bytes == nil || *h.Bytes < 1<<20 || h.Connections == nil || *h.Connections < 1 ||
		h.MaxConnections == nil || *h.MaxConnections < 10 || h.CacheHits == nil || *h.CacheHits <= 0 || *h.CacheHits > 1 {
		t.Errorf("%+v", h)
	}
	if len(h.Largest) != 1 || h.Largest[0].Name != "orders" || *h.Largest[0].Rows != 2000 {
		t.Errorf("largest %+v", h.Largest)
	}
	idle := false
	for _, q := range h.Running {
		idle = idle || q.Idle && q.Seconds >= 1
	}
	if !idle {
		t.Errorf("an open transaction is not named: %+v", h.Running)
	}
	if os.Getenv("DOKFORGE_TEST_DATABASE_URL") != "" {
		return // That server may not count statements.
	}
	if !h.Queries.On || h.Queries.Since == nil {
		t.Fatalf("queries %+v", h.Queries)
	}
	found := false
	for _, q := range h.Queries.List {
		if strings.Contains(q.Text, "ann@example.com") || strings.Contains(q.Text, "pg_stat") {
			t.Errorf("not to be shown: %q", q.Text)
		}
		found = found || strings.Contains(q.Text, "FROM orders WHERE email = $1") && q.Calls == 3 && q.MeanMS > 0 && q.MaxMS >= q.MeanMS && q.TotalMS > q.MeanMS
	}
	if !found {
		t.Errorf("the query is missing: %+v", h.Queries.List)
	}
	// The app's database is left as it was.
	var n int
	if err := app.QueryRow(ctx, "SELECT count(*) FROM pg_extension WHERE extname = 'pg_stat_statements'").Scan(&n); err != nil || n != 0 {
		t.Errorf("the extension is in the app's database: %d, %v", n, err)
	}
}

func TestRedisHealth(t *testing.T) {
	run := func(_ context.Context, cmd []string, _ string) (string, error) {
		return answer(cmd, `{"info":"# Server\r\nredis_version:7.4.1\r\nuptime_in_seconds:90\r\nconnected_clients:4\r\nmaxclients:10000\r\nused_memory:1048576\r\nkeyspace_hits:90\r\nkeyspace_misses:10\r\n",`+
			`"slow":[[12000,"HGETALL","cart:991"],[18000,"hgetall","cart:12"],[90000,"EVAL","return 1"],[500000,"SAVE",""]]}`, 0, ""), nil
	}
	h, err := ReadHealth(context.Background(), run, "redis")
	if err != nil {
		t.Fatal(err)
	}
	if h.Version != "7.4.1" || *h.Up != 90 || *h.Connections != 3 || *h.Bytes != 1<<20 || *h.CacheHits != 0.9 || h.Running == nil || h.Largest == nil {
		t.Errorf("%+v", h)
	}
	l := h.Queries.List
	if len(l) != 2 || l[0].Text != "EVAL" || l[1].Text != "HGETALL cart:*" || l[1].Calls != 2 || l[1].MeanMS != 15 || l[1].MaxMS != 18 {
		t.Errorf("slow %+v", l)
	}
	// Lua writes an empty list as an object.
	none := func(_ context.Context, cmd []string, _ string) (string, error) {
		return answer(cmd, `{"info":"redis_version:7.4.1","slow":{}}`, 0, ""), nil
	}
	if h, err = ReadHealth(context.Background(), none, "redis"); err != nil || len(h.Queries.List) != 0 || h.CacheHits != nil {
		t.Errorf("empty: %+v, %v", h, err)
	}
}

func TestRanked(t *testing.T) {
	var l []QueryStat
	for i := range 100 {
		l = append(l, QueryStat{Text: strings.Repeat("x", i), MeanMS: float64(i), TotalMS: float64(1000 - i)})
	}
	got := ranked(l)
	if len(got) != 2*healthTop || got[0].TotalMS != 1000 || got[len(got)-1].MeanMS != 99 {
		t.Errorf("%d: first %+v, last %+v", len(got), got[0], got[len(got)-1])
	}
}
