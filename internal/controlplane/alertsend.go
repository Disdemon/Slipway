package controlplane

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/Disdemon/Slipway/internal/state"
)

// Sending alerts until they arrive: see docs/adr/0130-alerts-that-arrive.md.

// AlertSendInterval is how often slipd looks for messages to try again. New
// ones go at once.
const AlertSendInterval = 10 * time.Second

// alertPauses are the waits after each try that failed, an hour in all. The
// try after the last one is the last.
var alertPauses = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 30 * time.Minute}

// alertSender sends to each target on its own, so that one that does not
// answer holds up nobody else.
type alertSender struct {
	// soon asks for a look at what is due before the next one.
	soon chan struct{}
	wg   sync.WaitGroup
	// phones is how many devices are sent to at once: a team's are mostly at
	// one push service.
	phones chan struct{}

	mu sync.Mutex
	// busy are the targets being sent to. Each has one sender at a time, so
	// that messages arrive in order.
	busy map[string]bool
	// arrived are messages that arrived when the database could not be told:
	// they are not sent again.
	arrived map[int64]bool
}

func newAlertSender() *alertSender {
	return &alertSender{soon: make(chan struct{}, 1), phones: make(chan struct{}, 16), busy: map[string]bool{}, arrived: map[int64]bool{}}
}

func (s *alertSender) wake() {
	select {
	case s.soon <- struct{}{}:
	default:
	}
}

func (s *alertSender) busyNow() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.busy))
	for id := range s.busy {
		out = append(out, id)
	}
	return out
}

// alertTargets are who is told of an alert: the channels that get its rule,
// and the devices of members who may know of it.
func (cp *ControlPlane) alertTargets(ctx context.Context, a state.Alert) ([]state.AlertTarget, error) {
	chans, err := cp.store.ListAlertChannels(ctx)
	if err != nil {
		return nil, err
	}
	var out []state.AlertTarget
	for _, c := range chans {
		if wants(c, a.Rule) {
			out = append(out, state.AlertTarget{Channel: c.ID})
		}
	}
	devices, users, err := cp.devicesAndUsers(ctx)
	if err != nil {
		return nil, err
	}
	for _, d := range devices {
		if u, ok := users[d.UserID]; ok && !d.Gone && mayHear(a, d, u) {
			out = append(out, state.AlertTarget{Device: d.ID})
		}
	}
	return out, nil
}

