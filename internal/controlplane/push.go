package controlplane

import (
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/Disdemon/Slipway/internal/state"
)

// Notifications on members' own devices, over Web Push; see
// docs/adr/0115-on-your-phone.md.

// pushServices are the hosts browsers get their messages from. slipd sends
// nowhere else, whatever address a member's browser claims to have.
var pushServices = []string{
	"fcm.googleapis.com",         // Chrome, Edge on Android, Brave, Opera, Samsung Internet
	".push.services.mozilla.com", // Firefox
	".push.apple.com",            // Safari, and every browser on an iPhone
	".notify.windows.com",        // Edge on Windows
}

// pushSubject is who push services can turn to about the messages.
const pushSubject = "https://github.com/Disdemon/Slipway"

// pushFor is how long a push service keeps a message for a device that is
// off or has no connection.
const pushFor = 24 * time.Hour

// DeviceRequest is a browser's subscription, and what it is told of.
type DeviceRequest struct {
	Name string `json:"name"`
	// URL is the browser's address at its push service.
	URL  string           `json:"url"`
	Keys state.DeviceKeys `json:"keys"`
	// Wants is any of alerts, approvals and updates.
	Wants []string `json:"wants"`
	// Replaces is the ID the same browser had before.
	Replaces string `json:"replaces,omitempty"`
}

// PushMessage is what a device gets, encrypted so that only it can read it.
type PushMessage struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	// Path is the dashboard's page it is about.
	Path string `json:"path"`
	// Item is the inbox item, which a new message about it replaces.
	Item string `json:"item"`
	// Quiet makes no sound: what was wrong is over.
	Quiet bool `json:"quiet,omitempty"`
}

// PushPublicKey is what a browser subscribes with.
func (cp *ControlPlane) PushPublicKey(ctx context.Context) (string, error) {
	k, err := cp.pushKey(ctx)
	return k.Public, err
}

func (cp *ControlPlane) pushKey(ctx context.Context) (state.PushKey, error) {
	return cp.store.PushKey(ctx, func() (k state.PushKey, err error) {
		k.Private, k.Public, err = webpush.GenerateVAPIDKeys()
		return k, err
	})
}

// ListDevices lists the member's devices.
func (cp *ControlPlane) ListDevices(ctx context.Context, userID string) ([]state.Device, error) {
	list, err := cp.store.ListDevices(ctx, userID)
	if list == nil {
		list = []state.Device{}
	}
	return list, err
}

// deviceID is made of the endpoint, so that a browser can work out its own.
func deviceID(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:16])
}

// AddDevice sends the member's notifications to a browser from now on.
func (cp *ControlPlane) AddDevice(ctx context.Context, userID string, req DeviceRequest) (state.Device, error) {
	d := state.Device{UserID: userID, Endpoint: req.URL, Keys: req.Keys, CreatedAt: cp.now()}
	invalid := func(format string, a ...any) (state.Device, error) {
		return state.Device{}, fmt.Errorf("%w: "+format, append([]any{ErrInvalidArgument}, a...)...)
	}
	u, err := url.Parse(req.URL)
	if err != nil || len(req.URL) > 2000 || u.Scheme != "https" || u.User != nil || u.Port() != "" || !isPushService(u.Hostname()) {
		return invalid("this browser gets its notifications from a service Slipway does not know")
	}
	point, err1 := decodeKey(req.Keys.P256dh)
	secret, err2 := decodeKey(req.Keys.Auth)
	if _, err := ecdh.P256().NewPublicKey(point); err1 != nil || err2 != nil || err != nil || len(secret) != 16 {
		return invalid("the browser's keys cannot be read")
	}
	if d.Name = clipRunes(strings.Join(strings.Fields(req.Name), " "), 60); d.Name == "" {
		d.Name = "A browser"
	}
	if d.Wants, err = deviceWants(req.Wants); err != nil {
		return state.Device{}, err
	}
	d.ID = deviceID(d.Endpoint)
	if err := cp.store.SaveDevice(ctx, d, req.Replaces); err != nil {
		return state.Device{}, storeErr(err)
	}
	return d, nil
}

func isPushService(host string) bool {
	host = strings.ToLower(host)
	return slices.ContainsFunc(pushServices, func(s string) bool { return host == s || s[0] == '.' && strings.HasSuffix(host, s) })
}

