package controlplane

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/dbcare"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// careRig has shop/db on n1, Postgres 17, and web on n4, which uses it. What
// runs inside the databases is acted out.
type careRig struct {
	*copyRig
	told   []string // the service, and what it was told
	fails  string   // what fails, by a part of a line of told
	writes string   // what the database says was written so far
	broken string   // the image that does not start
	stuck  bool     // the helper does not go away
}

func newCareRig(t *testing.T) *careRig {
	t.Helper()
	g := &careRig{copyRig: newCopyRig(t), writes: "7"}
	g.cp.care.run = func(_ context.Context, service string, c dbcare.Command) (string, int, error) {
		script := strings.Join(c.Args, " ") + c.Input
		what := "?"
		for _, k := range [][2]string{{"ALTER SYSTEM SET", "pause"}, {"ALTER SYSTEM RESET", "resume"}, {"pg_dumpall", "copy"}, {"DOKFORGE_SQL", "count"},
			{"CREATE ROLE", "add login"}, {"DROP ROLE", "remove login"}, {"rolcanlogin", "list logins"}, {"ALTER ROLE", "password"}, {"SELECT 'writes '", "writes"}} {
			if strings.Contains(script, k[0]) {
				what = k[1]
				break
			}
		}
		line := service + " " + what
		g.told = append(g.told, line)
		if g.fails != "" && strings.Contains(line, g.fails) {
			return "nope", dbcare.Unwritten, nil
		}
		switch what {
		case "count":
			return "3 40\n", 0, nil
		case "pause", "writes":
			return "writes " + g.writes + "\n", 0, nil
		case "list logins":
			return "anna_readonly\nother\n", 0, nil
		}
		return "", 0, nil
	}
	if _, err := g.cp.SetEnv(context.Background(), "shop", "", "web", state.EnvChange{Env: map[string]string{"DATABASE_URL": "${{db.DATABASE_URL}}"}}); err != nil {
		t.Fatal(err)
	}
	g.run()
	return g
}

// run has the servers do as they are told, and dokd look after databases.
func (g *careRig) run() {
	g.t.Helper()
	for range 12 {
		for _, id := range []string{"n1", "n4"} {
			req := &agentv1.ReportStatusRequest{}
			doc := g.doc(id)
			for _, w := range doc.GetWorkloads() {
				st := &agentv1.WorkloadStatus{Name: w.GetName(), ContainerId: "c", SpecHash: workload.FromProto(w).Hash(),
					State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, Address: "10.99.1.7"}
				if g.broken != "" && strings.HasPrefix(w.GetImage(), g.broken) {
					st.State, st.SpecHash, st.FailedSpecHash, st.FailedMessage = agentv1.WorkloadState_WORKLOAD_STATE_FAILED, "", st.SpecHash, "it stopped"
					st.FailedDeploy = w.GetDeploy()
				}
				req.Workloads = append(req.Workloads, st)
			}
			for _, m := range doc.GetMoves() {
				if g.stuck {
					continue
				}
				req.Moves = append(req.Moves, &agentv1.MoveStatus{Workload: m.GetWorkload(), Number: m.GetNumber(), Id: m.GetId(), Step: m.GetStep(),
					State: agentv1.MoveState_MOVE_STATE_DONE})
			}
			g.report(id, req)
		}
		if err := g.cp.sweepCare(context.Background()); err != nil {
			g.t.Fatal(err)
		}
	}
}

func (g *careRig) start(to string, practice bool) {
	g.t.Helper()
	if _, err := g.cp.UpgradeDatabase(context.Background(), "shop", "", "db", to, practice); err != nil {
		g.t.Fatal(err)
	}
}

func (g *careRig) last() state.Upgrade {
	g.t.Helper()
	svc := g.db()
	if len(svc.Upgrades) == 0 {
		g.t.Fatal("no upgrade")
	}
	return svc.Upgrades[len(svc.Upgrades)-1]
}

