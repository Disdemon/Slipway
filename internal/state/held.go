package state

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/workload"
)

// Held changes wait to be reviewed and deployed together: see
// docs/adr/0065-reviewing-changes.md. What is kept is the difference from
// what runs, not a copy of the settings, so a change someone makes meanwhile
// is not undone by it.

const (
	labelHeld       = "services.held"
	labelSharedHeld = "environments.shared_held"
)

// HoldMode says what becomes of a change to a service's settings.
type HoldMode int

const (
	// HoldNever deploys it at once.
	HoldNever HoldMode = iota
	// HoldAuto holds it if its environment has changes reviewed.
	HoldAuto
	// HoldAlways holds it whatever its environment says.
	HoldAlways
)

type holdKey struct{}

// WithHold returns a context whose changes to services are held for review
// as mode says.
func WithHold(ctx context.Context, mode HoldMode) context.Context {
	return context.WithValue(ctx, holdKey{}, mode)
}

// Holding reports whether a change made with ctx is held, given whether its
// environment has changes reviewed.
func Holding(ctx context.Context, review bool) bool {
	mode, _ := ctx.Value(holdKey{}).(HoldMode)
	return mode == HoldAlways || mode == HoldAuto && review
}

// held is what waits for one service, or for the shared variables. In its
// maps a nil value takes the entry away.
type held struct {
	Env     map[string]*string `json:"env,omitempty"`
	Secrets map[string]*string `json:"secrets,omitempty"`
	// BuildVars are the new scopes; ScopeRuntime takes one away.
	BuildVars map[string]BuildScope `json:"build_vars,omitempty"`
	// Files are the variables with the contents of config files, by path.
	Files map[string]*string `json:"files,omitempty"`
	// Spec has the other fields of the spec, by their JSON names.
	Spec map[string]json.RawMessage `json:"spec,omitempty"`
	// By says who held each change last, by its ID.
	By map[string]heldBy `json:"by,omitempty"`
}

type heldBy struct {
	Name string    `json:"name,omitempty"`
	At   time.Time `json:"at"`
}

func (h *held) empty() bool {
	return h == nil || len(h.Env)+len(h.Secrets)+len(h.BuildVars)+len(h.Files)+len(h.Spec) == 0
}

// HeldChange is one change that waits, as people review it.
type HeldChange struct {
	// ID names it within its service: variable:KEY, file:/path or
	// setting:field.
	ID   string `json:"id"`
	Kind string `json:"kind"` // variable, file or setting
	Name string `json:"name"`
	// Action is add, change or remove.
	Action string `json:"action"`
	// From and To are what it says now and will say, left out for secrets
	// and files.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// Secret is true when the new value is a secret, or the old one was.
	Secret bool `json:"secret,omitempty"`
	// Note says what else the change does, such as reach builds.
	Note string     `json:"note,omitempty"`
	By   string     `json:"by,omitempty"`
	At   *time.Time `json:"at,omitempty"`
}

// HeldView is a service's held changes and its settings with them made.
type HeldView struct {
	Changes    []HeldChange          `json:"changes"`
	Spec       workload.Spec         `json:"spec"`
	SecretKeys []string              `json:"secret_keys"`
	BuildVars  map[string]BuildScope `json:"build_vars,omitempty"`
}

// specFields returns a spec's fields but those held apart.
func specFields(spec workload.Spec) (map[string]json.RawMessage, error) {
	spec.Env, spec.Files, spec.Name = nil, nil, ""
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{}
	return out, json.Unmarshal(raw, &out)
}

func patch(m map[string]string, p map[string]*string) map[string]string {
	out := maps.Clone(m)
	if out == nil {
		out = map[string]string{}
	}
	for k, v := range p {
		if v == nil {
			delete(out, k)
		} else {
			out[k] = *v
		}
	}
	return out
}

func patchOf(from, to map[string]string) map[string]*string {
	out := map[string]*string{}
	for k, v := range to {
		if old, ok := from[k]; !ok || old != v {
			out[k] = &v
		}
	}
	for k := range from {
		if _, ok := to[k]; !ok {
			out[k] = nil
		}
	}
	return out
}

