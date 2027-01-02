package state

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestQueryStats(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	make := func(name, engine string) Service {
		svc, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: name}, ServiceOptions{Database: &Database{Engine: engine}}, t0)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	command := func(svc Service) string { return strings.Join(svc.Workload().Command, " ") }

	// A new PostgreSQL counts from the start, and stays that way.
	pg := make("db", "postgres")
	if !pg.QueryStats || command(pg) != "postgres -c shared_preload_libraries=pg_stat_statements" {
		t.Errorf("new: %v %q", pg.QueryStats, command(pg))
	}
	if pg = make("db", "postgres"); !pg.QueryStats {
		t.Error("saving it again turned it off")
	}
	gen := generation(t, s, "n1")
	pg, change, err := s.SetQueryStats(ctx, "shop", "", "db", false, t0)
	if err != nil || pg.QueryStats || len(pg.Workload().Command) != 0 || !slices.Equal(change.Nodes, []string{"n1"}) || generation(t, s, "n1") != gen+1 {
		t.Errorf("off: %+v %+v %v", pg.QueryStats, change, err)
	}
	if pg = make("db", "postgres"); pg.QueryStats {
		t.Error("saving it turned it on again")
	}
	// Nothing changes, so nothing restarts.
	if _, change, err = s.SetQueryStats(ctx, "shop", "", "db", false, t0); err != nil || len(change.Nodes) != 0 {
		t.Errorf("off twice: %+v %v", change, err)
	}
	// With the log shipped and a public port, the flags come last.
	pg.QueryStats, pg.PITR = true, &PITRSettings{Keep: 7}
	if c := pg.Workload().Command; len(c) != 3 || !strings.HasSuffix(c[2], "-c shared_preload_libraries=pg_stat_statements") || !strings.Contains(c[2], "archive_mode=on") {
		t.Errorf("with recovery: %q", c)
	}
	pg.PITR, pg.Spec.Command = nil, []string{"postgres", "-c", "shared_preload_libraries=timescaledb"}
	if c := command(pg); strings.Contains(c, "pg_stat") {
		t.Errorf("its own libraries are replaced: %q", c)
	}

	maria := make("maria", "mariadb")
	if maria.QueryStats || len(maria.Workload().Command) != 0 {
		t.Errorf("mariadb: %+v", maria.Workload().Command)
	}
	if maria, _, err = s.SetQueryStats(ctx, "shop", "", "maria", true, t0); err != nil || command(maria) != "mariadbd --performance-schema=ON" {
		t.Errorf("mariadb on: %q %v", command(maria), err)
	}
	make("cache", "redis")
	if _, _, err := s.SetQueryStats(ctx, "shop", "", "cache", true, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("redis: %v", err)
	}
}