func (g *careRig) names() []string {
	all, err := g.cp.store.ListServices(context.Background(), "shop", "")
	if err != nil {
		g.t.Fatal(err)
	}
	var out []string
	for _, s := range all {
		out = append(out, s.Name)
	}
	slices.Sort(out)
	return out
}

func (g *careRig) says(want ...string) {
	g.t.Helper()
	if !slices.Equal(g.told, want) {
		g.t.Errorf("told %q, not %q", g.told, want)
	}
	g.told = nil
}

func dataOf(svc state.Service) string { return svc.Spec.Volumes[0].Name }

func TestUpgradeDatabase(t *testing.T) {
	g := newCareRig(t)
	ctx := context.Background()
	before := g.db()
	if _, err := g.cp.UpgradeDatabase(ctx, "shop", "", "db", "18", false); err == nil || !strings.Contains(err.Error(), "practise") {
		t.Fatalf("moved without practice: %v", err)
	}

	g.start("18", true)
	if got := g.names(); !slices.Equal(got, []string{"db", "db-next", "web"}) {
		t.Fatalf("services %v", got)
	}
	// While it runs, nothing else may touch the database.
	if _, err := g.cp.SetEnv(ctx, "shop", "", "db", state.EnvChange{Env: before.Spec.Env, Secrets: map[string]*string{"X": new(string)}}); err == nil {
		t.Error("a deploy in the middle of it was allowed")
	}
	g.run()
	u := g.last()
	if !u.Practice || u.Status != state.UpgradeSucceeded || u.Objects != 3 || u.Rows != 40 || u.Cleanup != "" {
		t.Fatalf("practice %+v", u)
	}
	g.says("db-next copy", "db-next count", "db count")
	if svc := g.db(); svc.Deploy.Number != before.Deploy.Number || svc.Database.Version != "17" || !slices.Equal(g.names(), []string{"db", "web"}) {
		t.Fatalf("a practice changed the database: %+v, %v", svc.Deploy, g.names())
	}

	g.start("18", false)
	g.stuck = true // the helper still runs, on the same data
	g.run()
	if svc := g.db(); g.last().Status != state.UpgradeSwitching || svc.Database.Version != "17" {
		t.Fatalf("took the data over while the helper has it: %+v", g.last())
	}
	g.stuck = false
	g.run()
	svc := g.db()
	u = g.last()
	if u.Status != state.UpgradeSucceeded || svc.Database.Version != "18" || svc.Spec.Image != "postgres:18" || dataOf(svc) != "db-data-3" ||
		len(svc.Spec.Volumes) != 1 || svc.Spec.Volumes[0].Path != "/var/lib/postgresql" || u.Cleanup != state.CopyKept {
		t.Fatalf("after the move: %+v, %+v", u, svc.Spec)
	}
	g.says("db pause", "db-next copy", "db-next count", "db count", "db writes")
	if svc.Secrets["POSTGRES_PASSWORD"] != before.Secrets["POSTGRES_PASSWORD"] || svc.ID != before.ID {
		t.Error("the database is another one")
	}

	// Later deploys keep the new data.
	if _, err := g.cp.SetEnv(ctx, "shop", "", "db", state.EnvChange{Env: svc.Spec.Env, Secrets: map[string]*string{"EXTRA": &u.To}}); err != nil {
		t.Fatal(err)
	}
	g.run()
	if got := g.db(); dataOf(got) != "db-data-3" || len(got.Spec.Volumes) != 1 {
		t.Fatalf("a later deploy has volumes %+v", got.Spec.Volumes)
	}

	if _, err := g.cp.ReturnDatabaseUpgrade(ctx, "shop", "", "db"); err != nil {
		t.Fatal(err)
	}
	g.run()
	svc, u = g.db(), g.last()
	if u.Status != state.UpgradeReturned || svc.Database.Version != "17" || dataOf(svc) != dataOf(before) || u.LeftVolume() != "db-data-3" {
		t.Fatalf("after going back: %+v, %+v", u, svc.Spec)
	}
	g.says("db resume")

	if _, err := g.cp.CleanDatabaseUpgrade(ctx, "shop", "", "db"); err != nil {
		t.Fatal(err)
	}
	moves := g.doc("n1").GetMoves()
	if len(moves) != 1 || moves[0].GetStep() != agentv1.MoveStep_MOVE_STEP_CLEANUP || len(moves[0].GetVolumes()) != 2 ||
		!strings.HasSuffix(moves[0].GetVolumes()[0].GetVolume(), "-db-data-3") {
		t.Fatalf("clean up %v", moves)
	}
	g.run()
	if u := g.last(); u.Cleanup != "" {
		t.Fatalf("still there: %+v", u)
	}
	if _, err := g.cp.CleanDatabaseUpgrade(ctx, "shop", "", "db"); err == nil {
		t.Error("cleaned twice")
	}
}