// patchFiles is patch for the variables of files, by path.
func patchFiles(files []workload.File, p map[string]*string) []workload.File {
	out := slices.Clone(files)
	for _, path := range slices.Sorted(maps.Keys(p)) {
		variable := p[path]
		i := slices.IndexFunc(out, func(f workload.File) bool { return f.Path == path })
		switch {
		case variable == nil && i >= 0:
			out = slices.Delete(out, i, i+1)
		case variable != nil && i >= 0:
			out[i].Variable = *variable
		case variable != nil:
			out = append(out, workload.File{Path: path, Variable: *variable})
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// on returns svc with the held changes made.
func (h *held) on(svc Service) (Service, error) {
	if h.empty() {
		return svc, nil
	}
	spec := svc.Spec
	if len(h.Spec) > 0 {
		fields, err := specFields(svc.Spec)
		if err != nil {
			return svc, err
		}
		for k, v := range h.Spec {
			if v == nil || bytes.Equal(v, []byte("null")) {
				delete(fields, k)
			} else {
				fields[k] = v
			}
		}
		raw, err := json.Marshal(fields)
		if err != nil {
			return svc, err
		}
		spec = workload.Spec{}
		if err := json.Unmarshal(raw, &spec); err != nil {
			return svc, err
		}
		spec.Name = svc.Spec.Name
	}
	spec.Env = patch(svc.Spec.Env, h.Env)
	svc.Secrets = patch(svc.Secrets, h.Secrets)
	svc.SecretKeys = sortedKeys(svc.Secrets)
	spec.Files = patchFiles(svc.Spec.Files, h.Files)
	svc.Spec = spec
	scopes := map[string]BuildScope{}
	has := func(k string) bool {
		_, plain := spec.Env[k]
		_, secret := svc.Secrets[k]
		return plain || secret
	}
	for k, v := range svc.BuildVars {
		// One of a variable that is not there, as in a copy, stays.
		_, env := h.Env[k]
		_, secret := h.Secrets[k]
		if has(k) || !env && !secret {
			scopes[k] = v
		}
	}
	for k, v := range h.BuildVars {
		if v == ScopeRuntime || !has(k) || svc.Git == nil {
			delete(scopes, k)
		} else {
			scopes[k] = v
		}
	}
	svc.BuildVars = scopes
	if len(scopes) == 0 {
		svc.BuildVars = nil
	}
	return svc, nil
}

// holdBetween returns what turns live into want. Changes that were held
// already as they are keep who held them.
func holdBetween(live, want Service, old *held, by heldBy) (*held, error) {
	h := &held{Env: patchOf(live.Spec.Env, want.Spec.Env), Secrets: patchOf(live.Secrets, want.Secrets),
		BuildVars: map[string]BuildScope{}, Files: map[string]*string{}, Spec: map[string]json.RawMessage{}, By: map[string]heldBy{}}
	for k, v := range want.BuildVars {
		if live.BuildVars[k] != v {
			h.BuildVars[k] = v
		}
	}
	for k := range live.BuildVars {
		if _, ok := want.BuildVars[k]; !ok {
			h.BuildVars[k] = ScopeRuntime
		}
	}
	files := func(svc Service) map[string]string {
		out := map[string]string{}
		for _, f := range svc.Spec.Files {
			out[f.Path] = f.Variable
		}
		return out
	}
	h.Files = patchOf(files(live), files(want))
	from, err := specFields(live.Spec)
	if err != nil {
		return nil, err
	}
	to, err := specFields(want.Spec)
	if err != nil {
		return nil, err
	}
	for k, v := range to {
		if !bytes.Equal(from[k], v) {
			h.Spec[k] = v
		}
	}
	for k := range from {
		if _, ok := to[k]; !ok {
			h.Spec[k] = json.RawMessage("null")
		}
	}
	before := map[string]HeldChange{}
	if !old.empty() {
		staged, err := old.on(live)
		if err != nil {
			return nil, err
		}
		for _, c := range heldChanges(live, staged, old) {
			before[c.ID] = c
		}
	}
	for _, c := range heldChanges(live, want, nil) {
		h.By[c.ID] = by
		if was, ok := before[c.ID]; ok && was.At != nil && was.To == c.To && was.Action == c.Action && was.Note == c.Note && !c.Secret && c.Kind != "file" {
			h.By[c.ID] = heldBy{Name: was.By, At: *was.At}
		}
	}
	return h, nil
}

// fileOf returns the path of the file whose content is in a variable.
func fileOf(variable string, of ...Service) string {
	for _, svc := range of {
		for _, f := range svc.Spec.Files {
			if f.Variable == variable {
				return f.Path
			}
		}
	}
	return ""
}

// heldChanges lists what is different between a service as it is and as it
// will be.
func heldChanges(live, want Service, h *held) []HeldChange {
	out := []HeldChange{}
	add := func(c HeldChange) {
		if h != nil {
			if by, ok := h.By[c.ID]; ok {
				c.By, c.At = by.Name, &by.At
			}
		}
		out = append(out, c)
	}
	action := func(had, has bool) string {
		switch {
		case !had:
			return "add"
		case !has:
			return "remove"
		}
		return "change"
	}

	type field struct{ id, name, from, to string }
	o, n := live.Spec, want.Spec
	command := func(argv []string) string {
		if len(argv) == 3 && argv[0] == "/bin/sh" && argv[1] == "-c" {
			return argv[2]
		}
		return strings.Join(argv, " ")
	}
	folders := func(vs []workload.Volume) string {
		paths := make([]string, len(vs))
		for i, v := range vs {
			paths[i] = v.Path
		}
		return strings.Join(paths, ", ")
	}
	ports := func(ps []workload.Port) string {
		if len(ps) == 0 {
			return ""
		}
		return portList(ps)
	}
	pre := func(p *workload.PreDeploy) string {
		if p == nil {
			return ""
		}
		if p.TimeoutSeconds > 0 {
			return fmt.Sprintf("%s (at most %s)", p.Command, time.Duration(p.TimeoutSeconds)*time.Second)
		}
		return p.Command
	}
	amount := func(v int64, label func(int64) string) string {
		if v == 0 {
			return ""
		}
		return label(v)
	}
	// The same tag can name another version.
	oldImage, newImage := o.Image, n.Image
	if o.Image == n.Image && n.Digest != "" && o.Digest != n.Digest {
		newImage += " (" + shortDigest(n.Digest) + ")"
		if o.Digest != "" {
			oldImage += " (" + shortDigest(o.Digest) + ")"
		}
	}
	for _, f := range []field{
		{"image", "Image", oldImage, newImage},
		{"command", "Start command", command(o.Command), command(n.Command)},
		{"entrypoint", "Entrypoint", command(o.Entrypoint), command(n.Entrypoint)},
		{"user", "User it runs as", o.User, n.User},
		{"container", "Container settings", strings.Join(o.Container.Lines(), ", "), strings.Join(n.Container.Lines(), ", ")},
		{"site", "Website without a container", siteLabel(o), siteLabel(n)},
		{"trace", "Follows requests", traceLabel(o), traceLabel(n)},
		{"once", "Runs once", onceLabel(o), onceLabel(n)},
		{"wait_for", "Waits for", strings.Join(o.Normalized().WaitFor, ", "), strings.Join(n.Normalized().WaitFor, ", ")},
		{"stop_first", "Stops the old version first", onLabel(o.StopFirst), onLabel(n.StopFirst)},
		{"pre_deploy", "Pre-deploy command", pre(o.PreDeploy), pre(n.PreDeploy)},
		{"health", "Health check", healthLabel(o.Health), healthLabel(n.Health)},
		{"memory_bytes", "Memory limit", amount(o.MemoryBytes, memoryLabel), amount(n.MemoryBytes, memoryLabel)},
		{"cpu_millis", "CPU limit", amount(o.CPUMillis, cpuLabel), amount(n.CPUMillis, cpuLabel)},
		{"memory_reserved_bytes", "Reserved memory", amount(o.MemoryReserved, memoryLabel), amount(n.MemoryReserved, memoryLabel)},
		{"cpu_reserved_millis", "Reserved CPU", amount(o.CPUReserved, cpuLabel), amount(n.CPUReserved, cpuLabel)},
		{"volumes", "Folders kept", folders(o.Volumes), folders(n.Volumes)},
		{"ports", "Server ports", ports(o.Ports), ports(n.Ports)},
	} {
		if f.from != f.to {
			add(HeldChange{ID: "setting:" + f.id, Kind: "setting", Name: f.name, Action: action(f.from != "", f.to != ""), From: f.from, To: f.to})
		}
	}

	files := map[string]bool{}
	keys := map[string]bool{}
	for _, m := range []map[string]string{o.Env, n.Env, live.Secrets, want.Secrets} {
		for k := range m {
			keys[k] = true
		}
	}
	for k := range live.BuildVars {
		keys[k] = true
	}
	for k := range want.BuildVars {
		keys[k] = true
	}
	var variables []HeldChange
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		from, wasPlain := o.Env[k]
		oldSecret, wasSecret := live.Secrets[k]
		to, isPlain := n.Env[k]
		newSecret, isSecret := want.Secrets[k]
		scope := live.BuildVars[k] != want.BuildVars[k]
		if wasPlain == isPlain && wasSecret == isSecret && from == to && oldSecret == newSecret && !scope {
			continue
		}
		if path := fileOf(k, want, live); path != "" {
			files[path] = true
			continue
		}
		c := HeldChange{ID: "variable:" + k, Kind: "variable", Name: k, Action: action(wasPlain || wasSecret, isPlain || isSecret), Secret: wasSecret || isSecret}
		if !c.Secret {
			c.From, c.To = from, to
		}
		switch {
		case wasPlain && isSecret:
			c.Note = "becomes a secret"
		case wasSecret && isPlain:
			c.Note = "no longer a secret"
		}
		if scope && (isPlain || isSecret) {
			if c.Note != "" {
				c.Note += ", "
			}
			switch want.BuildVars[k] {
			case ScopeBuild:
				c.Note += "reaches builds too"
			case ScopeBuildOnly:
				c.Note += "reaches builds only"
			default:
				c.Note += "no longer reaches builds"
			}
		}
		variables = append(variables, c)
	}
	for _, c := range variables {
		add(c)
	}
	has := func(svc Service, path string) bool { return slices.Contains(filePaths(svc.Spec.Files), path) }
	for _, path := range append(filePaths(o.Files), filePaths(n.Files)...) {
		if has(live, path) != has(want, path) {
			files[path] = true
		}
	}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		add(HeldChange{ID: "file:" + path, Kind: "file", Name: path, Action: action(has(live, path), has(want, path))})
	}
	return out
}

func onLabel(on bool) string {
	if on {
		return "yes"
	}
	return ""
}

func healthLabel(h *workload.HealthCheck) string {
	if h == nil || *h == (workload.HealthCheck{}) {
		return ""
	}
	var parts []string
	if h.Path != "" {
		parts = append(parts, h.Path)
	}
	if h.Port != 0 {
		parts = append(parts, fmt.Sprintf("port %d", h.Port))
	}
	if h.TimeoutSeconds != 0 {
		parts = append(parts, fmt.Sprintf("within %ds", h.TimeoutSeconds))
	}
	if h.NoRestart {
		parts = append(parts, "not recovered when it goes wrong")
	}
	return strings.Join(parts, ", ")
}

// without returns h without one change, or nil if nothing is left.
func (h *held) without(id string, live Service) *held {
	out := held{Env: maps.Clone(h.Env), Secrets: maps.Clone(h.Secrets), BuildVars: maps.Clone(h.BuildVars), Files: maps.Clone(h.Files),
		Spec: maps.Clone(h.Spec), By: maps.Clone(h.By)}
	drop := func(variable string) {
		delete(out.Env, variable)
		delete(out.Secrets, variable)
		delete(out.BuildVars, variable)
	}
	kind, name, _ := strings.Cut(id, ":")
	switch kind {
	case "setting":
		delete(out.Spec, name)
		if name == "image" {
			delete(out.Spec, "digest")
		}
	case "variable":
		drop(name)
	case "file":
		if v := h.Files[name]; v != nil {
			drop(*v)
		}
		for _, f := range live.Spec.Files {
			if f.Path == name {
				drop(f.Variable)
			}
		}
		delete(out.Files, name)
	}
	delete(out.By, id)
	if out.empty() {
		return nil
	}
	return &out
}

// viewHeld fills in what a service shows of its held changes. A service
// that has caught up with them by another way shows none.
func viewHeld(svc *Service) error {
	svc.Held = nil
	if svc.held.empty() {
		return nil
	}
	want, err := svc.held.on(*svc)
	if err != nil {
		return err
	}
	changes := heldChanges(*svc, want, svc.held)
	if len(changes) == 0 {
		return nil
	}
	keys := want.SecretKeys
	if keys == nil {
		keys = []string{}
	}
	svc.Held = &HeldView{Changes: changes, Spec: want.Spec, SecretKeys: keys, BuildVars: want.BuildVars}
	return nil
}

func (s *PostgresStore) sealHeld(projectID, label string, h *held) ([]byte, error) {
	if h.empty() {
		return nil, nil
	}
	return s.keys.sealJSON(projectScope(projectID), label, h)
}

func (s *PostgresStore) saveHeld(ctx context.Context, tx pgx.Tx, svc Service, h *held) error {
	raw, err := s.sealHeld(svc.projectID, labelHeld, h)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE services SET held = $2 WHERE id = $1", svc.ID, raw)
	return err
}

func (s *PostgresStore) saveSharedHeld(ctx context.Context, tx pgx.Tx, envID, projectID string, h *held) error {
	raw, err := s.sealHeld(projectID, labelSharedHeld, h)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE environments SET shared_held = $2 WHERE id = $1", envID, raw)
	return err
}

// holdService saves a change to a service for later, if the environment
// could be deployed with it.
func (s *PostgresStore) holdService(ctx context.Context, tx pgx.Tx, project string, live, want Service, now time.Time) (Service, error) {
	h, err := holdBetween(live, want, live.held, heldBy{Name: ActorFrom(ctx).Name, At: now})
	if err != nil {
		return live, err
	}
	if err := s.saveHeld(ctx, tx, live, h); err != nil {
		return live, err
	}
	live.held = h
	if err := s.tryHeld(ctx, tx, project, live.Environment, live.Name, now); err != nil {
		return live, err
	}
	return live, viewHeld(&live)
}

// errTried ends the transaction of a trial.
var errTried = errors.New("tried")

// try runs fn and undoes what it did.
func try(ctx context.Context, tx pgx.Tx, fn func(pgx.Tx) error) error {
	err := pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		return errTried
	})
	if errors.Is(err, errTried) {
		return nil
	}
	return err
}