// alertSendLoop sends what is due until ctx ends, and then finishes the
// messages that are on their way.
func (cp *ControlPlane) alertSendLoop(ctx context.Context) {
	defer cp.sender.wg.Wait()
	tick := time.NewTicker(AlertSendInterval)
	defer tick.Stop()
	for {
		if err := cp.sendDueAlerts(ctx); err != nil && ctx.Err() == nil {
			cp.log.Error("send alerts", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-cp.sender.soon:
		}
	}
}

// sendDueAlerts starts sending the messages that are due, and waits for none.
func (cp *ControlPlane) sendDueAlerts(ctx context.Context) error {
	// Who is busy is asked first: a target that is done after this has its
	// results in the database by the time that is read.
	due, err := cp.store.DueAlerts(ctx, cp.sender.busyNow(), cp.now())
	if err != nil || len(due) == 0 {
		return err
	}
	chans, err := cp.store.ListAlertChannels(ctx)
	if err != nil {
		return err
	}
	channels := map[string]state.AlertChannel{}
	for _, c := range chans {
		channels[c.ID] = c
	}
	list, users, err := cp.devicesAndUsers(ctx)
	if err != nil {
		return err
	}
	devices := map[string]state.Device{}
	for _, d := range list {
		devices[d.ID] = d
	}
	byTarget := map[state.AlertTarget][]state.AlertDelivery{}
	for _, d := range due {
		byTarget[d.Target] = append(byTarget[d.Target], d)
	}
	for t, messages := range byTarget {
		send := func(ctx context.Context, a state.Alert) error {
			c, ok := channels[t.Channel]
			if !ok || !wants(c, a.Rule) {
				return errUnwanted
			}
			return cp.tellChannel(ctx, c, a)
		}
		if t.Device != "" {
			send = func(ctx context.Context, a state.Alert) error {
				cp.sender.phones <- struct{}{}
				defer func() { <-cp.sender.phones }()
				d := devices[t.Device]
				if u, ok := users[d.UserID]; !ok || d.Gone || !mayHear(a, d, u) {
					return errUnwanted
				}
				key, err := cp.pushKey(ctx)
				if err != nil {
					return err
				}
				m, urgency := cp.pushMessage(a)
				return cp.push(ctx, key, d, m, urgency)
			}
		}
		cp.sender.mu.Lock()
		cp.sender.busy[t.ID()] = true
		cp.sender.mu.Unlock()
		cp.sender.wg.Go(func() { cp.pass(func() { cp.sendInOrder(ctx, t, messages, send) }) })
	}
	return nil
}

// errUnwanted ends a message whose channel no longer gets the rule, or whose
// device's member may no longer know of it.
var errUnwanted = errors.New("no longer wanted there")

// sendInOrder sends one target its messages, one after another.
func (cp *ControlPlane) sendInOrder(ctx context.Context, t state.AlertTarget, messages []state.AlertDelivery, send func(context.Context, state.Alert) error) {
	recorded := true
	defer func() {
		cp.sender.mu.Lock()
		delete(cp.sender.busy, t.ID())
		cp.sender.mu.Unlock()
		if recorded {
			cp.sender.wake() // for what came in meanwhile
		}
	}()
	for _, d := range messages {
		if ctx.Err() != nil {
			return
		}
		// One that is on its way is finished when slipd stops: cut off, it
		// would not be known whether it arrived.
		err := cp.sendOne(context.WithoutCancel(ctx), d, send)
		if err != nil {
			recorded = false
			cp.log.Warn("record alert delivery", "to", t.ID(), "alert", d.Alert.ID, "err", err)
		}
	}
}

// sendOne sends a message, unless it arrived already, and records how that
// went. Its error is one of recording.
func (cp *ControlPlane) sendOne(ctx context.Context, d state.AlertDelivery, send func(context.Context, state.Alert) error) error {
	cp.sender.mu.Lock()
	arrived := cp.sender.arrived[d.ID]
	cp.sender.mu.Unlock()
	var err error
	if !arrived {
		err = send(ctx, alertToTell(d))
	}
	if err == nil {
		err := cp.store.AlertArrived(ctx, d.ID, cp.now())
		cp.sender.mu.Lock()
		defer cp.sender.mu.Unlock()
		if err != nil {
			cp.sender.arrived[d.ID] = true
		} else {
			delete(cp.sender.arrived, d.ID)
		}
		return err
	}
	var next *time.Time
	final := errors.Is(err, errUnwanted) || errors.Is(err, errGone)
	if !final && d.Attempts < len(alertPauses) {
		at := cp.now().Add(alertPauses[d.Attempts])
		next = &at
	}
	if !final {
		cp.log.Warn("send alert", "to", d.Target.ID(), "rule", d.Alert.Rule, "alert", d.Alert.ID, "try", d.Attempts+1, "again", next != nil, "err", err)
	}
	return cp.store.AlertFailed(ctx, d.ID, err.Error(), next)
}

// alertToTell is the alert as its message tells it.
func alertToTell(d state.AlertDelivery) state.Alert {
	a := d.Alert
	if a.Investigating {
		a.Message += " Slipway's AI is investigating: its diagnosis, and any fix it proposes, will be on the service's Diagnosis tab."
	}
	if d.Unannounced {
		a.Message += fmt.Sprintf(" This started at %s, but the message about it could not be delivered here.", a.StartedAt.UTC().Format(alertTimeFormat))
	}
	if d.Again {
		a.Message += " It has started again since."
	}
	return a
}

// pushMessage is an alert as a device shows it.
func (cp *ControlPlane) pushMessage(a state.Alert) (PushMessage, webpush.Urgency) {
	m := PushMessage{Title: alertTitle(a), Body: a.Message, Path: cp.alertPath(a), Item: "alert:" + strconv.FormatInt(a.ID, 10)}
	switch {
	case a.Rule == RuleUpdate:
		m.Item = "update"
		return m, webpush.UrgencyNormal
	case !a.Firing:
		m.Quiet = true
		return m, webpush.UrgencyNormal
	}
	return m, webpush.UrgencyHigh
}

// mayHear is whether a member's device is told of an alert.
func mayHear(a state.Alert, d state.Device, u state.User) bool {
	want, role := state.WantAlerts, state.RoleViewer
	if a.Rule == RuleUpdate {
		want, role = state.WantUpdates, state.RoleAdmin
	}
	return d.Wanted(want) && state.RoleRank(u.Role) >= state.RoleRank(role) && (a.Project == "" || u.CanReach(a.Project))
}

// devicesAndUsers lists every device, and the members by ID if there are any.
func (cp *ControlPlane) devicesAndUsers(ctx context.Context) ([]state.Device, map[string]state.User, error) {
	devices, err := cp.store.ListDevices(ctx, "")
	if err != nil || len(devices) == 0 {
		return nil, nil, err
	}
	list, err := cp.store.ListUsers(ctx)
	if err != nil {
		return nil, nil, err
	}
	users := map[string]state.User{}
	for _, u := range list {
		users[u.ID] = u
	}
	return devices, users, nil
}
