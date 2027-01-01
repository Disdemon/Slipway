package build

import (
	"slices"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

func TestTokenSecretPerHost(t *testing.T) {
	gh := &agentv1.Build{Repository: "https://github.com/acme/web.git"}
	bb := &agentv1.Build{Repository: "https://Bitbucket.org/acme/web.git"}
	if got := withSecret(nil, gh, true); !slices.Equal(got, []string{"--secret", "id=GIT_AUTH_TOKEN.github.com,env=" + tokenEnv}) {
		t.Errorf("github: %q", got)
	}
	if got := withSecret(nil, bb, true); !slices.Equal(got, []string{"--secret", "id=GIT_AUTH_HEADER.bitbucket.org,env=" + tokenEnv}) {
		t.Errorf("bitbucket: %q", got)
	}
	if got := tokenSecret(gh, "t"); got != "t" {
		t.Errorf("github secret %q", got)
	}
	// x-token-auth:t
	if got := tokenSecret(bb, "t"); got != "basic eC10b2tlbi1hdXRoOnQ=" {
		t.Errorf("bitbucket secret %q", got)
	}
}
