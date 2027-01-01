package controlplane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/cloud"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
)

// Servers DokForge makes at cloud providers. See
// docs/adr/0044-cloud-servers-dns-and-wildcards.md.

const (
	// CloudJoinTimeout is how long a new server has to join.
	CloudJoinTimeout = 20 * time.Minute
	// CloudMoveTimeout is the longest a removed server waits for its
	// services to start elsewhere before it is destroyed.
	CloudMoveTimeout = 15 * time.Minute
	// cloudInterval is how often servers that are booting or being
	// destroyed are checked.
	cloudInterval = 15 * time.Second
	// cloudAsking is how long a provider may still be making a server that
	// it was asked for, before DokForge looks for it there.
	cloudAsking = 90 * time.Second
	// cloudUnmade is when a server that its provider does not have was never
	// made.
	cloudUnmade = 10 * time.Minute
)

// cloudState is what the cloud loop keeps between passes.
type cloudState struct {
	mu sync.Mutex
	// options caches each provider's regions and sizes for an hour.
	options map[string]cachedOptions
	// moving are the services a removed server waits to see start on
	// other servers, by cloud server ID. Lost on restart: the server then
	// waits out CloudMoveTimeout.
	moving map[string][]serviceKey
	// kick asks the loop for a pass now.
	kick chan struct{}
}

type cachedOptions struct {
	o  cloud.Options
	at time.Time
}

type serviceKey struct{ project, env, name string }

// cloudProvider returns a provider's client, with its saved token.
func (cp *ControlPlane) cloudProvider(ctx context.Context, name string) (cloud.Provider, error) {
	if !slices.Contains(cloud.Providers, name) {
		return nil, &invalidArgError{fmt.Errorf("unknown cloud provider %q; it is one of %s", name, strings.Join(cloud.Providers, ", "))}
	}
	tok, err := cp.store.CloudToken(ctx, name)
	if err != nil {
		return nil, err
	}
	return cloud.New(name, tok, cp.cloudBase[name], cp.cloudHTTP)
}

// CloudTokens lists the providers that have a token.
func (cp *ControlPlane) CloudTokens(ctx context.Context) ([]state.CloudToken, error) {
	return cp.store.CloudTokens(ctx)
}

// SaveCloudToken checks a provider's token works, then saves it.
func (cp *ControlPlane) SaveCloudToken(ctx context.Context, provider, token string) error {
	if !slices.Contains(cloud.Providers, provider) {
		return &invalidArgError{fmt.Errorf("unknown cloud provider %q; it is one of %s", provider, strings.Join(cloud.Providers, ", "))}
	}
	p, err := cloud.New(provider, token, cp.cloudBase[provider], cp.cloudHTTP)
	if err != nil {
		return &invalidArgError{err}
	}
	if err := p.Check(ctx); err != nil {
		return &invalidArgError{err}
	}
	if err := cp.store.SaveCloudToken(ctx, provider, strings.TrimSpace(token), cp.now()); err != nil {
		return err
	}
	cp.cloud.mu.Lock()
	delete(cp.cloud.options, provider)
	cp.cloud.mu.Unlock()
	return nil
}

// DeleteCloudToken forgets a provider's token. Servers made with it stay;
// DokForge can no longer destroy them.
func (cp *ControlPlane) DeleteCloudToken(ctx context.Context, provider string) error {
	return cp.store.DeleteCloudToken(ctx, provider)
}

// CloudOptions lists where and how big servers can be made at a provider.
func (cp *ControlPlane) CloudOptions(ctx context.Context, provider string) (cloud.Options, error) {
	cp.cloud.mu.Lock()
	c, ok := cp.cloud.options[provider]
	cp.cloud.mu.Unlock()
	if ok && cp.now().Sub(c.at) < time.Hour {
		return c.o, nil
	}
	p, err := cp.cloudProvider(ctx, provider)
	if err != nil {
		return cloud.Options{}, err
	}
	o, err := p.Options(ctx)
	if err != nil {
		return o, unavailableError{err.Error()}
	}
	cp.cloud.mu.Lock()
	cp.cloud.options[provider] = cachedOptions{o, cp.now()}
	cp.cloud.mu.Unlock()
	return o, nil
}