func decodeKey(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

func deviceWants(wants []string) ([]string, error) {
	out := []string{}
	for _, w := range []string{state.WantAlerts, state.WantApprovals, state.WantUpdates} {
		if slices.Contains(wants, w) {
			out = append(out, w)
		}
	}
	for _, w := range wants {
		if !slices.Contains(out, w) {
			return nil, fmt.Errorf("%w: a device is told of alerts, approvals and updates, not of %q", ErrInvalidArgument, w)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: choose what to be told of, or remove the device", ErrInvalidArgument)
	}
	return out, nil
}

// SetDeviceWants sets what one of the member's devices is told of.
func (cp *ControlPlane) SetDeviceWants(ctx context.Context, userID, id string, wants []string) error {
	wants, err := deviceWants(wants)
	if err != nil {
		return err
	}
	return storeErr(cp.store.SetDeviceWants(ctx, userID, id, wants))
}

// DeleteDevice ends a device's notifications.
func (cp *ControlPlane) DeleteDevice(ctx context.Context, userID, id string) error {
	return storeErr(cp.store.DeleteDevice(ctx, userID, id))
}

// TestDevice sends one of the member's devices a notification.
func (cp *ControlPlane) TestDevice(ctx context.Context, userID, id string) error {
	devices, err := cp.store.ListDevices(ctx, userID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(devices, func(d state.Device) bool { return d.ID == id })
	if i < 0 {
		return fmt.Errorf("%w: you have no such device", state.ErrNotFound)
	}
	key, err := cp.pushKey(ctx)
	if err != nil {
		return err
	}
	if err := cp.push(ctx, key, devices[i], PushMessage{Title: "Notifications work", Body: "This is how Slipway tells you when something needs you.", Path: "/", Item: "test"}, webpush.UrgencyHigh); err != nil {
		return unavailableError{"the test did not arrive: " + err.Error()}
	}
	return nil
}

// pushAlert tells the devices of everyone who may know of an alert, and
// returns how many got it.
func (cp *ControlPlane) pushAlert(ctx context.Context, a state.Alert) int {
	want, role, urgency := state.WantAlerts, state.RoleViewer, webpush.UrgencyHigh
	m := PushMessage{Title: alertTitle(a), Body: a.Message, Path: cp.alertPath(a), Item: "alert:" + strconv.FormatInt(a.ID, 10)}
	switch {
	case a.Rule == RuleUpdate:
		want, role, urgency = state.WantUpdates, state.RoleAdmin, webpush.UrgencyNormal
		m.Item = "update"
	case !a.Firing:
		m.Quiet, urgency = true, webpush.UrgencyNormal
	}
	return cp.pushTo(ctx, m, urgency, func(d state.Device, u state.User) bool {
		return d.Wanted(want) && state.RoleRank(u.Role) >= state.RoleRank(role) && (a.Project == "" || u.CanReach(a.Project))
	})
}

// pushPlan tells the devices of everyone who may approve a plan that it
// waits, except those of who asked for it: unless it is a fix of the code,
// which takes minutes to write. It does not wait for them.
func (cp *ControlPlane) pushPlan(ctx context.Context, p state.Plan) {
	label := state.Service{Project: p.Project, Environment: p.Environment, Name: p.Service}.Label()
	m := PushMessage{Title: "Needs your approval: " + label, Body: p.Summary, Path: "/approvals#plan-" + strconv.FormatInt(p.ID, 10), Item: "plan:" + strconv.FormatInt(p.ID, 10)}
	ctx = context.WithoutCancel(ctx)
	go cp.pushTo(ctx, m, webpush.UrgencyHigh, func(d state.Device, u state.User) bool {
		return d.Wanted(state.WantApprovals) && state.RoleRank(u.Role) >= state.RoleRank(state.RoleDeveloper) && u.CanReach(p.Project) &&
			(p.Code || !strings.EqualFold(u.Email, p.RequestedBy))
	})
}

// pushTo sends a message to the devices that may have it, at once, and
// returns how many push services took it.
func (cp *ControlPlane) pushTo(ctx context.Context, m PushMessage, urgency webpush.Urgency, may func(state.Device, state.User) bool) int {
	devices, err := cp.store.ListDevices(ctx, "")
	if err != nil || len(devices) == 0 {
		if err != nil {
			cp.log.Warn("list devices", "err", err)
		}
		return 0
	}
	list, err := cp.store.ListUsers(ctx)
	if err != nil {
		cp.log.Warn("list members", "err", err)
		return 0
	}
	users := map[string]state.User{}
	for _, u := range list {
		users[u.ID] = u
	}
	key, err := cp.pushKey(ctx)
	if err != nil {
		cp.log.Warn("read the key for notifications", "err", err)
		return 0
	}
	var wg sync.WaitGroup
	var arrived atomic.Int64
	// A few at a time: a team's devices are mostly at one push service.
	room := make(chan struct{}, 16)
	for _, d := range devices {
		if u, ok := users[d.UserID]; !ok || d.Gone || !may(d, u) {
			continue
		}
		wg.Go(func() {
			room <- struct{}{}
			defer func() { <-room }()
			if err := cp.push(ctx, key, d, m, urgency); err != nil {
				cp.log.Warn("send notification", "device", d.ID, "err", err)
				return
			}
			arrived.Add(1)
		})
	}
	wg.Wait()
	return int(arrived.Load())
}

var errGone = errors.New("the browser no longer takes notifications: turn them on there again")

// push sends one message to one device, and records how that went.
func (cp *ControlPlane) push(ctx context.Context, key state.PushKey, d state.Device, m PushMessage, urgency webpush.Urgency) error {
	// A message takes at most 4 KB, and phones show a few lines.
	m.Title, m.Body = clipRunes(m.Title, 120), clipRunes(m.Body, 400)
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, deliverTimeout)
	defer cancel()
	err = func() error {
		resp, err := webpush.SendNotificationWithContext(ctx, body, &webpush.Subscription{Endpoint: d.Endpoint, Keys: webpush.Keys{P256dh: d.Keys.P256dh, Auth: d.Keys.Auth}},
			&webpush.Options{HTTPClient: cp.alertClient(), Subscriber: pushSubject, TTL: int(pushFor.Seconds()), Urgency: urgency, VAPIDPublicKey: key.Public, VAPIDPrivateKey: key.Private})
		if err != nil {
			// The address works as a password: say where without it.
			var uerr *url.Error
			if errors.As(err, &uerr) {
				err = uerr.Err
			}
			return fmt.Errorf("could not reach the browser's push service: %w", err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		switch {
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
			return errGone
		case resp.StatusCode >= 300:
			return fmt.Errorf("the browser's push service answered %s", resp.Status)
		}
		return nil
	}()
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if err := cp.store.RecordPush(context.WithoutCancel(ctx), d.ID, cp.now(), msg, errors.Is(err, errGone)); err != nil {
		cp.log.Warn("record notification", "device", d.ID, "err", err)
	}
	return err
}