// tryHeld returns why what is held for name could not be deployed, if that
// is because it is wrong rather than because something else is under way.
func (s *PostgresStore) tryHeld(ctx context.Context, tx pgx.Tx, project, env, name string, now time.Time) error {
	return try(ctx, tx, func(tx pgx.Tx) error {
		e, err := lookupEnvironment(ctx, tx, project, env)
		if err != nil {
			return err
		}
		plan, err := s.applyHeld(ctx, tx, project, env, e, "", now)
		if err != nil {
			return err
		}
		if err := plan.failed[name]; err != nil && errors.Is(err, ErrInvalid) {
			return err
		}
		return nil
	})
}

// HeldService is what is held for one service, or for the shared variables.
type HeldService struct {
	// Name is the service's, or SharedName for the shared variables when
	// Shared is true.
	Name    string       `json:"name"`
	Shared  bool         `json:"shared,omitempty"`
	Changes []HeldChange `json:"changes"`
	// Problem says why it cannot be deployed.
	Problem string `json:"problem,omitempty"`
}

// HeldEffect is what deploying the held changes does to one service.
type HeldEffect struct {
	Name string `json:"name"`
	// Deploys is true when its containers are replaced, Builds when it is
	// built again first.
	Deploys bool `json:"deploys,omitempty"`
	Builds  bool `json:"builds,omitempty"`
	// Note says what it does not do, such as build without a builder.
	Note string `json:"note,omitempty"`
}

