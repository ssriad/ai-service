# ADR-0045 — Consumer-signed JWT claim verification; grant ceiling deferred

> **Status:** Accepted
> **Date:** 2026-08-22
> **Deciders:** Product owner (edge auth-verification increment, following signature-verification and event-bus increments)
> **Triggered by:** [01 §8 Q2] ("Is the claim assertion format a JWT the consumer signs, or a runtime-issued exchange token?") — open since [01]'s initial draft; [20 §10] positions 5–6 ("Authentication," "Claims") currently pass-through stubs; [18 §3.2]/§3.3/§3.6 Layer 1–2 currently no-ops
> **Governed by:** [ADR-0000](ADR-0000-platform-philosophy.md) — P8 (fail closed), P13/P19 (no tenant secrets, consumer owns configuration), P23 (scope discipline)
> **Affects:** [18 §3.2, §3.3, §3.4.3, §3.6], [20 §10], `internal/adapter/grpcapi/claims.go`

---

## Context

`AuthInterceptor` (`internal/adapter/grpcapi/claims.go`) currently reads `airuntime-tenant`/`airuntime-subject`/`airuntime-scope`/etc. straight off gRPC metadata and constructs an `ExecutionContext` from them unconditionally. Its own doc comment states this plainly: "purely extractive: it never rejects, because the platform trusts the consumer's upstream authentication." Any caller that can reach the gRPC port can assert any tenant, any subject, any scope set.

This is not an oversight — [20 §10]'s interceptor table names positions 5 ("Authentication — caller service identity") and 6 ("Claims — signature, issuer, audience, expiry") as real, load-bearing positions the stack is supposed to occupy, and [18 §3.6]'s nine-layer defense-in-depth diagram names Layer 1 ("API authentication — caller identity, claim signature") and Layer 2 ("Grant ceiling — assertion bounded by provisioning") as the first two controls a request passes through. Both are currently absent, not weakened — the interceptor never runs a check that could fail.

What has never been decided is the mechanism: [01 §8 Q2] asks directly whether claims arrive as a JWT the consumer signs, or a runtime-issued exchange token, and marks the question open. [18 §3.3] states the shape ("Claims asserted by the app, signed, verified for signature/issuer/audience/expiry") without naming an algorithm, a key-distribution mechanism, or a library.

## Decision drivers

