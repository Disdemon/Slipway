package discover

import (
	"net/http"
	"os"
	"testing"

	"github.com/Disdemon/Slipway/internal/gitsource"
)

// The stand-ins for GitHub and Docker Hub in these tests are on this machine.
func TestMain(m *testing.M) {
	gitsource.DefaultClient = http.DefaultClient
	os.Exit(m.Run())
}