// HeldChanges is everything that waits in an environment.
type HeldChanges struct {
	// Revision names what was reviewed: deploying it fails if something
	// changed since.
	Revision string        `json:"revision"`
	Services []HeldService `json:"services"`
	Count    int           `json:"count"`
	// Effects are filled in when asked for.
	Effects []HeldEffect `json:"effects,omitempty"`
}

// heldPlan is what applying the held changes did.
type heldPlan struct {
	failed  map[string]error
	effects []HeldEffect
	change  Change
	applied []string
}

// revision is a digest of what is held and of the services it is held for.
func (s *PostgresStore) revision(ctx context.Context, q querier, envID string) (string, error) {
	var text string
	err := q.QueryRow(ctx, `SELECT coalesce(e.shared_held::text, '') || e.shared_env::text || coalesce(e.shared_secrets::text, '') ||
		coalesce((SELECT st.changed_at::text FROM secret_stores st WHERE st.environment_id = e.id), '') ||
		coalesce((SELECT string_agg(s.id || s.spec::text || s.secrets::text || coalesce(s.held::text, ''), ' ' ORDER BY s.id) FROM services s WHERE s.environment_id = e.id), '')
		FROM environments e WHERE e.id = $1`, envID).Scan(&text)
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:12]), err
}

// listHeld returns what is held in an environment.
func (s *PostgresStore) listHeld(ctx context.Context, q querier, e envRow) (HeldChanges, error) {
	out := HeldChanges{Services: []HeldService{}}
	shared, err := s.loadShared(ctx, q, e.id)
	if err != nil {
		return out, err
	}
	if shared.Held != nil {
		out.Services = append(out.Services, HeldService{Name: SharedName, Shared: true, Changes: shared.Held.Changes})
	}
	services, err := s.listServices(ctx, q, "s.environment_id = $1 AND s.held IS NOT NULL", e.id)
	if err != nil {
		return out, err
	}
	for _, svc := range services {
		if svc.Held != nil {
			out.Services = append(out.Services, HeldService{Name: svc.Name, Changes: svc.Held.Changes})
		}
	}
	for _, svc := range out.Services {
		out.Count += len(svc.Changes)
	}
	out.Revision, err = s.revision(ctx, q, e.id)
	return out, err
}