// CreateCloudServerRequest is a server to make.
type CreateCloudServerRequest struct {
	Provider string `json:"provider"`
	Name     string `json:"name"`
	Region   string `json:"region"`
	Size     string `json:"size"`
	Image    string `json:"image"`
}

// CloudServers lists the servers DokForge made.
func (cp *ControlPlane) CloudServers(ctx context.Context) ([]state.CloudServer, error) {
	return cp.store.CloudServers(ctx)
}

// reachableEndpoint refuses an agent address a server elsewhere cannot
// dial: localhost or a private address.
func reachableEndpoint(endpoint string) error {
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil {
		host = endpoint
	}
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return fmt.Errorf("agents dial dokd at %s, which a server elsewhere cannot reach; give dokd a public address or domain", endpoint)
	}
	ip, err := netip.ParseAddr(host)
	if err == nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()) {
		return fmt.Errorf("agents dial dokd at %s, a private address a cloud server cannot reach; give dokd a public address or domain", endpoint)
	}
	if err != nil && !strings.Contains(host, ".") {
		return fmt.Errorf("agents dial dokd at %s, a local host name a cloud server cannot resolve; give dokd a public address or domain", endpoint)
	}
	return nil
}

// CreateCloudServer makes a server at a provider. It boots with the agent
// and a one-use join token, and joins on its own.
func (cp *ControlPlane) CreateCloudServer(ctx context.Context, req CreateCloudServerRequest) (state.CloudServer, error) {
	if err := cloud.ValidName(req.Name); err != nil {
		return state.CloudServer{}, &invalidArgError{err}
	}
	if err := reachableEndpoint(cp.agentEndpoint); err != nil {
		return state.CloudServer{}, &invalidArgError{err}
	}
	if _, err := cp.store.CloudServer(ctx, req.Name); err == nil {
		return state.CloudServer{}, fmt.Errorf("%w: a server named %s already exists", ErrConflict, req.Name)
	}
	o, err := cp.CloudOptions(ctx, req.Provider)
	if err != nil {
		return state.CloudServer{}, err
	}
	if !slices.ContainsFunc(o.Regions, func(r cloud.Region) bool { return r.ID == req.Region }) {
		return state.CloudServer{}, &invalidArgError{fmt.Errorf("%s has no region %q", cloud.Title(req.Provider), req.Region)}
	}
	i := slices.IndexFunc(o.Sizes, func(s cloud.Size) bool { return s.ID == req.Size })
	if i < 0 {
		return state.CloudServer{}, &invalidArgError{fmt.Errorf("%s has no size %q", cloud.Title(req.Provider), req.Size)}
	}
	size := o.Sizes[i]
	if !slices.Contains(size.Regions, req.Region) {
		return state.CloudServer{}, &invalidArgError{fmt.Errorf("size %s is not available in %s", req.Size, req.Region)}
	}
	if req.Image == "" {
		req.Image = o.Images[0].ID
	}
	if !slices.ContainsFunc(o.Images, func(im cloud.Image) bool { return im.ID == req.Image }) {
		return state.CloudServer{}, &invalidArgError{fmt.Errorf("image %q is not one DokForge installs on", req.Image)}
	}
	price := size.Monthly
	if p, ok := size.Prices[req.Region]; ok {
		price = p
	}
	p, err := cp.cloudProvider(ctx, req.Provider)
	if err != nil {
		return state.CloudServer{}, err
	}
	issued, err := cp.CreateJoinToken(ctx, CloudJoinTimeout+10*time.Minute, 1)
	if err != nil {
		return state.CloudServer{}, err
	}
	tok, err := jointoken.Parse(issued.Token)
	if err != nil {
		return state.CloudServer{}, err
	}
	// It costs money from the moment it is made, so it is written down before,
	// and nobody leaving may stop what follows.
	now := cp.now()
	c := state.CloudServer{ID: "cs_" + randomHex(6), Provider: req.Provider, Name: req.Name, Region: req.Region,
		Size: req.Size, Image: req.Image, Monthly: price, Currency: size.Currency,
		Status: state.CloudCreating, Message: fmt.Sprintf("Asking %s for it.", cloud.Title(req.Provider)), JoinTokenID: tok.ID,
		CreatedAt: now, UpdatedAt: now}
	if err := cp.store.AddCloudServer(ctx, c); err != nil {
		return state.CloudServer{}, err
	}
	ctx = context.WithoutCancel(ctx)
	srv, err := p.Create(ctx, cloud.CreateRequest{Name: req.Name, Region: req.Region, Size: req.Size, Image: req.Image,
		UserData: cloud.UserData(issued.InstallCommand), Marker: c.ID})
	switch {
	case cloud.Refused(err):
		if derr := cp.store.DeleteCloudServer(ctx, c.ID); derr != nil {
			cp.log.Error("cloud: forget a server that was not made", "name", c.Name, "err", derr)
		}
		return state.CloudServer{}, unavailableError{err.Error()}
	case err != nil:
		// It may have been made all the same. cloudPass looks.
		cp.log.Warn("cloud: no clear answer about a new server", "provider", req.Provider, "name", c.Name, "err", err)
		c.Message = fmt.Sprintf("%s did not say whether it made the server. DokForge looks for it there in a minute or two.", cloud.Title(c.Provider))
	default:
		c = made(c, srv)
	}
	if err := cp.store.UpdateCloudServer(ctx, c, now); err != nil {
		if errors.Is(err, state.ErrNotFound) && c.ProviderID != "" {
			// Removed meanwhile: do not leave it running with nobody knowing.
			if derr := p.Delete(ctx, srv.ID); derr != nil {
				cp.log.Error("cloud: destroy a server that was removed meanwhile", "provider", req.Provider, "id", srv.ID, "err", derr)
			}
		}
		return state.CloudServer{}, err
	}
	cp.log.Info("cloud server created", "provider", req.Provider, "name", req.Name, "size", req.Size, "region", req.Region)
	cp.emitNode(EventNode, "")
	return c, nil
}

