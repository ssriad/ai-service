# ADR-0044 — Key-based plugin signature verification; keyless deferred

> **Status:** Accepted
> **Date:** 2026-08-21
> **Deciders:** Product owner (real-SignatureVerifier increment, following the audit-from-middleware and content-hashing increments)
> **Triggered by:** [05 §3.12.2] ("Artifact signature: Sigstore/cosign-style, keyless or key-based") — the only specification of plugin signature verification; [18 §3.12] echoing the same one-row requirement
> **Governed by:** [ADR-0000](ADR-0000-platform-philosophy.md) — P8 (fail closed), P19 (no tenant secrets, deployment config is separate and operator-owned), P23 (scope discipline: build only what a real caller needs)
> **Affects:** [05 §3.12.2], [05 §3.4.1] (admission sequence), `internal/app/ports.Provenance`, `internal/app/ports.PluginManifest`, `internal/app/lifecycle.SignatureVerifier`/`Config`

---

## Context

[05 §3.4.1]'s admission sequence diagram states the Lifecycle Manager itself verifies signatures: `SRC->>LM: artifact + signature + manifest` followed by `LM->>LM: verify provenance, publisher trust`. [05 §3.12.2] adds exactly one table row: "Artifact signature — Sigstore/cosign-style, keyless or key-based — At fetch, before start. Unsigned → rejected," plus "Publisher identity — Signature bound to a publisher; trust policy per deployment." [18 §3.13] restates "Publisher trust — A deployment-level policy — an operator chooses trusted publishers."

That is the entire specification. Neither document states:
- the signature bundle's wire shape (what bytes a `PluginSource` actually hands the Lifecycle Manager),
- which of Sigstore's two verification modes ("keyless" — Fulcio-issued short-lived certificates bound to an OIDC identity, checked against the Rekor transparency log — or "key-based" — a plain public-key signature) is the default or the minimum viable one,
- how deployment trust policy (which publishers/keys an operator trusts) is configured, or
- what changes in `ports.Provenance` (today: a pre-computed `SignatureVerified bool` plus three metadata strings — no signature bytes, no key material, no manifest-hash field) to carry a real, verifiable artifact.

The current `PermissiveVerifier` (`internal/app/lifecycle/manager.go`) accepts every artifact unconditionally and is paired only with the dev-only `LocalSource`, which itself constructs an empty `Provenance{}`. A real verifier cannot be built against that shape: there is nothing in it to cryptographically check.

## Decision drivers

1. **[05 §3.12.2] says "keyless OR key-based"** — both are named as valid; nothing requires the harder (keyless) mode first.
2. **[ADR-0000 P23] scope discipline** — build what a real caller needs. No `PluginSource` in this codebase produces Fulcio certificates or Rekor entries today; `LocalSource` is the only real caller, and it is explicitly dev-only.
3. **[ADR-0000 P19] / [01 §3.12.3]** — trust policy is deployment configuration, operator-owned, not tenant configuration and not a secret the runtime stores on a tenant's behalf. It belongs in `lifecycle.Config`, mirroring `HostABI`.
4. **Minimal dependency surface** — key-based verification needs only a public key and a signature; Go's standard `crypto/ed25519` covers it with no new third-party dependency. The full `sigstore/cosign` Go module pulls in the Fulcio/Rekor client machinery this decision explicitly defers.
5. **Fail closed** — an unsigned or unverifiable artifact is rejected, not warned-and-admitted; this holds for both modes and does not change with this ADR.

## Decision

> **This increment implements key-based verification only: an artifact is signed with Ed25519 over its manifest's canonical hash, verified against a per-deployment allowlist of (publisher identity → public key) configured through `lifecycle.Config`. Keyless (Fulcio/Rekor) verification is a named, deferred extension — `SignatureVerifier` stays an interface specifically so a keyless implementation can be added later without changing `Manager`'s admission logic.**

### D1 — `ports.Provenance` gains real, verifiable fields

```go
type Provenance struct {
	// ManifestDigest is SHA-256 over the manifest's canonical encoding —
	// what the signature actually covers ([05 §3.12.2] "manifest hash
	// covered by the signature"). The PluginSource computes it from the
	// manifest bytes it fetched, before this struct is constructed.
	ManifestDigest []byte
	// Signature is the raw Ed25519 signature over ManifestDigest.
	Signature []byte
	// PublisherIdentity names the signer, checked against the deployment's
	// trust policy — never trusted merely because it is present; the
	// signature must verify against a KEY the operator has configured for
	// this identity.
	PublisherIdentity string
	SBOMReference     string
	BuildAttestation  string
}
```

`SignatureVerified bool` is REMOVED — a boolean the source could set unconditionally was never a real verification result; `SignatureVerifier.Verify` now computes the fact itself from `ManifestDigest`/`Signature`/`PublisherIdentity`, instead of trusting one handed to it.

### D2 — Trust policy is deployment config, not tenant config

```go
// lifecycle.TrustedPublisher — construction input to Ed25519Verifier, NOT a
// field on lifecycle.Config: verifier construction already happens as its
// own step at the composition root (main.go builds PermissiveVerifier{} or
// a real verifier and passes it into Manager.New separately from Config),
// so trust policy travels the same path HostABI's sibling values do,
// without widening Config's own shape.
type TrustedPublisher struct {
	Identity  string // matches Provenance.PublisherIdentity
	PublicKey ed25519.PublicKey
}

func NewEd25519Verifier(trusted []TrustedPublisher) Ed25519Verifier
```

