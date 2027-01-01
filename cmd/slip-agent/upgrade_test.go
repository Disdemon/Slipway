package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClearDownloads(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"slip-agent-123.new", "slip-agent", "mesh.key"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	clearDownloads(dir)
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 2 {
		t.Fatalf("left %v", left)
	}
}
