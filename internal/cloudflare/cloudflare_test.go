package cloudflare

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClient(t *testing.T) {
	records := map[string]Record{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(code int, result any) {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": code < 300, "result": result,
				"errors": map[bool][]any{true: {}, false: {map[string]any{"code": 9109, "message": "Invalid access token"}}}[code < 300]})
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			reply(http.StatusUnauthorized, nil)
			return
		}
		switch p := r.URL.Path; {
		case p == "/user/tokens/verify":
			reply(200, map[string]string{"status": "active"})
		case p == "/zones":
			reply(200, []Zone{{ID: "z1", Name: "example.com"}, {ID: "z2", Name: "apps.example.com"}})
		case p == "/zones/z1/dns_records" && r.Method == http.MethodGet:
			var out []Record
			for _, rec := range records {
				if rec.Name == r.URL.Query().Get("name") {
					out = append(out, rec)
				}
			}
			reply(200, out)
		case p == "/zones/z1/dns_records" && r.Method == http.MethodPost:
			var rec Record
			body, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(body, &rec)
			rec.ID = "r" + rec.Name
			records[rec.ID] = rec
			reply(200, rec)
		case strings.HasPrefix(p, "/zones/z1/dns_records/") && r.Method == http.MethodPut:
			var rec Record
			_ = json.NewDecoder(r.Body).Decode(&rec)
			records[strings.TrimPrefix(p, "/zones/z1/dns_records/")] = rec
			reply(200, rec)
		case strings.HasPrefix(p, "/zones/z1/dns_records/") && r.Method == http.MethodDelete:
			id := strings.TrimPrefix(p, "/zones/z1/dns_records/")
			if _, ok := records[id]; !ok {
				reply(404, nil)
				return
			}
			delete(records, id)
			reply(200, map[string]string{"id": id})
		default:
			reply(404, nil)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	c := &Client{Token: "tok", Base: srv.URL}
	if err := c.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	zones, err := c.Zones(ctx)
	if err != nil || len(zones) != 2 {
		t.Fatalf("zones %v %v", zones, err)
	}
	if z, ok := ZoneFor(zones, "web.apps.example.com"); !ok || z.ID != "z2" {
		t.Fatalf("longest zone %v", z)
	}
	if z, ok := ZoneFor(zones, "*.example.com"); !ok || z.ID != "z1" {
		t.Fatalf("wildcard zone %v", z)
	}
	if _, ok := ZoneFor(zones, "example.org"); ok {
		t.Fatal("other zone")
	}
	rec, err := c.Create(ctx, "z1", Record{Type: "A", Name: "shop.example.com", Content: "203.0.113.1", Comment: Comment})
	if err != nil || rec.ID == "" || rec.TTL != 1 {
		t.Fatalf("create %+v %v", rec, err)
	}
	if got, _ := c.Records(ctx, "z1", "shop.example.com"); len(got) != 1 || got[0].Content != "203.0.113.1" {
		t.Fatalf("records %+v", got)
	}
	rec.Content = "203.0.113.2"
	if err := c.Update(ctx, "z1", rec); err != nil || records[rec.ID].Content != "203.0.113.2" {
		t.Fatalf("update %v", err)
	}
	if err := c.Delete(ctx, "z1", rec.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, "z1", rec.ID); err != nil {
		t.Fatalf("deleting again: %v", err)
	}
	bad := &Client{Token: "nope", Base: srv.URL}
	if err := bad.Verify(ctx); err == nil || !strings.Contains(err.Error(), "DNS:Edit") {
		t.Fatalf("bad token: %v", err)
	}
}