1. **[18 §3.3]'s own framing** — "mTLS or service JWT" for the consuming application, "signed... verified for signature/issuer/audience/expiry" for end-user claims. A signed token the consumer produces is the mechanism already implied; this ADR does not invent it, it concretizes it.
2. **[ADR-0000 P19] / [01 line 762]** — the tenant grant ceiling is explicitly "supplied via `ConfigurationProvider`," which does not exist in this codebase yet (deferred in an earlier increment: no tenant config store, no per-tenant secret distribution). Full grant-ceiling enforcement ([18 §3.4.3], [18 I15]) cannot be built honestly without it.
3. **No new infrastructure for the minimum viable mechanism** — a symmetric or asymmetric signing key configured per deployment (matching `lifecycle.TrustedPublisher`'s precedent from the signature-verification increment) needs no JWKS endpoint, no token-exchange service, no additional moving part.
4. **Fail closed ([ADR-0000 P8])** — an invalid, expired, or unverifiable claim set must reject the request, not fall back to unauthenticated behavior.

## Decision

> **This increment implements JWT claim verification (signature, issuer, audience, expiry) using `golang-jwt/jwt/v5` against a deployment-configured verification key — the consumer signs, the runtime verifies. The tenant grant ceiling ([18 §3.4.3], [18 I15]) is NOT implemented here: it requires `ConfigurationProvider`, which does not exist yet. This is a real, named gap, not a silently weakened control.**

### D1 — Claims arrive as a signed JWT, not a runtime-issued exchange token

Resolving [01 §8 Q2]: the consuming application signs a JWT carrying `tenant`, `sub` (subject), `scope` (space- or array-encoded), and standard registered claims (`iss`, `aud`, `exp`, `iat`). The runtime never issues, exchanges, or stores a token on the consumer's behalf — consistent with [ADR-0013] ("the runtime does not own user authorization") and [ADR-0000 P19] (no tenant state at rest). This is the lower-integration-cost option Q2 named: a consumer that already has a JWT-issuing identity system attaches one more claim set to its existing token, rather than standing up a token-exchange round trip against the runtime.

The JWT replaces today's individual `airuntime-tenant`/`airuntime-subject`/`airuntime-scope`/`airuntime-asserted-by` metadata headers with the raw token value in the `x-airuntime-claims` metadata key — **[20 §9]'s own metadata contract, not a free choice this ADR makes.** [20 §9] already reserves `authorization` for a DIFFERENT, separate mechanism: the caller's own SERVICE identity (mTLS-bound token or service JWT, [18 §3.3]), which is not this ADR's concern and stays unbuilt either way. An earlier draft of this ADR and its first implementation pass used `authorization: Bearer <jwt>` for the end-user claim JWT before this conflict was caught against [20 §9] — corrected here; `x-airuntime-claims` carries the raw token, no `Bearer ` prefix (that convention belongs to `authorization`, not a custom key). `airuntime-correlation` is unaffected: correlation is not a security-bearing claim ([17 §3.4], already just a caller-supplied identifier elsewhere in this codebase).

### D2 — Verification key is deployment configuration, not `ConfigurationProvider`

```go
// grpcapi.AuthConfig — deployment-scoped, loaded at the composition root the
// same way lifecycle.TrustedPublisher is (main.go), NOT via
// ConfigurationProvider (tenant-scoped, does not exist yet).
type AuthConfig struct {
	// VerificationKey verifies the consumer-signed JWT's signature.
	// HMAC (shared secret) or RSA/ECDSA public key, matching whatever the
	// operator's consumer uses to sign — this ADR does not mandate an
	// algorithm family, only that ONE key/algorithm pair is configured per
	// deployment (multi-issuer/JWKS is out of scope, see Consequences).
	VerificationKey []byte
	SigningMethod   jwt.SigningMethod
	ExpectedIssuer  string
	ExpectedAudience string
}
```

A deployment with `AuthConfig` unset runs with verification OFF — matching the "absence, not a disabled flag" discipline already used for `PLUGIN_SOURCE_ROOT`/`NATS_URL`: local/dev boot without a configured key does not silently accept forged claims disguised as verified ones, it stays in the SAME honestly-unverified state `AuthInterceptor` is in today, clearly logged as such.

### D3 — Grant ceiling is explicitly deferred

[18 §3.4.3]'s grant ceiling — "the maximum [scope] set provisioned for that tenant... assertions beyond the ceiling are rejected, not clamped" — requires a per-tenant value delivered via `ConfigurationProvider`. That port does not exist. This ADR implements verification (is this JWT authentic, unexpired, correctly addressed) but NOT authorization-ceiling enforcement (is this tenant allowed to assert these scopes at all). [18 I15] stays open until `ConfigurationProvider` exists — recorded here rather than silently narrowed.

### D4 — Interceptor position mapping

[20 §10]'s positions 5 and 6 collapse into ONE interceptor in this implementation: verifying a JWT's signature, issuer, audience, and expiry is a single cryptographic operation over one token, not two separable steps the way [20 §10]'s table lists them. `AuthInterceptor` becomes this combined check; position 7 (Tenant + ExecutionContext construction) is unchanged — it still runs after, now over claims that are cryptographically real rather than merely well-formed.

## Consequences

**Positive**
- The five checks [18 §3.2] line 93 requires for every client request — caller identity, claim signature, issuer, audience, expiry — are real for the first time. Grant ceiling (the sixth) is the one honestly not yet real.
- `golang-jwt/jwt/v5` is a single, minimal, widely-used dependency — no JWKS client, no OIDC discovery, no token-exchange service.
- Fail-closed: a missing, malformed, expired, or wrong-issuer/audience JWT is rejected before `ExecutionContext` construction, not after.

**Negative — knowingly paid**
- **No multi-issuer support.** One verification key per deployment. A consumer wanting per-environment or rotating keys needs a deployment restart with new config, not live rotation via JWKS. Named as a follow-up when `ConfigurationProvider` exists (per-tenant or per-consumer key material could then be delivered the same way the grant ceiling will be).
- **Grant ceiling remains unenforced** — a compromised or misconfigured consumer can still assert any scope within a validly-signed JWT; only the signature/issuer/audience/expiry are checked, not "is this tenant provisioned for this scope." This is the single largest remaining gap in [18 §3.6]'s defense-in-depth chain until `ConfigurationProvider` ships.
- Existing metadata-header-based test fixtures and any real consumer integration change wire format (individual headers → one JWT). This is the same kind of breaking change ADR-0044 made to `ports.Provenance` — an internal contract, not a stable public one yet, since no real consumer is integrated.

**Risks accepted**
- A leaked or misconfigured verification key defeats this control entirely — no different in kind from any signature-based system, and matches [18 §3.4.3]'s own "Still defends against: stolen or forged claim-signing key" / "No longer defends against: full compromise of the consuming application" framing, applied here to the runtime's own verification key instead of the ceiling.

## Alternatives rejected

### Runtime-issued exchange token
**What it offered:** the runtime controls token lifecycle end-to-end; revocation is immediate (the runtime simply stops honoring a token id).
**Why rejected:** [01 §8 Q2]'s own "impact if wrong" column flags integration effort — an exchange flow requires the consumer to call the runtime first, hold a second token type, and handle its own refresh logic, for a runtime that [ADR-0013] deliberately does not want to be a token-issuing authority for. [18 §3.3]'s "mTLS or service JWT" framing already points at the consumer bringing its own signed token.

### Build a minimal `ConfigurationProvider` now, to unblock grant ceiling too
**What it offered:** closes [18 I15] in the same increment, rather than leaving it open.
**Why rejected:** `ConfigurationProvider` is a real, separate, previously-deferred subsystem (gRPC service the consumer implements, two-tier cache, staleness contract [01 §3.12]) — building a "minimal" version to unblock one field would either be a toy that has to be rebuilt, or scope creep far beyond an auth-verification increment. [ADR-0000 P23] scope discipline: build what THIS increment needs.

## Reversibility

Bounded. `AuthConfig`/the verification key are composition-root inputs to `AuthInterceptor`; swapping in JWKS-based multi-issuer verification later changes the interceptor's internals, not its position or the `ExecutionContext`-construction path downstream of it.

## Revisit triggers

- When `ConfigurationProvider` is built: wire the grant ceiling ([18 §3.4.3], closing [18 I15]), and reconsider whether per-tenant verification keys should replace the single deployment-wide one.
- If a real consumer integration needs live key rotation without a restart: add JWKS support behind the same `AuthConfig` shape (an additive change, not a rewrite).

## References

- [01 §8 Q2] — the open question this ADR resolves
- [18 §3.2, §3.3, §3.4.3, §3.6] — the specification this ADR concretizes
- [20 §10] — the interceptor positions this ADR fills
- [ADR-0013] — authorization boundary (no user model; capability-level authorization only)
- [ADR-0000] P8 (fail closed), P19 (no tenant secrets/config at rest), P23 (scope discipline)
- [ADR-0044] — the sibling increment this mirrors in shape (deployment-configured key, honest scope-narrowing, deferred stronger mechanism named as a follow-up)
