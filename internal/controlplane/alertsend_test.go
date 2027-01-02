package controlplane

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
)

// checkAndSend does what Run's loops do: it checks the alert rules and sends
// what is due.
func checkAndSend(cp *ControlPlane) error {
	return errors.Join(cp.CheckAlerts(context.Background()), sendNow(cp))
}

func sendNow(cp *ControlPlane) error {
	err := cp.sendDueAlerts(context.Background())
	cp.sender.wg.Wait()
	return err
}

// hosts answers for the hosts alerts go to, and keeps what each got.
type hosts struct {
	mu   sync.Mutex
	down map[string]bool
	hang map[string]chan struct{}
	got  map[string][]string
	// tries counts the requests, whatever came of them.
	tries map[string]int
}

func (h *hosts) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	h.mu.Lock()
	h.tries[r.URL.Host]++
	wait := h.hang[r.URL.Host]
	h.mu.Unlock()
	if wait != nil {
		<-wait
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down[r.URL.Host] {
		return nil, errors.New("connection refused")
	}
	h.got[r.URL.Host] = append(h.got[r.URL.Host], string(body))
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
}

// take returns what a host got since last asked.
func (h *hosts) take(host string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.got[host]
	delete(h.got, host)
	return out
}

func sendSetup(t *testing.T, now *time.Time, names ...string) (*ControlPlane, *hosts) {
	t.Helper()
	cp, _ := observeSetup(t, now)
	sub := cp.hub.subscribe("n1", *now, true, true, true, true, true, true, true, true, true, true)
	t.Cleanup(func() { cp.hub.unsubscribe(sub, *now) })
	h := &hosts{down: map[string]bool{}, hang: map[string]chan struct{}{}, got: map[string][]string{}, tries: map[string]int{}}
	cp.alertHTTP = &http.Client{Transport: h}
	for _, n := range names {
		if _, err := cp.AddAlertChannel(context.Background(), ChannelRequest{Kind: state.ChannelWebhook, Name: n, URL: "https://" + n}); err != nil {
			t.Fatal(err)
		}
	}
	return cp, h
}

// fail has shop/web down long enough to alert.
func fail(t *testing.T, cp *ControlPlane, now *time.Time) {
	t.Helper()
	reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_FAILED, *now)
	if err := cp.CheckAlerts(context.Background()); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(AlertGrace)
	if err := cp.CheckAlerts(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAlertsAreTriedAgain(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	cp, h := sendSetup(t, &now, "up.example.com", "down.example.com")
	send := func() {
		t.Helper()
		if err := sendNow(cp); err != nil {
			t.Fatal(err)
		}
	}
	h.down["down.example.com"] = true
	fail(t, cp, &now)
	send()
	if got := h.take("up.example.com"); len(got) != 1 || !strings.Contains(got[0], "alert.firing") {
		t.Fatalf("the channel that works got %q", got)
	}
	send()
	if h.tries["down.example.com"] != 1 {
		t.Fatalf("tried %d times at once", h.tries["down.example.com"])
	}
	now = now.Add(alertPauses[0])
	send()
	if h.tries["down.example.com"] != 2 {
		t.Fatalf("tried %d times after the first pause", h.tries["down.example.com"])
	}
	// dokd restarts, and the channel answers again.
	cp.sender = newAlertSender()
	h.down["down.example.com"] = false
	send()
	if got := h.take("down.example.com"); len(got) != 0 {
		t.Fatalf("sent before the pause was over: %q", got)
	}
	now = now.Add(alertPauses[1])
	send()
	if got := h.take("down.example.com"); len(got) != 1 || !strings.Contains(got[0], "shop/web") {
		t.Fatalf("after the restart it got %q", got)
	}
	// Nobody hears of it twice.
	for range 20 {
		now = now.Add(10 * time.Minute)
		reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_FAILED, now)
		if err := checkAndSend(cp); err != nil {
			t.Fatal(err)
		}
	}
	for host, got := range maps.Clone(h.got) {
		for _, body := range got {
			if strings.Contains(body, RuleServiceDown) {
				t.Errorf("%s was told again: %s", host, body)
			}
		}
	}
}

func TestAlertsAreGivenUp(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	cp, h := sendSetup(t, &now, "down.example.com")
	h.down["down.example.com"] = true
	fail(t, cp, &now)
	start, last := now, now
	for now.Before(start.Add(3 * time.Hour)) {
		before := h.tries["down.example.com"]
		if err := sendNow(cp); err != nil {
			t.Fatal(err)
		}
		if h.tries["down.example.com"] > before {
			last = now
		}
		now = now.Add(AlertSendInterval)
	}
	if n := h.tries["down.example.com"]; n != len(alertPauses)+1 {
		t.Errorf("tried %d times", n)
	}
	if took := last.Sub(start); took < time.Hour || took > 70*time.Minute {
		t.Errorf("gave up after %s", took)
	}
	// That it is over is still told.
	h.down["down.example.com"] = false
	cp.reports.set("n1", &agentv1.ReportStatusRequest{Workloads: []*agentv1.WorkloadStatus{{Name: "shop-web", State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING}}}, now)
	if err := checkAndSend(cp); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(h.take("down.example.com"), "\n"); !strings.Contains(got, "alert.resolved") || !strings.Contains(got, "could not be delivered here") {
		t.Errorf("when it was over it got %q", got)
	}
}