// HeldChanges implements Store.
func (s *PostgresStore) HeldChanges(ctx context.Context, project, env string, check bool, now time.Time) (HeldChanges, error) {
	var out HeldChanges
	read := func(tx pgx.Tx) error {
		e, err := lookupEnvironment(ctx, tx, project, env)
		if err != nil {
			return err
		}
		if out, err = s.listHeld(ctx, tx, e); err != nil || !check || out.Count == 0 {
			return err
		}
		return try(ctx, tx, func(tx pgx.Tx) error {
			plan, err := s.applyHeld(ctx, tx, project, env, e, "", now)
			if err != nil {
				return err
			}
			for i := range out.Services {
				if err := plan.failed[heldKey(out.Services[i])]; err != nil {
					out.Services[i].Problem = err.Error()
				}
			}
			out.Effects = plan.effects
			return nil
		})
	}
	if !check {
		return out, pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, read)
	}
	err := s.placementTx(ctx, read)
	return out, err
}

func heldKey(h HeldService) string {
	if h.Shared {
		return sharedKey
	}
	return h.Name
}

// sharedKey stands for the shared variables where services go by name: a
// service cannot have it.
const sharedKey = "${shared}"

// applyHeld makes every held change, each service as one deploy, and forgets
// it. What fails is left out and returned by service.
func (s *PostgresStore) applyHeld(ctx context.Context, tx pgx.Tx, project, env string, e envRow, message string, now time.Time) (heldPlan, error) {
	plan := heldPlan{failed: map[string]error{}, effects: []HeldEffect{}}
	before, err := s.listServices(ctx, tx, "s.environment_id = $1", e.id)
	if err != nil {
		return plan, err
	}
	var todo []string
	shared, err := s.loadShared(ctx, tx, e.id)
	if err != nil {
		return plan, err
	}
	if !shared.held.empty() {
		todo = append(todo, sharedKey)
	}
	for _, svc := range before {
		if !svc.held.empty() {
			todo = append(todo, svc.Name)
		}
	}
	// One may need another: a variable that refers to a new one, or stops
	// referring to one that goes away. Those that fail wait for the rest.
	for progress := true; progress && len(todo) > 0; {
		progress = false
		var left []string
		for _, name := range todo {
			var change Change
			err := pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error {
				var err error
				if name == sharedKey {
					change, err = s.applySharedHeld(ctx, tx, project, env, e, now)
				} else {
					change, err = s.applyServiceHeld(ctx, tx, project, env, name, message, now)
				}
				return err
			})
			switch {
			case err == nil:
				plan.applied = append(plan.applied, name)
				plan.change.merge(change)
				delete(plan.failed, name)
				progress = true
			case errors.Is(err, ErrInvalid) || errors.Is(err, ErrConflict) || errors.Is(err, ErrNotFound):
				plan.failed[name] = err
				left = append(left, name)
			default:
				return plan, err
			}
		}
		todo = left
	}
	after, err := s.listServices(ctx, tx, "s.environment_id = $1", e.id)
	if err != nil {
		return plan, err
	}
	for i, svc := range after {
		was := before[i]
		if svc.Deploy.Number > was.Deploy.Number+1 {
			own := slices.Contains(plan.applied, svc.Name)
			if err := joinDeploys(ctx, tx, svc.ID, was.Deploy.Number, own, message); err != nil {
				return plan, err
			}
		}
		eff := HeldEffect{Name: svc.Name, Deploys: svc.Deploy.Number > was.Deploy.Number}
		eff.Builds = slices.ContainsFunc(plan.change.Rebuilt, func(r Service) bool { return r.ID == svc.ID })
		if i := slices.IndexFunc(plan.change.NotRebuilt, func(r NotRebuilt) bool { return r.Service.ID == svc.ID }); i >= 0 {
			eff.Note = "not built with the new values: " + plan.change.NotRebuilt[i].Reason
		}
		if eff.Deploys || eff.Builds || eff.Note != "" || slices.Contains(plan.applied, svc.Name) {
			plan.effects = append(plan.effects, eff)
		}
	}
	return plan, nil
}

