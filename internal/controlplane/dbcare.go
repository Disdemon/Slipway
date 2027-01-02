package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/dbcare"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// A database's passwords, its look-only logins and its connection pool. See
// docs/adr/0119-database-care.md.

// careFor returns a database that somebody wants to look after.
func (cp *ControlPlane) careFor(ctx context.Context, project, env, name string) (state.Service, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return svc, storeErr(err)
	}
	if svc.Database == nil || !dbcare.Known(svc.Database.Engine) {
		return svc, invalidArg("%s is not a database", name)
	}
	if svc.Restoring() || svc.NodeID == "" {
		return svc, &conflictMessage{name + " does not run yet"}
	}
	return svc, nil
}

// PasswordUse is who uses a database's password.
type PasswordUse struct {
	// Services take it from the database's variables: they get a new one by
	// themselves.
	Services []string `json:"services"`
	// Typed have it typed in, and would keep the old one.
	Typed []string `json:"typed"`
}

// PasswordUse says who a new password reaches, and who it does not.
func (cp *ControlPlane) PasswordUse(ctx context.Context, project, env, name string) (PasswordUse, error) {
	out := PasswordUse{Services: []string{}, Typed: []string{}}
	svc, err := cp.careFor(ctx, project, env, name)
	if err != nil {
		return out, err
	}
	all, err := cp.store.ListServices(ctx, project, svc.Environment)
	if err != nil {
		return out, err
	}
	var passwords []string
	for k := range svc.Database.NewPasswords() {
		if v := svc.Secrets[k]; len(v) > 3 {
			passwords = append(passwords, v)
		}
	}
	has := func(v string) bool {
		return slices.ContainsFunc(passwords, func(p string) bool { return strings.Contains(v, p) })
	}
	for _, o := range all {
		if o.ID == svc.ID {
			continue
		}
		typed, given := false, false
		for _, v := range o.Spec.Env {
			typed = typed || has(v)
		}
		for _, v := range o.Secrets {
			typed = typed || has(v)
		}
		for _, v := range o.Resolved {
			given = given || has(v)
		}
		switch {
		case typed:
			out.Typed = append(out.Typed, o.Name)
		case given:
			out.Services = append(out.Services, o.Name)
		}
	}
	slices.Sort(out.Services)
	slices.Sort(out.Typed)
	return out, nil
}

// ChangePassword gives a database new passwords, inside it and in its
// variables. It and the services that use them start again.
func (cp *ControlPlane) ChangePassword(ctx context.Context, project, env, name string) (ServiceView, error) {
	svc, err := cp.careFor(ctx, project, env, name)
	if err != nil {
		return ServiceView{}, err
	}
	if svc.ActiveUpgrade() != nil || svc.ActiveMove() != nil || svc.Deploy.Status == state.DeployPending {
		return ServiceView{}, &conflictMessage{name + " is in the middle of a deploy or a move; wait until that is done"}
	}
	job := "password/" + svc.ID
	if !cp.care.begin(job) {
		return ServiceView{}, &conflictMessage{"the password of " + name + " is being changed already; wait a moment"}
	}
	defer cp.care.end(job)
	if svc.PendingPasswords != nil {
		if err := cp.passwordBack(ctx, svc); err != nil {
			return ServiceView{}, &conflictMessage{"an earlier change of the password of " + name + " is not undone yet; try again in a few minutes"}
		}
	}
	// From here nobody leaving may stop this.
	ctx = context.WithoutCancel(ctx)
	fresh := svc.Database.NewPasswords()
	command, inside := dbcare.SetPasswords(svc.Database.Engine, svc.AppUser(), fresh)
	if inside {
		// Whatever happens next, somebody knows the password the database has.
		if err := cp.store.PendPasswords(ctx, svc, fresh); err != nil {
			return ServiceView{}, storeErr(err)
		}
		svc.PendingPasswords = fresh
		if _, err := cp.tellDatabase(ctx, svc, command); err != nil {
			if undo := cp.passwordBack(ctx, svc); undo != nil {
				cp.log.Warn("it is not known which password a database has", "service", svc.Label(), "err", undo)
				return ServiceView{}, fmt.Errorf("the password was not changed: %w. The database may have the new one for now; DokForge puts the old one back as soon as it answers", err)
			}
			return ServiceView{}, fmt.Errorf("the password was not changed: %w", err)
		}
	}
	after, change, err := cp.store.SetDatabasePasswords(ctx, project, env, name, fresh, cp.now())
	if err != nil {
		if inside {
			if undo := cp.passwordBack(ctx, svc); undo != nil {
				cp.log.Error("a database has another password than its variables", "service", svc.Label(), "err", undo)
				err = fmt.Errorf("%w. The database has the new password for now; DokForge puts the old one back as soon as it answers", err)
			}
		}
		return ServiceView{}, storeErr(err)
	}
	cp.changed(after, change)
	cp.log.Info("database password changed", "service", svc.Label())
	return cp.view(after, cp.reports.workloads(after.NodeID)), nil
}

