//go:build !linux

package mesh

import (
	"context"
	"errors"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// Supported reports whether this system can join the mesh.
const Supported = false

func (r *Reconciler) host(context.Context, *agentv1.Mesh) error {
	return errors.New("the mesh needs a Linux server")
}
