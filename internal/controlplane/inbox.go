package controlplane

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/Disdemon/Slipway/internal/state"
)

// Kinds of inbox items.
const (
	InboxAlert    = "alert"
	InboxApproval = "approval"
	InboxUpdate   = "update"
)

const (
	// inboxShown is how many items the inbox lists.
	inboxShown = 100
	// MaxInboxRead caps the items marked read in one go.
	MaxInboxRead = 200
)

// InboxItem is one thing in a member's inbox; see docs/adr/0068-inbox.md.
type InboxItem struct {
	// ID names the item, such as alert:12.
	ID   string `json:"id"`
	Kind string `json:"kind"`
	// Rule is an alert's rule.
	Rule        string `json:"rule,omitempty"`
	Subject     string `json:"subject,omitempty"`
	Project     string `json:"project,omitempty"`
	Environment string `json:"environment,omitempty"`
	Service     string `json:"service,omitempty"`
	Message     string `json:"message"`
	// Open says it still needs someone: the alert is firing, the plan
	// waits, or the update is not installed.
	Open bool `json:"open"`
	// PlanStatus is what became of a proposed fix.
	PlanStatus state.PlanStatus `json:"plan_status,omitempty"`
	// Auto says a policy let the fix run without asking anyone.
	Auto bool      `json:"auto,omitempty"`
	At   time.Time `json:"at"`
	// EndedAt is when the alert ended or the plan was decided.
	EndedAt *time.Time `json:"ended_at,omitempty"`
	Read    bool       `json:"read"`
}

// Inbox is what happened that a member may want to know, newest first.
type Inbox struct {
	Items  []InboxItem `json:"items"`
	Unread int         `json:"unread"`
}

// Inbox returns a member's inbox: the alerts of what they can reach, the
// fixes they may approve, and for admins a newer Slipway.
func (cp *ControlPlane) Inbox(ctx context.Context, u state.User) (Inbox, error) {
	read, err := cp.store.InboxRead(ctx, u.ID)
	if err != nil {
		return Inbox{}, err
	}
	items := []InboxItem{}
	add := func(it InboxItem, isRead bool) {
		it.Read = isRead || read.Items[it.ID]
		items = append(items, it)
	}
	alerts, err := cp.store.ListAlerts(ctx, false, 500)
	if err != nil {
		return Inbox{}, err
	}
	for _, a := range alerts {
		// One about a server has no project, and is for everyone.
		if a.Project != "" && !u.CanReach(a.Project) {
			continue
		}
		add(InboxItem{ID: "alert:" + strconv.FormatInt(a.ID, 10), Kind: InboxAlert, Rule: a.Rule, Subject: a.Subject, Project: a.Project,
			Environment: a.Environment, Service: a.Service, Message: a.Message, Open: a.Firing, At: a.StartedAt, EndedAt: a.ResolvedAt},
			!a.StartedAt.After(read.To))
	}
	if state.RoleRank(u.Role) >= state.RoleRank(state.RoleDeveloper) {
		plans, err := cp.store.ListPlans(ctx, state.PlanFilter{Limit: 100, Projects: u.OnlyProjects(), Statuses: []state.PlanStatus{state.PlanProposed, state.PlanRunning,
			state.PlanSucceeded, state.PlanFailed, state.PlanDenied, state.PlanUndoing, state.PlanUndone}})
		if err != nil {
			return Inbox{}, err
		}
		for _, p := range plans {
			// One a policy approved never waited for anyone. It is news only
			// if Slipway started it, about an alert.
			if p.Auto && p.AlertID == 0 {
				continue
			}
			add(InboxItem{ID: "plan:" + strconv.FormatInt(p.ID, 10), Kind: InboxApproval, Subject: state.Service{Project: p.Project, Environment: p.Environment, Name: p.Service}.Label(),
				Project: p.Project, Environment: p.Environment, Service: p.Service, Message: p.Summary, Open: p.Status == state.PlanProposed,
				PlanStatus: p.Status, Auto: p.Auto, At: p.CreatedAt, EndedAt: p.DecidedAt}, !p.CreatedAt.After(read.To))
		}
	}
	if state.RoleRank(u.Role) >= state.RoleRank(state.RoleAdmin) && cp.upgrades != nil {
		up, err := cp.Upgrade(ctx)
		if err != nil {
			return Inbox{}, err
		}
		if up.Available {
			// Slipway hears of a release some time after it came out, so the
			// time everything was read says nothing about it.
			msg := fmt.Sprintf("Slipway %s is out. This is %s.", up.Latest.Version, up.Version)
			if up.Latest.Security {
				msg += " It fixes a security problem."
			}
			add(InboxItem{ID: "update:" + up.Latest.Version, Kind: InboxUpdate, Subject: up.Latest.Version,
				Message: msg, Open: true, At: up.Latest.Published}, false)
		}
	}
	slices.SortStableFunc(items, func(a, b InboxItem) int { return cmp.Or(b.At.Compare(a.At), cmp.Compare(a.ID, b.ID)) })
	// What still needs someone stays, however old.
	left := inboxShown
	items = slices.DeleteFunc(items, func(it InboxItem) bool { left--; return left < 0 && !it.Open })
	box := Inbox{Items: items}
	for _, it := range items {
		if !it.Read {
			box.Unread++
		}
	}
	return box, nil
}

var inboxItemID = regexp.MustCompile(`^(alert:[0-9]{1,19}|plan:[0-9]{1,19}|update:[0-9A-Za-z.+-]{1,64})$`)

// MarkInboxRead marks items read in a member's inbox, and everything up to
// a time unless it is zero.
func (cp *ControlPlane) MarkInboxRead(ctx context.Context, userID string, items []string, to time.Time) error {
	if len(items) == 0 && to.IsZero() {
		return fmt.Errorf("%w: say what was read", ErrInvalidArgument)
	}
	if len(items) > MaxInboxRead {
		return fmt.Errorf("%w: at most %d items at a time", ErrInvalidArgument, MaxInboxRead)
	}
	for _, id := range items {
		if !inboxItemID.MatchString(id) {
			return fmt.Errorf("%w: %q is not an inbox item", ErrInvalidArgument, id)
		}
	}
	now := cp.now()
	// What has not happened yet cannot have been read.
	if to.After(now) {
		to = now
	}
	return cp.store.MarkInboxRead(ctx, userID, items, to, now)
}
