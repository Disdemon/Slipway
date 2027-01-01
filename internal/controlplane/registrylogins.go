package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/imageauth"
	"github.com/Disdemon/DokForge/internal/registry"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Sign-ins for the registries of private images. See
// docs/adr/0071-registry-sign-ins.md.

// RegistryLoginRequest saves a registry sign-in, in place of the one there is
// for the same address.
type RegistryLoginRequest struct {
	Address  string `json:"address"`
	Username string `json:"username"`
	Password string `json:"password"`
	// Unchecked saves it although DokForge cannot reach the registry: one only
	// the servers reach.
	Unchecked bool `json:"unchecked,omitempty"`
}

// RegistryLoginView is a registry sign-in without its password.
type RegistryLoginView struct {
	state.RegistryLogin
	// Services is how many services run an image that is pulled with it.
	Services int `json:"services"`
}

// RegistryLoginsView is every registry sign-in.
type RegistryLoginsView struct {
	Logins []RegistryLoginView `json:"logins"`
	// OldServers are the connected servers whose agent is too old to use
	// them.
	OldServers []string `json:"old_servers,omitempty"`
}

// RegistryLogins lists the registry sign-ins.
func (cp *ControlPlane) RegistryLogins(ctx context.Context) (RegistryLoginsView, error) {
	saved, err := cp.store.RegistryLogins(ctx)
	if err != nil {
		return RegistryLoginsView{}, err
	}
	out := RegistryLoginsView{Logins: make([]RegistryLoginView, 0, len(saved))}
	if len(saved) == 0 {
		return out, nil
	}
	used, err := cp.registryUse(ctx, saved)
	if err != nil {
		return RegistryLoginsView{}, err
	}
	for _, l := range saved {
		out.Logins = append(out.Logins, RegistryLoginView{RegistryLogin: l, Services: used[l.Address]})
	}
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return RegistryLoginsView{}, err
	}
	for _, n := range nodes {
		if cp.hub.lacksLogins(n.ID) {
			name := n.Hostname
			if name == "" {
				name = n.ID
			}
			out.OldServers = append(out.OldServers, name)
		}
	}
	return out, nil
}

// registryUse counts the services whose image is pulled with each sign-in,
// by its address.
func (cp *ControlPlane) registryUse(ctx context.Context, saved []state.RegistryLogin) (map[string]int, error) {
	services, err := cp.store.ListServices(ctx, "", "")
	if err != nil {
		return nil, err
	}
	logins, out := asLogins(saved), map[string]int{}
	seen := map[string]bool{} // a service with replicas is listed once for each
	for _, svc := range services {
		if seen[svc.ID] || svc.Spec.Image == "" || workload.IsBuiltImage(svc.Spec.Image) {
			continue
		}
		seen[svc.ID] = true
		if l, ok := imageauth.For(logins, svc.Spec.Image); ok {
			out[l.Address]++
		}
	}
	return out, nil
}

// SaveRegistryLogin checks a sign-in with its registry, saves it, and has the
// servers that need it fetch it.
func (cp *ControlPlane) SaveRegistryLogin(ctx context.Context, req RegistryLoginRequest) (RegistryLoginView, error) {
	l, err := state.RegistryLogin{Address: req.Address, Username: req.Username, Password: req.Password}.Normalized()
	if err != nil {
		return RegistryLoginView{}, invalidArg("%v", err)
	}
	checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	switch err := cp.digests.SignIn(checkCtx, l.Login()); {
	case errors.Is(err, registry.ErrRefused):
		return RegistryLoginView{}, invalidArg("%v", err)
	case err != nil && !req.Unchecked:
		return RegistryLoginView{}, unavailableError{unreachable(imageauth.Host(l.Address+"/x"), err)}
	case err != nil:
		cp.log.Warn("registry sign-in saved without a check", "registry", l.Address, "err", err)
	}
	if l, err = cp.store.SaveRegistryLogin(ctx, l, cp.now()); err != nil {
		return RegistryLoginView{}, storeErr(err)
	}
	cp.log.Info("registry sign-in saved", "registry", l.Address, "username", l.Username)
	cp.tellEveryNode(ctx)
	cp.emit(EventSettings, "", "", "")
	used, err := cp.registryUse(ctx, []state.RegistryLogin{l})
	if err != nil {
		return RegistryLoginView{}, err
	}
	return RegistryLoginView{RegistryLogin: l, Services: used[l.Address]}, nil
}