// passwordBack gives a database the passwords of its variables again, after
// it was told to take the pending ones and may have them, or some of them.
func (cp *ControlPlane) passwordBack(ctx context.Context, svc state.Service) error {
	ctx = context.WithoutCancel(ctx)
	recorded := true
	for k, v := range svc.PendingPasswords {
		recorded = recorded && svc.Secrets[k] == v
	}
	if !recorded {
		command, _ := dbcare.SetPasswords(svc.Database.Engine, svc.AppUser(), svc.Secrets)
		// Its container's variables do not have the new ones.
		if _, err := cp.tellDatabase(ctx, svc, dbcare.SignedIn(command, svc.PendingPasswords)); err != nil {
			if _, old := cp.tellDatabase(ctx, svc, command); old != nil {
				return errors.Join(err, old)
			}
		}
	}
	return cp.store.ForgetPending(ctx, svc.ID)
}

// sweepPending settles the passwords of databases whose change was cut off,
// such as by a restart of dokd.
func (cp *ControlPlane) sweepPending(ctx context.Context) error {
	pending, err := cp.store.PasswordsPending(ctx)
	if err != nil {
		return err
	}
	for _, svc := range pending {
		job := "password/" + svc.ID
		if svc.Deploy.Status != state.DeploySucceeded || !up(cp.reports.workloads(svc.NodeID)[svc.WorkloadName()]) ||
			cp.care.waiting(job, cp.now()) || !cp.care.begin(job) {
			continue
		}
		// Read again: a change may have ended since.
		err := func() error {
			defer cp.care.end(job)
			now, err := cp.store.GetService(ctx, svc.Project, svc.Environment, svc.Name)
			if err != nil || now.PendingPasswords == nil {
				return err
			}
			return cp.passwordBack(ctx, now)
		}()
		if err == nil {
			cp.care.settled(job)
		} else if ctx.Err() == nil {
			cp.care.due(job, cp.now(), time.Minute)
			cp.log.Warn("give a database its password back", "service", svc.Label(), "err", err)
		}
	}
	return nil
}

// settlePassword gives the data of a restored database the password that its
// variables have: the data is of a time before that was changed.
func (cp *ControlPlane) settlePassword(ctx context.Context, svc state.Service) error {
	if svc.Deploy.Status != state.DeploySucceeded || !up(cp.reports.workloads(svc.NodeID)[svc.WorkloadName()]) {
		return nil
	}
	command, inside := dbcare.SetPasswords(svc.Database.Engine, svc.AppUser(), svc.Secrets)
	if inside {
		if _, err := cp.tellDatabase(ctx, svc, command); err != nil {
			return err
		}
	}
	return cp.store.PasswordSettled(ctx, svc.ID)
}

// Logins are who can sign in to a database besides its app.
type Logins struct {
	Logins []dbcare.Login `json:"logins"`
	// Cannot says why no look-only login can be made; empty when one can.
	Cannot string `json:"cannot,omitempty"`
}