func (c *Change) merge(o Change) {
	for _, n := range o.Nodes {
		c.Nodes = appendNode(c.Nodes, n)
	}
	for _, r := range o.Rebuilt {
		c.Rebuilt = slices.DeleteFunc(c.Rebuilt, func(have Service) bool { return have.ID == r.ID })
		c.Rebuilt = append(c.Rebuilt, r)
	}
	c.Ended = append(c.Ended, o.Ended...)
	for _, r := range o.NotRebuilt {
		c.NotRebuilt = slices.DeleteFunc(c.NotRebuilt, func(have NotRebuilt) bool { return have.Service.ID == r.Service.ID })
		c.NotRebuilt = append(c.NotRebuilt, r)
	}
}

func (s *PostgresStore) applyServiceHeld(ctx context.Context, tx pgx.Tx, project, env, name, message string, now time.Time) (Change, error) {
	cur, err := s.getService(ctx, tx, project, env, name, true)
	if err != nil {
		return Change{}, err
	}
	want, err := cur.held.on(cur)
	if err != nil {
		return Change{}, err
	}
	settings := settingsOf(want)
	if settings.buildVars == nil {
		settings.buildVars = map[string]BuildScope{}
	}
	if err := keepsFiles(cur, want.Spec, settings); err != nil {
		return Change{}, kindError(ErrInvalid, err)
	}
	if err := checkReservedPorts(want.Spec); err != nil {
		return Change{}, kindError(ErrInvalid, err)
	}
	_, change, err := s.putServiceTx(ctx, tx, project, cur.Environment, want.Spec, settings, now, deployMeta{message: message})
	if err != nil {
		return change, err
	}
	return change, s.saveHeld(ctx, tx, cur, nil)
}