// made is a cloud server once its provider has it.
func made(c state.CloudServer, srv cloud.Server) state.CloudServer {
	c.ProviderID, c.IPv4, c.IPv6 = srv.ID, srv.IPv4, srv.IPv6
	if c.Status == state.CloudCreating {
		c.Status, c.Message = state.CloudBooting, "Installing Docker and dok-agent; it joins in a few minutes."
	}
	return c
}

// RemoveCloudServer destroys a server that has not joined, or failed to.
// A server that joined is removed as a node.
func (cp *ControlPlane) RemoveCloudServer(ctx context.Context, id string) error {
	c, err := cp.store.CloudServer(ctx, id)
	if err != nil {
		return err
	}
	if c.Status == state.CloudReady && c.NodeID != "" {
		return fmt.Errorf("%w: %s has joined as a server; remove the server instead, which destroys it once its services have moved", ErrConflict, c.Name)
	}
	if err := cp.destroyCloudServer(ctx, c); err != nil {
		return err
	}
	cp.emitNode(EventNode, "")
	return nil
}

// destroyCloudServer destroys a server at its provider, and forgets it.
func (cp *ControlPlane) destroyCloudServer(ctx context.Context, c state.CloudServer) error {
	p, err := cp.cloudProvider(ctx, c.Provider)
	if err != nil {
		return fmt.Errorf("destroy %s: %w", c.Name, err)
	}
	if c.ProviderID == "" {
		if cp.now().Sub(c.CreatedAt) < cloudAsking {
			return fmt.Errorf("%w: %s is still being made; try again in two minutes", ErrConflict, c.Name)
		}
		srv, err := p.Find(ctx, c.ID)
		if err != nil && !errors.Is(err, cloud.ErrGone) {
			return unavailableError{fmt.Sprintf("look for %s at %s: %v", c.Name, cloud.Title(c.Provider), err)}
		}
		c.ProviderID = srv.ID
	}
	if c.ProviderID != "" {
		if err := p.Delete(ctx, c.ProviderID); err != nil {
			return unavailableError{fmt.Sprintf("destroy %s at %s: %v", c.Name, cloud.Title(c.Provider), err)}
		}
	}
	cp.cloud.mu.Lock()
	delete(cp.cloud.moving, c.ID)
	cp.cloud.mu.Unlock()
	cp.log.Info("cloud server destroyed", "provider", c.Provider, "name", c.Name)
	return cp.store.DeleteCloudServer(ctx, c.ID)
}