// minLoginVersion is the oldest Postgres with look-only logins: before it,
// anybody who could sign in could make tables.
const minLoginVersion = 15

func cannotLogin(svc state.Service) string {
	d := svc.Database
	switch {
	case !dbcare.HasLogins(d.Engine):
		return "Redis forgets its logins when it starts again, so there are none here."
	case d.Engine == state.EnginePostgres && d.Major() < minLoginVersion:
		return fmt.Sprintf("Look-only logins need PostgreSQL %d or newer.", minLoginVersion)
	}
	return ""
}

// DatabaseLogins lists who can sign in to a database.
func (cp *ControlPlane) DatabaseLogins(ctx context.Context, project, env, name string) (Logins, error) {
	svc, err := cp.careFor(ctx, project, env, name)
	if err != nil {
		return Logins{}, err
	}
	out := Logins{Logins: []dbcare.Login{}, Cannot: cannotLogin(svc)}
	if !dbcare.HasLogins(svc.Database.Engine) {
		return out, nil
	}
	said, err := cp.tellDatabase(ctx, svc, dbcare.ListLogins(svc.Database.Engine))
	if err != nil {
		return out, err
	}
	out.Logins = dbcare.ParseLogins(said, svc.AppUser())
	return out, nil
}

// NewLogin is a login just made. Its password is in no other place.
type NewLogin struct {
	Name     string `json:"name"`
	Password string `json:"password"`
	// URL is how to connect inside the environment, and PublicURL from
	// outside, if the database has a public port.
	URL       string `json:"url"`
	PublicURL string `json:"public_url,omitempty"`
}

// AddLogin makes a look-only login for somebody.
func (cp *ControlPlane) AddLogin(ctx context.Context, project, env, name, who string) (NewLogin, error) {
	svc, err := cp.careFor(ctx, project, env, name)
	if err != nil {
		return NewLogin{}, err
	}
	if why := cannotLogin(svc); why != "" {
		return NewLogin{}, &invalidArgError{errors.New(why)}
	}
	if svc.ActiveUpgrade() != nil {
		return NewLogin{}, &conflictMessage{name + " is being moved to another version; wait until that is done"}
	}
	login, err := dbcare.LoginName(who)
	if err != nil {
		return NewLogin{}, &invalidArgError{err}
	}
	password := state.NewPassword()
	if _, err := cp.tellDatabase(ctx, svc, dbcare.AddLogin(svc.Database.Engine, svc.AppDatabase(), login, password)); err != nil {
		return NewLogin{}, err
	}
	out := NewLogin{Name: login, Password: password, URL: svc.LoginURL(login, password)}
	if pub := svc.PublicURL(); pub != "" {
		out.PublicURL = strings.Replace(pub, "//"+svc.AppUser()+":PASSWORD@", "//"+login+":"+password+"@", 1)
	}
	return out, nil
}

// RemoveLogin takes a look-only login away.
func (cp *ControlPlane) RemoveLogin(ctx context.Context, project, env, name, login string) error {
	svc, err := cp.careFor(ctx, project, env, name)
	if err != nil {
		return err
	}
	if !dbcare.IsLookOnly(login) || !dbcare.HasLogins(svc.Database.Engine) {
		return invalidArg("DokForge removes only the look-only logins it made")
	}
	_, err = cp.tellDatabase(ctx, svc, dbcare.RemoveLogin(svc.Database.Engine, login))
	return err
}

// poolerImage is PgBouncer, which shares a few connections to a Postgres
// database among many.
const poolerImage = "edoburu/pgbouncer:v1.26.2-p0"

const poolURL = "POOL_URL"

func poolName(db string) string {
	return strings.TrimRight(db[:min(len(db), 32-len("-pool"))], "-") + "-pool"
}

// PoolResult is what became of a database's connection pool.
type PoolResult struct {
	Pool string `json:"pool"`
	// Switched are the services that go through it now, or no longer do.
	Switched []string `json:"switched"`
}

