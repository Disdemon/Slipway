package gitsource

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/netguard"
)

var guarded = DefaultClient

// The stand-ins for git hosts in these tests are on this machine.
func TestMain(m *testing.M) {
	DefaultClient = &http.Client{Timeout: 30 * time.Second, CheckRedirect: netguard.StayHTTPS}
	os.Exit(m.Run())
}

func TestNoGitHostOnThisMachine(t *testing.T) {
	asked := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	defer srv.Close()
	if _, err := ResolveBranch(t.Context(), guarded, srv.URL+"/a/b.git", "main", ""); !errors.Is(err, netguard.ErrRefused) || asked {
		t.Errorf("asked %v: %v", asked, err)
	}
}
