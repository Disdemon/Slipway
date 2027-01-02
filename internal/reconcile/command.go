package reconcile

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Disdemon/DokForge/internal/docker"
)

// railpackEnv is set in every image Railpack builds, and only there.
const railpackEnv = "RAILPACK_BUILT_AT="

// railpackEntrypoint is the entrypoint of those images.
var railpackEntrypoint = []string{"/bin/bash", "-c"}

// needsQuotes are the characters a shell does not take as they are.
const needsQuotes = " \t\n|&;<>()$`\\\"'*?[]#~=%!{}^"

// CommandFor returns what a container made from cfg takes to run command. The
// shell that an image built by Railpack starts with reads the first word alone
// as its script, so there the words become one. An image that merely starts
// with a shell, as one from a Dockerfile can, gets the words as they are: it
// may count on them. The spec's hash does not see any of this, so containers
// that run are left alone.
func (w *Workloads) CommandFor(ctx context.Context, cfg docker.ContainerConfig, command []string) ([]string, error) {
	// One word is a whole script already, and so is a first one that no
	// program is called, with what follows for its arguments.
	if len(command) < 2 || len(cfg.Entrypoint) > 0 || strings.ContainsAny(command[0], needsQuotes) {
		return command, nil
	}
	in, ok := w.Runtime.(ImageInspector)
	if !ok {
		return command, nil
	}
	entrypoint, err := in.ImageEntrypoint(ctx, cfg.Image)
	if err != nil {
		return nil, fmt.Errorf("inspect image: %w", err)
	}
	if !slices.Equal(entrypoint, railpackEntrypoint) {
		return command, nil
	}
	env, err := in.ImageEnv(ctx, cfg.Image)
	if err != nil {
		return nil, fmt.Errorf("inspect image: %w", err)
	}
	if !slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, railpackEnv) }) {
		return command, nil
	}
	if len(command) == 3 && command[0] == "/bin/sh" && command[1] == "-c" {
		return command[2:], nil // it is in a shell as it is
	}
	words := make([]string, len(command))
	for i, word := range command {
		if word == "" || strings.ContainsAny(word, needsQuotes) {
			word = "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
		}
		words[i] = word
	}
	return []string{strings.Join(words, " ")}, nil
}