// SetPool puts a connection pool in front of a Postgres database, as a
// service of its own, and has apps connect through it.
func (cp *ControlPlane) SetPool(ctx context.Context, project, env, name string, apps []string) (PoolResult, error) {
	out := PoolResult{Pool: poolName(name), Switched: []string{}}
	svc, err := cp.careFor(ctx, project, env, name)
	if err != nil {
		return out, err
	}
	if svc.Database.Engine != state.EnginePostgres {
		return out, invalidArg("a connection pool is for PostgreSQL; other databases take many connections by themselves")
	}
	direct, pooled := "${{"+name+"."+svc.Database.URLVar()+"}}", "${{"+out.Pool+"."+poolURL+"}}"
	var switching []state.Service
	for _, a := range slices.Compact(slices.Sorted(slices.Values(apps))) {
		app, err := cp.store.GetService(ctx, project, env, a)
		if err != nil {
			return out, storeErr(err)
		}
		if env := wantedEnv(ctx, app); !refersTo(env, direct) && !refersTo(env, pooled) {
			return out, invalidArg("%s does not take its address from %s, so it cannot be switched here", a, direct)
		}
		switching = append(switching, app)
	}
	old, err := cp.store.GetService(ctx, project, env, out.Pool)
	switch {
	case errors.Is(err, state.ErrNotFound):
		if err := cp.makePool(ctx, svc, out.Pool); err != nil {
			return out, err
		}
	case err != nil:
		return out, err
	case !isPool(old, name):
		return out, &conflictMessage{fmt.Sprintf("there is a service named %s already, which is not a connection pool of %s", out.Pool, name)}
	}
	out.Switched, err = cp.switchApps(ctx, switching, direct, pooled)
	return out, err
}

func (cp *ControlPlane) makePool(ctx context.Context, svc state.Service, name string) error {
	ref := func(key string) string { return "${{" + svc.Name + "." + key + "}}" }
	port := strconv.Itoa(svc.Database.Port())
	_, err := cp.PutService(ctx, svc.Project, svc.Environment, workload.Spec{
		Name: name, Image: poolerImage, Health: &workload.HealthCheck{Port: svc.Database.Port()},
		Env: map[string]string{
			"DB_HOST": ref(state.VarPrivateHost), "DB_PORT": port, "DB_USER": ref("POSTGRES_USER"), "DB_PASSWORD": ref("POSTGRES_PASSWORD"),
			"AUTH_TYPE": "scram-sha-256", "POOL_MODE": "transaction", "DEFAULT_POOL_SIZE": "20", "MAX_CLIENT_CONN": "1000",
			"MAX_PREPARED_STATEMENTS": "200", "IGNORE_STARTUP_PARAMETERS": "extra_float_digits,options",
			poolURL: fmt.Sprintf("postgresql://%s:%s@${{%s.%s}}:%s/%s", ref("POSTGRES_USER"), ref("POSTGRES_PASSWORD"), name, state.VarPrivateHost, port, ref("POSTGRES_DB")),
		},
	}, state.ServiceOptions{PinnedNode: svc.PinnedNode})
	return err
}

// isPool reports whether a service is the connection pool of a database.
func isPool(svc state.Service, db string) bool {
	image, _, _ := strings.Cut(poolerImage, ":")
	return strings.HasPrefix(svc.Spec.Image, image+":") && strings.Contains(svc.Spec.Env[poolURL], "${{"+db+".")
}

// wantedEnv is the variables that a change made with ctx begins from: what
// waits for review is part of them when the change will wait too.
func wantedEnv(ctx context.Context, svc state.Service) map[string]string {
	if svc.Held != nil && state.Holding(ctx, svc.ReviewChanges) {
		return svc.Held.Spec.Env
	}
	return svc.Spec.Env
}

func refersTo(env map[string]string, ref string) bool {
	for _, v := range env {
		if strings.Contains(v, ref) {
			return true
		}
	}
	return false
}

