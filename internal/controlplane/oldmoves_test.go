package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// oldServer is a server that Dokploy is on too: it runs what it is told, and
// stops, copies and starts old apps.
type oldServer struct {
	t    *testing.T
	cp   *ControlPlane
	ctx  context.Context
	done chan struct{}

	mu sync.Mutex
	// stopped are the old apps that are, and log is what was asked of it.
	stopped map[string]bool
	log     []string
	// What goes wrong: say is an answer by action, broken a service that does
	// not run here, and status what the domains answer here.
	say    map[string]string
	broken string
	status int32
	// behind is an old app that starts only once another one runs.
	behind map[string]string
	// slow holds a copy up until it is closed.
	slow chan struct{}
}

func newOldServer(t *testing.T) *oldServer {
	t.Helper()
	poll, ready, settle, arrive, copied := oldPoll, oldReady, oldSettle, oldArrive, copyPoll
	oldPoll, oldReady, oldSettle, oldArrive, copyPoll = 5*time.Millisecond, 10*time.Second, 300*time.Millisecond, 300*time.Millisecond, 5*time.Millisecond
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	began := time.Now()
	cp := newControlPlane(t, func() time.Time { return now.Add(time.Since(began)) })
	ctx, stop := context.WithCancel(state.WithActor(context.Background(), state.Actor{Name: "user:1"}))
	s := &oldServer{t: t, cp: cp, ctx: ctx, done: make(chan struct{}), stopped: map[string]bool{}, say: map[string]string{}, status: 200}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(cp.store.AddJoinToken(ctx, state.JoinToken{ID: "tok", SecretHash: jointoken.HashSecret("s"), CreatedAt: now, ExpiresAt: now.Add(time.Hour), UsesLeft: 1}))
	_, err := cp.store.EnrollNode(ctx, "tok", "s", now, state.Node{ID: "n1", EnrolledAt: now})
	must(err)
	cp.hub.subscribe("n1", now, true, true, true, true, true, true, true, true, true, true)
	_, err = cp.CreateProject(ctx, "shop")
	must(err)
	// shop uses db, and so does its worker. blog is for itself.
	for _, a := range []struct {
		spec   workload.Spec
		opts   state.ServiceOptions
		host   string
		env    map[string]*string
		origin state.Origin
	}{
		{spec: workload.Spec{Name: "db"}, opts: state.ServiceOptions{Database: &state.Database{Engine: state.EnginePostgres}}, origin: state.Origin{Name: "shop-db-x1"}},
		{spec: workload.Spec{Name: "web", Image: "nginx", Volumes: []workload.Volume{{Name: "uploads", Path: "/uploads"}}}, host: "shop.example.com",
			env: map[string]*string{"DATABASE_URL": new("postgres://shop:secret@db:5432/shop")}, origin: state.Origin{Name: "shop-web-x2"}},
		{spec: workload.Spec{Name: "worker", Image: "busybox"}, env: map[string]*string{"DB_HOST": new("db"), "QUEUE": new("web")}, origin: state.Origin{Name: "shop-worker-x3"}},
		{spec: workload.Spec{Name: "blog", Image: "nginx"}, host: "blog.example.com", env: map[string]*string{"THEME": new("db"), "ABOUT": new("my web/db shop")}, origin: state.Origin{Name: "blog-x4"}},
	} {
		if a.host != "" {
			a.opts.Domains = []state.Domain{{Host: a.host}}
		}
		_, err := cp.PutService(ctx, "shop", "", a.spec, a.opts)
		must(err)
		if a.env != nil {
			_, err = cp.SetEnv(ctx, "shop", "", a.spec.Name, state.EnvChange{ChangeEnv: a.env})
			must(err)
		}
		svc, err := cp.store.GetService(ctx, "shop", "production", a.spec.Name)
		must(err)
		a.origin.NodeID, a.origin.Platform = "n1", "dokploy"
		must(cp.store.SetOrigin(ctx, svc.ID, a.origin, now))
	}
	off := false
	_, err = cp.CreateCronJob(ctx, "shop", "", "web", CronJobRequest{Name: "nightly", Schedule: "0 3 * * *", Command: "true", Enabled: &off})
	must(err)

	stream := cp.requests.attach("n1")
	s.report()
	go func() {
		defer close(s.done)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				s.report()
			case req := <-stream.out:
				go s.answer(req)
			}
		}
	}()
	t.Cleanup(func() {
		for end := time.Now().Add(10 * time.Second); cp.oldMoves.get("n1") != nil && time.Now().Before(end); {
			time.Sleep(time.Millisecond)
		}
		stop()
		<-s.done
		oldPoll, oldReady, oldSettle, oldArrive, copyPoll = poll, ready, settle, arrive, copied
	})
	return s
}