// beforeRemoveNode notes what a cloud server's node runs, before the node
// is removed, so the server is destroyed once those services run elsewhere.
// Services with files do not start elsewhere, so nothing waits for them: the
// server only goes when somebody agreed to do without those.
func (cp *ControlPlane) beforeRemoveNode(ctx context.Context, nodeID string) (*state.CloudServer, []serviceKey, error) {
	c, err := cp.store.CloudServer(ctx, nodeID)
	if errors.Is(err, state.ErrNotFound) || err == nil && c.NodeID != nodeID {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	_, services, err := cp.store.NodeServices(ctx, nodeID)
	if err != nil {
		return nil, nil, err
	}
	var keys []serviceKey
	for _, s := range services {
		if len(s.Spec.Volumes) == 0 {
			keys = append(keys, serviceKey{s.Project, s.Environment, s.Name})
		}
	}
	return &c, keys, nil
}

// afterRemoveNode marks a removed node's cloud server to be destroyed, or
// forgets it if keep is set.
func (cp *ControlPlane) afterRemoveNode(ctx context.Context, c *state.CloudServer, moving []serviceKey, keep bool) {
	if c == nil {
		return
	}
	if keep {
		if err := cp.store.DeleteCloudServer(ctx, c.ID); err != nil {
			cp.log.Error("cloud: forget a kept server", "name", c.Name, "err", err)
		}
		return
	}
	now := cp.now()
	after := now.Add(CloudMoveTimeout)
	if len(moving) == 0 {
		after = now
	}
	c.Status, c.DestroyAfter = state.CloudDestroying, &after
	c.Message = fmt.Sprintf("Destroying at %s once its services run on other servers.", cloud.Title(c.Provider))
	if err := cp.store.UpdateCloudServer(ctx, *c, now); err != nil {
		cp.log.Error("cloud: mark a server to destroy", "name", c.Name, "err", err)
		return
	}
	cp.cloud.mu.Lock()
	cp.cloud.moving[c.ID] = moving
	cp.cloud.mu.Unlock()
	select {
	case cp.cloud.kick <- struct{}{}:
	default:
	}
}

// movedOff reports whether every service a removed server ran is running
// on another server.
func (cp *ControlPlane) movedOff(ctx context.Context, keys []serviceKey) bool {
	for _, k := range keys {
		svc, err := cp.store.GetService(ctx, k.project, k.env, k.name)
		if errors.Is(err, state.ErrNotFound) {
			continue // removed since
		}
		if err != nil || svc.NodeID == "" {
			return false
		}
		w := cp.reports.workloads(svc.NodeID)[svc.WorkloadName()]
		if !up(w) && !ended(w) {
			return false
		}
	}
	return true
}

// cloudLoop checks booting and removed servers until ctx ends.
func (cp *ControlPlane) cloudLoop(ctx context.Context) {
	t := time.NewTicker(cloudInterval)
	defer t.Stop()
	for {
		cp.cloudPass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-cp.cloud.kick:
		}
	}
}

