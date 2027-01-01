package controlplane

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Disdemon/DokForge/internal/state"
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

// CompareEnvironments says what one environment of a project has that
// another does not.
func (cp *ControlPlane) CompareEnvironments(ctx context.Context, project, from, to string) (state.Comparison, error) {
	v, err := cp.store.CompareEnvironments(ctx, project, from, to)
	return v, storeErr(err)
}

// ChangesCopied is what copying changes to an environment did.
type ChangesCopied struct {
	Count int `json:"count"`
	// Waiting is true when they wait there for review.
	Waiting bool `json:"waiting"`
	// New are the services made, Building those of them that build first.
	New      []string           `json:"new"`
	Building []string           `json:"building,omitempty"`
	Effects  []state.HeldEffect `json:"effects,omitempty"`
	Notes    []string           `json:"notes,omitempty"`
}

// CopyChanges copies changes and services from one environment to another.
func (cp *ControlPlane) CopyChanges(ctx context.Context, project, to string, req state.CopyRequest) (ChangesCopied, error) {
	res, err := cp.store.CopyChanges(ctx, project, to, req, cp.now())
	if err != nil {
		return ChangesCopied{}, storeErr(err)
	}
	cp.notify(res.Change)
	cp.heldChanged(project, to)
	for _, e := range res.Effects {
		cp.emit(EventService, project, to, e.Name)
	}
	out := ChangesCopied{Count: res.Count, Waiting: res.Waiting && res.Count > 0, New: []string{}, Effects: res.Effects, Notes: res.Notes}
	for _, svc := range res.New {
		out.New = append(out.New, svc.Name)
		cp.emit(EventService, project, to, svc.Name)
	}
	building, notes := cp.buildCopies(ctx, res.Build, res.Uploads)
	out.Building, out.Notes = building, append(out.Notes, notes...)
	cp.log.Info("changes copied", "project", project, "from", req.From, "to", to, "changes", res.Count, "new", len(res.New), "waiting", out.Waiting)
	return out, nil
}

func (cp *ControlPlane) heldChanged(project, env string) { cp.emit(EventProject, project, env, "") }