func TestAlertOverBeforeItWasSent(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	cp, h := sendSetup(t, &now, "up.example.com", "down.example.com")
	h.down["down.example.com"] = true
	fail(t, cp, &now)
	if err := sendNow(cp); err != nil {
		t.Fatal(err)
	}
	h.take("up.example.com")
	h.down["down.example.com"] = false
	now = now.Add(10 * time.Second)
	reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, now)
	if err := checkAndSend(cp); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if err := sendNow(cp); err != nil {
		t.Fatal(err)
	}
	if got := h.take("up.example.com"); len(got) != 1 || !strings.Contains(got[0], "alert.resolved") || strings.Contains(got[0], "could not be delivered") {
		t.Errorf("who knew of it got %q", got)
	}
	if got := h.take("down.example.com"); len(got) != 1 || !strings.Contains(got[0], "alert.resolved") || !strings.Contains(got[0], "This started at 2026-12-31 12:02 UTC") {
		t.Errorf("who did not got %q", got)
	}
}

// What is switched off, or of a channel that no longer gets the rule, is not
// sent later.
func TestAlertNoLongerWanted(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	cp, h := sendSetup(t, &now, "a.example.com", "b.example.com")
	h.down["a.example.com"], h.down["b.example.com"] = true, true
	fail(t, cp, &now)
	if err := sendNow(cp); err != nil {
		t.Fatal(err)
	}
	h.down["a.example.com"], h.down["b.example.com"] = false, false
	list, _ := cp.ListAlertChannels(ctx)
	a := slices.IndexFunc(list, func(c ChannelView) bool { return c.Name == "a.example.com" })
	if _, err := cp.SetAlertChannelRules(ctx, list[a].ID, []string{RuleDiskFull}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := sendNow(cp); err != nil {
		t.Fatal(err)
	}
	if got := h.take("a.example.com"); len(got) != 0 {
		t.Errorf("a channel without the rule got %q", got)
	}
	if got := h.take("b.example.com"); len(got) != 1 {
		t.Errorf("the other got %q", got)
	}
}

// dokd may stop between recording an alert and sending it.
func TestAlertOutlivesDokd(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	cp, h := sendSetup(t, &now, "up.example.com")
	a := state.Alert{Rule: RuleDiskFull, Key: "n1", Subject: "server box-1", Message: "full"}
	to, err := cp.alertTargets(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cp.store.FireAlert(ctx, a, now, to...); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{0, 1, 0} {
		if err := sendNow(cp); err != nil {
			t.Fatal(err)
		}
		if got := h.take("up.example.com"); len(got) != want {
			t.Fatalf("at %s: %q, want %d", now, got, want)
		}
		now = now.Add(state.AlertHold)
	}
}

// One that arrived while the database was away is only recorded later.
func TestAlertArrivedUnrecorded(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	cp, h := sendSetup(t, &now, "up.example.com")
	fail(t, cp, &now)
	due, err := cp.store.DueAlerts(ctx, nil, now)
	if err != nil || len(due) != 1 {
		t.Fatalf("due: %+v %v", due, err)
	}
	cp.sender.arrived[due[0].ID] = true
	if err := sendNow(cp); err != nil {
		t.Fatal(err)
	}
	if h.tries["up.example.com"] != 0 || len(cp.sender.arrived) != 0 {
		t.Errorf("sent %d times, still remembered: %v", h.tries["up.example.com"], cp.sender.arrived)
	}
	if due, err := cp.store.DueAlerts(ctx, nil, now.Add(time.Hour)); err != nil || len(due) != 0 {
		t.Errorf("still due: %+v %v", due, err)
	}
}

// A channel that does not answer holds up neither the checks nor the others,
// and is not sent the same again meanwhile.
func TestSlowChannelHoldsNothingUp(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	cp, h := sendSetup(t, &now, "up.example.com", "slow.example.com")
	hang := make(chan struct{})
	h.hang["slow.example.com"] = hang
	fail(t, cp, &now)
	for range 3 {
		if err := cp.sendDueAlerts(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; len(h.take("up.example.com")) == 0; i++ {
		if i > 500 {
			t.Fatal("the other channel waits")
		}
		time.Sleep(10 * time.Millisecond)
	}
	reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, now)
	if err := cp.CheckAlerts(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cp.sendDueAlerts(ctx); err != nil {
		t.Fatal(err)
	}
	close(hang)
	if err := sendNow(cp); err != nil {
		t.Fatal(err)
	}
	cp.sender.wg.Wait()
	if err := sendNow(cp); err != nil {
		t.Fatal(err)
	}
	got := h.take("slow.example.com")
	if len(got) != 2 || !strings.Contains(got[0], "alert.firing") || !strings.Contains(got[1], "alert.resolved") || strings.Contains(got[1], "could not be delivered") {
		t.Errorf("the slow channel got %q", got)
	}
}
