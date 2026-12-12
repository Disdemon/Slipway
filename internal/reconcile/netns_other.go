//go:build !linux

package reconcile

import "context"

// NetnsRoutes needs Linux; elsewhere there is no mesh to route into.
func NetnsRoutes(context.Context, int, []NetRoute) error { return nil }