// report says that everything runs as it is told to.
func (s *oldServer) report() {
	services, err := s.cp.store.ListServices(s.ctx, "", "")
	node, err2 := s.cp.store.GetNode(s.ctx, "n1")
	if err != nil || err2 != nil {
		return
	}
	s.mu.Lock()
	broken := s.broken
	s.mu.Unlock()
	b := &agentv1.BesideStatus{Platform: "dokploy", Here: node.Switched}
	req := &agentv1.ReportStatusRequest{Proxy: &agentv1.ProxyStatus{State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, Beside: b}}
	for _, svc := range services {
		for _, d := range svc.Domains {
			if !slices.Contains(node.Switched, d.Host) {
				b.There = append(b.There, d.Host)
			}
		}
		w := svc.Workload()
		st := &agentv1.WorkloadStatus{Name: w.Name, ContainerId: "c", SpecHash: w.Hash(), State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING}
		if s := s.holding("stop shop-web-x2"); s && svc.Name == broken {
			st.FailedSpecHash, st.FailedDeploy, st.FailedMessage = st.SpecHash, uint64(svc.Deploy.Number), "it exits with code 1"
		}
		req.Workloads = append(req.Workloads, st)
	}
	_, _ = (&agentService{cp: s.cp}).ReportStatus(context.WithValue(s.ctx, nodeIDKey{}, "n1"), req)
}

func (s *oldServer) answer(req *agentv1.WatchRequestsResponse) {
	agent := &agentService{cp: s.cp}
	ctx := context.WithValue(s.ctx, nodeIDKey{}, "n1")
	rep := &agentv1.ReplyRequest{Id: req.GetId()}
	switch r := req.GetOldApp(); {
	case r != nil:
		out := s.old(r)
		if out.err != "" {
			rep.Error = out.err
		} else {
			rep.Reply = &agentv1.ReplyRequest_OldApp{OldApp: out.rep}
		}
	case req.GetShell() != nil:
		s.did("copy " + req.GetShell().GetWorkload())
		stream := &fakeShellStream{ctx: ctx, in: make(chan *agentv1.ShellRequest, 4), out: make(chan *agentv1.ShellResponse, 64)}
		stream.in <- &agentv1.ShellRequest{Session: req.GetShell().GetSession()}
		stream.in <- &agentv1.ShellRequest{Exited: true}
		go func() { _ = agent.Shell(stream) }()
		rep.Reply = &agentv1.ReplyRequest_Shell{Shell: &agentv1.StartShellReply{}}
	case req.GetOldPlatform() != nil:
		rep.Reply = &agentv1.ReplyRequest_OldPlatform{OldPlatform: &agentv1.OldPlatformReply{}}
	default:
		rep.Error = "this server does not do that"
	}
	_, _ = agent.Reply(ctx, rep)
}

func (s *oldServer) did(what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.log) == 0 || s.log[len(s.log)-1] != what {
		s.log = append(s.log, what)
	}
}

type oldAnswer struct {
	rep *agentv1.OldAppReply
	err string
}

