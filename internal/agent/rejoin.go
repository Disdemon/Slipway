package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/fileutil"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/pki"
)

// formerFile has the IDs of the nodes this server was before.
const formerFile = "former-nodes.json"

// Rejoin is Join for a server that may have joined before. It keeps an
// identity that the control plane accepts, or that it cannot ask about, and
// reports joined as false. One that the control plane refuses, because the
// server was removed, is replaced. others are further nodes this server was,
// going by what runs on it. See
// docs/adr/0131-data-outlives-what-it-was-made-for.md.
func Rejoin(ctx context.Context, server, token, dataDir string, info *agentv1.NodeInfo, others []string) (id *Identity, joined bool, err error) {
	var rec nodeRecord
	raw, err := os.ReadFile(filepath.Join(dataDir, nodeFile))
	switch {
	case err == nil:
		_ = json.Unmarshal(raw, &rec) // a damaged one is replaced
		if old, err := LoadIdentity(dataDir); err == nil {
			if tok, err := jointoken.Parse(token); err == nil && tok.CAFingerprint != pki.Fingerprint(old.CA) {
				return nil, false, fmt.Errorf("this server belongs to another DokForge, at %s. To give it to this one, take that off first with install.sh --remove, and delete %s",
					old.Server, filepath.Join(dataDir, nodeFile))
			}
			if !refused(ctx, old) {
				return old, false, nil
			}
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, false, err
	}

	if id, err = enroll(ctx, server, token, info); err != nil {
		return nil, false, err
	}
	former := append(Former(dataDir), others...)
	if rec.NodeID != "" {
		former = append(former, rec.NodeID)
	}
	slices.Sort(former)
	former = slices.DeleteFunc(slices.Compact(former), func(n string) bool { return n == id.NodeID })
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, false, err
	}
	if len(former) > 0 {
		raw, err := json.Marshal(former)
		if err != nil {
			return nil, false, err
		}
		if err := fileutil.WriteAtomic(filepath.Join(dataDir, formerFile), raw, 0o600); err != nil {
			return nil, false, err
		}
	}
	// node.json first: without it nothing takes the rest for an identity.
	for _, f := range []string{nodeFile, stateCacheFile} {
		if err := os.Remove(filepath.Join(dataDir, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, false, err
		}
	}
	return id, true, id.save(dataDir)
}

// refused asks the control plane whether it still knows a node. Not getting
// an answer is not a refusal.
func refused(ctx context.Context, id *Identity) bool {
	// One that expired a while ago is still renewed, by the agent when it
	// starts: as a new node the server would lose its services.
	if time.Now().After(id.Cert.Leaf.NotAfter.Add(pki.NodeCertGrace)) {
		return true
	}
	conn, err := dial(id.Server, (&Agent{id: id}).tlsConfig())
	if err != nil {
		return false
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Who asks is looked at first. The request itself asks for nothing.
	_, err = agentv1.NewAgentServiceClient(conn).RenewCertificate(ctx, &agentv1.RenewCertificateRequest{})
	code := status.Code(err)
	return code == codes.Unauthenticated || code == codes.PermissionDenied
}

// Former returns the nodes this server was before, whose containers may still
// be there.
func Former(dataDir string) []string {
	raw, err := os.ReadFile(filepath.Join(dataDir, formerFile))
	if err != nil {
		return nil
	}
	var ids []string
	_ = json.Unmarshal(raw, &ids)
	return ids
}

// ForgetFormer is called once nothing is left of them.
func ForgetFormer(dataDir string) error {
	err := os.Remove(filepath.Join(dataDir, formerFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
