// Package contenthash computes tenant-salted content digests ([18 §3.8] Q1,
// [23 §3.14.1] Q5). It exists so "these 400 failing requests share a prompt
// hash" is answerable from Zone 2 telemetry — token counts, hashes, shapes,
// never content itself ([23 §3.14.1]) — without a bare, unsalted hash acting
// as a weak cross-tenant identifier: two tenants sending byte-identical
// content must never produce the same digest ([18 §8 Q1] "Unsalted hashes
// let a Zone-2 holder correlate identical prompts across tenants").
//
// Scope is deliberately minimal, matching internal/platform/money's own
// "narrow primitive, no consumer wiring" precedent: a single Digest function
// and nothing else. No storage, no schema, no wiring into any Execution
// Graph node payload — the two documented consumers ([06 §3.7.1]'s
// Generation-node prompt hash for strict replay, and [09 §3.9.1]'s
// approvals.arguments_digest for replay-protected approvals) are both
// unbuilt features; this package is the mechanism they will use, not an
// early integration into either.
//
// SALT SOURCE, stated plainly because it is a real, lasting security
// property: the salt is derived FROM the tenant id itself
// (HMAC-SHA256(key = derived-from-TenantID, message = content)), not from an
// externally-issued per-tenant secret. [01 §3.12.3]/[ADR-0000 P19]: the
// runtime owns NO tenant secret store — all per-tenant configuration arrives
// over gRPC through ConfigurationProvider, which does not exist yet in this
// codebase (deferred, [ADR-0043]'s sibling increment notes). A
// TenantID-derived salt is available today with no new infrastructure and
// defeats the STATED threat: a Zone-2 holder with cross-tenant access can no
// longer compare raw digests to learn that two tenants sent the same
// content, because the digests differ per tenant even for identical
// content. It does NOT defend against a party who already knows a specific
// TenantID deriving that tenant's salt themselves — no weaker a property
// than TenantID already has elsewhere in this architecture, where tenant
// ids are identifiers, never secrets. When ConfigurationProvider exists, an
// externally-issued per-tenant salt is a strictly stronger drop-in
// replacement for the key derivation below; nothing about this package's
// public API would need to change.
package contenthash

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"

	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// saltPrefix domain-separates the tenant-id-derived key from any other use
// of the tenant id as an HMAC key elsewhere in the platform, so a collision
// in one context can never leak into this one.
const saltPrefix = "airuntime.contenthash.v1|"

// Digest returns the tenant-salted, hex-encoded SHA-256 HMAC of content.
// Deterministic ([ADR-0000 P9]): the same tenant and content always produce
// the same digest, and no two tenants produce the same digest for the same
// content. tenant must be non-empty — a content hash with no tenant to
// salt against is exactly the unsalted, cross-tenant-comparable hash this
// package exists to prevent ([18 §8 Q1]).
func Digest(tenant shared.TenantID, content []byte) (string, error) {
	if tenant.Empty() {
		return "", perr.New(perr.Invalid, "CONTENTHASH_TENANT_REQUIRED")
	}
	key := sha256.Sum256([]byte(saltPrefix + tenant.String()))
	mac := hmac.New(sha256.New, key[:])
	mac.Write(content)
	return hex.EncodeToString(mac.Sum(nil)), nil
}