func (s *oldServer) old(r *agentv1.OldAppRequest) oldAnswer {
	action := strings.ToLower(strings.TrimPrefix(r.GetAction().String(), "ACTION_"))
	what := strings.TrimSpace(action + " " + r.GetName())
	if action != "progress" && action != "ask" && action != "leave" && action != "reach" {
		s.did(what)
	}
	node, _ := s.cp.store.GetNode(s.ctx, "n1")
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.say[what]; e != "" {
		if e == "old agent" {
			return oldAnswer{rep: &agentv1.OldAppReply{}}
		}
		return oldAnswer{err: e}
	}
	switch action {
	case "ask":
		out := &agentv1.OldAppReply{State: "asked"}
		for _, h := range r.GetHosts() {
			one := &agentv1.OldHost{Host: h, Status: 200, Arrives: slices.Contains(node.Switched, h)}
			if one.Arrives {
				one.Status = s.status
			}
			out.Hosts = append(out.Hosts, one)
		}
		return oldAnswer{rep: out}
	case "stop":
		s.stopped[r.GetName()] = true
		return oldAnswer{rep: &agentv1.OldAppReply{State: "stopped"}}
	case "hold":
		if !s.stopped[r.GetName()] {
			return oldAnswer{err: r.GetName() + " runs again"}
		}
		return oldAnswer{rep: &agentv1.OldAppReply{State: "stopped"}}
	case "start":
		if first := s.behind[r.GetName()]; s.stopped[first] {
			return oldAnswer{err: "cannot join the network of " + first + ", which does not run"}
		}
		delete(s.stopped, r.GetName())
		return oldAnswer{rep: &agentv1.OldAppReply{State: "started"}}
	case "progress":
		if s.slow != nil {
			select {
			case <-s.slow:
			default:
				return oldAnswer{rep: &agentv1.OldAppReply{State: CopyRunning}}
			}
		}
		return oldAnswer{rep: &agentv1.OldAppReply{State: CopySucceeded}}
	}
	return oldAnswer{rep: &agentv1.OldAppReply{Address: "10.0.0.5"}}
}

// fails has an action end with an error, or not any more.
func (s *oldServer) fails(what, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.say[what] = why
}

// asked is what the server did since the last time.
func (s *oldServer) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.log
	s.log = nil
	return out
}

// holding reports whether it was asked to do something since the last time.
func (s *oldServer) holding(what string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.log, what)
}

func (s *oldServer) runs() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.stopped) == 0
}

func (s *oldServer) group(service string) OldGroup {
	s.t.Helper()
	groups, err := s.cp.OldGroups(s.ctx, "n1")
	if err != nil {
		s.t.Fatal(err)
	}
	for _, g := range groups {
		if slices.ContainsFunc(g.Services, func(o OldGroupService) bool { return o.Name == service }) {
			return g
		}
	}
	s.t.Fatalf("no group has %s: %+v", service, groups)
	return OldGroup{}
}

// ready waits until a group can move.
func (s *oldServer) ready(service string) OldGroup {
	s.t.Helper()
	waitFor(s.t, func() bool { return s.group(service).Why == "" })
	return s.group(service)
}

// ends waits until the move of a service is over.
func (s *oldServer) ends(service string) state.OldMove {
	s.t.Helper()
	waitFor(s.t, func() bool {
		m := s.group(service).Move
		return m != nil && m.FinishedAt != nil && s.cp.oldMoves.get("n1") == nil
	})
	return *s.group(service).Move
}

func (s *oldServer) switched() []string {
	s.t.Helper()
	n, err := s.cp.store.GetNode(s.ctx, "n1")
	if err != nil {
		s.t.Fatal(err)
	}
	return n.Switched
}

func (s *oldServer) job() bool {
	s.t.Helper()
	jobs, err := s.cp.store.ListCronJobs(s.ctx, "shop", "production", "web")
	if err != nil || len(jobs) != 1 {
		s.t.Fatal(jobs, err)
	}
	return jobs[0].Enabled
}

func (s *oldServer) moves(service string, jobs bool) {
	s.t.Helper()
	g, err := s.cp.MoveOld(s.ctx, "n1", "shop", "", service, jobs)
	if err != nil || g.Move == nil || g.Move.Status != state.OldMoveRunning {
		s.t.Fatalf("%+v %v", g, err)
	}
}

