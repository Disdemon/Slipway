package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/backup"
	"github.com/Disdemon/DokForge/internal/beside"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/fileutil"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

// oldCopyTimeout bounds copying an app's files on the server.
const oldCopyTimeout = 6 * time.Hour

// oldApps does what dokd asks about the platform this server is shared with.
// See docs/adr/0120-beside-another-platform.md.
type oldApps struct {
	manager    *beside.Manager // nil on a server that is not shared
	containers interface {
		RunningContainer(ctx context.Context, workload string) (string, error)
	}
	backups *backup.Runner

	mu     sync.Mutex
	copies map[string]*agentv1.OldAppReply // the last copy of files, by workload
	// reached is where a container of DokForge's was put on the other
	// platform's network. It is kept in a file, as dokd may not come back to
	// take it off.
	reached  []reached
	loaded   bool
	watching sync.Once
}

// reached is a container on a network of the other platform's.
type reached struct {
	Container string    `json:"container"`
	Network   string    `json:"network"`
	Since     time.Time `json:"since"`
}

// reachedFor is how long a container stays on the other platform's network
// without a copy that runs in it.
const reachedFor = 10 * time.Minute

func (o *oldApps) reachedFile() string { return filepath.Join(o.backups.TempDir, "reached.json") }

// note changes what is reached. Called with o.mu held.
func (o *oldApps) note(change func([]reached) []reached) error {
	if !o.loaded {
		raw, err := os.ReadFile(o.reachedFile())
		if err == nil {
			err = json.Unmarshal(raw, &o.reached)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		o.loaded = true
	}
	before := len(o.reached)
	o.reached = change(o.reached)
	if before == 0 && len(o.reached) == 0 {
		return nil
	}
	raw, err := json.Marshal(o.reached)
	if err != nil {
		return err
	}
	return fileutil.WriteAtomic(o.reachedFile(), raw, 0o600)
}

func (o *oldApps) forget(container, network string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.note(func(all []reached) []reached {
		return slices.DeleteFunc(all, func(x reached) bool { return x.Container == container && x.Network == network })
	})
}

// run takes containers off the other platform's network that dokd put there
// and forgot, as when it restarted during a copy.
func (o *oldApps) run(ctx context.Context) {
	if o.manager == nil {
		return
	}
	o.watching.Do(func() {
		for {
			o.sweep(ctx, time.Now())
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Minute):
			}
		}
	})
}

func (o *oldApps) sweep(ctx context.Context, now time.Time) {
	var all []reached
	o.mu.Lock()
	err := o.note(func(x []reached) []reached { all = slices.Clone(x); return x })
	o.mu.Unlock()
	if err != nil {
		slog.Warn("read which containers are on the other platform's network", "err", err)
	}
	for _, x := range all {
		if now.Sub(x.Since) < reachedFor {
			continue
		}
		code, err := o.backups.Docker.Exec(ctx, x.Container, backup.CopyRuns, nil, io.Discard, io.Discard)
		if err == nil && code == 0 {
			continue
		}
		// A container that is gone or stopped has nothing to leave.
		if err := o.manager.Leave(ctx, x.Container, x.Network); err != nil && !errors.Is(err, docker.ErrNotFound) {
			slog.Warn("leave the other platform's network", "container", x.Container, "network", x.Network, "err", err)
			continue
		}
		if err := o.forget(x.Container, x.Network); err != nil {
			slog.Warn("forget a container that left the other platform's network", "err", err)
		}
	}
}

func (o *oldApps) handle(ctx context.Context, req *agentv1.WatchRequestsResponse) *agentv1.ReplyRequest {
	if o.manager == nil {
		return &agentv1.ReplyRequest{Error: "this server is not shared with another platform"}
	}
	if t := req.GetTakePorts(); t != nil {
		if err := o.manager.Change(ctx, t.GetBack()); err != nil {
			return &agentv1.ReplyRequest{Error: err.Error()}
		}
		return &agentv1.ReplyRequest{}
	}
	if p := req.GetOldPlatform(); p != nil {
		out, err := o.platform(ctx, p)
		if err != nil {
			return &agentv1.ReplyRequest{Error: err.Error()}
		}
		return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_OldPlatform{OldPlatform: out}}
	}
	out, err := o.app(ctx, req.GetOldApp())
	if err != nil {
		return &agentv1.ReplyRequest{Error: err.Error()}
	}
	return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_OldApp{OldApp: out}}
}

