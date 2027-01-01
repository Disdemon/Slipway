// Package signing checks that a release file was signed by this
// repository's release workflow: a keyless Sigstore signature, whose
// certificate names the workflow and the tag it ran on. See
// docs/adr/0055-signed-releases.md.
//
// Only slipd imports it. slip-agent takes its binary from slipd, so it needs
// none of this.
package signing

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tuf"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

const (
	// Issuer is who vouches for the workflow's identity: GitHub Actions.
	Issuer = "https://token.actions.githubusercontent.com"
	// Workflow is the file that signs releases. It has no workflow_call
	// trigger, so only runs of this repository carry its identity.
	Workflow = ".github/workflows/release.yml"
	// BundleSuffix names a file's signature: <file>.sigstore.json, a
	// Sigstore bundle holding the certificate, the signature and the
	// transparency log entry.
	BundleSuffix = ".sigstore.json"
)

const tagRef = "refs/tags/"

// TemplatesWorkflow is the file that signs the templates published between
// two releases. See docs/adr/0123-templates-between-releases.md.
const TemplatesWorkflow = ".github/workflows/templates.yml"

// Identity is the certificate identity of the release workflow of a
// repository (owner/name) run on a git ref.
func Identity(repo, ref string) string { return identity(repo, Workflow, ref) }

func identity(repo, workflow, ref string) string {
	return "https://github.com/" + repo + "/" + workflow + "@" + ref
}

// Verifier checks release signatures.
type Verifier struct {
	// Repo is the repository whose release workflow must have signed.
	Repo string
	// CacheDir keeps Sigstore's trusted root between runs; empty keeps
	// nothing.
	CacheDir string
	// Ref, when set, is the git ref the workflow must have run on, in place
	// of the version's tag. `slipd verify-release --ref` sets it to check a
	// rehearsal of the release workflow, which runs on a branch.
	Ref string
	// Workflow is the workflow that must have signed, when it is not the
	// release workflow. It goes with a Ref.
	Workflow string

	// trusted and options are replaced by tests, which have their own
	// certificate authority and transparency log.
	trusted func() (root.TrustedMaterial, error)
	options []verify.VerifierOption

	mu sync.Mutex
}

// Verify checks that bundleJSON is a signature over data, made by the release
// workflow on the tag version, and returns that tag. With an empty version,
// any release tag will do, and the caller learns which it was.
//
// A signature is bound to its tag: an older release's files, signed just as
// well, do not pass for a newer version.
func (v *Verifier) Verify(ctx context.Context, data, bundleJSON []byte, version string) (string, error) {
	b := &bundle.Bundle{}
	if err := b.UnmarshalJSON(bundleJSON); err != nil {
		return "", fmt.Errorf("read the signature: %w", err)
	}
	return v.verifyEntity(ctx, b, verify.WithArtifact(bytes.NewReader(data)), version)
}

func (v *Verifier) verifyEntity(ctx context.Context, entity verify.SignedEntity, artifact verify.ArtifactPolicyOption, version string) (string, error) {
	if v.Repo == "" {
		return "", errors.New("no repository to check the signature against")
	}
	var san, sanRegex string
	switch {
	case v.Workflow != "" && v.Ref == "":
		return "", errors.New("no git ref to check the signature against")
	case v.Workflow != "":
		san = identity(v.Repo, v.Workflow, v.Ref)
	case v.Ref != "":
		san = Identity(v.Repo, v.Ref)
	case version != "":
		san = Identity(v.Repo, tagRef+version)
	default:
		sanRegex = "^" + regexp.QuoteMeta(Identity(v.Repo, tagRef+"v")) + `[0-9A-Za-z.+-]*$`
	}
	id, err := verify.NewShortCertificateIdentity(Issuer, "", san, sanRegex)
	if err != nil {
		return "", err
	}
	material, err := v.material(ctx)
	if err != nil {
		return "", fmt.Errorf("get Sigstore's trusted root (from tuf-repo-cdn.sigstore.dev): %w", err)
	}
	options := v.options
	if options == nil {
		options = []verify.VerifierOption{
			verify.WithSignedCertificateTimestamps(1),
			verify.WithTransparencyLog(1),
			verify.WithObserverTimestamps(1),
		}
	}
	verifier, err := verify.NewVerifier(material, options...)
	if err != nil {
		return "", err
	}
	result, err := verifier.Verify(entity, verify.NewPolicy(artifact, verify.WithCertificateIdentity(id)))
	if err != nil {
		want := san
		if want == "" {
			want = Identity(v.Repo, tagRef+"v*")
		}
		return "", fmt.Errorf("the signature is not valid for %s: %w", want, err)
	}
	if result.Signature == nil || result.Signature.Certificate == nil {
		return "", errors.New("the signature has no certificate")
	}
	_, ref, ok := strings.Cut(result.Signature.Certificate.SubjectAlternativeName, "@")
	if !ok {
		return "", errors.New("the signature's certificate names no git ref")
	}
	return strings.TrimPrefix(ref, tagRef), nil
}

// material is Sigstore's trusted root: the certificate authority and
// transparency log keys, kept current with TUF from the root compiled in.
func (v *Verifier) material(ctx context.Context) (root.TrustedMaterial, error) {
	if v.trusted != nil {
		return v.trusted()
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	opts := tuf.DefaultOptions().WithContext(ctx)
	if v.CacheDir == "" {
		opts = opts.WithDisableLocalCache()
	} else {
		opts = opts.WithCachePath(v.CacheDir)
	}
	return root.FetchTrustedRootWithOptions(opts)
}
