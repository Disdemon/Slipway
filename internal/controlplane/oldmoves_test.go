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
	// other is that something else goes on to answer for the stopped apps.
	other bool
	// mute is what the server does not answer, as if its line were cut.
	mute string
}

func newOldServer(t *testing.T) *oldServer {
	t.Helper()
	poll, halt, ready, settle, arrive, silent, copied := oldPoll, oldStop, oldReady, oldSettle, oldArrive, oldSilent, copyPoll
	oldPoll, oldStop, oldReady, oldSettle, oldArrive, oldSilent, copyPoll = 5*time.Millisecond, 2*time.Second, 10*time.Second, 300*time.Millisecond, 300*time.Millisecond, 100*time.Millisecond, 5*time.Millisecond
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
		oldPoll, oldStop, oldReady, oldSettle, oldArrive, oldSilent, copyPoll = poll, halt, ready, settle, arrive, silent, copied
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
		s.mu.Lock()
		cut := s.mute != "" && s.mute == strings.ToLower(strings.TrimPrefix(r.GetAction().String(), "ACTION_"))+" "+r.GetName()
		s.mu.Unlock()
		if cut {
			return
		}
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
			switch {
			case one.Arrives:
				one.Status = s.status
			case s.stopped[map[string]string{"shop.example.com": "shop-web-x2", "blog.example.com": "blog-x4"}[h]] && !s.other:
				one.Status = 502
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

// copiedAll notes that the first copies are there, so that a move is quick.
func (s *oldServer) copiedAll() {
	s.t.Helper()
	for _, name := range []string{"web", "db"} {
		svc, err := s.cp.store.GetService(s.ctx, "shop", "production", name)
		if err != nil {
			s.t.Fatal(err)
		}
		if err := s.cp.store.SetCopied(s.ctx, svc.ID, "", s.cp.now()); err != nil {
			s.t.Fatal(err)
		}
	}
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
	s.copiedAll()
	for name, c := range map[string]struct {
		what, say string
		broken    string
		status    int32
		other     bool
		step      string
		want      string
	}{
		"an old agent":         {what: "ask", say: "old agent", step: oldStepCheck, want: "too old"},
		"another one answers":  {other: true, step: oldStepStop, want: "shop.example.com still answers there. Something else runs it"},
		"it does not stop":     {what: "stop shop-worker-x3", say: "Docker does not answer", step: oldStepStop, want: "Docker does not answer"},
		"it is not copied":     {what: "copy shop-web-x2", say: "no space left", step: oldStepCopy, want: "the data of web was not copied: Nothing here changed: no space left"},
		"it does not run here": {broken: "worker", step: oldStepStart, want: "worker does not start with the copied data"},
		"it runs again":        {what: "hold shop-web-x2", say: "shop-web-x2 runs again", step: oldStepStart, want: "runs again"},
		"it answers badly":     {status: 502, step: oldStepSwitch, want: "shop.example.com answers with the error 502 here, and worked before"},
	} {
		s.mu.Lock()
		s.say, s.broken, s.status, s.other = map[string]string{c.what: c.say}, c.broken, 200, c.other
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
	s.copiedAll()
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

// The old app would start again by itself if the server never heard that it
// stays stopped. So a move is not done before that, and nothing undoes it
// meanwhile: visitors are here already.
func TestMoveOldAppIsDoneOnceTheServerKnows(t *testing.T) {
	s := newOldServer(t)
	s.ready("blog")
	s.mu.Lock()
	s.mute = "hold blog-x4"
	s.mu.Unlock()
	s.moves("blog", false)
	waitFor(t, func() bool { return s.group("blog").Move.Step == oldStepEnd })
	time.Sleep(50 * time.Millisecond)
	if m := s.group("blog").Move; m.Status != state.OldMoveRunning || m.FinishedAt != nil {
		t.Errorf("done before the server answered: %+v", m)
	}
	if _, err := s.cp.BackOld(s.ctx, "n1", "shop", "", "blog"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "came over already") {
		t.Errorf("stopped too late: %v", err)
	}
	s.mu.Lock()
	s.mute = ""
	s.mu.Unlock()
	if m := s.ends("blog"); m.Status != state.OldMoveDone || len(m.Notes) != 0 || !slices.Equal(s.switched(), []string{"blog.example.com"}) {
		t.Errorf("%+v, switched %v", m, s.switched())
	}
}

// dokd restarts when an app came over, and the old one runs again meanwhile.
func TestMoveOldAppIsFinishedAfterARestart(t *testing.T) {
	s := newOldServer(t)
	s.ready("web")
	now := s.cp.now()
	m, err := s.cp.store.AddOldMove(s.ctx, state.OldMove{NodeID: "n1", Project: "shop", Environment: "production", Status: state.OldMoveRunning, Step: oldStepSwitch, Services: []string{"web", "worker", "db"},
		Apps: []state.OldMoveApp{{Service: "web", Name: "shop-web-x2"}, {Service: "worker", Name: "shop-worker-x3"}}, Hosts: []string{"shop.example.com"}, StartedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	m.StoppedAt, m.Step, m.Jobs = &now, oldStepEnd, []string{"web/nightly"}
	if err := s.cp.store.SaveOldMove(s.ctx, m); err != nil {
		t.Fatal(err)
	}
	if _, err := s.cp.store.SwitchDomain(s.ctx, "n1", "shop.example.com", true); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.stopped["shop-worker-x3"] = true // and the other one runs
	s.mu.Unlock()
	go s.cp.resumeOldMoves(s.ctx)
	if m := s.ends("web"); m.Status != state.OldMoveDone || len(m.Notes) != 0 || !s.job() || !slices.Equal(s.switched(), []string{"shop.example.com"}) {
		t.Errorf("%+v, cron job %v, switched %v", m, s.job(), s.switched())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopped["shop-web-x2"] || !s.stopped["shop-worker-x3"] {
		t.Errorf("stopped %v", s.stopped)
	}
}

// If one of two does not start any more, the other must not run there beside
// the one here.
func TestGoBackHalfwayStaysHere(t *testing.T) {
	s := newOldServer(t)
	s.ready("web")
	s.copiedAll()
	s.moves("web", false)
	if m := s.ends("web"); m.Status != state.OldMoveDone {
		t.Fatalf("%+v", m)
	}
	s.fails("start shop-web-x2", "its container is gone")
	s.asked()
	if _, err := s.cp.BackOld(s.ctx, "n1", "shop", "", "web"); err != nil {
		t.Fatal(err)
	}
	if m := s.ends("web"); m.Status != state.OldMoveDone || !strings.HasSuffix(m.Message, "its container is gone") || !slices.Equal(s.switched(), []string{"shop.example.com"}) {
		t.Errorf("%+v, switched %v", m, s.switched())
	}
	if !s.holding("start shop-worker-x3") {
		t.Error("the other one was not even started")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopped["shop-web-x2"] || !s.stopped["shop-worker-x3"] {
		t.Errorf("stopped %v", s.stopped)
	}
}

// A server cannot go while an app is between two places.
func TestNoServerIsRemovedDuringAMove(t *testing.T) {
	s := newOldServer(t)
	s.ready("web")
	slow := make(chan struct{})
	s.mu.Lock()
	s.slow = slow
	s.mu.Unlock()
	s.moves("web", false)
	if err := s.cp.RemoveNode(s.ctx, "n1", nil); !errors.Is(err, ErrConflict) {
		t.Errorf("%v", err)
	}
	close(slow)
	s.ends("web")
}

func TestWhichServicesNeedOneAnother(t *testing.T) {
	db := state.Service{Name: "db", Project: "shop", Environment: "production"}
	host := db.PrivateHost()
	shared := map[string]string{"DATABASE_URL": "postgres://u:p@" + host + "/shop", "INNER": "${{db.DATABASE_URL}}", "OUTER": "${{ shared.INNER }}", "TITLE": "db"}
	for _, c := range []struct {
		k, v string
		want bool
	}{
		{"DATABASE_URL", "postgres://u:p@" + host + ":5432/shop", true},
		{"DATABASE_URL", "postgres://u:p@db/shop", true},
		{"DB_HOST", host, true},
		{"DB_HOST", "${{db.DOKFORGE_PRIVATE_HOST}}", true},
		{"DSN", "u:p@tcp(" + host + ":3306)/shop?parseTime=true", true},         // Go, MySQL
		{"ConnectionStrings__Default", "Host=db;Port=5432;Database=shop", true}, // .NET
		{"ConnectionStrings__Default", "Server=tcp:" + host + ",1433;Database=shop;Uid=u", true},
		{"ConnectionStrings__Default", "Data Source=db; Database=shop", true},
		{"DATABASE_DSN", "user=u host=" + host + " dbname=shop", true}, // libpq
		{"DB_DSN", "mysql:host=db;dbname=shop", true},                  // PHP PDO
		{"SETTINGS", `{"cache": {"host": "db"}}`, true},
		{"FILE_APP_YML", "database:\n  host: db\n  name: shop", true},
		{"FILE_NGINX_CONF", "location / { proxy_pass http://db; }", true},
		{"MEMCACHED", "a:11211 db:11211", true},
		{"REDIS", "db", true},
		{"KAFKA_BROKERS", "db", true},
		{"DB", "db", true},
		{"DATABASE_URL", "${{shared.DATABASE_URL}}", true},
		{"DATABASE_URL", "${{ shared.OUTER }}", true},

		{"DB_NAME", "db", false},
		{"THEME", "db", false},
		{"THEME", "${{shared.TITLE}}", false},
		{"DATABASE_URL", "postgres://u:p@my-db:5432/db", false},
		{"DATABASE_URL", "postgres://u:p@10.0.0.4/db", false},
		{"DATABASE_URL", "${{shared.MISSING}}", false},
		{"DSN", "host=pg dbname=db", false},
		{"ABOUT", "how my db works", false},
		{"IMAGE", "/files/db/x", false},
	} {
		app := state.Service{Name: "web", Project: "shop", Environment: "production"}
		app.Spec.Env = map[string]string{c.k: c.v}
		if got := needs(app, db, shared); got != c.want {
			t.Errorf("%s=%s: %v", c.k, c.v, got)
		}
		app.Spec.Env, app.Secrets = nil, map[string]string{c.k: c.v}
		if got := needs(app, db, shared); got != c.want {
			t.Errorf("the secret %s=%s: %v", c.k, c.v, got)
		}
	}
	for command, want := range map[string]bool{"serve --redis db:6379": true, "psql -h db shop": true, "wait --host=db": true, "db": false, "run db": false, "db migrate": false} {
		app := state.Service{Name: "web"}
		app.Spec.Command = strings.Fields(command)
		if got := needs(app, db, nil); got != want {
			t.Errorf("command %q: %v", command, got)
		}
		app.Spec.Command, app.Spec.PreDeploy = nil, &workload.PreDeploy{Command: command}
		if got := needs(app, db, nil); got != want {
			t.Errorf("before a deploy, %q: %v", command, got)
		}
	}
}

// Nobody can see that an app uses a database it asks somebody else for.
func TestADatabaseThatNobodyNames(t *testing.T) {
	s := newOldServer(t)
	_, err := s.cp.PutService(s.ctx, "shop", "", workload.Spec{Name: "ledger"}, state.ServiceOptions{Database: &state.Database{Engine: state.EnginePostgres}})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := s.cp.store.GetService(s.ctx, "shop", "production", "ledger")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.cp.store.SetOrigin(s.ctx, svc.ID, state.Origin{NodeID: "n1", Platform: "dokploy", Name: "ledger-x5"}, s.cp.now()); err != nil {
		t.Fatal(err)
	}
	if w := s.group("blog").Warnings; len(w) != 1 || !strings.Contains(w[0], "No app here seems to use ledger, so that data does not come along. If blog does") {
		t.Errorf("%q", w)
	}
	// Said with the words of a driver for it.
	dsn := "shop:secret@tcp(" + svc.PrivateHost() + ":3306)/shop"
	if _, err := s.cp.SetEnv(s.ctx, "shop", "", "blog", state.EnvChange{ChangeEnv: map[string]*string{"DSN": &dsn}}); err != nil {
		t.Fatal(err)
	}
	if g := s.group("blog"); names(g) != "blog ledger" || len(g.Warnings) != 0 {
		t.Errorf("%s: %q", names(g), g.Warnings)
	}
}
