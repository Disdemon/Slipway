package state

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestPanelAddresses(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	put := func(name, host string) error {
		_, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "nginx"}, ServiceOptions{Domains: []Domain{{Host: host, Port: 80}}}, t0)
		return err
	}
	// list is each domain, with * at the main one and + at those that want to be.
	list := func() string {
		t.Helper()
		all, err := s.PanelAddresses(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(all))
		for i, a := range all {
			out[i] = a.Domain + map[bool]string{true: "*"}[a.Main] + map[bool]string{true: "+"}[a.WantsMain]
		}
		return strings.Join(out, " ")
	}

	// One domain leads to one thing: the dashboard, a service or a status page.
	if err := put("web", "web.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveStatusPage(ctx, StatusPage{Slug: "acme", Title: "Acme", Domain: "status.example.com"}, t0); err != nil {
		t.Fatal(err)
	}
	for domain, want := range map[string]error{"web.example.com": ErrConflict, "status.example.com": ErrConflict, "not a domain": ErrInvalid, "": ErrInvalid} {
		if err := s.AddPanelAddress(ctx, domain, t0); !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", domain, err, want)
		}
	}
	for range 2 { // adding it again changes nothing
		if err := s.AddPanelAddress(ctx, "panel.example.com", t0); err != nil {
			t.Fatal(err)
		}
	}
	if err := put("api", "panel.example.com"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "dashboard") {
		t.Errorf("a service takes the dashboard's domain: %v", err)
	}
	if _, err := s.SaveStatusPage(ctx, StatusPage{Slug: "two", Title: "Two", Domain: "Panel.example.com"}, t0); !errors.Is(err, ErrConflict) {
		t.Errorf("a status page takes the dashboard's domain: %v", err)
	}

	// One is the main one. Once somebody chose, no other takes over.
	if err := s.AddPanelAddress(ctx, "two.example.com", t0.Add(1)); err != nil {
		t.Fatal(err)
	}
	if got := list(); got != "panel.example.com+ two.example.com+" {
		t.Errorf("added: %s", got)
	}
	if ok, err := s.PromotePanelAddress(ctx, "panel.example.com"); err != nil || !ok {
		t.Fatalf("one that waits: %v, %v", ok, err)
	}
	for _, d := range []string{"two.example.com", "nope.example.com"} {
		if ok, err := s.PromotePanelAddress(ctx, d); err != nil || ok {
			t.Errorf("%s no longer waits: %v, %v", d, ok, err)
		}
	}
	if got := list(); got != "panel.example.com* two.example.com" {
		t.Errorf("one promoted: %s", got)
	}
	if err := s.SetMainPanelAddress(ctx, "two.example.com"); err != nil {
		t.Fatal(err)
	}
	if got := list(); got != "panel.example.com two.example.com*" {
		t.Errorf("one chosen: %s", got)
	}
	if err := s.SetMainPanelAddress(ctx, "nope.example.com"); !errors.Is(err, ErrNotFound) {
		t.Errorf("one it does not have: %v", err)
	}
	if got := list(); got != "panel.example.com two.example.com*" {
		t.Errorf("after one it does not have: %s", got)
	}
	if err := s.SetMainPanelAddress(ctx, "panel.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMainPanelAddress(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if got := list(); got != "panel.example.com two.example.com" {
		t.Errorf("the installed one again: %s", got)
	}

	for i := range MaxPanelAddresses - 2 {
		if err := s.AddPanelAddress(ctx, fmt.Sprintf("x%d.example.com", i), t0); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddPanelAddress(ctx, "more.example.com", t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("one too many: %v", err)
	}
	if err := s.DeletePanelAddress(ctx, "panel.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeletePanelAddress(ctx, "panel.example.com"); !errors.Is(err, ErrNotFound) {
		t.Errorf("removed twice: %v", err)
	}
	if err := put("api", "panel.example.com"); err != nil {
		t.Errorf("a service takes what the dashboard no longer has: %v", err)
	}
}
