// Package registry runs the image registry on builders and lets every node's
// Docker reach the builders' registries. A builder pushes each image it
// builds to its own registry, on its mesh address; other nodes pull from it
// over the mesh. Both sides prove who they are with certificates from the
// cluster CA. Two containers serve the same images: one that only reads, for
// the other nodes, and one that writes, for the builder alone. See
// docs/adr/0017-registry.md and docs/adr/0111-metadata-and-registry-writes.md.
package registry

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/fileutil"
	"github.com/Disdemon/Slipway/internal/mesh"
	"github.com/Disdemon/Slipway/internal/pki"
)

const (
	// Image is the registry Slipway runs, pinned.
	Image = "registry:3.1.5"
	// ContainerName and Volume hold a builder's registry and its images.
	// PushContainerName is the side the builder writes to.
	ContainerName     = "slipway-registry"
	PushContainerName = "slipway-registry-push"
	Volume            = "slipway-registry"
	// LabelRegistry marks the registry container, with the node ID.
	LabelRegistry = "slipway.registry"
	// labelSide tells the two containers apart.
	labelSide     = "slipway.registry-side"
	labelManaged  = "slipway.managed"
	labelSpecHash = "slipway.spec-hash"
	// Keep is how many images per service a registry keeps, newest builds
	// first, besides the images services use.
	Keep = 10
	// renewBefore is when the registry's certificate is renewed.
	renewBefore = 30 * 24 * time.Hour
	// gcEvery is how often unused images are deleted, at most.
	gcEvery = time.Hour
	// marker marks the folders in certs.d that Slipway wrote.
	marker = ".slipway"
)

// Docker is what the registry needs of Docker. *docker.Client implements
// it.
type Docker interface {
	ListContainers(ctx context.Context, labels map[string]string) ([]docker.Container, error)
	ImageExists(ctx context.Context, ref string) (bool, error)
	PullImage(ctx context.Context, ref string) error
	CreateContainer(ctx context.Context, name string, cfg docker.ContainerConfig) (string, error)
	StartContainer(ctx context.Context, id string) error
	RemoveContainer(ctx context.Context, id string) error
	Exec(ctx context.Context, containerID string, cmd, env []string, stdout, stderr io.Writer) (int, error)
}

// Registry keeps a node's part of the registries in step with its desired
// state.
type Registry struct {
	Docker  Docker
	NodeID  string
	Desired func() *agentv1.DesiredState
	// MeshReady reports whether the node's mesh address is up.
	MeshReady func() bool
	// Dir holds the registry's key, certificate and configuration.
	Dir string
	// CertsDir is Docker's certs.d, where it finds a registry's CA and the
	// client certificate to present.
	CertsDir string
	// Issue has the control plane sign the registry's certificate.
	Issue func(ctx context.Context, csrDER []byte) ([]byte, error)
	// TLSFiles returns the cluster CA and the node's certificate and key.
	TLSFiles func() (caPEM, certPEM, keyPEM []byte, err error)
	Log      *slog.Logger
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu      sync.Mutex
	address string // host:port to push to while the registry serves
	lastGC  time.Time
	pushing sync.Mutex // held by a push, and by the clean-up
}

// Address is the host:port this node's builds push to while its registry
// serves, or "".
func (r *Registry) Address() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.address
}

