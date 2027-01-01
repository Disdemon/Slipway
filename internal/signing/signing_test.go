package signing

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

func artifact(data []byte) verify.ArtifactPolicyOption {
	return verify.WithArtifact(bytes.NewReader(data))
}

// virtual is a Sigstore of the test's own: a certificate authority and a
// transparency log in memory, so nothing goes to the real one.
func virtual(t *testing.T, repo string) (*Verifier, *ca.VirtualSigstore) {
	t.Helper()
	vs, err := ca.NewVirtualSigstore()
	if err != nil {
		t.Fatal(err)
	}
	return &Verifier{
		Repo:    repo,
		trusted: func() (root.TrustedMaterial, error) { return vs, nil },
		// The test authority writes no certificate transparency log entries.
		options: []verify.VerifierOption{verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1)},
	}, vs
}

func TestVerify(t *testing.T) {
	const repo = "Disdemon/DokForge"
	v, vs := virtual(t, repo)
	sums := []byte("abc  dokd-linux-amd64\n")
	release := Identity(repo, "refs/tags/v1.2.3")
	for _, tc := range []struct {
		name     string
		identity string
		issuer   string
		data     []byte
		version  string
		ref      string
		tag      string // "" when it must be refused
	}{
		{name: "the release's own tag", identity: release, issuer: Issuer, data: sums, version: "v1.2.3", tag: "v1.2.3"},
		{name: "any release tag", identity: release, issuer: Issuer, data: sums, tag: "v1.2.3"},
		{name: "a changed file", identity: release, issuer: Issuer, data: []byte("abd  dokd-linux-amd64\n"), version: "v1.2.3"},
		{name: "an older release passed off as newer", identity: release, issuer: Issuer, data: sums, version: "v1.3.0"},
		{name: "a tag that only starts the same", identity: release, issuer: Issuer, data: sums, version: "v1.2"},
		{name: "another repository", identity: Identity("someone/DokForge", "refs/tags/v1.2.3"), issuer: Issuer, data: sums, version: "v1.2.3"},
		{name: "another workflow", identity: "https://github.com/" + repo + "/.github/workflows/ci.yml@refs/tags/v1.2.3", issuer: Issuer, data: sums},
		{name: "a branch", identity: Identity(repo, "refs/heads/main"), issuer: Issuer, data: sums},
		{name: "a branch named like a tag", identity: Identity(repo, "refs/heads/refs/tags/v1.2.3"), issuer: Issuer, data: sums},
		{name: "a tag that is not a release", identity: Identity(repo, "refs/tags/latest"), issuer: Issuer, data: sums},
		{name: "another issuer", identity: release, issuer: "https://accounts.example.com", data: sums, version: "v1.2.3"},
		{name: "a rehearsal", identity: Identity(repo, "refs/heads/main"), issuer: Issuer, data: sums, ref: "refs/heads/main", tag: "refs/heads/main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// What is signed is always sums; the case may hand over other data.
			entity, err := vs.Sign(tc.identity, tc.issuer, sums)
			if err != nil {
				t.Fatal(err)
			}
			v.Ref = tc.ref
			tag, err := v.verifyEntity(context.Background(), entity, artifact(tc.data), tc.version)
			switch {
			case tc.tag == "" && err == nil:
				t.Fatalf("accepted, as tag %q", tag)
			case tc.tag != "" && err != nil:
				t.Fatal(err)
			case tag != tc.tag:
				t.Fatalf("tag = %q, want %q", tag, tc.tag)
			}
		})
	}
}