func (s *PostgresStore) applySharedHeld(ctx context.Context, tx pgx.Tx, project, env string, e envRow, now time.Time) (Change, error) {
	_, change, err := s.changeSharedTx(ctx, tx, project, env, e, now, false, "shared variables changed", func(shared Service) (Service, error) { return shared.held.on(shared) })
	if err != nil {
		return change, err
	}
	return change, s.saveSharedHeld(ctx, tx, e.id, e.projectID, nil)
}

// joinDeploys makes one deploy of those a service got since the deploy
// number before, all in this transaction: nothing has seen them yet.
func joinDeploys(ctx context.Context, tx pgx.Tx, serviceID string, before int, own bool, message string) error {
	rows, err := tx.Query(ctx, "SELECT changes FROM deploys WHERE service_id = $1 AND number > $2 ORDER BY number", serviceID, before)
	if err != nil {
		return err
	}
	lists, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return err
	}
	all := []string{}
	for _, raw := range lists {
		var some []string
		if err := json.Unmarshal(raw, &some); err != nil {
			return err
		}
		for _, c := range some {
			if !slices.Contains(all, c) {
				all = append(all, c)
			}
		}
	}
	raw, err := json.Marshal(all)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM deploys d WHERE service_id = $1 AND number > $2
		AND number < (SELECT max(number) FROM deploys WHERE service_id = $1)`, serviceID, before); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE deploys SET number = $2 + 1, changes = $3, message = CASE WHEN $4 THEN $5 ELSE message END
		WHERE service_id = $1 AND number > $2`, serviceID, before, raw, own, message)
	return err
}

