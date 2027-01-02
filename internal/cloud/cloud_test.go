package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeAPI answers a provider's requests from a table of method+path to body.
func fakeAPI(t *testing.T, routes map[string]string, got *[]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"unable to authenticate","code":"unauthorized"}}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		*got = append(*got, r.Method+" "+r.URL.RequestURI()+" "+string(body))
		key := r.Method + " " + r.URL.Path
		reply, ok := routes[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"id":"not_found","message":"The resource you were accessing could not be found."}`)
			return
		}
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestHetzner(t *testing.T) {
	var got []string
	srv := fakeAPI(t, map[string]string{
		"GET /ssh_keys":  `{"ssh_keys":[]}`,
		"GET /locations": `{"locations":[{"name":"fsn1","city":"Falkenstein","country":"DE"},{"name":"ash","city":"Ashburn, VA","country":"US"}]}`,
		"GET /server_types": `{"server_types":[
			{"name":"cx32","cores":4,"memory":8,"disk":80,"architecture":"x86","prices":[{"location":"fsn1","price_monthly":{"gross":"8.2110"}}]},
			{"name":"cax11","cores":2,"memory":4,"disk":40,"architecture":"arm","prices":[{"location":"fsn1","price_monthly":{"gross":"4.5100"}},{"location":"ash","price_monthly":{"gross":"5.1000"}}]},
			{"name":"cx11","cores":1,"memory":2,"disk":20,"architecture":"x86","deprecated":true,"prices":[]}]}`,
		"POST /servers":      `{"server":{"id":42,"name":"web-1","status":"initializing","public_net":{"ipv4":{"ip":"203.0.113.10"},"ipv6":{"ip":"2001:db8:1::/64"}}}}`,
		"GET /servers/42":    `{"server":{"id":42,"name":"web-1","status":"running","public_net":{"ipv4":{"ip":"203.0.113.10"},"ipv6":{"ip":"2001:db8:1::/64"}}}}`,
		"DELETE /servers/42": ``,
	}, &got)
	p, err := New(Hetzner, "tok", srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := p.Check(ctx); err != nil {
		t.Fatal(err)
	}
	o, err := p.Options(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Regions) != 2 || o.Regions[0].Name != "Falkenstein, DE" || len(o.Sizes) != 2 || o.Sizes[0].ID != "cax11" ||
		o.Sizes[0].Arch != "arm64" || o.Sizes[0].Monthly != 4.51 || o.Sizes[0].Prices["ash"] != 5.1 || o.Sizes[1].MemoryMB != 8192 || len(o.Images) != 3 {
		t.Fatalf("options %+v", o)
	}
	s, err := p.Create(ctx, CreateRequest{Name: "web-1", Region: "fsn1", Size: "cax11", Image: "ubuntu-24.04", UserData: "#!/bin/sh\n"})
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != "42" || s.IPv4 != "203.0.113.10" || s.IPv6 != "2001:db8:1::1" {
		t.Fatalf("server %+v", s)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(strings.SplitN(got[len(got)-1], " ", 3)[2]), &body)
	if body["server_type"] != "cax11" || body["location"] != "fsn1" || body["user_data"] != "#!/bin/sh\n" {
		t.Fatalf("create body %v", body)
	}
	if s, err = p.Get(ctx, "42"); err != nil || s.Status != "running" {
		t.Fatalf("get %+v %v", s, err)
	}
	if _, err := p.Get(ctx, "7"); !errors.Is(err, ErrGone) {
		t.Fatalf("gone: %v", err)
	}
	if err := p.Delete(ctx, "42"); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(ctx, "7"); err != nil {
		t.Fatalf("deleting a gone server: %v", err)
	}
	bad, _ := New(Hetzner, "nope", srv.URL, nil)
	if err := bad.Check(ctx); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("bad token: %v", err)
	}
}

func TestDigitalOcean(t *testing.T) {
	var got []string
	srv := fakeAPI(t, map[string]string{
		"GET /account": `{"account":{"status":"active"}}`,
		"GET /regions": `{"regions":[{"slug":"fra1","name":"Frankfurt 1","available":true},{"slug":"old1","name":"Old","available":false}]}`,
		"GET /sizes": `{"sizes":[
			{"slug":"s-1vcpu-512mb-10gb","memory":512,"vcpus":1,"disk":10,"price_monthly":4,"regions":["fra1"],"available":true},
			{"slug":"s-2vcpu-2gb","memory":2048,"vcpus":2,"disk":60,"price_monthly":18,"regions":["fra1"],"available":true},
			{"slug":"s-1vcpu-1gb","memory":1024,"vcpus":1,"disk":25,"price_monthly":6,"regions":["fra1"],"available":true}]}`,
		"POST /droplets":     `{"droplet":{"id":9,"name":"web-2","status":"new","networks":{"v4":[],"v6":[]}}}`,
		"GET /droplets/9":    `{"droplet":{"id":9,"name":"web-2","status":"active","networks":{"v4":[{"ip_address":"10.0.0.2","type":"private"},{"ip_address":"198.51.100.9","type":"public"}],"v6":[{"ip_address":"2001:db8::9","type":"public"}]}}}`,
		"DELETE /droplets/9": ``,
	}, &got)
	p, _ := New(DigitalOcean, "tok", srv.URL, nil)
	ctx := context.Background()
	if err := p.Check(ctx); err != nil {
		t.Fatal(err)
	}
	o, err := p.Options(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Regions) != 1 || len(o.Sizes) != 2 || o.Sizes[0].ID != "s-1vcpu-1gb" || o.Sizes[0].Currency != "USD" {
		t.Fatalf("options %+v", o)
	}
	s, err := p.Create(ctx, CreateRequest{Name: "web-2", Region: "fra1", Size: "s-1vcpu-1gb", Image: "ubuntu-24-04-x64"})
	if err != nil || s.ID != "9" || s.IPv4 != "" {
		t.Fatalf("create %+v %v", s, err)
	}
	if s, err = p.Get(ctx, "9"); err != nil || s.IPv4 != "198.51.100.9" || s.IPv6 != "2001:db8::9" {
		t.Fatalf("get %+v %v", s, err)
	}
	if err := p.Delete(ctx, "9"); err != nil {
		t.Fatal(err)
	}
}

func TestUserDataAndNames(t *testing.T) {
	ud := UserData("curl -fsSL https://example.com/install.sh | sudo sh -s -- join --server dok.example.com:7443 --token sj1.abc")
	if !strings.HasPrefix(ud, "#!/bin/sh\n") || !strings.Contains(ud, "| sh -s -- join --server dok.example.com:7443 --token sj1.abc") || strings.Contains(ud, "sudo") {
		t.Fatalf("user data:\n%s", ud)
	}
	for _, ok := range []string{"web-1", "a", "node9"} {
		if err := ValidName(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-a", "a-", "Web", "a_b", strings.Repeat("a", 64)} {
		if ValidName(bad) == nil {
			t.Errorf("%q is valid", bad)
		}
	}
	if _, err := New("aws", "tok", "", nil); err == nil {
		t.Fatal("unknown provider")
	}
}

// A server is found again by the marker it was made with, and only a clear no
// counts as one.
func TestFind(t *testing.T) {
	for provider, c := range map[string]struct{ path, body, none, create, asked string }{
		Hetzner: {"/servers", `{"servers":[{"id":42,"status":"running","public_net":{"ipv4":{"ip":"203.0.113.10"},"ipv6":{"ip":""}}}]}`, `{"servers":[]}`,
			`"dokforge-id":"cs_1"`, "GET /servers?label_selector=dokforge-id%3D%3Dcs_1"},
		DigitalOcean: {"/droplets", `{"droplets":[{"id":42,"status":"active","networks":{"v4":[{"ip_address":"203.0.113.10","type":"public"}],"v6":[]}}]}`, `{"droplets":[]}`,
			`"dokforge_cs_1"`, "GET /droplets?tag_name=dokforge_cs_1"},
	} {
		var got []string
		routes := map[string]string{"GET " + c.path: c.body, "POST " + c.path: `{}`}
		srv := fakeAPI(t, routes, &got)
		p, err := New(provider, "tok", srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		if _, err := p.Create(ctx, CreateRequest{Name: "web", Marker: "cs_1"}); err != nil || !strings.Contains(got[len(got)-1], c.create) {
			t.Errorf("%s: %v, %s", provider, err, got[len(got)-1])
		}
		if s, err := p.Find(ctx, "cs_1"); err != nil || s.ID != "42" || s.IPv4 != "203.0.113.10" || !strings.HasPrefix(got[len(got)-1], c.asked) {
			t.Errorf("%s: %+v, %v, %s", provider, s, err, got[len(got)-1])
		}
		routes["GET "+c.path] = c.none
		if _, err := p.Find(ctx, "cs_1"); !errors.Is(err, ErrGone) {
			t.Errorf("%s: %v", provider, err)
		}
		wrong, _ := New(provider, "nope", srv.URL, nil)
		if _, err := wrong.Create(ctx, CreateRequest{}); !Refused(err) {
			t.Errorf("%s refused: %v", provider, err)
		}
		srv.Close()
		if _, err := p.Create(ctx, CreateRequest{}); err == nil || Refused(err) {
			t.Errorf("%s gone: %v", provider, err)
		}
	}
}