// The templates published between releases are signed by their own workflow, on
// the main branch only: a pull request runs it too.
func TestVerifyTemplatesWorkflow(t *testing.T) {
	const repo = "Disdemon/DokForge"
	v, vs := virtual(t, repo)
	v.Workflow, v.Ref = TemplatesWorkflow, "refs/heads/main"
	data := []byte("index")
	for id, ok := range map[string]bool{
		identity(repo, TemplatesWorkflow, "refs/heads/main"):               true,
		identity(repo, TemplatesWorkflow, "refs/heads/other"):              false,
		identity(repo, TemplatesWorkflow, "refs/pull/7/merge"):             false,
		identity(repo, Workflow, "refs/heads/main"):                        false,
		identity("someone/DokForge", TemplatesWorkflow, "refs/heads/main"): false,
	} {
		entity, err := vs.Sign(id, Issuer, data)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := v.verifyEntity(context.Background(), entity, artifact(data), ""); (err == nil) != ok {
			t.Errorf("%s: %v", id, err)
		}
		if _, err := v.verifyEntity(context.Background(), entity, artifact([]byte("other")), ""); err == nil {
			t.Errorf("%s: changed data is taken", id)
		}
	}
	v.Ref = ""
	entity, _ := vs.Sign(identity(repo, TemplatesWorkflow, "refs/heads/main"), Issuer, data)
	if _, err := v.verifyEntity(context.Background(), entity, artifact(data), ""); err == nil {
		t.Error("a workflow without a ref is taken")
	}
}

// A signature made with another certificate authority is not Sigstore's.
func TestVerifyUntrustedAuthority(t *testing.T) {
	const repo = "Disdemon/DokForge"
	v, _ := virtual(t, repo)
	_, other := virtual(t, repo)
	data := []byte("sums")
	entity, err := other.Sign(Identity(repo, "refs/tags/v1.2.3"), Issuer, data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.verifyEntity(context.Background(), entity, artifact(data), "v1.2.3"); err == nil {
		t.Fatal("accepted a signature from an authority it does not trust")
	}
}

func TestVerifyNotABundle(t *testing.T) {
	v, _ := virtual(t, "Disdemon/DokForge")
	for _, b := range []string{"", "not json", "{}", `{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`} {
		_, err := v.Verify(context.Background(), []byte("sums"), []byte(b), "v1.2.3")
		if err == nil || !strings.Contains(err.Error(), "signature") {
			t.Errorf("Verify(%q) = %v", b, err)
		}
	}
}

// A real bundle from the public Sigstore, signed by a GitHub Actions workflow
// (sigstore-js's own release), checked against the public trusted root as it
// was: see testdata/README.md. It shows the options dokd uses accept what
// GitHub and Sigstore really issue, and that the identity is matched against
// a real certificate.
func TestVerifyRealBundle(t *testing.T) {
	trustedJSON, err := os.ReadFile("testdata/public-good.json")
	if err != nil {
		t.Fatal(err)
	}
	material, err := root.NewTrustedRootFromJSON(trustedJSON)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("testdata/sigstore-js-2.0.0-provenance.sigstore.json")
	if err != nil {
		t.Fatal(err)
	}
	b := &bundle.Bundle{}
	if err := b.UnmarshalJSON(data); err != nil {
		t.Fatal(err)
	}
	// It attests to the npm package, which the bundle names by its SHA-512.
	var doc struct {
		Envelope struct {
			Payload []byte `json:"payload"`
		} `json:"dsseEnvelope"`
	}
	var statement struct {
		Subject []struct {
			Digest map[string]string `json:"digest"`
		} `json:"subject"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(doc.Envelope.Payload, &statement); err != nil {
		t.Fatal(err)
	}
	digest, err := hex.DecodeString(statement.Subject[0].Digest["sha512"])
	if err != nil {
		t.Fatal(err)
	}
	subject := verify.WithArtifactDigest("sha512", digest)

	v := &Verifier{
		Repo:    "sigstore/sigstore-js",
		Ref:     "refs/heads/main",
		trusted: func() (root.TrustedMaterial, error) { return material, nil },
	}
	ref, err := v.verifyEntity(context.Background(), b, subject, "")
	if err != nil {
		t.Fatal(err)
	}
	if ref != "refs/heads/main" {
		t.Errorf("ref = %q", ref)
	}
	// The same genuine signature is not a release of this repository.
	v.Repo = "Disdemon/DokForge"
	if _, err := v.verifyEntity(context.Background(), b, subject, ""); err == nil {
		t.Error("accepted another project's signature")
	}
}
