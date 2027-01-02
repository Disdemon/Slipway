package registry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/pki"
)

var t0 = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

func TestExpired(t *testing.T) {
	var tags []string
	for n := 1; n <= 14; n++ {
		tags = append(tags, "b"+strconv.Itoa(n)+"-0123456789ab")
	}
	tags = append(tags, "latest", "b-x", "bad")
	keep := kept{images: map[string]bool{"shop-web:b2-0123456789ab": true}}
	got := expired("shop-web", tags, keep)
	want := []string{"b1-0123456789ab", "b3-0123456789ab", "b4-0123456789ab"}
	if !slices.Equal(got, want) {
		t.Fatalf("expired %q, want %q", got, want)
	}
	if got := expired("shop-web", tags[:Keep], kept{}); len(got) != 0 {
		t.Fatalf("within retention: %q", got)
	}
	// Those of a service that is there stay as they did; those of one that is
	// gone go, but for what another service runs.
	keep.workloads = map[string]bool{"shop-web": true}
	if got := expired("shop-web", tags, keep); !slices.Equal(got, want) {
		t.Fatalf("of a service that is there, expired %q", got)
	}
	keep.workloads = map[string]bool{"shop-api": true}
	if got := expired("shop-web", tags, keep); len(got) != 13 || slices.Contains(got, "b2-0123456789ab") || slices.Contains(got, "latest") {
		t.Fatalf("of a service that is gone, expired %q", got)
	}
}

func TestKeeping(t *testing.T) {
	k := keeping(&agentv1.BuilderSettings{KeepImages: []string{"dokforge.local/shop-web:b2-0123456789ab", "nginx:1"}})
	if k.workloads != nil || !maps.Equal(k.images, map[string]bool{"shop-web:b2-0123456789ab": true}) {
		t.Errorf("an older dokd: %+v", k)
	}
	// None at all is not the same as not knowing.
	if k := keeping(&agentv1.BuilderSettings{Existing: &agentv1.ExistingWorkloads{}}); k.workloads == nil {
		t.Errorf("no services: %+v", k)
	}
}

type testCA struct {
	ca *pki.CA
}

func newCA(t *testing.T) testCA {
	ca, err := pki.NewCA(t0)
	if err != nil {
		t.Fatal(err)
	}
	return testCA{ca}
}

// files returns the CA and a node certificate and key, as an agent has them.
func (c testCA) files(t *testing.T) func() ([]byte, []byte, []byte, error) {
	key, csr, err := pki.NewNodeKey()
	if err != nil {
		t.Fatal(err)
	}
	cert, err := c.ca.SignNodeCSR(csr, "node-1", t0)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM, err := pki.EncodePrivateKeyPEM(key)
	if err != nil {
		t.Fatal(err)
	}
	return func() ([]byte, []byte, []byte, error) {
		return pki.EncodeCertPEM(c.ca.Cert), pki.EncodeCertPEM(cert), keyPEM, nil
	}
}