func names(g OldGroup) string {
	var out []string
	for _, s := range g.Services {
		out = append(out, s.Name)
	}
	return strings.Join(out, " ")
}

func TestMoveOldApp(t *testing.T) {
	s := newOldServer(t)
	g := s.ready("web")
	if names(g) != "web worker db" || fmt.Sprint(g.Hosts, g.Jobs) != "[shop.example.com] [web/nightly]" || g.Here || g.Move != nil {
		t.Fatalf("%+v", g)
	}
	if b := s.ready("blog"); names(b) != "blog" {
		t.Errorf("%+v", b)
	}
	if _, err := s.cp.BackOld(s.ctx, "n1", "shop", "", "web"); !errors.Is(err, ErrConflict) {
		t.Errorf("undone before it moved: %v", err)
	}
	if _, err := s.cp.MoveOld(s.ctx, "n1", "shop", "", "nothing", false); !errors.Is(err, ErrNotFound) {
		t.Errorf("what is not there: %v", err)
	}
	s.mu.Lock()
	s.slow = make(chan struct{})
	s.mu.Unlock()
	s.moves("worker", true)

	// Meanwhile nothing else may touch the server.
	waitFor(t, func() bool { return s.group("web").Move.Step == oldStepTry })
	if why := s.group("blog").Why; !strings.Contains(why, "web is moving over") {
		t.Errorf("the other one: %q", why)
	}
	_, e1 := s.cp.MoveOld(s.ctx, "n1", "shop", "", "web", false)
	_, e2 := s.cp.MoveOld(s.ctx, "n1", "shop", "", "blog", false)
	_, e3 := s.cp.SwitchDomain(s.ctx, "n1", "blog.example.com", true)
	_, e4 := s.cp.TakePorts(s.ctx, "n1", true)
	_, e5 := s.cp.CopyOld(s.ctx, "shop", "", "db")
	_, e6 := s.cp.ChangeOldPlatform(s.ctx, "n1", "off", nil, false)
	for i, err := range []error{e1, e2, e3, e4, e5, e6} {
		if !errors.Is(err, ErrConflict) {
			t.Errorf("%d meanwhile: %v", i+1, err)
		}
	}
	if s.cp.busyWith("n1") == "" {
		t.Error("the server could be restarted")
	}
	if !s.runs() {
		t.Error("an old app was stopped for the first copy")
	}
	close(s.slow)
	m := s.ends("web")
	if m.Status != state.OldMoveDone || m.StoppedAt == nil || m.Message != "" || len(m.Notes) != 0 || fmt.Sprint(m.Jobs) != "[web/nightly]" {
		t.Fatalf("%+v", m)
	}
	if got := s.switched(); !slices.Equal(got, []string{"shop.example.com"}) || !s.job() {
		t.Errorf("switched %v, cron job %v", got, s.job())
	}
	// The data came twice, the second time with the old apps stopped, and the
	// database was never stopped.
	log := s.asked()
	at := func(what string, from int) int {
		if i := slices.Index(log[from:], what); i >= 0 {
			return from + i
		}
		t.Fatalf("no %q from %d on in %q", what, from, log)
		return 0
	}
	at("copy shop-web-x2", 0)
	at("copy shop-db", 0)
	stop := max(at("stop shop-web-x2", 0), at("stop shop-worker-x3", 0))
	again := max(at("copy shop-web-x2", stop), at("copy shop-db", stop))
	at("hold shop-worker-x3", again)
	if strings.Contains(strings.Join(log, ","), "stop shop-db") {
		t.Errorf("the database was stopped: %q", log)
	}
	g = s.group("web")
	if !g.Here || g.Why != "" || len(g.Hosts) != 0 {
		t.Errorf("%+v", g)
	}
	for _, o := range g.Services {
		if o.Data != (o.Name != "worker") || o.Data != (o.CopiedAt != nil) {
			t.Errorf("%+v", o)
		}
	}
	if _, err := s.cp.MoveOld(s.ctx, "n1", "shop", "", "web", false); !errors.Is(err, ErrConflict) {
		t.Errorf("moved twice: %v", err)
	}

	// Its old app is stopped, so the domain cannot go back alone.
	if _, err := s.cp.SwitchDomain(s.ctx, "n1", "shop.example.com", false); err == nil || !strings.Contains(err.Error(), "Go back with all of web, worker, db") {
		t.Errorf("one domain back: %v", err)
	}
	if _, err := s.cp.BackOld(s.ctx, "n1", "shop", "", "web"); err != nil {
		t.Fatal(err)
	}
	if m := s.ends("web"); m.Status != state.OldMoveUndone || !s.runs() || len(s.switched()) != 0 || s.job() {
		t.Errorf("%+v, runs %v, switched %v, cron job %v", m, s.runs(), s.switched(), s.job())
	}
	// And over again, without the first copy.
	s.asked()
	s.ready("web")
	s.moves("web", false)
	if m := s.ends("web"); m.Status != state.OldMoveDone || s.job() {
		t.Errorf("%+v", m)
	}
	if log := s.asked(); !strings.HasPrefix(log[0], "stop ") {
		t.Errorf("%q", log)
	}
}

