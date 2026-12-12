package reconcile

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
)

// NetnsRoutes adds or replaces the routes in the network namespace of a
// process. Routes it added before and no longer wants stay until the
// process restarts; they only point into the mesh.
func NetnsRoutes(ctx context.Context, pid int, routes []NetRoute) error {
	for _, r := range routes {
		cmd := exec.CommandContext(ctx, "nsenter", "-t", strconv.Itoa(pid), "-n", "ip", "route", "replace", r.Dest, "via", r.Via)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("route %s via %s: %w: %s", r.Dest, r.Via, err, out)
		}
	}
	return nil
}