// platform looks at all of the other platform, after beginning what is asked.
func (o *oldApps) platform(ctx context.Context, r *agentv1.OldPlatformRequest) (*agentv1.OldPlatformReply, error) {
	var err error
	switch r.GetAction() {
	case agentv1.OldPlatformRequest_ACTION_OFF:
		err = o.manager.TurnOff(ctx)
	case agentv1.OldPlatformRequest_ACTION_ON:
		err = o.manager.TurnOn(ctx)
	case agentv1.OldPlatformRequest_ACTION_DELETE:
		err = o.manager.Delete(ctx, r.GetVolumes(), r.GetFolder())
	}
	if err != nil {
		return nil, err
	}
	old, err := o.manager.Look(ctx)
	if err != nil {
		return nil, err
	}
	out := &agentv1.OldPlatformReply{Foreign: old.Foreign, Folder: old.Folder, Doing: old.Doing, Failed: old.Failed, Gone: old.Gone, Kept: old.Kept}
	if !old.Off.IsZero() {
		out.OffAt = old.Off.Unix()
	}
	for _, t := range old.Things {
		out.Things = append(out.Things, &agentv1.OldThing{Name: t.Name, Part: t.Part, Title: t.Title, Core: t.Core, Running: t.Running, Volumes: t.Volumes, Folders: t.Folders})
	}
	return out, nil
}