func TestTrustWritesAndCleansCertsD(t *testing.T) {
	ca := newCA(t)
	dir := t.TempDir()
	// Someone else's registry configuration stays.
	if err := os.MkdirAll(filepath.Join(dir, "registry.example.com"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &Registry{CertsDir: dir, TLSFiles: ca.files(t), Log: slog.New(slog.DiscardHandler)}
	if err := r.trust([]string{"node-a", "node-b"}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"node-a/ca.crt", "node-a/client.cert", "node-a/client.key", "node-b/ca.crt"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.trust([]string{"node-b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "node-a")); !os.IsNotExist(err) {
		t.Fatalf("node-a left: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "registry.example.com")); err != nil {
		t.Fatalf("another registry's folder removed: %v", err)
	}
}

func TestCertificateIsIssuedOnceAndRenewed(t *testing.T) {
	ca := newCA(t)
	now := t0
	issued := 0
	r := &Registry{
		Dir: t.TempDir(), Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return now },
		Issue: func(_ context.Context, csr []byte) ([]byte, error) {
			issued++
			c, err := ca.ca.SignRegistryCSR(csr, "node-1", net.ParseIP("10.240.0.1"), now)
			if err != nil {
				return nil, err
			}
			return c.Raw, nil
		},
	}
	first, err := r.ensureCert(context.Background(), "10.240.0.1")
	if err != nil {
		t.Fatal(err)
	}
	again, err := r.ensureCert(context.Background(), "10.240.0.1")
	if err != nil || string(again) != string(first) || issued != 1 {
		t.Fatalf("reissued: %d, %v", issued, err)
	}
	// Close to expiry: a new one.
	now = t0.Add(pki.ServerCertValidity - renewBefore + time.Hour)
	if _, err := r.ensureCert(context.Background(), "10.240.0.1"); err != nil || issued != 2 {
		t.Fatalf("not renewed: %d, %v", issued, err)
	}
	// The node's mesh address moved: the certificate is for the old one.
	if _, err := r.ensureCert(context.Background(), "10.240.16.1"); err == nil {
		t.Fatal("a certificate for the wrong address was accepted")
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "tls", "key.pem")); err != nil {
		t.Fatal(err)
	}
}

type fakeDocker struct {
	containers []docker.Container
	created    map[string]docker.ContainerConfig // by name
	removed    []string
	pullErr    error // makes the image one that must be pulled, and cannot be
}

func (f *fakeDocker) ListContainers(context.Context, map[string]string) ([]docker.Container, error) {
	return f.containers, nil
}
func (f *fakeDocker) ImageExists(context.Context, string) (bool, error) {
	return f.pullErr == nil, nil
}
func (f *fakeDocker) PullImage(context.Context, string) error { return f.pullErr }
func (f *fakeDocker) CreateContainer(_ context.Context, name string, cfg docker.ContainerConfig) (string, error) {
	if f.created == nil {
		f.created = map[string]docker.ContainerConfig{}
	}
	f.created[name] = cfg
	return name, nil
}
func (f *fakeDocker) StartContainer(context.Context, string) error { return nil }
func (f *fakeDocker) RemoveContainer(_ context.Context, id string) error {
	f.removed = append(f.removed, id)
	return nil
}
func (f *fakeDocker) Exec(context.Context, string, []string, []string, io.Writer, io.Writer) (int, error) {
	return 0, nil
}

// Other nodes pull from the old registry while its successor's image is not
// here.
func TestRegistryStaysWhileItsUpdateCannotBeHad(t *testing.T) {
	ca := newCA(t)
	d := &fakeDocker{containers: []docker.Container{{ID: "old", State: "running"}}, pullErr: errors.New("too many requests")}
	r := &Registry{
		Docker: d, NodeID: "node-1", Dir: t.TempDir(), CertsDir: t.TempDir(), TLSFiles: ca.files(t), Log: slog.New(slog.DiscardHandler),
		Desired: func() *agentv1.DesiredState {
			return &agentv1.DesiredState{Mesh: &agentv1.Mesh{NodeAddress: "10.240.0.1"}, Builder: &agentv1.BuilderSettings{}}
		},
		Issue: func(_ context.Context, csr []byte) ([]byte, error) {
			c, err := ca.ca.SignRegistryCSR(csr, "node-1", net.ParseIP("10.240.0.1"), time.Now())
			if err != nil {
				return nil, err
			}
			return c.Raw, nil
		},
	}
	if err := r.Reconcile(context.Background()); err == nil || !strings.Contains(err.Error(), "too many requests") {
		t.Fatalf("err = %v", err)
	}
	if len(d.removed) != 0 {
		t.Fatalf("removed %v", d.removed)
	}
}

// A builder that had one container for both gets two: the one other nodes
// reach only reads. What fits already is left alone.
func TestRegistryHasAReadOnlySideForOtherNodes(t *testing.T) {
	ca := newCA(t)
	d := &fakeDocker{containers: []docker.Container{{ID: "both-in-one", State: "running", Labels: map[string]string{labelSpecHash: "x"}}}}
	r := &Registry{
		Docker: d, NodeID: "node-1", Dir: t.TempDir(), TLSFiles: ca.files(t), Log: slog.New(slog.DiscardHandler),
		Issue: func(_ context.Context, csr []byte) ([]byte, error) {
			c, err := ca.ca.SignRegistryCSR(csr, "node-1", net.ParseIP("10.240.0.1"), time.Now())
			if err != nil {
				return nil, err
			}
			return c.Raw, nil
		},
	}
	// Nothing answers in a test: the containers are made before that shows.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.serve(ctx, "10.240.0.1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if !slices.Equal(d.removed, []string{"both-in-one"}) || len(d.created) != 2 {
		t.Fatalf("removed %v, created %v", d.removed, d.created)
	}
	pull, push := d.created[ContainerName], d.created[PushContainerName]
	if !pull.HostConfig.Mounts[0].ReadOnly || push.HostConfig.Mounts[0].ReadOnly {
		t.Fatalf("pull %+v, push %+v", pull.HostConfig.Mounts[0], push.HostConfig.Mounts[0])
	}
	for file, want := range map[string]string{"config.yml": "addr: 10.240.0.1:5443", "push.yml": "addr: 10.240.0.1:5445"} {
		if raw, err := os.ReadFile(filepath.Join(r.Dir, file)); err != nil || !strings.Contains(string(raw), want) {
			t.Fatalf("%s lacks %q: %s %v", file, want, raw, err)
		}
	}

	d.containers = []docker.Container{{ID: "pull", State: "running", Labels: pull.Labels}, {ID: "push", State: "running", Labels: push.Labels}}
	d.created, d.removed = nil, nil
	if err := r.serve(ctx, "10.240.0.1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if len(d.removed) != 0 || len(d.created) != 0 {
		t.Fatalf("a second pass removed %v and created %v", d.removed, d.created)
	}
}

func TestNotABuilderRunsNoRegistry(t *testing.T) {
	ca := newCA(t)
	d := &fakeDocker{containers: []docker.Container{{ID: "old-registry-container"}}}
	dir := t.TempDir()
	ds := &agentv1.DesiredState{
		Mesh:      &agentv1.Mesh{NodeAddress: "10.240.0.1"},
		Workloads: []*agentv1.Workload{{Name: "shop-web", ImageSource: "builder-b"}},
	}
	r := &Registry{Docker: d, NodeID: "node-1", Desired: func() *agentv1.DesiredState { return ds },
		CertsDir: dir, Dir: t.TempDir(), TLSFiles: ca.files(t), Log: slog.New(slog.DiscardHandler)}
	if err := r.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(d.removed, []string{"old-registry-container"}) || r.Address() != "" {
		t.Fatalf("removed %v, address %q", d.removed, r.Address())
	}
	// It still trusts the builder it pulls from.
	if _, err := os.Stat(filepath.Join(dir, "builder-b", "client.cert")); err != nil {
		t.Fatal(err)
	}
}

func TestConfigRequiresClientCertificates(t *testing.T) {
	for _, s := range sides("10.240.0.1") {
		c := config(s)
		wants := []string{"addr: 10.240.0.1:", "clientcas:\n      - /certs/ca.pem", "delete:\n    enabled: true"}
		if s.readOnly {
			wants[2] = "readonly:\n      enabled: true"
		}
		for _, want := range wants {
			if !strings.Contains(c, want) {
				t.Errorf("%s config lacks %q:\n%s", s.name, want, c)
			}
		}
		if s.readOnly == strings.Contains(c, "delete:") {
			t.Errorf("%s config: read-only %v:\n%s", s.name, s.readOnly, c)
		}
	}
	r := &Registry{NodeID: "node-1", Dir: "/var/lib/dok-agent/registry"}
	cfg := r.containerConfig(sides("10.240.0.1")[1], "abc")
	if cfg.HostConfig.NetworkMode != "host" || cfg.Image != Image || len(cfg.HostConfig.Mounts) != 3 || cfg.Labels[LabelRegistry] != "node-1" {
		t.Fatalf("container %+v", cfg)
	}
}

// Builds of unchanged code share one image: deleting it for an old tag would
// take the tags in use along.
func TestDeleteExpiredKeepsImagesThatKeptTagsName(t *testing.T) {
	digests := map[string]string{} // by tag
	for n := 1; n <= 14; n++ {
		digests[fmt.Sprintf("b%d-0123456789ab", n)] = fmt.Sprintf("sha256:%d", n)
	}
	digests["b1-0123456789ab"] = "sha256:14" // the same as the newest
	digests["b3-0123456789ab"] = "sha256:2"  // the same as the one in use
	var deletes []string
	broken := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/shop-web/tags/list" {
			fmt.Fprintf(w, `{"tags":["%s"]}`, strings.Join(slices.Sorted(maps.Keys(digests)), `","`))
			return
		}
		ref := strings.TrimPrefix(r.URL.Path, "/v2/shop-web/manifests/")
		if r.Method == http.MethodDelete {
			deletes = append(deletes, ref)
			maps.DeleteFunc(digests, func(_, d string) bool { return d == ref })
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if ref == broken {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Docker-Content-Digest", digests[ref])
	}))
	defer srv.Close()
	keep := kept{images: map[string]bool{"shop-web:b2-0123456789ab": true}}

	// A build wants to push: nothing more is deleted.
	wanted := true
	if n, err := deleteExpired(context.Background(), srv.Client(), srv.URL+"/v2/", "shop-web", keep, func() bool { return wanted }); err != nil || n != 0 || len(deletes) != 0 {
		t.Fatalf("deleted %q while a build waits, %v", deletes, err)
	}
	wanted = false
	// What a kept tag names cannot be told: nothing is deleted.
	broken = "b14-0123456789ab"
	if _, err := deleteExpired(context.Background(), srv.Client(), srv.URL+"/v2/", "shop-web", keep, func() bool { return wanted }); err == nil || len(deletes) != 0 {
		t.Fatalf("deleted %q, %v", deletes, err)
	}
	broken = ""
	n, err := deleteExpired(context.Background(), srv.Client(), srv.URL+"/v2/", "shop-web", keep, func() bool { return wanted })
	if err != nil || n != 1 || !slices.Equal(deletes, []string{"sha256:4"}) {
		t.Fatalf("deleted %d, %q, %v", n, deletes, err)
	}
	if digests["b14-0123456789ab"] == "" || digests["b2-0123456789ab"] == "" {
		t.Fatalf("an image in use is gone: %v", digests)
	}
}

