package controlplane

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Disdemon/Slipway/internal/state"
)

// maxDeployMessage is the longest message a deploy can be given.
const maxDeployMessage = 200

// HeldChanges returns the changes of an environment that wait to be
// deployed, and with check what deploying them would do.
func (cp *ControlPlane) HeldChanges(ctx context.Context, project, env string, check bool) (state.HeldChanges, error) {
	v, err := cp.store.HeldChanges(ctx, project, env, check, cp.now())
	return v, storeErr(err)
}

// DeployHeld deploys all of them together.
func (cp *ControlPlane) DeployHeld(ctx context.Context, project, env, revision, message string) (state.HeldChanges, error) {
	message = strings.Join(strings.Fields(message), " ")
	if utf8.RuneCountInString(message) > maxDeployMessage {
		return state.HeldChanges{}, fmt.Errorf("%w: a message has at most %d characters", ErrInvalidArgument, maxDeployMessage)
	}
	v, change, err := cp.store.DeployHeld(ctx, project, env, revision, message, cp.now())
	if err != nil {
		return state.HeldChanges{}, storeErr(err)
	}
	cp.notify(change)
	cp.heldChanged(project, env)
	for _, e := range v.Effects {
		cp.emit(EventService, project, env, e.Name)
	}
	cp.log.Info("changes deployed", "project", project, "environment", env, "changes", v.Count, "services", len(v.Effects))
	return v, nil
}

// DiscardHeld forgets changes that wait, and returns what is left.
func (cp *ControlPlane) DiscardHeld(ctx context.Context, project, env string, d state.Discard) (state.HeldChanges, error) {
	v, err := cp.store.DiscardHeld(ctx, project, env, d)
	if err != nil {
		return v, storeErr(err)
	}
	cp.heldChanged(project, env)
	cp.log.Info("changes discarded", "project", project, "environment", env, "service", d.Service, "change", d.Change, "left", v.Count)
	return v, nil
}

// SetReviewChanges says whether an environment holds changes for review.
func (cp *ControlPlane) SetReviewChanges(ctx context.Context, project, env string, on bool) error {
	if err := cp.store.SetReviewChanges(ctx, project, env, on); err != nil {
		return storeErr(err)
	}
	cp.heldChanged(project, env)
	return nil
}

func (cp *ControlPlane) heldChanged(project, env string) { cp.emit(EventProject, project, env, "") }