func (o *oldApps) app(ctx context.Context, r *agentv1.OldAppRequest) (*agentv1.OldAppReply, error) {
	app := beside.App{Name: r.GetName(), Part: r.GetPart()}
	switch r.GetAction() {
	case agentv1.OldAppRequest_ACTION_REACH:
		id, err := o.containers.RunningContainer(ctx, r.GetWorkload())
		if err != nil {
			return nil, err
		}
		address, network, err := o.manager.Reach(ctx, app, id)
		if err != nil {
			return nil, err
		}
		o.mu.Lock()
		err = o.note(func(all []reached) []reached {
			all = slices.DeleteFunc(all, func(x reached) bool { return x.Container == id && x.Network == network })
			return append(all, reached{Container: id, Network: network, Since: time.Now()})
		})
		o.mu.Unlock()
		if err != nil {
			return nil, errors.Join(fmt.Errorf("write down what has to leave %s's network again: %w", o.manager.Title(), err), o.manager.Leave(ctx, id, network))
		}
		go o.run(context.WithoutCancel(ctx))
		return &agentv1.OldAppReply{Address: address, Network: network}, nil
	case agentv1.OldAppRequest_ACTION_LEAVE:
		id, err := o.containers.RunningContainer(ctx, r.GetWorkload())
		if err != nil {
			return nil, err
		}
		// An earlier copy that goes on needs the network; run comes back to it.
		if code, err := o.backups.Docker.Exec(ctx, id, backup.CopyRuns, nil, io.Discard, io.Discard); err == nil && code == 0 {
			return &agentv1.OldAppReply{}, nil
		}
		if err := o.manager.Leave(ctx, id, r.GetNetwork()); err != nil {
			return nil, err
		}
		return &agentv1.OldAppReply{}, o.forget(id, r.GetNetwork())
	case agentv1.OldAppRequest_ACTION_COPY:
		return o.copyFiles(ctx, app, r)
	case agentv1.OldAppRequest_ACTION_STOP:
		if r.GetLeaseSeconds() <= 0 {
			return nil, errors.New("a stop needs a time after which the app starts again")
		}
		// Also when dokd hangs up meanwhile: halfway helps nobody.
		ran, err := o.manager.Halt(context.WithoutCancel(ctx), app, time.Duration(r.GetLeaseSeconds())*time.Second)
		if err != nil {
			return nil, err
		}
		out := &agentv1.OldAppReply{State: "stopped"}
		if !ran {
			out.Message = fmt.Sprintf("%s did not run at %s, so nothing there was stopped", app, o.manager.Title())
		}
		return out, nil
	case agentv1.OldAppRequest_ACTION_HOLD:
		return &agentv1.OldAppReply{State: "stopped"}, o.manager.Hold(ctx, app, time.Duration(max(0, r.GetLeaseSeconds()))*time.Second)
	case agentv1.OldAppRequest_ACTION_START:
		return &agentv1.OldAppReply{State: "started"}, o.manager.Unhalt(context.WithoutCancel(ctx), app)
	case agentv1.OldAppRequest_ACTION_ASK:
		out := &agentv1.OldAppReply{State: "asked"}
		for _, s := range o.manager.Ask(ctx, r.GetHosts()) {
			out.Hosts = append(out.Hosts, &agentv1.OldHost{Host: s.Host, Arrives: s.Arrives, Status: int32(s.Status)}) //nolint:gosec // an HTTP status
		}
		return out, nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if c := o.copies[r.GetWorkload()]; c != nil {
		return c, nil
	}
	c := o.backups.OldCopy(r.GetWorkload())
	return &agentv1.OldAppReply{State: c.State, Message: c.Message}, nil
}

// user is a container that runs and uses one of the folders, or "".
func (o *oldApps) user(ctx context.Context, folders []backup.OldFolder) (string, error) {
	list, err := o.manager.Docker.ListAllContainers(ctx)
	if err != nil {
		return "", err
	}
	for _, c := range list {
		if c.Labels[reconcile.LabelManaged] != "" || c.Labels[docker.LabelKeeps] != "" || !c.Running() {
			continue
		}
		for _, m := range c.Mounts {
			if slices.ContainsFunc(folders, func(f backup.OldFolder) bool {
				return m.Type == f.From.Type && f.From.Source != "" && (m.Type == "volume" && m.Name == f.From.Source || m.Type == "bind" && m.Source == f.From.Source)
			}) {
				return cmp.Or(c.Name(), c.ID), nil
			}
		}
	}
	return "", nil
}

// databaseFolder is one of the folders that a database keeps its files in, or
// "".
func databaseFolder(folders []*agentv1.OldFolder) string {
	for _, f := range folders {
		if backup.DatabaseFolder(f.GetPath()) {
			return strings.TrimSuffix(f.GetPath(), "/")
		}
	}
	return ""
}

// leftThere are the folders of the old app that nothing here gets, by where the
// app has them.
func leftThere(old map[string]docker.Mount, folders []*agentv1.OldFolder) []string {
	var out []string
	for at, m := range old {
		// What belongs to the server itself is here too.
		if slices.ContainsFunc(folders, func(f *agentv1.OldFolder) bool { return f.GetPath() == at }) ||
			at == "/etc/localtime" || at == "/etc/timezone" || strings.HasSuffix(at, "/docker.sock") {
			continue
		}
		what := "folder"
		if m.Type == "volume" {
			what = "volume"
		}
		out = append(out, fmt.Sprintf("%s (%s %s on the server)", at, what, m.Source))
	}
	slices.Sort(out)
	return out
}

func (o *oldApps) copyFiles(ctx context.Context, app beside.App, r *agentv1.OldAppRequest) (*agentv1.OldAppReply, error) {
	old, err := o.manager.Folders(ctx, app)
	if err != nil {
		return nil, err
	}
	var folders []backup.OldFolder
	var missing, single []string
	for _, f := range r.GetFolders() {
		from, ok := old[f.GetPath()]
		if !ok {
			missing = append(missing, f.GetPath())
			continue
		}
		// A volume here has a folder's place, and the rest can still come.
		if at, err := os.Stat(from.Source); from.Type == "bind" && err == nil && !at.IsDir() {
			single = append(single, f.GetPath())
			continue
		}
		folders = append(folders, backup.OldFolder{From: from, Volume: f.GetVolume()})
	}
	if len(folders) == 0 && len(single) > 0 {
		return nil, fmt.Errorf("%s is a single file there, not a folder. Remove that volume from the app here, and add the file to its config files", strings.Join(single, ", "))
	}
	if len(folders) == 0 {
		return nil, fmt.Errorf("%s keeps no files at %s in its container there", app, strings.Join(missing, ", "))
	}
	var notes []string
	if left := leftThere(old, r.GetFolders()); len(left) > 0 {
		notes = append(notes, "These are still only there, as no volume here is for them: "+strings.Join(left, ", ")+".")
	}
	if len(missing) > 0 {
		notes = append(notes, "The old one keeps nothing at "+strings.Join(missing, ", ")+", so that stayed as it is.")
	}
	if len(single) > 0 {
		notes = append(notes, "Not copied, as it is a single file there and not a folder: "+strings.Join(single, ", ")+". Remove that volume from the app here, and add the file to its config files.")
	}
	// A database writes to several files at once, which a copy would catch at
	// different moments.
	if at := databaseFolder(r.GetFolders()); at != "" {
		if on, err := o.user(ctx, folders); err != nil {
			return nil, err
		} else if on != "" {
			return nil, fmt.Errorf("%s is a database that runs, and %s holds its files. Copied now they would be damaged. Stop it at %s, copy its files, and start it there again if its visitors still need it", app, at, o.manager.Title())
		}
	}
	if on, err := o.user(ctx, folders); err != nil {
		return nil, err
	} else if on != "" {
		notes = append(notes, fmt.Sprintf("%s was running meanwhile and uses the same files, so what it wrote last may be missing or incomplete here. To be sure, stop it there and copy once more.", on))
	}
	done := &agentv1.OldAppReply{State: "succeeded", Message: strings.Join(notes, " ")}
	running := &agentv1.OldAppReply{State: "running"}
	o.mu.Lock()
	defer o.mu.Unlock()
	// What it copied so far is from before whoever asks stopped the old app.
	if o.copies[r.GetWorkload()].GetState() == "running" {
		return nil, errors.New("an earlier copy of its files still goes on. Wait until that is done, then try again")
	}
	if o.copies == nil {
		o.copies = map[string]*agentv1.OldAppReply{}
	}
	o.copies[r.GetWorkload()] = running
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oldCopyTimeout)
		defer cancel()
		end := done
		if err := o.backups.CopyOld(ctx, r.GetWorkload(), folders, done.GetMessage()); errors.Is(err, backup.ErrOldEmpty) {
			end = &agentv1.OldAppReply{State: "succeeded", Message: "There is not a single file in its folders there, so nothing was copied and what is here stayed."}
		} else if err != nil {
			end = &agentv1.OldAppReply{State: "failed", Message: err.Error()}
		}
		o.mu.Lock()
		defer o.mu.Unlock()
		o.copies[r.GetWorkload()] = end
	}()
	return running, nil
}
