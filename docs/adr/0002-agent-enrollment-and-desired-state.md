# ADR-002: Agent enrollment and the desired-state stream

- **Status:** Accepted
- **Date:** 2026-12-09

## Context

[ADR-001](0001-no-orchestrator-in-core.md) has every node run `slip-agent`,
dial out to `slipd`, and reconcile to a signed desired state. This record fixes
how a node gets an identity, how it trusts the control plane, and the format of
what it receives. These are the hardest parts to change once nodes are in the
field.

Requirements:

- Adding a server is one command, with no certificates copied by hand.
- A node's private key never leaves the node.
- A node cannot be tricked into enrolling with, or taking orders from, an
  impostor control plane.
- A node keeps running its last known desired state when `slipd` is down, and
  refuses tampered or older copies of it.

## Decision

### Trust roots

`slipd` creates two keys on first start, in its data directory:

| Key | Type | Used for |
|-----|------|----------|
| Cluster CA | ECDSA P-256, 10-year self-signed certificate | Issues the slipd server certificate and every node's client certificate |
| State signing key | Ed25519 | Signs every desired-state document |

The server certificate is issued in memory from the CA, valid 90 days, and
reissued automatically before it expires. It carries only the `serverAuth`
extended key usage; node certificates carry only `clientAuth`. Each side checks
the usage, so a node certificate cannot pose as the control plane.

### Join tokens

An operator creates a join token (`slip token create`). It looks like:

```
sj1.<id>.<secret>.<ca-sha256>
```

- `id`: 8 random bytes, hex. Identifies the token.
- `secret`: 32 random bytes, base64url. `slipd` stores only its SHA-256.
- `ca-sha256`: hex SHA-256 of the cluster CA certificate. The agent pins the CA
  with it on first contact, the way `kubeadm join` uses a discovery hash.

Tokens expire (default 1 hour) and have a use count (default 1).

### Enrollment

1. `slip-agent join --server <host:port> --token <token>` generates an ECDSA
   P-256 key on the node and a certificate signing request (CSR).
2. It connects over TLS without a client certificate. It accepts the server
   only if the presented chain contains a CA whose hash matches the token, and
   the server certificate verifies against that CA for `serverAuth`.
3. It calls `Enroll(token, csr, node info)`. `slipd` checks the token (exists,
   not expired, uses left; secret compared in constant time), consumes one use,
   creates the node, and signs the CSR with the node ID as the subject. The
   certificate is valid for 1 year.
4. The agent stores its key, certificate, the CA certificate and the state
   signing public key in its data directory (files readable only by the agent's
   user).

`Enroll` is the only call that works without a client certificate. Every other
call needs a verified node certificate whose node still exists.

Agents renew their certificate over the authenticated connection
(`RenewCertificate`) once less than 120 days are left.

### Desired state

The API is gRPC over mutual TLS, defined in
`proto/slipway/agent/v1/agent.proto`.

`WatchDesiredState` is a server stream. The agent sends the generation it
already has; `slipd` sends the current document if it is newer, then every
change as it happens.

Each message carries `payload` (a serialized `DesiredState`) and an Ed25519
`signature` over `"slipway.desired-state.v1\x00" || payload`. The prefix keeps
the signature from being valid for any other kind of message. Signing the exact
bytes on the wire avoids depending on deterministic protobuf encoding.

`DesiredState` holds the node ID and a generation that only increases. The
agent accepts a document only if the signature verifies, the node ID is its
own, and the generation is not lower than the one it holds. It writes each
accepted document, still signed, to its local cache, and verifies the cache
again on start. The workload fields arrive in slice 2.

Connections use gRPC keepalives in both directions, so a dead link is noticed
within about a minute. The agent reconnects with capped exponential backoff and
jitter, and keeps reconciling from its cache in the meantime.

## Consequences

**Good**

- Joining a server is one command; no inbound ports on nodes.
- A stolen join token is useless once used or expired, and is useless against
  a different cluster.
- The cached state can be trusted after a reboot, and a replayed old document is
  refused.

**Costs**

- The CA private key and the state signing key are the cluster's crown jewels.
  They need backing up with `slipd`'s data and, later, an option to keep them
  in a KMS or HSM.
- If `slipd` is restored from a backup older than the generations its nodes
  hold, nodes refuse the older documents. `slipd restore` must raise every
  node's generation above any value it may have issued. A later change may add
  an epoch to the document for this.
- There is no certificate revocation list yet. Removing a node from `slipd`
  stops it at the next call, because every call checks that the node exists.
- Until user authentication lands, the admin HTTP API that creates tokens binds
  to `127.0.0.1` only.

## Alternatives considered

- **SSH from the control plane:** rejected in ADR-001.
- **Pre-shared API keys per node:** a key is a bearer secret that can be copied
  and replayed; client certificates tie the identity to a key that never
  leaves the node.
- **Trust on first use without a CA hash:** a network attacker present during
  the first connection could take over the node.
- **JSON over WebSockets:** workable, but gRPC gives typed, versioned messages,
  streaming, keepalives and generated clients for free.
- **Signing a canonical JSON form:** needs a canonicalization step on both
  sides; signing the exact bytes sent is simpler and harder to get wrong.