Loaded the same way `HostABI` is today — from deployment configuration at `cmd/airuntime`'s composition root, never from `ConfigurationProvider` (which is tenant-scoped and does not exist yet) and never persisted by the runtime itself ([ADR-0000 P19]).

### D3 — `Ed25519Verifier` replaces `PermissiveVerifier` for real sources

```go
type Ed25519Verifier struct {
	trusted map[string]ed25519.PublicKey // PublisherIdentity -> key
}

func (v Ed25519Verifier) Verify(ctx context.Context, ec *execctx.ExecutionContext, p ports.Provenance) error {
	key, ok := v.trusted[p.PublisherIdentity]
	if !ok {
		return perr.New(perr.Denied, "PLUGIN_PUBLISHER_NOT_TRUSTED")
	}
	if len(p.Signature) == 0 || len(p.ManifestDigest) == 0 {
		return perr.New(perr.Denied, "PLUGIN_UNSIGNED")
	}
	if !ed25519.Verify(key, p.ManifestDigest, p.Signature) {
		return perr.New(perr.Denied, "PLUGIN_SIGNATURE_INVALID")
	}
	return nil
}
```

`PermissiveVerifier` is UNCHANGED and stays paired only with `LocalSource` — this ADR does not touch the dev-only path's own honesty about doing no verification.

### D4 — Manifest digest computed by the source, checked identically by the verifier

The `PluginSource` (today only `LocalSource`, dev-only) is responsible for computing `ManifestDigest` from the same canonical manifest encoding a real, signing-capable source would use. This ADR does not build a new production `PluginSource` — none exists yet beyond `LocalSource` — so `ManifestDigest`/`Signature` construction for a real signed artifact has no real producer to test against end-to-end. The verifier is built and unit-tested against manufactured (test-signed) provenance; `LocalSource` remains paired with `PermissiveVerifier`, unchanged.

## Consequences

**Positive**
- `SignatureVerifier.Verify` performs a real cryptographic check for the first time; `PLUGIN_SIGNATURE_INVALID`/`PLUGIN_UNSIGNED`/`PLUGIN_PUBLISHER_NOT_TRUSTED` are real, distinct, fail-closed outcomes.
- No new third-party dependency — `crypto/ed25519` is standard library.
- `SignatureVerifier` stays an interface; a keyless implementation is additive, not a rewrite.

**Negative — knowingly paid**
- No real `PluginSource` in this codebase produces a signed artifact yet, so `Ed25519Verifier` has no live end-to-end caller — it is verified by unit test against manufactured provenance, not by an admission pass through a real signing pipeline. This mirrors `PermissiveVerifier`'s own situation before this ADR: the mechanism is real, its production trigger is not yet built.
- `ports.Provenance`'s shape change (removing `SignatureVerified`, adding `ManifestDigest`/`Signature`) is a breaking change to that Go type — no wire/proto contract is affected (it is an internal port), but any future `PluginSource` implementation must be built against the new shape.

**Risks accepted**
- Key-based trust requires an operator to provision and rotate keys out of band; this ADR does not build key distribution or rotation tooling. Recorded, not solved — matching [18 §3.13]'s own "not fully closable" entries for problems outside the platform's control.

## Alternatives rejected

### Implement keyless (Fulcio/Rekor) first
**What it offered:** the more modern Sigstore flow; no key management burden on operators.
**Why rejected:** requires an OIDC identity provider integration, a Fulcio client, and a Rekor transparency-log client — a materially larger dependency and configuration surface, with no real caller (no `PluginSource` produces Fulcio certificates today) to justify it now. [05 §3.12.2] names both modes as acceptable; nothing requires keyless first.

### Keep `Provenance.SignatureVerified` as a source-computed bool
**What it offered:** no struct change; `SignatureVerifier` stays a policy-only check over a fact the source already computed.
**Why rejected:** contradicts [05 §3.4.1]'s own sequence diagram, which has the Lifecycle Manager perform verification, not merely trust a source's claim. A bool the source sets is not a verification result the Lifecycle Manager can attest to.

## Reversibility

Bounded. `SignatureVerifier` remains the single interface `Manager` depends on; `Ed25519Verifier` is one implementation behind it. Adding a keyless implementation, or changing the trust-policy config shape, does not touch `Manager`'s admission logic.

## Revisit triggers

- When a real, non-dev `PluginSource` (OCI-backed, marketplace-backed) is built, its signature-bundle production must match `Provenance`'s shape — if it naturally produces Fulcio/Rekor material instead of a plain Ed25519 signature, that is the trigger to add the keyless `SignatureVerifier` implementation this ADR defers.
- If key rotation/distribution becomes an operational burden, revisit whether the platform should offer tooling for it (currently explicitly out of scope, an operator concern).

## References

- [05 §3.12.2] — the one-row specification this ADR concretizes
- [05 §3.4.1] — the admission sequence diagram establishing the Lifecycle Manager as the verification point
- [18 §3.13] — "Publisher trust — a deployment-level policy"
- [ADR-0000] P8 (fail closed), P19 (no tenant secrets), P23 (scope discipline)