// Without data nobody has to wait: the domain comes first.
func TestMoveOldAppWithoutData(t *testing.T) {
	s := newOldServer(t)
	s.ready("blog")
	s.fails("stop blog-x4", "Docker does not answer")
	s.moves("blog", false)
	if m := s.ends("blog"); m.Status != state.OldMoveFailed || m.Step != oldStepStop || m.Message != "Docker does not answer" || len(s.switched()) != 0 {
		t.Errorf("%+v, switched %v", m, s.switched())
	}
	s.fails("stop blog-x4", "")
	s.ready("blog")
	s.asked()
	s.moves("blog", false)
	if m := s.ends("blog"); m.Status != state.OldMoveDone {
		t.Errorf("%+v", m)
	}
	if log := s.asked(); fmt.Sprint(log) != "[stop blog-x4 hold blog-x4]" {
		t.Errorf("%q", log)
	}
}

// Whatever fails, the old apps run again and have their domains.
func TestMoveOldAppFails(t *testing.T) {
	s := newOldServer(t)
	s.ready("web")
	// The first copies are there, so that what follows is quick.
	for _, name := range []string{"web", "db"} {
		svc, err := s.cp.store.GetService(s.ctx, "shop", "production", name)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.cp.store.SetCopied(s.ctx, svc.ID, "", s.cp.now()); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		what, say string
		broken    string
		status    int32
		step      string
		want      string
	}{
		"an old agent":         {what: "ask", say: "old agent", step: oldStepCheck, want: "too old"},
		"it does not stop":     {what: "stop shop-worker-x3", say: "Docker does not answer", step: oldStepStop, want: "Docker does not answer"},
		"it is not copied":     {what: "copy shop-web-x2", say: "no space left", step: oldStepCopy, want: "the data of web was not copied: Nothing here changed: no space left"},
		"it does not run here": {broken: "worker", step: oldStepStart, want: "worker does not start with the copied data"},
		"it runs again":        {what: "hold shop-web-x2", say: "shop-web-x2 runs again", step: oldStepStart, want: "runs again"},
		"it answers badly":     {status: 502, step: oldStepSwitch, want: "shop.example.com answers with the error 502 here, and worked before"},
	} {
		s.mu.Lock()
		s.say, s.broken, s.status = map[string]string{c.what: c.say}, c.broken, 200
		if c.status != 0 {
			s.status = c.status
		}
		s.mu.Unlock()
		s.asked()
		s.ready("web")
		s.moves("web", true)
		if m := s.ends("web"); m.Status != state.OldMoveFailed || m.Step != c.step || !strings.Contains(m.Message, c.want) || !s.runs() || len(s.switched()) != 0 || s.job() {
			t.Errorf("%s: %+v, runs %v, switched %v, cron job %v", name, m, s.runs(), s.switched(), s.job())
		}
	}
}