// Whatever fails, the database has to be as it was and take writes.
func TestUpgradeDatabaseFails(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(g *careRig)
		want string
		told []string
	}{
		"copy":    {func(g *careRig) { g.fails = "copy" }, "Nope", []string{"db pause", "db-next copy", "db resume"}},
		"pausing": {func(g *careRig) { g.fails = "pause" }, "pause writes", []string{"db pause", "db resume"}},
		"written": {func(g *careRig) {
			run := g.cp.care.run
			g.cp.care.run = func(ctx context.Context, s string, c dbcare.Command) (string, int, error) {
				if strings.Contains(c.Args[2], "pg_dumpall") {
					g.writes = "8"
				}
				return run(ctx, s, c)
			}
		}, "Something was written", []string{"db pause", "db-next copy", "db-next count", "db count", "db writes", "db resume"}},
		"helper": {func(g *careRig) { g.broken = "postgres:18" }, "did not start: it stopped", nil},
	} {
		t.Run(name, func(t *testing.T) {
			g := newCareRig(t)
			g.start("18", true)
			g.run()
			g.told = nil
			before := g.db()
			c.do(g)
			g.start("18", false)
			g.run()
			u, svc := g.last(), g.db()
			if u.Status != state.UpgradeFailed || !strings.Contains(strings.ToLower(u.Message), strings.ToLower(c.want)) || u.Cleanup != "" {
				t.Errorf("upgrade %+v", u)
			}
			if svc.Deploy.Number != before.Deploy.Number || svc.Database.Version != "17" || !slices.Equal(g.names(), []string{"db", "web"}) {
				t.Errorf("the database changed: %+v, %v", svc.Database, g.names())
			}
			g.says(c.told...)
		})
	}
}

// The newer version may copy everything, and yet not start in the database's
// place: then the older one is back by itself.
func TestUpgradeDatabaseDoesNotStart(t *testing.T) {
	g := newCareRig(t)
	g.start("18", true)
	g.run()
	before := g.db()
	g.start("18", false)
	run := g.cp.care.run
	g.cp.care.run = func(ctx context.Context, s string, c dbcare.Command) (string, int, error) {
		if s == "db" && strings.Contains(c.Input, "'writes '") && !strings.Contains(c.Input, "ALTER SYSTEM") {
			g.broken = "postgres:18"
		}
		return run(ctx, s, c)
	}
	g.told = nil
	g.run()
	u, svc := g.last(), g.db()
	if u.Status != state.UpgradeFailed || !strings.Contains(u.Message, "did not start with the data") || svc.Database.Version != "17" || dataOf(svc) != dataOf(before) {
		t.Fatalf("upgrade %+v, volumes %+v", u, svc.Spec.Volumes)
	}
	if last := g.told[len(g.told)-1]; last != "db resume" {
		t.Errorf("told %v", g.told)
	}
}

