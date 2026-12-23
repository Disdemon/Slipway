package compose

import (
	"slices"
	"testing"
)

// An empty entrypoint does without the image's, so the command is all that
// runs; one that is not there keeps the image's.
func TestEmptyEntrypoint(t *testing.T) {
	f, err := Load([]byte(`
services:
  list: {image: "example/app:1", entrypoint: [], command: [sh, -c, run]}
  text: {image: "example/app:1", command: sh -c run, entrypoint: ""}
  kept: {image: "example/app:1", command: [run]}
  none: {image: "example/app:1", entrypoint: null, command: [run]}
  bare: {image: "example/app:1", entrypoint: []}
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, _ := Translate(f, Source{})
	for _, p := range plans {
		entry, command := []string(nil), []string{"run"}
		switch p.Name {
		case "list", "text":
			entry, command = []string{"sh", "-c", "run"}, nil
		case "bare":
			command = nil
		}
		if !slices.Equal(p.Spec.Entrypoint, entry) || !slices.Equal(p.Spec.Command, command) {
			t.Errorf("%s: entrypoint %q, command %q", p.Name, p.Spec.Entrypoint, p.Spec.Command)
		}
	}
	for _, s := range f.Services {
		if s.Name == "bare" && len(s.Unsupported) != 1 {
			t.Errorf("bare: %q", s.Unsupported)
		}
	}
}
