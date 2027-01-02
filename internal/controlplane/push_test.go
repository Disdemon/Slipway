package controlplane

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

// phone is a browser that takes notifications: it has the private keys, and
// reads a message as RFC 8291 says.
type phone struct {
	key  *ecdh.PrivateKey
	auth []byte
}

func newPhone(t *testing.T) phone {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p := phone{key, make([]byte, 16)}
	_, _ = rand.Read(p.auth)
	return p
}

func (p phone) request(name string, wants ...string) DeviceRequest {
	b64 := base64.RawURLEncoding.EncodeToString
	return DeviceRequest{Name: name, URL: "https://fcm.googleapis.com/fcm/send/" + strings.ToLower(name), Wants: wants,
		Keys: state.DeviceKeys{P256dh: b64(p.key.PublicKey().Bytes()), Auth: b64(p.auth)}}
}

func (p phone) read(t *testing.T, body []byte) PushMessage {
	t.Helper()
	salt, theirs, sealed := body[:16], body[21:21+int(body[20])], body[21+int(body[20]):]
	pub, err := ecdh.P256().NewPublicKey(theirs)
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := p.key.ECDH(pub)
	ikm, _ := hkdf.Key(sha256.New, shared, p.auth, "WebPush: info\x00"+string(p.key.PublicKey().Bytes())+string(theirs), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, sealed, nil)
	if err != nil {
		t.Fatalf("the phone cannot read it: %v", err)
	}
	var m PushMessage
	if err := json.Unmarshal(plain[:slices.Index(plain, 2)], &m); err != nil {
		t.Fatal(err)
	}
	return m
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDevices(t *testing.T) {
	now := time.Date(2027, 6, 1, 12, 0, 0, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	if _, err := cp.CreateProject(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	got := map[string][]byte{}
	answer := http.StatusCreated
	cp.alertHTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") || r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("TTL") != "86400" {
			t.Errorf("headers: %v", r.Header)
		}
		b, _ := io.ReadAll(r.Body)
		got[r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]] = b
		return &http.Response{StatusCode: answer, Status: http.StatusText(answer), Body: http.NoBody}, nil
	})}
	sent := func() []string {
		mu.Lock()
		defer mu.Unlock()
		names := []string{}
		for n := range got {
			names = append(names, n)
		}
		slices.Sort(names)
		return names
	}
	expect := func(what string, want ...string) {
		t.Helper()
		if s := sent(); !slices.Equal(s, want) {
			t.Errorf("%s: told %q, want %q", what, s, want)
		}
		mu.Lock()
		clear(got)
		mu.Unlock()
	}

	users, phones, ids := map[string]state.User{}, map[string]phone{}, map[string]string{}
	add := func(name, role string, projects []string, wants ...string) {
		t.Helper()
		u, err := cp.store.CreateUser(ctx, state.User{ID: "usr_" + name, Email: name + "@example.test", Role: role, CreatedAt: now, PasswordHash: "x",
			AllProjects: projects == nil, Projects: projects}, false)
		if err != nil {
			t.Fatal(err)
		}
		users[name], phones[name] = u, newPhone(t)
		d, err := cp.AddDevice(ctx, u.ID, phones[name].request(name, wants...))
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = d.ID
	}
	all := []string{state.WantAlerts, state.WantApprovals, state.WantUpdates}
	add("admin", state.RoleAdmin, nil, all...)
	add("dev", state.RoleDeveloper, nil, all...)
	add("viewer", state.RoleViewer, nil, all...)
	add("blogger", state.RoleDeveloper, []string{"blog"}, all...)
	add("calm", state.RoleAdmin, nil, state.WantApprovals)

	down := state.Alert{ID: 7, Rule: RuleServiceDown, Subject: "shop/web", Project: "shop", Environment: "production", Service: "web", Message: "It stopped.", Firing: true, StartedAt: now}
	if n := cp.sendAlert(ctx, down); n != 3 {
		t.Errorf("%d got it", n)
	}
	mu.Lock()
	m := phones["dev"].read(t, got["dev"])
	if strings.Contains(string(got["dev"]), "shop") {
		t.Error("the push service can read it")
	}
	mu.Unlock()
	if m.Item != "alert:7" || m.Path != "/projects/shop/production/services/web" || !strings.Contains(m.Title, "shop/web") || m.Body != "It stopped." || m.Quiet {
		t.Errorf("message %+v", m)
	}
	expect("an alert of shop", "admin", "dev", "viewer")
	// One about a server is for everyone who wants alerts.
	cp.sendAlert(ctx, state.Alert{ID: 8, Rule: RuleNodeOffline, Subject: "node-1", NodeID: "node-1", StartedAt: now})
	mu.Lock()
	if m := phones["blogger"].read(t, got["blogger"]); !m.Quiet || m.Path != "/servers" {
		t.Errorf("over: %+v", m)
	}
	mu.Unlock()
	expect("an alert of a server", "admin", "blogger", "dev", "viewer")
	cp.sendAlert(ctx, state.Alert{Rule: RuleUpdate, Subject: "v9 is out", Firing: true, StartedAt: now})
	expect("an update", "admin")

	waits := state.Plan{ID: 3, Project: "shop", Environment: "production", Service: "web", Summary: "Restart it.", Status: state.PlanProposed, RequestedBy: "DEV@example.test"}
	cp.pushPlan(ctx, waits)
	for i := 0; i < 200 && len(sent()) < 2; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if m := phones["calm"].read(t, got["calm"]); m.Path != "/approvals#plan-3" || m.Item != "plan:3" {
		t.Errorf("plan: %+v", m)
	}
	mu.Unlock()
	expect("a plan the developer asked for", "admin", "calm")

	// A browser that gave up its address is not asked again.
	answer = http.StatusGone
	if err := cp.TestDevice(ctx, users["dev"].ID, ids["dev"]); err == nil {
		t.Error("the test arrived")
	}
	answer = http.StatusCreated
	mu.Lock()
	clear(got)
	mu.Unlock()
	cp.sendAlert(ctx, down)
	expect("after dev's is gone", "admin", "viewer")
	list, _ := cp.ListDevices(ctx, users["dev"].ID)
	if len(list) != 1 || !list[0].Gone || list[0].Error == "" {
		t.Errorf("dev's: %+v", list)
	}
	if shown, _ := json.Marshal(list); strings.Contains(string(shown), "googleapis") || strings.Contains(string(shown), "p256dh") {
		t.Errorf("shown: %s", shown)
	}
	// Turned on again under a new address, it takes the old one's place.
	again := phones["dev"].request("dev2", state.WantAlerts)
	again.Replaces = ids["dev"]
	if _, err := cp.AddDevice(ctx, users["dev"].ID, again); err != nil {
		t.Fatal(err)
	}
	if list, _ := cp.ListDevices(ctx, users["dev"].ID); len(list) != 1 || list[0].Gone || list[0].Name != "dev2" {
		t.Errorf("dev's: %+v", list)
	}

	// Nobody changes someone else's, and somebody new on a browser has it.
	if err := cp.DeleteDevice(ctx, users["viewer"].ID, ids["admin"]); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("someone else's: %v", err)
	}
	if err := cp.SetDeviceWants(ctx, users["viewer"].ID, ids["admin"], all); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("someone else's: %v", err)
	}
	if _, err := cp.AddDevice(ctx, users["viewer"].ID, phones["admin"].request("admin", state.WantAlerts)); err != nil {
		t.Fatal(err)
	}
	if list, _ := cp.ListDevices(ctx, users["admin"].ID); len(list) != 0 {
		t.Errorf("admin's: %+v", list)
	}

	for what, change := range map[string]func(*DeviceRequest){
		"inside":  func(r *DeviceRequest) { r.URL = "https://10.0.0.1/x" },
		"plain":   func(r *DeviceRequest) { r.URL = "http://fcm.googleapis.com/x" },
		"port":    func(r *DeviceRequest) { r.URL = "https://fcm.googleapis.com:8443/x" },
		"alike":   func(r *DeviceRequest) { r.URL = "https://evilpush.apple.com.example.com/x" },
		"key":     func(r *DeviceRequest) { r.Keys.P256dh = "AAAA" },
		"secret":  func(r *DeviceRequest) { r.Keys.Auth = "" },
		"nothing": func(r *DeviceRequest) { r.Wants = nil },
		"unknown": func(r *DeviceRequest) { r.Wants = []string{"everything"} },
	} {
		req := newPhone(t).request("x", state.WantAlerts)
		change(&req)
		if _, err := cp.AddDevice(ctx, users["dev"].ID, req); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%s: %v", what, err)
		}
	}

	// A new password ends them, as it does sessions.
	if _, err := cp.store.SetPassword(ctx, "dev@example.test", "y"); err != nil {
		t.Fatal(err)
	}
	if list, _ := cp.ListDevices(ctx, users["dev"].ID); len(list) != 0 {
		t.Errorf("after a new password: %+v", list)
	}
}
