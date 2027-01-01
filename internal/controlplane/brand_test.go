package controlplane

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

func TestBrand(t *testing.T) {
	ctx := t.Context()
	cp := newControlPlane(t, time.Now)
	if b, err := cp.Brand(ctx); err != nil || b != (state.Brand{}) {
		t.Fatalf("at first: %+v %v", b, err)
	}
	for _, bad := range []state.Brand{{Name: strings.Repeat("a", 41)}, {Name: "a\x00b"}, {Look: "../x"}, {Accent: "red"}} {
		if _, err := cp.SetBrand(ctx, bad); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	for _, bad := range []string{"hello", "<html><body>", "GIF89a", strings.Repeat("<svg>", MaxBrandLogo/4)} {
		if _, err := cp.SetBrandLogo(ctx, []byte(bad)); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%.20q: %v", bad, err)
		}
	}
	// The logo first: it needs no name.
	svg := `<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"/>`
	b, err := cp.SetBrandLogo(ctx, []byte(svg))
	if err != nil || len(b.Logo) != 16 {
		t.Fatalf("logo: %+v %v", b, err)
	}
	b, err = cp.SetBrand(ctx, state.Brand{Name: "  Acme   Cloud ", Look: "nord", Accent: "#F97316"})
	if err != nil || b.Name != "Acme Cloud" || b.Accent != "#f97316" || b.Logo == "" {
		t.Fatalf("brand: %+v %v", b, err)
	}
	if l, err := cp.BrandLogo(ctx); err != nil || l.Type != "image/svg+xml" || string(l.Data) != svg {
		t.Fatalf("logo: %+v %v", l, err)
	}
	if b, err = cp.SetBrandLogo(ctx, nil); err != nil || b.Logo != "" || b.Name != "Acme Cloud" {
		t.Fatalf("no logo: %+v %v", b, err)
	}
	if _, err := cp.BrandLogo(ctx); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("no logo: %v", err)
	}
}
