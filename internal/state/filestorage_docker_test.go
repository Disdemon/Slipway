package state

import (
	"bytes"
	"context"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/s3"
	"github.com/Disdemon/DokForge/internal/workload"
)

// TestFileStorageInDocker runs file storage the way an agent does, with no
// more than 256 MiB of memory, and keeps a file in it: with the bucket in the
// path and in the host name, through a signed link, and after a restart. It
// needs Docker, so it runs only with DOKFORGE_DOCKER_TESTS=1, as in CI.
func TestFileStorageInDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run file storage in Docker")
	}
	dc, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	d, err := Database{Engine: EngineGarage}.Normalized()
	if err != nil {
		t.Fatal(err)
	}
	spec, err := databaseSpec(d, workload.Spec{Name: "files"}, "files-data")
	if err != nil {
		t.Fatal(err)
	}
	secrets := databaseSecrets(d)
	svc := Service{Project: "shop", Environment: DefaultEnvironment, Name: "files", Spec: spec, Database: &d, Secrets: secrets}
	const host = "files.shop.internal"
	svc.Resolved = map[string]string{}
	for k, v := range spec.Env {
		v = strings.ReplaceAll(v, "${{files.DOKFORGE_PRIVATE_HOST}}", host)
		if !strings.Contains(v, "${{") {
			svc.Resolved[k] = v
		}
	}
	for k, v := range secrets {
		svc.Resolved[k] = v
	}
	w := svc.Workload()

	const name = "dokforge-files-test"
	if err := dc.PullImage(ctx, w.Image); err != nil {
		t.Fatal(err)
	}
	const limit = 256 << 20
	cfg := docker.ContainerConfig{Image: w.Image, Cmd: w.Command, HostConfig: docker.HostConfig{Memory: limit, MemorySwap: limit,
		Mounts: []docker.Mount{{Type: "volume", Source: name, Target: w.Volumes[0].Path}}}}
	for k, v := range w.ContainerEnv() {
		cfg.Env = append(cfg.Env, k+"="+v)
	}
	for _, f := range w.Files {
		cfg.Files = append(cfg.Files, docker.File{Path: f.Path, Content: w.Env[f.Variable]})
	}
	id, err := dc.CreateContainer(ctx, name, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = dc.RemoveContainer(context.Background(), id)
		_ = dc.RemoveVolume(context.Background(), name)
	})
	logs := func() string {
		out, _ := dc.Logs(ctx, id, docker.LogOptions{Tail: 60})
		return string(out)
	}

	// Names below files.shop.internal lead to the container, as they do for
	// its neighbours.
	var ip string
	web := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		h, port, _ := net.SplitHostPort(addr)
		if h != host && !strings.HasSuffix(h, "."+host) {
			t.Errorf("a request went to %s", addr)
		}
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip, port))
	}}}
	client := func(pathStyle bool) *s3.Client {
		return &s3.Client{Endpoint: svc.Resolved["AWS_ENDPOINT_URL_S3"], Region: svc.Resolved["AWS_REGION"], Bucket: svc.Resolved["GARAGE_DEFAULT_BUCKET"],
			AccessKey: secrets["GARAGE_DEFAULT_ACCESS_KEY"], SecretKey: secrets["GARAGE_DEFAULT_SECRET_KEY"], PathStyle: pathStyle, HTTP: web}
	}
	start := func() {
		t.Helper()
		if err := dc.StartContainer(ctx, id); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(time.Minute)
		for {
			c, err := dc.InspectContainer(ctx, id)
			if err == nil {
				ip = c.IP("")
				if _, _, err = client(true).Stat(ctx, "ready"); err == nil {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("never ready: %v\n%s", err, logs())
			}
			time.Sleep(300 * time.Millisecond)
		}
	}
	start()

	big := make([]byte, 100<<20)
	src := rand.NewChaCha8([32]byte{1})
	_, _ = src.Read(big)
	for style, c := range map[string]*s3.Client{"path": client(true), "host": client(false)} {
		if err := c.Put(ctx, style+"/big.bin", big); err != nil {
			t.Fatalf("put with the bucket in the %s: %v\n%s", style, err, logs())
		}
	}
	check := func(when string) {
		t.Helper()
		for style, c := range map[string]*s3.Client{"path": client(true), "host": client(false)} {
			var got bytes.Buffer
			if _, err := c.Get(ctx, style+"/big.bin", &got); err != nil || !bytes.Equal(got.Bytes(), big) {
				t.Fatalf("%s, with the bucket in the %s: %d bytes, %v\n%s", when, style, got.Len(), err, logs())
			}
			link, err := c.Presign(http.MethodGet, style+"/big.bin", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := web.Get(link)
			if err != nil {
				t.Fatal(err)
			}
			n, _ := io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || n != int64(len(big)) {
				t.Fatalf("%s, a signed link with the bucket in the %s: %s, %d bytes", when, style, resp.Status, n)
			}
		}
	}
	check("at once")

	other := client(true)
	other.SecretKey = "not-the-secret-key-of-this-storage"
	if _, _, err := other.Stat(ctx, "path/big.bin"); err == nil {
		t.Fatal("it answered a client with the wrong key")
	}

	// Its own commands work, as the guide says.
	var out, errOut bytes.Buffer
	if code, err := dc.Exec(ctx, id, []string{"/garage", "bucket", "list"}, nil, &out, &errOut); err != nil || code != 0 || !strings.Contains(out.String(), "files") {
		t.Fatalf("garage bucket list: %d, %v\n%s%s", code, err, out.String(), errOut.String())
	}

	if err := dc.StopContainer(ctx, id, 20*time.Second); err != nil {
		t.Fatal(err)
	}
	start()
	check("after a restart")
	if s, err := dc.Stats(ctx, id); err == nil {
		t.Logf("memory in use after 1 GB of traffic: %+v", s)
	}
}
