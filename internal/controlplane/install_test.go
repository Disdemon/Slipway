package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestDashboardDomainIsReserved(t *testing.T) {
	cp := newControlPlane(t, nil)
	cp.publicURL = "https://dok.example.com"
	ctx := context.Background()
	_, err := cp.PutService(ctx, "default", "", workload.Spec{Name: "web", Image: "nginx:1.27"},
		state.ServiceOptions{Domains: []state.Domain{{Host: "DOK.example.com"}}})
	if !errors.Is(err, ErrInvalidArgument) || !strings.Contains(err.Error(), "dashboard") {
		t.Fatalf("err = %v", err)
	}
	if _, err := cp.PutService(ctx, "default", "", workload.Spec{Name: "web", Image: "nginx:1.27"},
		state.ServiceOptions{Domains: []state.Domain{{Host: "www.example.com"}}}); err != nil {
		t.Fatal(err)
	}
}

func TestJoinTokenInstallCommand(t *testing.T) {
	cp := newControlPlane(t, nil)
	tok, err := cp.CreateJoinToken(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := "curl -fsSL https://raw.githubusercontent.com/Disdemon/DokForge/main/deploy/install.sh | sudo sh -s -- join --server panel.example.com:7443 --token " + tok.Token
	if tok.InstallCommand != want {
		t.Fatalf("install command:\n%s\nwant\n%s", tok.InstallCommand, want)
	}
}
