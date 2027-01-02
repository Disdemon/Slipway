package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

// buildsOn makes servers that build, on the mesh, and the service web on the
// first of them with its first build queued there.
func buildsOn(t *testing.T, s *PostgresStore, nodes ...string) Service {
	t.Helper()
	for i, n := range nodes {
		enroll(t, s, n, t0.Add(time.Duration(i)))
		if _, err := s.SetNodeMesh(ctx, n, "key-"+n, n+".example.com:51820", 64); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.SetBuilder(ctx, n, &BuilderSettings{}); err != nil {
			t.Fatal(err)
		}
	}
	svc, err := putGit(t, s, workload.Spec{Name: "web"}, GitSource{Repository: "https://github.com/acme/web"}, nil, nodes[0])
	if err != nil {
		t.Fatal(err)
	}
	queue(t, s, svc.ID, sha1, t0)
	return svc
}

func queue(t *testing.T, s *PostgresStore, id, commit string, at time.Time, offline ...string) Change {
	t.Helper()
	_, change, err := s.QueueBuild(ctx, id, BuildRequest{Commit: commit, Trigger: TriggerManual, Offline: offline}, at)
	if err != nil {
		t.Fatal(err)
	}
	return change
}

// building lists the builds a server has to make, by number.
func building(t *testing.T, s *PostgresStore, node string) []int {
	t.Helper()
	jobs, err := s.ActiveBuilds(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, j := range jobs {
		out = append(out, j.Number)
	}
	return out
}

func sweep(t *testing.T, s *PostgresStore, offline OfflineBuilders, at time.Time) []SweptBuild {
	t.Helper()
	out, err := s.SweepBuilds(ctx, offline, at)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func lastBuild(t *testing.T, s *PostgresStore) Build {
	t.Helper()
	builds, err := s.ListBuilds(ctx, "default", "", "web", 1)
	if err != nil || len(builds) != 1 {
		t.Fatalf("builds %v %v", builds, err)
	}
	return builds[0]
}

func TestCancelBuild(t *testing.T) {
	s := openStore(t)
	svc := buildsOn(t, s, "n1")
	gen := generation(t, s, "n1")
	me := WithActor(ctx, Actor{Name: "ann@example.com"})
	got, b, change, err := s.CancelBuild(me, "default", "", "web", 1, t0)
	if err != nil || b.Status != BuildCanceled || b.Message != "canceled by ann@example.com" || b.FinishedAt == nil ||
		got.Build.Status != BuildCanceled || !slices.Equal(change.Nodes, []string{"n1"}) {
		t.Fatalf("canceled: %+v %+v %+v %v", got.Build, b, change, err)
	}
	if len(building(t, s, "n1")) != 0 || generation(t, s, "n1") != gen+1 {
		t.Fatal("the builder was not told")
	}
	// What the builder still says of it changes nothing.
	out, err := s.UpdateBuild(ctx, "n1", "default-web", 1, BuildUpdate{Status: BuildSucceeded}, t0)
	if err != nil || out.Settled || lastBuild(t, s).Status != BuildCanceled {
		t.Fatalf("after it was canceled: %+v %v", out, err)
	}
	if _, _, _, err := s.CancelBuild(me, "default", "", "web", 1, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("twice: %v", err)
	}
	if _, _, _, err := s.CancelBuild(me, "default", "", "web", 9, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no such build: %v", err)
	}

	// One that runs, and one that waits for CI, which no builder has.
	queue(t, s, svc.ID, sha2, t0)
	if _, err := s.UpdateBuild(ctx, "n1", "default-web", 2, BuildUpdate{Status: BuildRunning}, t0); err != nil {
		t.Fatal(err)
	}
	if _, b, _, err := s.CancelBuild(ctx, "default", "", "web", 2, t0); err != nil || b.Status != BuildCanceled {
		t.Fatalf("running: %+v %v", b, err)
	}
	if _, err := s.SetCIGate(ctx, "default", "", "web", true, 0, 0, t0); err != nil {
		t.Fatal(err)
	}
	held := push(t, s, svc.ID, sha3)
	if _, b, change, err := s.CancelBuild(ctx, "default", "", "web", held, t0); err != nil || b.Status != BuildCanceled || len(change.Nodes) != 0 {
		t.Fatalf("waiting: %+v %+v %v", b, change, err)
	}
	if left, err := s.WaitingBuilds(ctx); err != nil || len(left) != 0 {
		t.Fatalf("still waiting: %+v %v", left, err)
	}
}

func TestBuildsGoToBuildersThatAreConnected(t *testing.T) {
	s := openStore(t)
	svc := buildsOn(t, s, "n1", "n2")
	if got := building(t, s, "n1"); !slices.Equal(got, []int{1}) {
		t.Fatalf("n1 builds %v", got)
	}
	queue(t, s, svc.ID, sha2, t0, "n1")
	if got := building(t, s, "n2"); !slices.Equal(got, []int{2}) {
		t.Fatalf("with n1 offline, n2 builds %v", got)
	}
	// With none online, its own server has it.
	queue(t, s, svc.ID, sha3, t0, "n1", "n2")
	if got := building(t, s, "n1"); !slices.Equal(got, []int{3}) {
		t.Fatalf("with both offline, n1 builds %v", got)
	}

	// Queued on a server that went offline: it moves.
	gen1, gen2 := generation(t, s, "n1"), generation(t, s, "n2")
	swept := sweep(t, s, OfflineBuilders{Offline: []string{"n1"}}, t0)
	if len(swept) != 1 || swept[0].MovedTo != "n2" || swept[0].Build.Status != BuildQueued || swept[0].Service.ID != svc.ID {
		t.Fatalf("swept %+v", swept)
	}
	if !slices.Equal(building(t, s, "n2"), []int{3}) || len(building(t, s, "n1")) != 0 ||
		generation(t, s, "n1") != gen1+1 || generation(t, s, "n2") != gen2+1 {
		t.Fatal("the build did not move from n1 to n2")
	}
	// The server it was on has no say in it any more.
	if out, err := s.UpdateBuild(ctx, "n1", "default-web", 3, BuildUpdate{Status: BuildSucceeded}, t0); err != nil || out.Settled {
		t.Fatalf("from n1: %+v %v", out, err)
	}
	// One that already runs stays: its server may only have lost its way to us.
	if _, err := s.UpdateBuild(ctx, "n2", "default-web", 3, BuildUpdate{Status: BuildRunning}, t0); err != nil {
		t.Fatal(err)
	}
	if swept := sweep(t, s, OfflineBuilders{Offline: []string{"n2"}}, t0.Add(time.Minute)); len(swept) != 0 {
		t.Fatalf("a running build was swept: %+v", swept)
	}
}

// A build whose server is back stays there, however busy it is.
func TestBuildStaysOnAServerThatIsBack(t *testing.T) {
	s := openStore(t)
	buildsOn(t, s, "n1", "n2")
	if _, err := s.Pool().Exec(ctx, "UPDATE services SET node_id = NULL, pinned_node_id = NULL"); err != nil {
		t.Fatal(err)
	}
	if swept := sweep(t, s, OfflineBuilders{Offline: []string{"n1", "n2"}}, t0); len(swept) != 1 || swept[0].MovedTo != "" {
		t.Fatalf("both offline: %+v", swept)
	}
	if swept := sweep(t, s, OfflineBuilders{}, t0); len(swept) != 1 || swept[0].MovedTo != "" ||
		lastBuild(t, s).Message != "" || !slices.Equal(building(t, s, "n1"), []int{1}) {
		t.Fatalf("they are back: %+v, build %+v", swept, lastBuild(t, s))
	}
}

// A server that is not on the mesh cannot get an image from another.
func TestBuildStaysOnAServerOffTheMesh(t *testing.T) {
	s := openStore(t)
	svc := buildsOn(t, s, "n1", "n2")
	if _, err := s.Pool().Exec(ctx, "UPDATE nodes SET mesh_key = '' WHERE id = 'n1'"); err != nil {
		t.Fatal(err)
	}
	queue(t, s, svc.ID, sha2, t0, "n1")
	if got := building(t, s, "n1"); !slices.Equal(got, []int{2}) {
		t.Fatalf("n1 builds %v", got)
	}
}

func TestBuildWaitsForTheOnlyBuilder(t *testing.T) {
	s := openStore(t)
	buildsOn(t, s, "n1")
	off := OfflineBuilders{Offline: []string{"n1"}}
	swept := sweep(t, s, off, t0)
	if len(swept) != 1 || swept[0].Build.Status != BuildQueued || !strings.Contains(lastBuild(t, s).Message, "which is offline") {
		t.Fatalf("offline: %+v, now %+v", swept, lastBuild(t, s))
	}
	if swept := sweep(t, s, off, t0); len(swept) != 0 {
		t.Fatalf("said twice: %+v", swept)
	}
	// It is back.
	if swept := sweep(t, s, OfflineBuilders{}, t0); len(swept) != 1 || lastBuild(t, s).Message != "" {
		t.Fatalf("back: %+v, now %+v", swept, lastBuild(t, s))
	}
	// It stays away.
	off.Gone = off.Offline
	swept = sweep(t, s, off, t0)
	if b := lastBuild(t, s); len(swept) != 1 || b.Status != BuildFailed || !strings.Contains(b.Message, "more than a day") || b.FinishedAt == nil {
		t.Fatalf("gone: %+v, now %+v", swept, b)
	}
}

func TestBuildsOfARemovedServer(t *testing.T) {
	s := openStore(t)
	svc := buildsOn(t, s, "n1", "n2")
	remove := func(node string) {
		t.Helper()
		if _, err := s.DeleteNode(ctx, node, NodeRemoval{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.UpdateBuild(ctx, "n1", "default-web", 1, BuildUpdate{Status: BuildRunning, Log: "abc", LogSize: 3}, t0); err != nil {
		t.Fatal(err)
	}
	remove("n1")
	swept := sweep(t, s, OfflineBuilders{}, t0)
	b := lastBuild(t, s)
	if len(swept) != 1 || swept[0].MovedTo != "n2" || b.Status != BuildQueued || b.StartedAt != nil || b.LogSize != 0 || !slices.Equal(building(t, s, "n2"), []int{1}) {
		t.Fatalf("swept %+v, build %+v", swept, b)
	}
	remove("n2")
	if swept := sweep(t, s, OfflineBuilders{}, t0); len(swept) != 1 || !strings.Contains(lastBuild(t, s).Message, "no server builds images any more") {
		t.Fatalf("no builders: %+v, build %+v", swept, lastBuild(t, s))
	}

	// One from long ago, which an older version left behind, is not made now.
	enroll(t, s, "n3", t0)
	if _, _, err := s.SetBuilder(ctx, "n3", &BuilderSettings{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool().Exec(ctx, "UPDATE services SET pinned_node_id = NULL, node_id = 'n3' WHERE id = $1", svc.ID); err != nil {
		t.Fatal(err)
	}
	queue(t, s, svc.ID, sha2, t0)
	if _, err := s.Pool().Exec(ctx, "UPDATE builds SET node_id = NULL WHERE number = 2"); err != nil {
		t.Fatal(err)
	}
	if swept := sweep(t, s, OfflineBuilders{}, t0.Add(BuildGiveUp)); len(swept) != 1 || lastBuild(t, s).Status != BuildFailed {
		t.Fatalf("an old build: %+v, build %+v", swept, lastBuild(t, s))
	}
}

func TestOverdueBuildsFail(t *testing.T) {
	s := openStore(t)
	svc := buildsOn(t, s, "n1")
	run := func(number int, size int64, at time.Time) {
		t.Helper()
		if _, err := s.UpdateBuild(ctx, "n1", "default-web", number, BuildUpdate{Status: BuildRunning, LogSize: size}, at); err != nil {
			t.Fatal(err)
		}
	}
	// Waiting behind others costs it none of its time.
	started := t0.Add(5 * time.Hour)
	if swept := sweep(t, s, OfflineBuilders{}, started); len(swept) != 0 {
		t.Fatalf("queued: %+v", swept)
	}
	run(1, 10, started)
	run(1, 20, started.Add(time.Minute))
	end := started.Add(DefaultBuildTimeout + BuildOverdue)
	if swept := sweep(t, s, OfflineBuilders{}, end); len(swept) != 0 {
		t.Fatalf("within its time: %+v", swept)
	}
	// The agent was restarted and began it again.
	run(1, 5, started.Add(30*time.Minute))
	if swept := sweep(t, s, OfflineBuilders{}, end.Add(time.Second)); len(swept) != 0 {
		t.Fatalf("its second try: %+v", swept)
	}
	swept := sweep(t, s, OfflineBuilders{}, end.Add(30*time.Minute+time.Second))
	if b := lastBuild(t, s); len(swept) != 1 || !slices.Equal(swept[0].Change.Nodes, []string{"n1"}) || b.Status != BuildFailed ||
		!strings.Contains(b.Message, "stopped after 1h") || len(building(t, s, "n1")) != 0 {
		t.Fatalf("overdue: %+v, build %+v", swept, b)
	}

	// With a limit of its own.
	if _, err := s.SetBuildTimeout(ctx, "default", "", "web", 3*time.Hour, t0); err != nil {
		t.Fatal(err)
	}
	queue(t, s, svc.ID, sha2, t0)
	run(2, 1, t0)
	if swept := sweep(t, s, OfflineBuilders{}, t0.Add(3*time.Hour)); len(swept) != 0 {
		t.Fatalf("within 3h: %+v", swept)
	}
	if swept := sweep(t, s, OfflineBuilders{}, t0.Add(3*time.Hour+BuildOverdue+time.Second)); len(swept) != 1 {
		t.Fatal("past 3h it goes on")
	}
}

func TestBuildTimeoutSetting(t *testing.T) {
	s := openStore(t)
	svc := buildsOn(t, s, "n1")
	if svc.Git.BuildTimeout() != time.Hour {
		t.Fatalf("by default %s", svc.Git.BuildTimeout())
	}
	for _, bad := range []time.Duration{time.Second, 25 * time.Hour, -time.Hour} {
		if _, err := s.SetBuildTimeout(ctx, "default", "", "web", bad, t0); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	svc, err := s.SetBuildTimeout(ctx, "default", "", "web", 90*time.Minute, t0)
	if err != nil || svc.Git.BuildTimeout() != 90*time.Minute || svc.Build.Number != 1 {
		t.Fatalf("set: %+v %v", svc.Git, err)
	}
	// Who says nothing of it keeps it.
	if g := (GitSource{}).KeepBuildTimeout(svc.Git); g.BuildTimeout() != 90*time.Minute {
		t.Fatalf("kept %s", g.BuildTimeout())
	}
	if svc, err = s.SetBuildTimeout(ctx, "default", "", "web", time.Hour, t0); err != nil || svc.Git.TimeoutSeconds != 0 {
		t.Fatalf("back to the default: %+v %v", svc.Git, err)
	}
}

func TestActiveBuildsSayWhetherTheServiceStartsItsOwnWay(t *testing.T) {
	s := openStore(t)
	svc := buildsOn(t, s, "n1")
	for _, c := range []struct {
		spec workload.Spec
		want bool
	}{
		{workload.Spec{Name: "web"}, false},
		{workload.Spec{Name: "web", Command: []string{"npm", "run", "worker"}}, true},
		{workload.Spec{Name: "web", Entrypoint: []string{"node"}}, true},
	} {
		if _, err := putGit(t, s, c.spec, *svc.Git, nil, "n1"); err != nil {
			t.Fatal(err)
		}
		jobs, err := s.ActiveBuilds(ctx, "n1")
		if err != nil || len(jobs) != 1 || jobs[0].StartCommand != c.want {
			t.Errorf("%+v: %+v %v", c.spec, jobs, err)
		}
	}
}