// cloudPass is one check of the servers that are booting or to destroy.
func (cp *ControlPlane) cloudPass(ctx context.Context) {
	if !cp.cloudBusy.TryLock() {
		return
	}
	defer cp.cloudBusy.Unlock()
	list, err := cp.store.CloudServers(ctx)
	if err != nil {
		cp.log.Warn("cloud: list servers", "err", err)
		return
	}
	now := cp.now()
	for _, c := range list {
		if c.Status == state.CloudReady && c.ProviderID == "" {
			cp.checkBooting(ctx, c, now) // it joined before its provider answered
			continue
		}
		switch c.Status {
		case state.CloudBooting, state.CloudCreating:
			cp.checkBooting(ctx, c, now)
		case state.CloudDestroying:
			cp.cloud.mu.Lock()
			moving, known := cp.cloud.moving[c.ID]
			cp.cloud.mu.Unlock()
			due := c.DestroyAfter == nil || !now.Before(*c.DestroyAfter) || (known && cp.movedOff(ctx, moving))
			if !due {
				continue
			}
			if err := cp.destroyCloudServer(ctx, c); err != nil {
				c.Message = err.Error() + "; retrying."
				_ = cp.store.UpdateCloudServer(ctx, c, now)
				cp.log.Warn("cloud: destroy a removed server", "name", c.Name, "err", err)
				continue
			}
			cp.emitNode(EventNode, "")
		}
	}
}

// checkBooting follows a server that has not joined yet.
func (cp *ControlPlane) checkBooting(ctx context.Context, c state.CloudServer, now time.Time) {
	before := c
	if c.ProviderID == "" {
		c = cp.lookForServer(ctx, c, now)
	} else if now.Sub(c.CreatedAt) > CloudJoinTimeout {
		c.Status = state.CloudFailed
		c.Message = fmt.Sprintf("It did not join in %s. It still costs money: see its console at %s, or remove it to destroy it.",
			CloudJoinTimeout, cloud.Title(c.Provider))
	} else if p, err := cp.cloudProvider(ctx, c.Provider); err == nil {
		srv, err := p.Get(ctx, c.ProviderID)
		switch {
		case errors.Is(err, cloud.ErrGone):
			c.Status, c.Message = state.CloudFailed, fmt.Sprintf("It was deleted at %s.", cloud.Title(c.Provider))
		case err != nil:
			cp.log.Warn("cloud: check a booting server", "name", c.Name, "err", err)
		default:
			c.IPv4, c.IPv6 = srv.IPv4, srv.IPv6
		}
	}
	if c != before {
		if err := cp.store.UpdateCloudServer(ctx, c, now); err != nil {
			cp.log.Warn("cloud: update a booting server", "name", c.Name, "err", err)
		}
		cp.emitNode(EventNode, "")
	}
}

// lookForServer finds out whether a provider made a server that it gave no
// answer about.
func (cp *ControlPlane) lookForServer(ctx context.Context, c state.CloudServer, now time.Time) state.CloudServer {
	if now.Sub(c.CreatedAt) < cloudAsking {
		return c
	}
	p, err := cp.cloudProvider(ctx, c.Provider)
	if err == nil {
		var srv cloud.Server
		if srv, err = p.Find(ctx, c.ID); err == nil {
			return made(c, srv)
		}
	}
	switch {
	case !errors.Is(err, cloud.ErrGone):
		cp.log.Warn("cloud: look for a server", "name", c.Name, "err", err)
	case c.Status == state.CloudCreating && now.Sub(c.CreatedAt) > cloudUnmade:
		c.Status, c.Message = state.CloudFailed, fmt.Sprintf("%s did not make it. Remove it here and try again.", cloud.Title(c.Provider))
	}
	return c
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
