package agent_test

import (
	"context"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/agent"
	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/pki"
)

const day = 24 * time.Hour

// agingCluster is a cluster three years old, whose CA the test has, and a
// server that joined it.
func agingCluster(t *testing.T) (c *cluster, ca *pki.CA, id *agent.Identity, dataDir string) {
	t.Helper()
	c = startClusterWith(t, func(cfg *controlplane.Config) {
		var err error
		if ca, err = pki.LoadOrCreateCA(cfg.DataDir, time.Now().Add(-3*365*day)); err != nil {
			t.Fatal(err)
		}
	})
	dataDir = t.TempDir()
	id, err := agent.Join(ctx(t), c.addr, c.token(t, 1), dataDir, info)
	if err != nil {
		t.Fatal(err)
	}
	return c, ca, id, dataDir
}

// certExpiring is a certificate ca signed for a node, which expires after
// left. It expired if that is negative.
func certExpiring(t *testing.T, ca *pki.CA, nodeID string, left time.Duration) tls.Certificate {
	t.Helper()
	key, csr, err := pki.NewNodeKey()
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.SignNodeCSR(csr, nodeID, time.Now().Add(left-pki.NodeCertValidity))
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}
}

// install makes a certificate the one in a server's data directory.
func install(t *testing.T, dataDir string, cert tls.Certificate) {
	t.Helper()
	key, err := pki.EncodePrivateKeyPEM(cert.PrivateKey.(crypto.Signer))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "node.pem"), append(pki.EncodeCertPEM(cert.Leaf), key...), 0o600); err != nil {
		t.Fatal(err)
	}
}

func installedExpiry(t *testing.T, dataDir string) time.Time {
	t.Helper()
	id, err := agent.LoadIdentity(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	return id.Cert.Leaf.NotAfter
}

// connect is a client with a certificate of the test's choice.
func (c *cluster) connect(t *testing.T, ca *x509.Certificate, cert tls.Certificate) agentv1.AgentServiceClient {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	conn, err := grpc.NewClient(c.addr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		RootCAs: roots, GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &cert, nil },
	})))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return agentv1.NewAgentServiceClient(conn)
}

func TestServerThatWasOffPastItsCertificateComesBack(t *testing.T) {
	_, ca, id, dataDir := agingCluster(t)
	old := certExpiring(t, ca, id.NodeID, -35*day)
	install(t, dataDir, old)

	runCtx, stop := context.WithCancel(ctx(t))
	a, done := runAgent(t, runCtx, dataDir)
	waitForGeneration(t, a, 1)
	stop()
	<-done
	if left := time.Until(installedExpiry(t, dataDir)); left < 300*day {
		t.Fatalf("the certificate in use expires in %s", left)
	}

	// A copy of the files from before is worth nothing now.
	install(t, dataDir, old)
	_, done = runAgent(t, ctx(t), dataDir)
	select {
	case err := <-done:
		if !errors.Is(err, agent.ErrRejected) {
			t.Fatalf("with the old certificate: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the old certificate was not refused")
	}
}

// The installer, run again on a server that was off for long, leaves it the
// node it is for as long as it can still renew its certificate.
func TestRejoinWithAnExpiredCertificate(t *testing.T) {
	c, ca, id, dataDir := agingCluster(t)
	token := c.token(t, 1)
	install(t, dataDir, certExpiring(t, ca, id.NodeID, -35*day))
	same, joined, err := agent.Rejoin(ctx(t), c.addr, token, dataDir, info, nil)
	if err != nil || joined || same.NodeID != id.NodeID {
		t.Fatalf("35 days after: %v, %v", joined, err)
	}
	install(t, dataDir, certExpiring(t, ca, id.NodeID, -91*day))
	other, joined, err := agent.Rejoin(ctx(t), c.addr, token, dataDir, info, nil)
	if err != nil || !joined || other.NodeID == id.NodeID {
		t.Fatalf("91 days after: %v, %v", joined, err)
	}
}

func TestExpiredCertificateOnlyRenews(t *testing.T) {
	c, ca, id, _ := agingCluster(t)
	expired := certExpiring(t, ca, id.NodeID, -time.Hour)
	client := c.connect(t, ca.Cert, expired)
	if _, err := client.ReportStatus(ctx(t), &agentv1.ReportStatusRequest{}); status.Code(err) != codes.Unauthenticated {
		t.Errorf("a report: %v", err)
	}
	stream, err := client.WatchDesiredState(ctx(t), &agentv1.WatchDesiredStateRequest{})
	if err == nil {
		_, err = stream.Recv()
	}
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("the desired state: %v", err)
	}
	_, csr, err := pki.NewNodeKey()
	if err != nil {
		t.Fatal(err)
	}
	renew := func(ca *x509.Certificate, cert tls.Certificate) error {
		_, err := c.connect(t, ca, cert).RenewCertificate(ctx(t), &agentv1.RenewCertificateRequest{CsrDer: csr})
		return err
	}
	if err := renew(ca.Cert, expired); err != nil {
		t.Errorf("renewal: %v", err)
	}

	// Not for ever, not one that another CA signed, not one whose key the
	// caller lacks, and not once the server was removed.
	if err := renew(ca.Cert, certExpiring(t, ca, id.NodeID, -91*day)); err == nil {
		t.Error("renewed 91 days after it expired")
	}
	other, err := pki.NewCA(time.Now().Add(-3 * 365 * day))
	if err != nil {
		t.Fatal(err)
	}
	if err := renew(ca.Cert, certExpiring(t, other, id.NodeID, -time.Hour)); err == nil {
		t.Error("renewed one of another cluster")
	}
	stolen := expired
	stolen.PrivateKey = certExpiring(t, ca, id.NodeID, day).PrivateKey
	if err := renew(ca.Cert, stolen); err == nil {
		t.Error("renewed without the certificate's key")
	}
	if err := c.cp.RemoveNode(context.Background(), id.NodeID, nil); err != nil {
		t.Fatal(err)
	}
	if err := renew(ca.Cert, expired); status.Code(err) != codes.PermissionDenied {
		t.Errorf("a removed server: %v", err)
	}
}

// dokd ends a connection in time for the server to come back with its new
// certificate, before the one it was made with expires.
func TestConnectionOutlivesItsCertificate(t *testing.T) {
	c, ca, id, dataDir := agingCluster(t)
	install(t, dataDir, certExpiring(t, ca, id.NodeID, 6*time.Second))
	a, done := runAgent(t, ctx(t), dataDir)
	waitForGeneration(t, a, 1)
	deadline := time.Now().Add(12 * time.Second)
	for {
		used, err := c.store.NodeCertificateExpiry(context.Background(), id.NodeID)
		if err != nil {
			t.Fatal(err)
		}
		if time.Until(used) > 300*day {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("still connected with the certificate that expires at %s", used)
		}
		time.Sleep(50 * time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("the agent gave up: %v", err)
	default:
	}
}