// Somebody stops a move, and dokd restarts in the middle of one.
func TestMoveOldAppBrokenOff(t *testing.T) {
	s := newOldServer(t)
	s.ready("web")
	slow := make(chan struct{})
	s.mu.Lock()
	s.slow = slow
	s.mu.Unlock()
	for _, name := range []string{"web", "db"} {
		svc, err := s.cp.store.GetService(s.ctx, "shop", "production", name)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.cp.store.SetCopied(s.ctx, svc.ID, "", s.cp.now()); err != nil {
			t.Fatal(err)
		}
	}
	s.moves("web", true)
	waitFor(t, func() bool { return s.group("web").Move.Step == oldStepCopy })
	if s.runs() {
		t.Error("it is copied while the old one runs")
	}
	if _, err := s.cp.BackOld(s.ctx, "n1", "shop", "", "db"); err != nil {
		t.Fatal(err)
	}
	if m := s.ends("web"); m.Status != state.OldMoveUndone || m.Message != "" || !s.runs() {
		t.Errorf("stopped: %+v", m)
	}
	close(slow)
	waitFor(t, func() bool { d, _ := s.cp.CopyOf(s.ctx, "shop", "", "web"); return d.Status != CopyRunning })

	// One that is in the network of another, such as an app behind a VPN, is
	// asked again once that one runs.
	s.ready("web")
	s.mu.Lock()
	s.say["copy shop-web-x2"] = "no space left"
	s.behind = map[string]string{"shop-web-x2": "shop-worker-x3"}
	s.mu.Unlock()
	s.moves("web", false)
	if m := s.ends("web"); m.Status != state.OldMoveFailed || !strings.Contains(m.Message, "no space left") || strings.Contains(m.Message, "Look at") || !s.runs() {
		t.Errorf("one behind another: %+v, runs %v", m, s.runs())
	}
	s.fails("copy shop-web-x2", "")
	s.mu.Lock()
	s.behind = nil
	s.mu.Unlock()

	// A move that an earlier dokd left. Its server does not answer at first.
	s.mu.Lock()
	s.stopped["shop-web-x2"], s.stopped["shop-worker-x3"] = true, true
	s.mu.Unlock()
	s.fails("start shop-worker-x3", "Docker is busy")
	now := s.cp.now()
	m, err := s.cp.store.AddOldMove(s.ctx, state.OldMove{NodeID: "n1", Project: "shop", Environment: "production", Status: state.OldMoveRunning, Step: oldStepSwitch, Services: []string{"web", "worker", "db"},
		Apps: []state.OldMoveApp{{Service: "web", Name: "shop-web-x2"}, {Service: "worker", Name: "shop-worker-x3"}}, Hosts: []string{"shop.example.com"}, StartedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	m.StoppedAt = &now
	if err := s.cp.store.SaveOldMove(s.ctx, m); err != nil {
		t.Fatal(err)
	}
	if _, err := s.cp.store.SwitchDomain(s.ctx, "n1", "shop.example.com", true); err != nil {
		t.Fatal(err)
	}
	s.asked()
	go s.cp.resumeOldMoves(s.ctx)
	waitFor(t, func() bool { return s.holding("start shop-worker-x3") })
	s.fails("start shop-worker-x3", "")
	if m := s.ends("web"); m.Status != state.OldMoveFailed || !strings.Contains(m.Message, "restarted in the middle") || strings.Contains(m.Message, "Look at") || !s.runs() || len(s.switched()) != 0 {
		t.Errorf("after a restart: %+v, runs %v, switched %v", m, s.runs(), s.switched())
	}

	// An old app that does not start any more: better here than nowhere.
	s.ready("web")
	s.moves("web", false)
	if m := s.ends("web"); m.Status != state.OldMoveDone {
		t.Fatalf("%+v", m)
	}
	s.fails("start shop-web-x2", "its container is gone")
	if _, err := s.cp.BackOld(s.ctx, "n1", "shop", "", "web"); err != nil {
		t.Fatal(err)
	}
	if m := s.ends("web"); m.Status != state.OldMoveDone || !strings.Contains(m.Message, "It stays here, as the old one does not start: its container is gone") || len(s.switched()) != 1 {
		t.Errorf("%+v, switched %v", m, s.switched())
	}
}