func (r *Registry) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Reconcile makes one pass: Docker's trust in the registries this node pulls
// from, then on a builder its own registry and its retention.
func (r *Registry) Reconcile(ctx context.Context) error {
	ds := r.Desired()
	m := ds.GetMesh()
	ready := m != nil && (r.MeshReady == nil || r.MeshReady())
	own := ""
	if ready && ds.GetBuilder() != nil {
		own = mesh.RegistryPushAddress(m.GetNodeAddress())
	}
	var errs []error
	if err := r.trust(sources(ds, own, ready)); err != nil {
		errs = append(errs, fmt.Errorf("registry trust: %w", err))
	}
	if own == "" {
		r.setAddress("")
		if err := r.remove(ctx); err != nil {
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	}
	if err := r.serve(ctx, m.GetNodeAddress()); err != nil {
		r.setAddress("")
		errs = append(errs, fmt.Errorf("registry: %w", err))
		return errors.Join(errs...)
	}
	r.setAddress(own)
	if len(ds.GetBuilds()) == 0 && r.now().Sub(r.lastGC) >= gcEvery && r.pushing.TryLock() {
		// Tried again in an hour, failed or not.
		r.lastGC = r.now()
		collectCtx, cancel := context.WithTimeout(ctx, collectTimeout)
		err := r.collect(collectCtx, own, ds.GetBuilder().GetKeepImages())
		cancel()
		r.pushing.Unlock()
		if err != nil {
			errs = append(errs, fmt.Errorf("registry retention: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (r *Registry) setAddress(a string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.address = a
}

// sources are the registries this node's Docker talks to: the ones its
// workloads' images come from, and both sides of its own.
func sources(ds *agentv1.DesiredState, own string, ready bool) []string {
	if !ready {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(a string) {
		if a != "" && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	add(own)
	if ds.GetBuilder() != nil {
		// Scans read this node's own images as the other nodes do.
		add(mesh.RegistryAddress(ds.GetMesh().GetNodeAddress()))
	}
	for _, w := range ds.GetWorkloads() {
		add(w.GetImageSource())
	}
	for _, m := range ds.GetMoves() {
		add(m.GetImageSource())
	}
	return out
}

// trust writes, for each registry, the cluster CA and the node's client
// certificate where Docker looks for them, and removes what Slipway wrote
// for registries no longer used.
func (r *Registry) trust(addresses []string) error {
	var ca, cert, key []byte
	if len(addresses) > 0 {
		var err error
		if ca, cert, key, err = r.TLSFiles(); err != nil {
			return err
		}
	}
	wanted := map[string]bool{}
	for _, a := range addresses {
		wanted[a] = true
		dir := filepath.Join(r.CertsDir, a)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		for name, data := range map[string][]byte{"ca.crt": ca, "client.cert": cert, "client.key": key, marker: nil} {
			mode := os.FileMode(0o644)
			if name == "client.key" {
				mode = 0o600
			}
			if err := writeIfChanged(filepath.Join(dir, name), data, mode); err != nil {
				return err
			}
		}
	}
	entries, err := os.ReadDir(r.CertsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() || wanted[e.Name()] {
			continue
		}
		if _, err := os.Stat(filepath.Join(r.CertsDir, e.Name(), marker)); err == nil {
			if err := os.RemoveAll(filepath.Join(r.CertsDir, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeIfChanged(path string, data []byte, mode os.FileMode) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return nil
	}
	return fileutil.WriteAtomic(path, data, mode)
}

// side is one of the registry's two containers.
type side struct {
	name, container, address, config string
	readOnly                         bool
}

// sides are the registry's containers at a mesh address. The writable one is
// first: it makes the volume that the other only reads.
func sides(host string) []side {
	return []side{
		{name: "push", container: PushContainerName, address: mesh.RegistryPushAddress(host), config: "push.yml"},
		{name: "pull", container: ContainerName, address: mesh.RegistryAddress(host), config: "config.yml", readOnly: true},
	}
}

// serve makes sure both sides of the registry run at host with a current
// certificate, and answer.
func (r *Registry) serve(ctx context.Context, host string) error {
	certPEM, err := r.ensureCert(ctx, host)
	if err != nil {
		return err
	}
	caPEM, _, _, err := r.TLSFiles()
	if err != nil {
		return err
	}
	tlsDir := filepath.Join(r.Dir, "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		return err
	}
	if err := writeIfChanged(filepath.Join(tlsDir, "ca.pem"), caPEM, 0o644); err != nil {
		return err
	}
	want := sides(host)
	hashes := map[string]string{} // by side
	for _, s := range want {
		if err := writeIfChanged(filepath.Join(r.Dir, s.config), []byte(config(s)), 0o644); err != nil {
			return err
		}
		sum := sha256.Sum256([]byte(Image + "\n" + config(s) + "\n" + string(certPEM) + string(caPEM)))
		hashes[s.name] = hex.EncodeToString(sum[:8])
	}

	containers, err := r.Docker.ListContainers(ctx, map[string]string{labelManaged: "true", LabelRegistry: r.NodeID})
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	keep := map[string]docker.Container{} // by side
	var old []docker.Container
	for _, c := range containers {
		name := c.Labels[labelSide]
		if _, dup := keep[name]; !dup && hashes[name] != "" && c.Labels[labelSpecHash] == hashes[name] {
			keep[name] = c
		} else {
			old = append(old, c)
		}
	}
	// Before the old one goes: other nodes pull from it meanwhile.
	if len(keep) < len(want) {
		if ok, err := r.Docker.ImageExists(ctx, Image); err != nil {
			return err
		} else if !ok {
			if err := r.Docker.PullImage(ctx, Image); err != nil {
				return err
			}
		}
	}
	for _, c := range old {
		// Older settings or certificate: replace it. The images stay in the
		// volume.
		if err := r.Docker.RemoveContainer(ctx, c.ID); err != nil {
			return fmt.Errorf("remove old registry: %w", err)
		}
	}
	for _, s := range want {
		c, ok := keep[s.name]
		switch {
		case ok && c.Running():
		case ok:
			if err := r.Docker.StartContainer(ctx, c.ID); err != nil {
				return err
			}
		default:
			id, err := r.Docker.CreateContainer(ctx, s.container, r.containerConfig(s, hashes[s.name]))
			if err != nil {
				return err
			}
			if err := r.Docker.StartContainer(ctx, id); err != nil {
				_ = r.Docker.RemoveContainer(ctx, id)
				return err
			}
			r.Log.Info("registry started", "side", s.name, "address", s.address, "image", Image)
		}
	}
	for _, s := range want {
		if err := r.waitReady(ctx, s.address); err != nil {
			return err
		}
	}
	return nil
}

func (r *Registry) containerConfig(s side, hash string) docker.ContainerConfig {
	return docker.ContainerConfig{
		Image: Image,
		Labels: map[string]string{
			labelManaged:  "true",
			LabelRegistry: r.NodeID,
			labelSide:     s.name,
			labelSpecHash: hash,
		},
		HostConfig: docker.HostConfig{
			// It listens on the node's mesh address only.
			NetworkMode:   "host",
			RestartPolicy: docker.RestartPolicy{Name: "unless-stopped"},
			Memory:        512 << 20,
			Mounts: []docker.Mount{
				{Type: "volume", Source: Volume, Target: "/var/lib/registry", ReadOnly: s.readOnly,
					VolumeOptions: &docker.VolumeOptions{Labels: map[string]string{labelManaged: "true", LabelRegistry: r.NodeID}}},
				{Type: "bind", Source: filepath.Join(r.Dir, s.config), Target: "/etc/distribution/config.yml", ReadOnly: true},
				{Type: "bind", Source: filepath.Join(r.Dir, "tls"), Target: "/certs", ReadOnly: true},
			},
		},
	}
}

// config is the configuration of one side of the registry. Both take only
// clients with a certificate from the cluster CA. The side that writes also
// deletes images, for retention; the other refuses every change, and leaves
// clearing up unfinished uploads to it.
func config(s side) string {
	access := `  delete:
    enabled: true
`
	if s.readOnly {
		access = `  maintenance:
    uploadpurging:
      enabled: false
    readonly:
      enabled: true
`
	}
	return `version: 0.1
log:
  level: warn
storage:
  filesystem:
    rootdirectory: /var/lib/registry
` + access + `http:
  addr: ` + s.address + `
  tls:
    certificate: /certs/cert.pem
    key: /certs/key.pem
    clientcas:
      - /certs/ca.pem
`
}

// ensureCert returns the registry's certificate for host, asking the control
// plane for a new one when there is none, it is for another address or it
// expires soon. The key never leaves the node.
func (r *Registry) ensureCert(ctx context.Context, host string) ([]byte, error) {
	tlsDir := filepath.Join(r.Dir, "tls")
	certPath, keyPath := filepath.Join(tlsDir, "cert.pem"), filepath.Join(tlsDir, "key.pem")
	if raw, err := os.ReadFile(certPath); err == nil {
		if c, err := pki.ParseCertPEM(raw); err == nil && certFits(c, host, r.now()) {
			if _, err := os.Stat(keyPath); err == nil {
				return raw, nil
			}
		}
	}
	key, csr, err := pki.NewNodeKey()
	if err != nil {
		return nil, err
	}
	der, err := r.Issue(ctx, csr)
	if err != nil {
		return nil, fmt.Errorf("get the registry certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	if !leaf.PublicKey.(*ecdsa.PublicKey).Equal(&key.PublicKey) || !certFits(leaf, host, r.now()) {
		return nil, errors.New("the control plane sent a registry certificate for another key or address")
	}
	keyPEM, err := pki.EncodePrivateKeyPEM(key)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		return nil, err
	}
	if err := fileutil.WriteAtomic(keyPath, keyPEM, 0o600); err != nil {
		return nil, err
	}
	certPEM := pki.EncodeCertPEM(leaf)
	if err := fileutil.WriteAtomic(certPath, certPEM, 0o644); err != nil {
		return nil, err
	}
	r.Log.Info("registry certificate issued", "address", host, "expires_at", leaf.NotAfter)
	return certPEM, nil
}

func certFits(c *x509.Certificate, host string, now time.Time) bool {
	ip := net.ParseIP(host)
	if ip == nil || len(c.IPAddresses) != 1 || !c.IPAddresses[0].Equal(ip) {
		return false
	}
	return c.NotAfter.Sub(now) > renewBefore
}

// remove stops a registry the node no longer runs. Its images stay in the
// volume, for when the node is a builder again.
func (r *Registry) remove(ctx context.Context) error {
	containers, err := r.Docker.ListContainers(ctx, map[string]string{labelManaged: "true", LabelRegistry: r.NodeID})
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	for _, c := range containers {
		if err := r.Docker.RemoveContainer(ctx, c.ID); err != nil {
			return fmt.Errorf("remove registry: %w", err)
		}
		r.Log.Info("registry removed", "container", c.ID[:min(12, len(c.ID))])
	}
	return nil
}

// client is an HTTPS client to a registry with the node's certificate.
func (r *Registry) client() (*http.Client, error) {
	caPEM, certPEM, keyPEM, err := r.TLSFiles()
	if err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(caPEM)
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			RootCAs:      roots,
			Certificates: []tls.Certificate{pair},
		}},
	}, nil
}

// waitReady waits until the registry answers at address.
func (r *Registry) waitReady(ctx context.Context, address string) error {
	c, err := r.client()
	if err != nil {
		return err
	}
	deadline := r.now().Add(30 * time.Second)
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+address+"/v2/", nil)
		resp, err := c.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			err = fmt.Errorf("status %s", resp.Status)
		}
		if r.now().After(deadline) {
			return fmt.Errorf("the registry does not answer at %s: %w", address, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
