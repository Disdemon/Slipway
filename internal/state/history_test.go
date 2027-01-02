package state

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/workload"
)

// numbers lists one table's rows of a service.
func numbers(t *testing.T, s *PostgresStore, table, serviceID string) []int {
	t.Helper()
	rows, err := s.pool.Query(ctx, "SELECT number FROM "+table+" WHERE service_id = $1 ORDER BY number", serviceID)
	if err != nil {
		t.Fatal(err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func span(from, to int) (out []int) {
	for n := from; n <= to; n++ {
		out = append(out, n)
	}
	return out
}

func TestPruneHistory(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, _, err := s.SetBuilder(ctx, "n1", &BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	put := func(name string) Service {
		t.Helper()
		svc, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "nginx:1"}, ServiceOptions{}, t0)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	web, few, copied, calm := put("web"), put("few"), put("copied"), put("calm")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := t0.Add(400 * 24 * time.Hour)
	old := now.Add(-100 * 24 * time.Hour)
	exec("DELETE FROM deploys")
	// 300 old builds and deploys of web, one for the other, and 40 of few.
	insert := func(id string, n int, at time.Time) {
		exec(`INSERT INTO deploys (service_id, number, spec, status, created_at, finished_at, pre_deploy_output)
			SELECT $1, n, jsonb_build_object('image', 'dokforge.local/' || $1 || ':' || n), 'succeeded', $3, $3, 'migrated' FROM generate_series(1, $2::int) n`, id, n, at)
		exec(`INSERT INTO builds (service_id, number, source, commit, branch, trigger, image, status, log, log_size, deploy, created_at, finished_at, node_id)
			SELECT $1, n, '{}', 'c' || n, 'main', 'push', 'dokforge.local/' || $1 || ':' || n, 'succeeded', 'built it', 8, n, $3, $3, 'n1' FROM generate_series(1, $2::int) n`, id, n, at)
		exec(`INSERT INTO diagnoses (service_id, number, subject, status, created_at, finished_at)
			SELECT $1, n, 'service', 'succeeded', $3, $3 FROM generate_series(1, $2::int) n`, id, n, at)
	}
	insert(web.ID, 300, old)
	insert(few.ID, 40, old)
	insert(calm.ID, 300, now.Add(-89*24*time.Hour))

	// What has to stay though it is old: what never finished, what a rollback
	// went back to, what another service runs, and what a scan is of.
	exec("UPDATE deploys SET status = 'pending', finished_at = NULL WHERE service_id = $1 AND number = 20", web.ID)
	exec("UPDATE deploys SET rollback_of = 30 WHERE service_id = $1 AND number = 290", web.ID)
	exec("UPDATE builds SET status = 'running', finished_at = NULL WHERE service_id = $1 AND number = 40", web.ID)
	exec("UPDATE services SET spec = jsonb_set(spec, '{image}', to_jsonb('dokforge.local/' || $2::text || ':50')) WHERE id = $1", copied.ID, web.ID)
	exec("INSERT INTO image_scans (service_id, deploy, image, tried_at) VALUES ($1, 60, 'x', $2)", web.ID, old)
	// Only three of the last hundred deploys succeeded, and seven before.
	exec("UPDATE deploys SET status = 'failed' WHERE service_id = $1 AND number NOT IN (20, 30, 71, 72, 73, 74, 75, 76, 77, 78, 298, 299, 300)", web.ID)
	// A newer build made an old deploy.
	exec("UPDATE builds SET deploy = 80 WHERE service_id = $1 AND number = 280", web.ID)
	exec("UPDATE diagnoses SET status = 'running', finished_at = NULL WHERE service_id = $1 AND number = 5", web.ID)
	plan := func(n int, status string) {
		exec(`INSERT INTO ai_plans (environment_id, service, diagnosis_number, status, created_at)
			SELECT environment_id, name, $2, $3, $4 FROM services WHERE id = $1`, web.ID, n, status, old)
	}
	plan(6, "proposed")
	for range 130 {
		plan(0, "succeeded")
	}
	exec("INSERT INTO orphaned_images (image, node_id) VALUES ('dokforge.local/gone:1', 'n1'), ('nginx:1', 'n1')")

	gone, err := s.PruneHistory(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	check := func(what string, got, want []int) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}
	keep := slices.Concat([]int{20, 30, 60}, span(72, 78), []int{80}, span(201, 300))
	check("web's deploys", numbers(t, s, "deploys", web.ID), keep)
	check("web's builds", numbers(t, s, "builds", web.ID), slices.Concat([]int{20, 30, 40, 50, 60}, span(72, 78), []int{80}, span(201, 300)))
	check("web's diagnoses", numbers(t, s, "diagnoses", web.ID), slices.Concat([]int{5, 6}, span(201, 300)))
	for _, table := range []string{"deploys", "builds", "diagnoses"} {
		check("few's "+table, numbers(t, s, table, few.ID), span(1, 40))
		check("calm's "+table, numbers(t, s, table, calm.ID), span(1, 300))
	}
	var plans, waiting int
	if err := s.pool.QueryRow(ctx, "SELECT count(*), count(*) FILTER (WHERE status = 'proposed') FROM ai_plans").Scan(&plans, &waiting); err != nil || plans != 101 || waiting != 1 {
		t.Errorf("%d plans, %d waiting, %v", plans, waiting, err)
	}
	if nodes, err := s.BuildNodes(ctx, []string{"dokforge.local/gone:1", "nginx:1", "dokforge.local/" + web.ID + ":50"}); err != nil || len(nodes) != 2 || nodes["dokforge.local/gone:1"] != "" {
		t.Errorf("where images are: %v %v", nodes, err)
	}
	// Logs go after 90 days, and say so.
	b, err := s.GetBuild(ctx, "shop", "", "few", 1)
	if err != nil || b.Log != logRemoved || b.LogSize != int64(len(logRemoved)) {
		t.Errorf("an old log: %q %d %v", b.Log, b.LogSize, err)
	}
	if b, err := s.GetBuild(ctx, "shop", "", "calm", 1); err != nil || b.Log != "built it" {
		t.Errorf("a newer log: %q %v", b.Log, err)
	}
	if out, err := s.GetPreDeployLog(ctx, "shop", "", "few", 40); err != nil || !strings.Contains(out.Output, "removed") {
		t.Errorf("an old pre-deploy log: %+v %v", out, err)
	}
	if gone["builds"] != 300-113 {
		t.Errorf("gone: %v", gone)
	}
	// A rollback still has where to go, and the numbers go on.
	if _, _, err := s.Rollback(ctx, "shop", "", "web", 78, now); err != nil {
		t.Errorf("rollback: %v", err)
	}
	if list := numbers(t, s, "deploys", web.ID); list[len(list)-1] != 301 {
		t.Errorf("the next deploy is #%d", list[len(list)-1])
	}
	// Nothing is left to do.
	if gone, err := s.PruneHistory(ctx, now); err != nil || len(gone) != 0 {
		t.Errorf("a second time: %v %v", gone, err)
	}
}