func (cp *ControlPlane) switchApps(ctx context.Context, apps []state.Service, from, to string) ([]string, error) {
	switched := []string{}
	for _, app := range apps {
		now := wantedEnv(ctx, app)
		if !refersTo(now, from) {
			continue
		}
		env := map[string]*string{}
		for k, v := range now {
			if strings.Contains(v, from) {
				v = strings.ReplaceAll(v, from, to)
				env[k] = &v
			}
		}
		if _, err := cp.SetEnv(ctx, app.Project, app.Environment, app.Name, state.EnvChange{ChangeEnv: env}); err != nil {
			return switched, fmt.Errorf("%s: %w", app.Name, err)
		}
		switched = append(switched, app.Name)
	}
	return switched, nil
}

// RemovePool has every app connect to the database itself again, and removes
// its connection pool.
func (cp *ControlPlane) RemovePool(ctx context.Context, project, env, name string) (PoolResult, error) {
	out := PoolResult{Pool: poolName(name), Switched: []string{}}
	svc, err := cp.careFor(ctx, project, env, name)
	if err != nil {
		return out, err
	}
	pool, err := cp.store.GetService(ctx, project, env, out.Pool)
	if errors.Is(err, state.ErrNotFound) || err == nil && !isPool(pool, name) {
		return out, &conflictMessage{name + " has no connection pool"}
	}
	if err != nil {
		return out, err
	}
	all, err := cp.store.ListServices(ctx, project, svc.Environment)
	if err != nil {
		return out, err
	}
	for _, o := range all {
		if o.Held != nil && refersTo(o.Held.Spec.Env, "${{"+out.Pool+".") && !refersTo(o.Spec.Env, "${{"+out.Pool+".") {
			return out, &conflictMessage{fmt.Sprintf("a change of %s waits to be deployed that has it use the pool: deploy or discard that first", o.Name)}
		}
	}
	// Not held for review: the pool goes now, so nothing may use it.
	if out.Switched, err = cp.switchApps(state.WithHold(ctx, state.HoldNever), all, "${{"+out.Pool+"."+poolURL+"}}", "${{"+name+"."+svc.Database.URLVar()+"}}"); err != nil {
		return out, err
	}
	return out, cp.DeleteService(ctx, project, env, out.Pool)
}

// PoolStatus is whether a database has a connection pool, and who uses it.
type PoolStatus struct {
	Pool string `json:"pool"`
	On   bool   `json:"on"`
	// Apps take the database's address from its variables, so they can be
	// switched.
	Apps []PoolApp `json:"apps"`
}

// PoolApp is a service that connects to a database.
type PoolApp struct {
	Name string `json:"name"`
	// Pooled is set when it goes through the pool, and Waits when it will
	// once its changes are deployed.
	Pooled bool `json:"pooled"`
	Waits  bool `json:"waits,omitempty"`
}

// Pool says whether a database has a connection pool, and who could use it.
func (cp *ControlPlane) Pool(ctx context.Context, project, env, name string) (PoolStatus, error) {
	out := PoolStatus{Pool: poolName(name), Apps: []PoolApp{}}
	svc, err := cp.careFor(ctx, project, env, name)
	if err != nil {
		return out, err
	}
	all, err := cp.store.ListServices(ctx, project, svc.Environment)
	if err != nil {
		return out, err
	}
	direct, pooled := "${{"+name+"."+svc.Database.URLVar()+"}}", "${{"+out.Pool+"."+poolURL+"}}"
	for _, o := range all {
		switch {
		case o.Name == out.Pool:
			out.On = isPool(o, name)
		case refersTo(o.Spec.Env, pooled):
			out.Apps = append(out.Apps, PoolApp{Name: o.Name, Pooled: true})
		case o.Held != nil && refersTo(o.Held.Spec.Env, pooled):
			out.Apps = append(out.Apps, PoolApp{Name: o.Name, Waits: true})
		case refersTo(o.Spec.Env, direct):
			out.Apps = append(out.Apps, PoolApp{Name: o.Name})
		}
	}
	return out, nil
}
