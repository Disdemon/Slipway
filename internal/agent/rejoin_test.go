package agent_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/agent"
)

// The installer can run again on a server that was removed: it joins as a new
// one, and remembers what it was.
func TestRejoin(t *testing.T) {
	c := startCluster(t)
	dir := t.TempDir()
	first, joined, err := agent.Rejoin(ctx(t), c.addr, c.token(t, 1), dir, info, nil)
	if err != nil || !joined || len(agent.Former(dir)) != 0 {
		t.Fatalf("a new server: %v, %v, %v", joined, err, agent.Former(dir))
	}
	// Still known, so it goes on, and the token is not used.
	token := c.token(t, 1)
	same, joined, err := agent.Rejoin(ctx(t), c.addr, token, dir, info, nil)
	if err != nil || joined || same.NodeID != first.NodeID {
		t.Fatalf("one that is still known: %v, %v", joined, err)
	}
	// Nor is one given up because the control plane does not answer.
	raw, err := os.ReadFile(filepath.Join(dir, "node.json"))
	if err != nil {
		t.Fatal(err)
	}
	away := strings.Replace(string(raw), c.addr, "127.0.0.1:1", 1)
	if err := os.WriteFile(filepath.Join(dir, "node.json"), []byte(away), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, joined, err := agent.Rejoin(ctx(t), c.addr, token, dir, info, nil); err != nil || joined {
		t.Fatalf("without an answer: %v, %v", joined, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "node.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := c.cp.RemoveNode(context.Background(), first.NodeID, nil); err != nil {
		t.Fatal(err)
	}
	// A token that does not work leaves everything as it is.
	if _, _, err := agent.Rejoin(ctx(t), c.addr, "nonsense", dir, info, nil); err == nil {
		t.Fatal("joined with a bad token")
	}
	if id, err := agent.LoadIdentity(dir); err != nil || id.NodeID != first.NodeID {
		t.Fatalf("lost its identity: %v", err)
	}
	second, joined, err := agent.Rejoin(ctx(t), c.addr, token, dir, info, []string{"n-before"})
	if err != nil || !joined || second.NodeID == first.NodeID {
		t.Fatalf("one that was removed: %v, %v", joined, err)
	}
	want := []string{first.NodeID, "n-before"}
	slices.Sort(want)
	if got := agent.Former(dir); !slices.Equal(got, want) {
		t.Fatalf("was %v, not %v", got, want)
	}
	if id, err := agent.LoadIdentity(dir); err != nil || id.NodeID != second.NodeID {
		t.Fatalf("saved %v", err)
	}
	if err := agent.ForgetFormer(dir); err != nil || len(agent.Former(dir)) != 0 {
		t.Fatal(err)
	}

	// A server of another DokForge is not taken from it.
	other := startCluster(t)
	if _, _, err := agent.Rejoin(ctx(t), other.addr, other.token(t, 1), dir, info, nil); err == nil || !strings.Contains(err.Error(), "another DokForge") {
		t.Fatalf("%v", err)
	}
}