// unreachable says in plain words why a sign-in could not be checked.
func unreachable(host string, err error) string {
	var dns *net.DNSError
	var call *url.Error
	switch {
	case errors.As(err, &dns) && dns.IsNotFound:
		return fmt.Sprintf("DokForge cannot find %s. Check the address", host)
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &call) && call.Timeout():
		return fmt.Sprintf("DokForge could not check the sign-in: %s did not answer", host)
	case errors.As(err, &call):
		return fmt.Sprintf("DokForge could not reach %s to check the sign-in: %v", host, call.Err)
	}
	return fmt.Sprintf("DokForge could not check the sign-in: %v", err)
}

// DeleteRegistryLogin forgets a registry sign-in, here and on the servers,
// and returns its address. What runs keeps running.
func (cp *ControlPlane) DeleteRegistryLogin(ctx context.Context, id string) (string, error) {
	address, err := cp.store.DeleteRegistryLogin(ctx, id)
	if err != nil {
		return "", storeErr(err)
	}
	cp.log.Info("registry sign-in removed", "registry", address)
	cp.tellEveryNode(ctx)
	cp.emit(EventSettings, "", "", "")
	return address, nil
}

func asLogins(saved []state.RegistryLogin) []imageauth.Login {
	out := make([]imageauth.Login, 0, len(saved))
	for _, l := range saved {
		out = append(out, l.Login())
	}
	return out
}

func (cp *ControlPlane) registryLogins(ctx context.Context) ([]imageauth.Login, error) {
	saved, err := cp.store.RegistryLogins(ctx)
	return asLogins(saved), err
}

// loginState adds to a node's desired state the sign-ins that its images
// are pulled with, and no others, and tells its builds that there are some:
// only a build itself knows the images it starts from.
func (cp *ControlPlane) loginState(ctx context.Context, doc *agentv1.DesiredState) error {
	logins, err := cp.registryLogins(ctx)
	if err != nil || len(logins) == 0 {
		return err
	}
	for _, b := range doc.Builds {
		b.RegistryLogins = true
	}
	var sent []string
	add := func(image string) {
		if image == "" || workload.IsBuiltImage(image) {
			return
		}
		if l, ok := imageauth.For(logins, image); ok && !slices.Contains(sent, l.Address) {
			sent = append(sent, l.Address)
			doc.RegistryLogins = append(doc.RegistryLogins, l.Proto())
		}
	}
	for _, w := range doc.Workloads {
		add(w.GetImage())
	}
	for _, mv := range doc.Moves {
		add(mv.GetImage())
	}
	return nil
}

// lookupDigest asks an image's registry which version its tag names now,
// signed in if there is a saved sign-in for it.
func (cp *ControlPlane) lookupDigest(ctx context.Context, image string) (string, error) {
	logins, err := cp.registryLogins(ctx)
	if err != nil {
		return "", err
	}
	login, ok := imageauth.For(logins, image)
	if !ok {
		return cp.digests.Digest(ctx, image, nil)
	}
	digest, err := cp.digests.Digest(ctx, image, &login)
	if errors.Is(err, registry.ErrRefused) {
		// A password that no longer works must not stop a public image.
		if digest, anyErr := cp.digests.Digest(ctx, image, nil); anyErr == nil {
			return digest, nil
		}
		return "", fmt.Errorf("the sign-in saved for %s no longer works: %w", login.Address, err)
	}
	return digest, err
}
