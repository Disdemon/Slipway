package controlplane

import (
	"context"
	"runtime/debug"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A panic ends the program, and slipd does the work of every app: one app that
// trips it up must not stop the deploys, backups and alerts of all others, again
// after every restart. net/http sees to the API's requests itself.

// pass runs one round of what slipd does by itself. A panic is logged with its
// stack and ends that round only. It reports whether do got to its end.
func (cp *ControlPlane) pass(do func()) (done bool) {
	defer func() {
		if done {
			return
		}
		if p := recover(); p != nil {
			cp.log.Error("slipd tripped over a mistake of its own and goes on; please report it", "panic", p, "stack", string(debug.Stack()))
		}
	}()
	do()
	return true
}

// afterPanic is how long a loop that panicked rests, as what it does first may
// be what it tripped over.
var afterPanic = time.Minute

// keep runs a loop until it returns, and starts it again when it panicked.
func (cp *ControlPlane) keep(ctx context.Context, loop func(context.Context)) {
	for !cp.pass(func() { loop(ctx) }) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(afterPanic):
		}
	}
}

// every does something now and then again and again until ctx ends.
func (cp *ControlPlane) every(ctx context.Context, d time.Duration, do func()) {
	tick := time.NewTicker(d)
	defer tick.Stop()
	for ctx.Err() == nil {
		cp.pass(do)
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}

var errPanicked = status.Error(codes.Internal, "slipd could not handle this; its log says why")

// unaryPanics and streamPanics answer a server whose call panicked with an
// error.
func (cp *ControlPlane) unaryPanics(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (res any, err error) {
	if !cp.pass(func() { res, err = next(ctx, req) }) {
		return nil, errPanicked
	}
	return res, err
}

func (cp *ControlPlane) streamPanics(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler) (err error) {
	if !cp.pass(func() { err = next(srv, ss) }) {
		return errPanicked
	}
	return err
}