// DeployHeld implements Store.
func (s *PostgresStore) DeployHeld(ctx context.Context, project, env, revision, message string, now time.Time) (HeldChanges, Change, error) {
	var out HeldChanges
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		change = Change{}
		e, err := lookupEnvironment(ctx, tx, project, env)
		if err != nil {
			return err
		}
		if out, err = s.listHeld(ctx, tx, e); err != nil {
			return err
		}
		if out.Count == 0 {
			return kindError(ErrInvalid, fmt.Errorf("%s has no changes waiting", scopeLabel(project, env)))
		}
		if revision != "" && revision != out.Revision {
			return kindError(ErrConflict, errors.New("something changed since you reviewed this; look again before you deploy"))
		}
		plan, err := s.applyHeld(ctx, tx, project, env, e, message, now)
		if err != nil {
			return err
		}
		for _, svc := range out.Services {
			if err := plan.failed[heldKey(svc)]; err != nil {
				return fmt.Errorf("nothing was deployed: %w", err)
			}
		}
		out.Effects, change = plan.effects, plan.change
		return nil
	})
	return out, change, err
}

// DiscardHeld implements Store.
func (s *PostgresStore) DiscardHeld(ctx context.Context, project, env string, d Discard) (HeldChanges, error) {
	var out HeldChanges
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		e, err := lookupEnvironment(ctx, tx, project, env)
		if err != nil {
			return err
		}
		if d.Service == "" && !d.Shared {
			if _, err := tx.Exec(ctx, "UPDATE services SET held = NULL WHERE environment_id = $1", e.id); err != nil {
				return err
			}
			if err := s.saveSharedHeld(ctx, tx, e.id, e.projectID, nil); err != nil {
				return err
			}
		} else {
			var svc Service
			if d.Shared {
				svc, err = s.loadShared(ctx, tx, e.id)
			} else {
				svc, err = s.getService(ctx, tx, project, env, d.Service, true)
			}
			if err != nil {
				return err
			}
			var left *held
			if d.Change != "" && !svc.held.empty() {
				left = svc.held.without(d.Change, svc)
			}
			if d.Shared {
				err = s.saveSharedHeld(ctx, tx, e.id, e.projectID, left)
			} else {
				err = s.saveHeld(ctx, tx, svc, left)
			}
			if err != nil {
				return err
			}
		}
		out, err = s.listHeld(ctx, tx, e)
		return err
	})
	return out, err
}

// Discard says which held changes to forget: all, a service's, or one.
type Discard struct {
	Service string
	Shared  bool
	// Change is a HeldChange's ID, or empty for all of the service's.
	Change string
}

// SetReviewChanges implements Store.
func (s *PostgresStore) SetReviewChanges(ctx context.Context, project, env string, on bool) error {
	e, err := lookupEnvironment(ctx, s.pool, project, env)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, "UPDATE environments SET review_changes = $2 WHERE id = $1", e.id, on)
	return err
}