func TestCancelDatabaseUpgrade(t *testing.T) {
	g := newCareRig(t)
	ctx := context.Background()
	g.start("18", true)
	if _, err := g.cp.CancelDatabaseUpgrade(ctx, "shop", "", "db"); err != nil {
		t.Fatal(err)
	}
	g.run()
	if u := g.last(); u.Status != state.UpgradeFailed || u.Message != "You cancelled it." || !slices.Equal(g.names(), []string{"db", "web"}) {
		t.Fatalf("%+v, %v", u, g.names())
	}
	g.says()
	if _, err := g.cp.CancelDatabaseUpgrade(ctx, "shop", "", "db"); !errors.Is(err, ErrConflict) {
		t.Errorf("cancelled nothing: %v", err)
	}

	// dokd that starts again in the middle of a copy undoes it.
	g.start("18", true)
	g.run()
	g.start("18", false)
	u := g.last()
	if _, ok, err := g.cp.store.StepUpgrade(ctx, g.db().ID, u.Number, state.UpgradeStarting, state.UpgradeStep{To: state.UpgradeCopying}, g.now); err != nil || !ok {
		t.Fatal(ok, err)
	}
	g.told = nil
	g.run()
	if u := g.last(); u.Status != state.UpgradeFailed || !strings.Contains(u.Message, "started again") {
		t.Fatalf("%+v", u)
	}
	g.says("db resume")
}

func TestUpgradeDatabaseRefuses(t *testing.T) {
	g := newCareRig(t)
	for to, want := range map[string]string{"16": "newer than 16", "17": "cannot go back", "": "which version", "x y": "must be a version"} {
		if _, err := g.cp.UpgradeDatabase(context.Background(), "shop", "", "db", to, true); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("to %q: %v", to, err)
		}
	}
	if _, err := g.cp.UpgradeDatabase(context.Background(), "shop", "", "web", "18", true); err == nil || !strings.Contains(err.Error(), "not a database") {
		t.Errorf("an app: %v", err)
	}
}

