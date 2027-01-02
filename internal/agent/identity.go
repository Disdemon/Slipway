// Package agent is dok-agent's side of the agent protocol: joining a
// cluster, keeping the node's identity, and receiving its signed desired
// state. See docs/adr/0002-agent-enrollment-and-desired-state.md.
package agent

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/desiredstate"
	"github.com/Disdemon/DokForge/internal/fileutil"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/pki"
)

// Files in the agent's data directory.
const (
	nodeFile       = "node.json" // node ID and control plane address
	nodeCertFile   = "node.pem"  // node certificate and key, in one file so they change together
	caFile         = "ca.crt"    // cluster CA certificate
	statePubFile   = "state-signing.pub"
	stateCacheFile = "desired-state.pb" // last accepted signed desired state
)

// ErrNotEnrolled is returned when the data directory holds no identity.
var ErrNotEnrolled = errors.New("this node has not joined a cluster; run dok-agent join first")

// Identity is everything a node needs to talk to its control plane.
type Identity struct {
	NodeID string
	// Server is the control plane's agent endpoint, host:port.
	Server   string
	CA       *x509.Certificate
	StateKey ed25519.PublicKey
	Cert     tls.Certificate
}

type nodeRecord struct {
	NodeID string `json:"node_id"`
	Server string `json:"server"`
}

// Join enrolls this machine with the control plane at server using a join
// token, and saves the resulting identity in dataDir.
func Join(ctx context.Context, server, token, dataDir string, info *agentv1.NodeInfo) (*Identity, error) {
	if _, err := os.Stat(filepath.Join(dataDir, nodeFile)); err == nil {
		return nil, fmt.Errorf("this node has already joined a cluster; remove %s to join again", dataDir)
	}
	id, err := enroll(ctx, server, token, info)
	if err != nil {
		return nil, err
	}
	if err := id.save(dataDir); err != nil {
		return nil, err
	}
	return id, nil
}

// enroll gets this machine an identity, which it does not save.
func enroll(ctx context.Context, server, token string, info *agentv1.NodeInfo) (*Identity, error) {
	tok, err := jointoken.Parse(token)
	if err != nil {
		return nil, err
	}
	key, csr, err := pki.NewNodeKey()
	if err != nil {
		return nil, err
	}

	// The first connection trusts only a server that presents the CA named
	// in the token.
	tlsConf := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // replaced by VerifyConnection below
		VerifyConnection: func(cs tls.ConnectionState) error {
			ca, err := pki.FindCA(cs.PeerCertificates, tok.CAFingerprint)
			if err != nil {
				return err
			}
			return pki.VerifyServer(ca, cs.PeerCertificates, time.Now())
		},
	}
	conn, err := dial(server, tlsConf)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	resp, err := agentv1.NewAgentServiceClient(conn).Enroll(ctx, &agentv1.EnrollRequest{
		Token:  token,
		CsrDer: csr,
		Info:   info,
	})
	if err != nil {
		return nil, fmt.Errorf("enroll: %w", err)
	}

	ca, err := x509.ParseCertificate(resp.GetCaCertificateDer())
	if err != nil {
		return nil, fmt.Errorf("CA certificate from server: %w", err)
	}
	if pki.Fingerprint(ca) != tok.CAFingerprint {
		return nil, errors.New("the server returned a CA other than the one in the join token")
	}
	stateKey := ed25519.PublicKey(resp.GetStateSigningPublicKey())
	if len(stateKey) != ed25519.PublicKeySize {
		return nil, errors.New("the server returned an invalid state signing key")
	}
	cert, err := nodeCert(resp.GetCertificateDer(), key, ca, resp.GetNodeId())
	if err != nil {
		return nil, err
	}

	return &Identity{NodeID: resp.GetNodeId(), Server: server, CA: ca, StateKey: stateKey, Cert: cert}, nil
}

// nodeCert checks a certificate the control plane issued for this node and
// pairs it with the node's key.
func nodeCert(der []byte, key crypto.Signer, ca *x509.Certificate, nodeID string) (tls.Certificate, error) {
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("node certificate: %w", err)
	}
	// It was made just now, so a clock that is behind is no reason to refuse it.
	now := time.Now()
	if now.Before(leaf.NotBefore) {
		now = leaf.NotBefore
	}
	got, err := pki.VerifyNode(ca, leaf, now)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("node certificate: %w", err)
	}
	if got != nodeID {
		return tls.Certificate{}, fmt.Errorf("node certificate names %q, want %q", got, nodeID)
	}
	pub, ok := leaf.PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(key.Public()) {
		return tls.Certificate{}, errors.New("node certificate does not match this node's key")
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, nil
}

