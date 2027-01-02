package reconcile

import (
	"slices"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/imageauth"
)

func TestPullsWithTheSavedSignIn(t *testing.T) {
	const image = "ghcr.io/acme/web:1"
	right := imageauth.Login{Address: "ghcr.io/acme", Username: "bot", Password: "right"}
	pulls := func(h *harness) []string {
		var out []string
		for _, c := range h.rt.calls {
			if strings.HasPrefix(c, "pull ") {
				out = append(out, c)
			}
		}
		return out
	}
	start := func(logins ...imageauth.Login) *harness {
		h := newHarness()
		h.rt.private = map[string]string{image: right.Header()}
		h.set(1, web(image))
		h.desired.Logins = logins
		return h
	}

	h := start(imageauth.Login{Address: "ghcr.io", Username: "other", Password: "x"}, right)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if got := pulls(h); !slices.Equal(got, []string{"pull ghcr.io/acme/web:1 as bot:right at ghcr.io"}) {
		t.Fatalf("pulled %q", got)
	}

	// Without one, and with one that no longer works, the error says what to
	// do, and never the password.
	h = start()
	if err := h.pass(t); err == nil || !strings.Contains(err.Error(), "ghcr.io refused this image. If it is private") ||
		!strings.Contains(err.Error(), "Settings → Registries") {
		t.Fatalf("no sign-in: %v", err)
	}
	h = start(imageauth.Login{Address: "ghcr.io", Username: "bot", Password: "0ld"})
	if err := h.pass(t); err == nil || !strings.Contains(err.Error(), "ghcr.io refused this image to bot,") ||
		strings.Contains(err.Error(), "0ld") {
		t.Fatalf("an old sign-in: %v", err)
	}
}

func TestAnOldSignInDoesNotStopAPublicImage(t *testing.T) {
	h := newHarness()
	h.rt.refuseLogins = true
	h.set(1, web("nginx:1"))
	h.desired.Logins = []imageauth.Login{{Address: "docker.io", Username: "bot", Password: "old"}}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if !h.rt.images["nginx:1"] {
		t.Fatal("not pulled")
	}
}

func TestDesiredStateCarriesSignIns(t *testing.T) {
	d := DesiredFrom(&agentv1.DesiredState{RegistryLogins: []*agentv1.RegistryLogin{{Address: "ghcr.io", Username: "a", Password: "b"}}})
	if len(d.Logins) != 1 || d.Logins[0] != (imageauth.Login{Address: "ghcr.io", Username: "a", Password: "b"}) {
		t.Fatalf("%+v", d.Logins)
	}
}