func TestChangeDatabasePassword(t *testing.T) {
	g := newCareRig(t)
	ctx := context.Background()
	before := g.db()
	old := before.Secrets["POSTGRES_PASSWORD"]
	if _, err := g.cp.PutService(ctx, "shop", "", workload.Spec{Name: "typed", Image: "nginx", Env: map[string]string{"URL": "postgresql://app:" + old + "@db/app"}},
		state.ServiceOptions{PinnedNode: "n4"}); err != nil {
		t.Fatal(err)
	}
	g.run()
	use, err := g.cp.PasswordUse(ctx, "shop", "", "db")
	if err != nil || !slices.Equal(use.Services, []string{"web"}) || !slices.Equal(use.Typed, []string{"typed"}) {
		t.Errorf("used by %+v, %v", use, err)
	}
	web, err := g.cp.store.GetService(ctx, "shop", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	g.fails = "password"
	if _, err := g.cp.ChangePassword(ctx, "shop", "", "db"); err == nil || g.db().Secrets["POSTGRES_PASSWORD"] != old {
		t.Fatalf("changed although the database refused: %v", err)
	}
	g.fails = ""
	if _, err := g.cp.ChangePassword(ctx, "shop", "", "db"); err != nil {
		t.Fatal(err)
	}
	after := g.db()
	fresh := after.Secrets["POSTGRES_PASSWORD"]
	if fresh == old || len(fresh) != 32 || after.PasswordChangedAt == nil || after.Deploy.Number != before.Deploy.Number+1 {
		t.Errorf("after: changed %v, deploy %d", fresh != old, after.Deploy.Number)
	}
	if now, err := g.cp.store.GetService(ctx, "shop", "", "web"); err != nil || now.Deploy.Number != web.Deploy.Number+1 || !strings.Contains(now.Resolved["DATABASE_URL"], fresh) {
		t.Errorf("web did not get it: %v", err)
	}
}

func TestDatabaseLogins(t *testing.T) {
	g := newCareRig(t)
	ctx := context.Background()
	got, err := g.cp.DatabaseLogins(ctx, "shop", "", "db")
	if err != nil || got.Cannot != "" || !slices.Equal(got.Logins, []dbcare.Login{{Name: "anna_readonly", LookOnly: true}, {Name: "other"}}) {
		t.Fatalf("%+v, %v", got, err)
	}
	made, err := g.cp.AddLogin(ctx, "shop", "", "db", "bo")
	if err != nil || made.Name != "bo_readonly" || made.URL != "postgresql://bo_readonly:"+made.Password+"@"+g.db().PrivateHost()+":5432/app" {
		t.Errorf("%+v, %v", made, err)
	}
	if err := g.cp.RemoveLogin(ctx, "shop", "", "db", "other"); err == nil {
		t.Error("removed a login that is not its own")
	}
	if err := g.cp.RemoveLogin(ctx, "shop", "", "db", "bo_readonly"); err != nil {
		t.Error(err)
	}
	if _, err := g.cp.DatabaseLogins(ctx, "shop", "", "web"); err == nil {
		t.Error("an app has logins")
	}
}

func TestConnectionPool(t *testing.T) {
	g := newCareRig(t)
	ctx := context.Background()
	url := func() string {
		svc, err := g.cp.store.GetService(ctx, "shop", "", "web")
		if err != nil {
			t.Fatal(err)
		}
		return svc.Spec.Env["DATABASE_URL"]
	}
	if _, err := g.cp.RemovePool(ctx, "shop", "", "db"); !errors.Is(err, ErrConflict) {
		t.Errorf("removed no pool: %v", err)
	}
	out, err := g.cp.SetPool(ctx, "shop", "", "db", []string{"web"})
	if err != nil || out.Pool != "db-pool" || !slices.Equal(out.Switched, []string{"web"}) || url() != "${{db-pool.POOL_URL}}" {
		t.Fatalf("%+v, %v, %s", out, err, url())
	}
	pool, err := g.cp.store.GetService(ctx, "shop", "", "db-pool")
	if err != nil || !strings.Contains(pool.Resolved["POOL_URL"], pool.PrivateHost()+":5432/app") || pool.Resolved["DB_HOST"] != g.db().PrivateHost() {
		t.Fatalf("pool %+v, %v", pool.Resolved, err)
	}
	if out, err = g.cp.RemovePool(ctx, "shop", "", "db"); err != nil || !slices.Equal(out.Switched, []string{"web"}) || url() != "${{db.DATABASE_URL}}" {
		t.Fatalf("%+v, %v, %s", out, err, url())
	}
	if !slices.Equal(g.names(), []string{"db", "web"}) {
		t.Errorf("left %v", g.names())
	}

	// With changes that wait for review, the switch waits with them.
	hold := state.WithHold(ctx, state.HoldAlways)
	svc, _ := g.cp.store.GetService(ctx, "shop", "", "web")
	env := maps.Clone(svc.Spec.Env)
	env["COLOR"] = "blue"
	if _, err := g.cp.SetEnv(hold, "shop", "", "web", state.EnvChange{Env: env}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.cp.SetPool(hold, "shop", "", "db", []string{"web"}); err != nil {
		t.Fatal(err)
	}
	svc, err = g.cp.store.GetService(ctx, "shop", "", "web")
	if err != nil || svc.Held == nil || svc.Held.Spec.Env["COLOR"] != "blue" || svc.Held.Spec.Env["DATABASE_URL"] != "${{db-pool.POOL_URL}}" || url() != "${{db.DATABASE_URL}}" {
		t.Fatalf("held %+v, %v", svc.Held, err)
	}
	if st, err := g.cp.Pool(ctx, "shop", "", "db"); err != nil || !slices.Equal(st.Apps, []PoolApp{{Name: "web", Waits: true}}) {
		t.Errorf("%+v, %v", st, err)
	}
	if _, err := g.cp.RemovePool(ctx, "shop", "", "db"); !errors.Is(err, ErrConflict) {
		t.Errorf("removed a pool that a change needs: %v", err)
	}
}