// LoadIdentity reads the identity saved by Join.
func LoadIdentity(dataDir string) (*Identity, error) {
	raw, err := os.ReadFile(filepath.Join(dataDir, nodeFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotEnrolled
	}
	if err != nil {
		return nil, err
	}
	var rec nodeRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("%s: %w", nodeFile, err)
	}

	caPEM, err := os.ReadFile(filepath.Join(dataDir, caFile))
	if err != nil {
		return nil, err
	}
	ca, err := pki.ParseCertPEM(caPEM)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", caFile, err)
	}
	pubPEM, err := os.ReadFile(filepath.Join(dataDir, statePubFile))
	if err != nil {
		return nil, err
	}
	stateKey, err := desiredstate.ParsePublicKeyPEM(pubPEM)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", statePubFile, err)
	}
	certPEM, err := os.ReadFile(filepath.Join(dataDir, nodeCertFile))
	if err != nil {
		return nil, err
	}
	leaf, err := pki.ParseCertPEM(certPEM)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", nodeCertFile, err)
	}
	key, err := pki.ParsePrivateKeyPEM(certPEM)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", nodeCertFile, err)
	}
	if pub, ok := leaf.PublicKey.(interface{ Equal(crypto.PublicKey) bool }); !ok || !pub.Equal(key.Public()) {
		return nil, fmt.Errorf("%s: certificate does not match key", nodeCertFile)
	}

	return &Identity{
		NodeID:   rec.NodeID,
		Server:   rec.Server,
		CA:       ca,
		StateKey: stateKey,
		Cert:     tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf},
	}, nil
}

// save writes the identity. node.json goes last, so a crash part-way leaves
// a directory that LoadIdentity reports as not enrolled.
func (id *Identity) save(dataDir string) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	if err := fileutil.WriteAtomic(filepath.Join(dataDir, caFile), pki.EncodeCertPEM(id.CA), 0o644); err != nil {
		return err
	}
	pubPEM, err := desiredstate.EncodePublicKeyPEM(id.StateKey)
	if err != nil {
		return err
	}
	if err := fileutil.WriteAtomic(filepath.Join(dataDir, statePubFile), pubPEM, 0o644); err != nil {
		return err
	}
	if err := saveCert(dataDir, id.Cert); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(nodeRecord{NodeID: id.NodeID, Server: id.Server}, "", "  ")
	if err != nil {
		return err
	}
	return fileutil.WriteAtomic(filepath.Join(dataDir, nodeFile), raw, 0o600)
}

func saveCert(dataDir string, cert tls.Certificate) error {
	keyPEM, err := pki.EncodePrivateKeyPEM(cert.PrivateKey.(crypto.Signer))
	if err != nil {
		return err
	}
	data := append(pki.EncodeCertPEM(cert.Leaf), keyPEM...)
	return fileutil.WriteAtomic(filepath.Join(dataDir, nodeCertFile), data, 0o600)
}

// Keepalive pings must not be more frequent than dokd's enforcement policy
// allows (every 15 seconds), or dokd closes the connection.
const (
	keepaliveTime    = 30 * time.Second
	keepaliveTimeout = 10 * time.Second
)

func dial(server string, tlsConf *tls.Config) (*grpc.ClientConn, error) {
	return grpc.NewClient(server,
		grpc.WithTransportCredentials(credentials.NewTLS(tlsConf)),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                keepaliveTime,
			Timeout:             keepaliveTimeout,
			PermitWithoutStream: true,
		}),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxStateBytes)),
		grpc.WithUnaryInterceptor(textOnly),
	)
}

// Repoint changes the control plane address saved in dataDir, for when the
// control plane moved to another server (restored from a backup). The node
// keeps its identity: the new control plane has the same CA.
func Repoint(dataDir, server string) (old string, err error) {
	host, port, err := net.SplitHostPort(server)
	if err != nil || host == "" || port == "" {
		return "", fmt.Errorf("--server must be host:port, such as dok.example.com:7443; not %q", server)
	}
	path := filepath.Join(dataDir, nodeFile)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrNotEnrolled
	}
	if err != nil {
		return "", err
	}
	var rec nodeRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return "", fmt.Errorf("%s: %w", nodeFile, err)
	}
	old, rec.Server = rec.Server, server
	raw, err = json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return "", err
	}
	return old, fileutil.WriteAtomic(path, raw, 0o600)
}