func TestCleanUpWaitsForPushes(t *testing.T) {
	r := &Registry{}
	done, err := r.Pushing(t.Context(), func() { t.Error("waits for nothing") })
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.alone(); ok {
		t.Fatal("the clean-up may run while an image is pushed")
	}
	done()
	cleaned, ok := r.alone()
	if !ok {
		t.Fatal("the clean-up may not run once it is pushed")
	}
	// A push waits for a clean-up, and gives up with its build.
	waits := 0
	short, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := r.Pushing(short, func() { waits++ }); !errors.Is(err, context.DeadlineExceeded) || waits != 1 {
		t.Fatalf("pushed during a clean-up: %v, said so %d times", err, waits)
	}
	got := make(chan error)
	go func() {
		done, err := r.Pushing(t.Context(), func() {})
		if err == nil {
			done()
		}
		got <- err
	}()
	for !r.pushWaits() {
		time.Sleep(time.Millisecond)
	}
	cleaned()
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	if r.pushWaits() {
		t.Error("still waits once it is pushed")
	}
}

// Deploys wait for a pass, so a pass does not wait for the clean-up.
func TestCleanUpHoldsNothingUp(t *testing.T) {
	now := t0
	asked, answer := make(chan struct{}), make(chan struct{})
	r := &Registry{NodeID: "node-1", Dir: t.TempDir(), Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return now },
		TLSFiles: func() ([]byte, []byte, []byte, error) {
			asked <- struct{}{}
			<-answer
			return nil, nil, nil, errors.New("no")
		}}
	r.cleanUp(t.Context(), "10.240.0.1:5445", &agentv1.BuilderSettings{})
	<-asked // it is under way, and cleanUp returned
	now = now.Add(2 * gcEvery)
	r.cleanUp(t.Context(), "10.240.0.1:5445", &agentv1.BuilderSettings{}) // no second one beside it
	close(answer)
	done, err := r.Pushing(t.Context(), func() {})
	if err != nil {
		t.Fatal(err)
	}
	done()
	select {
	case <-asked:
		t.Fatal("two clean-ups")
	default:
	}
}

func TestRepositoriesAreListedAPageAtATime(t *testing.T) {
	var all []string
	for i := range catalogPage + 5 {
		all = append(all, fmt.Sprintf("repo-%05d", i))
	}
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.RawQuery)
		if n, _ := strconv.Atoi(r.URL.Query().Get("n")); n > catalogPage {
			http.Error(w, "too many", http.StatusBadRequest)
			return
		}
		from := 0
		if last := r.URL.Query().Get("last"); last != "" {
			from = slices.Index(all, last) + 1
		}
		page := all[from:min(from+catalogPage, len(all))]
		fmt.Fprintf(w, `{"repositories":["%s"]}`, strings.Join(page, `","`))
	}))
	defer srv.Close()
	got, err := repositories(context.Background(), srv.Client(), srv.URL+"/v2/")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, all) {
		t.Fatalf("got %d repositories, want %d", len(got), len(all))
	}
	if len(asked) != 2 || !strings.Contains(asked[1], "last=repo-00999") {
		t.Fatalf("requests: %q", asked)
	}
}
