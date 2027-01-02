package controlplane

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
)

func TestHomePanels(t *testing.T) {
	ctx := t.Context()
	cp := newControlPlane(t, time.Now)
	for _, bad := range []state.HomePanel{{Kind: "x", W: 1}, {Kind: "app"}, {Kind: "app", X: 11, W: 2}, {Kind: "app", W: 1, Y: -1}, {Kind: "chart", Chart: "x", W: 1},
		{Kind: "search", Project: "shop", W: 1}, {Kind: "search", Search: "q=x", W: 1}, {Kind: "app", Project: "shop", Search: "q=x", W: 1}} {
		if err := cp.SetHomePanels(ctx, []state.HomePanel{bad}); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	want := []state.HomePanel{{Kind: "projects", W: 12}, {Kind: "chart", Project: "shop", Environment: "production", Service: "web", Chart: "cpu", Range: "24h", Y: 1, W: 4, Tall: 30},
		{Kind: "search", Project: "shop", Environment: "production", Search: "level=error&range=24h", W: 4}}
	if err := cp.SetHomePanels(ctx, want); err != nil {
		t.Fatal(err)
	}
	if got, err := cp.HomePanels(ctx); err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %+v %v", got, err)
	}
	if err := cp.SetHomePanels(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := cp.HomePanels(ctx); err != nil || got != nil {
		t.Fatalf("the usual order: %+v %v", got, err)
	}
}
