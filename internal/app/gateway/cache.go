package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strconv"

	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// This file implements the EXACT tier of [14 §3.11] — the only tier whose key
// composition the architecture fully specifies ("Tenant + deployment +
// compiled-prompt hash + parameters").
//
// [ADR-0000 §"caching is a correctness decision"] requires every cache to state
// its key composition, its invalidation rule, and its privacy implications. All
// three are stated here, in the code that enforces them:
//
//	KEY COMPOSITION — tenant ‖ operation ‖ model ‖ model version ‖ pricing
//	version ‖ deployment ‖ request hash. The tenant is the FIRST component and is
//	mandatory: a request without a tenant is not cacheable at all ([14 I9],
//	[ADR-0000 P14]). The model and pricing versions participate so a catalog
//	revision cannot serve a response carrying a superseded cost figure — the
//	cache can never make a cost figure lie ([14 §3.9]).
//
//	INVALIDATION — by key displacement only. Entries are immutable once written;
//	a changed request, model version, or pricing version composes a DIFFERENT key
//	rather than mutating an existing entry. Expiry and capacity bounds are the
//	store's ([14 §3.11] "everything bounded", [ADR-0000 P6]).
//
//	PRIVACY — an entry is reachable only through a key containing its tenant, so
//	a response cannot cross tenants even if two tenants issue byte-identical
//	requests ([14 I9]). Requests carrying a passthrough block are never cached at
//	all ([14 I12]).
//
// The SEMANTIC tier is not implemented, which is the strongest possible reading
// of [14 I11] ("semantic caching MUST be off by default"): it is absent, not
// flag-disabled, so no configuration mistake can enable it. The PROMPT-PREFIX
// tier is provider-native and belongs with the cache markers of [14 §3.6],
// inside the adapters — not here.

// cacheDecision is the admission outcome for one request ([14 §3.11]). It is a
// pure function of the request, so the same request always yields the same
// decision — a cache that admitted nondeterministically would make replay
// ([ADR-0000 P9]) unreproducible.
type cacheDecision struct {
	// read permits consulting the cache for a stored response.
	read bool
	// write permits storing a successful response.
	write bool
	// reason is a bounded, content-free label for observability.
	reason string
}

// cacheable determines whether a completion request may read and/or write the
// exact cache ([14 §3.11]).
//
// The tier applies to "deterministic requests — temperature 0, no tools". Every
// condition below is a fail-CLOSED admission gate ([ADR-0000 P8]): anything not
// provably deterministic and portable is not cached. Being wrong in this
// direction costs a cache miss; being wrong in the other direction returns a
// stale or cross-tenant answer.
func cacheable(req model.CompleteRequest, ec *execctx.ExecutionContext) cacheDecision {
	// A passthrough block disables caching outright ([14 I12], [14 §3.14]):
	// non-portable provider parameters may change semantics unpredictably, so a
	// response produced under one is not a valid answer to the same request
	// without it.
	if req.Common.Passthrough.Present() {
		return cacheDecision{reason: "passthrough"}
	}
	// Tenant-composed keys are mandatory ([14 I9]). A context without a tenant
	// cannot compose one, so it is not cacheable — never a shared key.
	if ec == nil || ec.Tenant().Empty() {
		return cacheDecision{reason: "no_tenant"}
	}
	// Tool calling makes the response an instruction to perform an effect, not a
	// value. Replaying a stored tool call would re-issue an effect the model has
	// not asked for in this request's context ([14 §3.11] excludes tools).
	if len(req.Tools) > 0 {
		return cacheDecision{reason: "tools"}
	}
	// "Deterministic requests — temperature 0". Temperature must be EXPLICITLY
	// zero: an unset temperature means the deployment's default, which is not
	// known to be zero and may change under the platform ([14 §3.4] — the
	// pointer distinguishes unset from a deliberate zero).
	if req.Common.Params.Temperature == nil || *req.Common.Params.Temperature != 0 {
		return cacheDecision{reason: "nondeterministic_params"}
	}
	// TopP is a second sampling dimension; a non-unit TopP still samples even at
	// temperature 0, so an explicit TopP other than 1 is not deterministic.
	if req.Common.Params.TopP != nil && *req.Common.Params.TopP != 1 {
		return cacheDecision{reason: "nondeterministic_params"}
	}

	switch req.Common.Cache {
	case model.CacheForbid:
		// Some data must not be reused across requests ([14 §3.11]): neither read
		// nor write.
		return cacheDecision{reason: "forbidden"}
	case model.CacheBypass:
		// Skips the cache for THIS request but does not forbid others ([14 §3.4]):
		// a fresh response is produced, and storing it still serves later requests.
		return cacheDecision{write: true, reason: "bypass"}
	case model.CacheUse:
		return cacheDecision{read: true, write: true, reason: "eligible"}
	default:
		// An unset or unrecognized directive is not an instruction to cache.
		// Fail closed ([ADR-0000 P8]).
		return cacheDecision{reason: "not_requested"}
	}
}

// CacheKeyVersion identifies the key FORMAT. It is the first component hashed,
// so every key produced by a given format is confined to its own key space.
//
// This makes a future format change explicit and migration-safe: bumping it
// causes every new key to differ from every old one, so stale entries written
// under the previous format become unreachable rather than being reinterpreted
// under the new rules. That is the safe direction — a key-format change without
// a version prefix would let an entry written under old semantics be served as
// though it had been written under the new ones.
//
// Entries are not migrated in place. They age out under the TTL, and the bound
// reclaims their memory; there is no rewrite step to get wrong.
const CacheKeyVersion = "v1"

// cacheKey composes the exact-tier key ([14 §3.11]).
//
// The key is a hex SHA-256 over a LENGTH-PREFIXED encoding of every component.
// Length prefixing is what makes the encoding injective: without it the
// components ("ab","c") and ("a","bc") would produce identical bytes, so two
// different requests could collide onto one key — a correctness failure, and in
// the tenant position a cross-tenant leak. With it, no component boundary is
// ambiguous.
//
// Hashing the canonical encoding (rather than storing it) means the key is
// fixed-length and carries no recoverable request content, so it is safe to use
// as a map key and cannot leak a prompt through a store that holds it.
//
// The encoding walks only ordered slices and fixed struct fields; it never
// iterates a map, so the digest is stable across processes and runs
// ([ADR-0000 P9], and the determinism analyzer forbids map range here).
func cacheKey(ec *execctx.ExecutionContext, mi model.ModelInfo, dep model.DeploymentID, operation string, req model.CompleteRequest) string {
	h := sha256.New()
	// Key FORMAT version first, so a format change cannot alias onto old entries.
	writeField(h, CacheKeyVersion)
	// Tenant FIRST among the identity components ([14 I9], [ADR-0000 P14]).
	writeField(h, ec.Tenant().String())
	writeField(h, operation)
	writeField(h, mi.ID.String())
	// Model and pricing versions bind the entry to the catalog revision that
	// produced it, so a revised model or rate cannot serve a stale cost figure.
	writeField(h, mi.Version)
	writeField(h, mi.Pricing.Version)
	writeField(h, dep.String())
	// The compiled-prompt hash and parameters ([14 §3.11]).
	writeRequest(h, req)
	return hex.EncodeToString(h.Sum(nil))
}

// hashWriter is the subset of hash.Hash the encoder needs. Writes to a hash
// never fail, so the error is discarded by contract, not by oversight.
type hashWriter interface{ Write(p []byte) (int, error) }

// writeField appends one length-prefixed component.
func writeField(h hashWriter, s string) {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(s)))
	_, _ = h.Write(n[:])
	_, _ = h.Write([]byte(s))
}

// writeBytes appends one length-prefixed opaque payload.
func writeBytes(h hashWriter, b []byte) {
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(b)))
	_, _ = h.Write(n[:])
	_, _ = h.Write(b)
}

// writeCount appends a length-prefixed element count, so a shorter list can
// never be a prefix of a longer one.
func writeCount(h hashWriter, n int) { writeField(h, strconv.Itoa(n)) }

// writeRequest encodes the request's semantic content: the structured prompt
// components ([14 §3.6] — the gateway hashes STRUCTURE, never a rendered
// string) and the normalized generation parameters.
//
// Every field that can change the response participates. Fields that cannot —
// the target (already bound via the resolved model and deployment), the cache
// directive itself, and the cost ceiling (a budget bound, not a generation
// input) — deliberately do not, so two requests differing only in those share
// an entry.
func writeRequest(h hashWriter, req model.CompleteRequest) {
	writeCount(h, len(req.System))
	for _, p := range req.System {
		writePart(h, p)
	}
	writeCount(h, len(req.Messages))
	for _, m := range req.Messages {
		writeField(h, string(m.Role))
		writeField(h, m.Name)
		writeCount(h, len(m.Parts))
		for _, p := range m.Parts {
			writePart(h, p)
		}
	}
	// Tools never reach here (a request carrying them is not cacheable), but the
	// count is encoded so the encoding stays total and an admission-rule change
	// cannot silently alias tool-bearing requests onto tool-free entries.
	writeCount(h, len(req.Tools))
	for _, t := range req.Tools {
		writeField(h, t.Name)
		writeField(h, t.Description)
		writeBytes(h, t.Parameters)
	}
	if req.Output != nil {
		writeField(h, "output")
		writeField(h, req.Output.Name)
		writeBytes(h, req.Output.Schema)
	} else {
		writeField(h, "no_output")
	}
	writeParams(h, req.Common.Params)
}

// writePart encodes one typed content part. The Kind is encoded first so two
// parts of different kinds can never collide even with identical payloads.
func writePart(h hashWriter, p model.ContentPart) {
	writeField(h, string(p.Kind))
	switch p.Kind {
	case model.PartText:
		writeField(h, p.Text)
	case model.PartReasoning:
		writeField(h, p.Reasoning)
	case model.PartStructured:
		writeBytes(h, p.Structured)
	case model.PartMedia:
		writeMedia(h, p.Media)
	case model.PartToolCall:
		if p.ToolCall == nil {
			writeField(h, "nil")
			return
		}
		writeField(h, p.ToolCall.ID)
		writeField(h, p.ToolCall.Name)
		writeBytes(h, p.ToolCall.Arguments)
	case model.PartToolResult:
		if p.ToolResult == nil {
			writeField(h, "nil")
			return
		}
		writeField(h, p.ToolResult.CallID)
		writeField(h, strconv.FormatBool(p.ToolResult.IsError))
		writeCount(h, len(p.ToolResult.Content))
		for _, c := range p.ToolResult.Content {
			writePart(h, c)
		}
	default:
		// An unrecognized kind contributes only its discriminator. It cannot be
		// silently treated as equal to a known kind.
		writeField(h, "unknown_kind")
	}
}

// writeMedia encodes media by its full inline bytes or its URI. Inline data is
// hashed in full rather than sampled: a digest over part of the content would
// let two different images share a key.
func writeMedia(h hashWriter, m *model.MediaContent) {
	if m == nil {
		writeField(h, "nil")
		return
	}
	writeField(h, string(m.Kind))
	writeField(h, m.MIMEType)
	writeBytes(h, m.Data)
	writeField(h, m.URI)
}

// writeParams encodes the normalized generation parameters ([14 §3.11] "…and
// parameters"). Pointer fields encode their unset-ness distinctly from any
// value, because unset means "the deployment default" and is not the same
// request as an explicit value that happens to match it today.
func writeParams(h hashWriter, p model.GenerationParams) {
	writeOptFloat(h, p.Temperature)
	writeOptFloat(h, p.TopP)
	if p.MaxOutputTokens != nil {
		writeField(h, "set")
		writeField(h, strconv.Itoa(*p.MaxOutputTokens))
	} else {
		writeField(h, "unset")
	}
	writeCount(h, len(p.StopSequences))
	for _, s := range p.StopSequences {
		writeField(h, s)
	}
	writeField(h, string(p.ReasoningEffort))
	if p.Seed != nil {
		writeField(h, "set")
		writeField(h, strconv.FormatInt(*p.Seed, 10))
	} else {
		writeField(h, "unset")
	}
}

// writeOptFloat encodes an optional float exactly. Format 'b' is used because
// it is an exact, lossless representation of the float64 bits — a decimal
// rendering could map two distinct values onto one string.
func writeOptFloat(h hashWriter, v *float64) {
	if v == nil {
		writeField(h, "unset")
		return
	}
	writeField(h, "set")
	writeField(h, strconv.FormatFloat(*v, 'b', -1, 64))
}

// lookupCache consults the cache for a stored response ([14 §3.11]).
//
// A store failure is NOT a request failure: a cache is an optimization, and a
// gateway that failed a request because its cache was unhealthy would have
// turned an accelerator into a dependency. The error is observed and treated as
// a miss ([14 §5] blast-radius discipline).
func (r *Router) lookupCache(ctx context.Context, ec *execctx.ExecutionContext, key string) (model.CompleteResponse, bool) {
	if r.cache == nil {
		return model.CompleteResponse{}, false
	}
	resp, found, err := r.cache.Get(ctx, ec, key)
	if err != nil {
		r.observeCacheOutcome(ctx, ec, "error")
		r.obs.Log.Error(ctx, ec, "gateway.cache_get_failed", obs.F("err", perr.AsError(err).Code()))
		return model.CompleteResponse{}, false
	}
	if !found {
		return model.CompleteResponse{}, false
	}
	return resp, true
}

// storeCache stores a successful response ([14 §3.11]). Like lookup, a store
// failure is observed and swallowed — the caller already has a valid response,
// and failing it because it could not be memoized would be indefensible.
//
// The stored value is normalized first: the CacheHit flag is cleared so a
// re-served entry is marked by the SERVING path, not by whatever produced it.
// Storing an entry with the flag already set would make a first hit
// indistinguishable from a second.
func (r *Router) storeCache(ctx context.Context, ec *execctx.ExecutionContext, key string, resp model.CompleteResponse) {
	if r.cache == nil {
		return
	}
	stored := resp
	stored.Resolution.CacheHit = false
	if err := r.cache.Put(ctx, ec, key, stored); err != nil {
		r.observeCacheOutcome(ctx, ec, "error")
		r.obs.Log.Error(ctx, ec, "gateway.cache_put_failed", obs.F("err", perr.AsError(err).Code()))
	}
}

// observeCacheOutcome records the cache outcome for an invocation ([14 §3.17]
// "Cache outcome — hit, miss, bypass, tier"). The outcome and tier are bounded
// labels; no tenant identity, key, or content reaches a metric label
// ([ADR-0033]) — the key is derived from request content and would be a
// content-bearing label.
// A deployment with no cache configured emits nothing: there is no cache
// outcome to report, and a per-request signal that is always the same value
// would be cost without information.
//
// Two metrics are emitted, deliberately. gateway_cache_total{outcome,tier} is
// the generic counter — one series covering every outcome, including reasons a
// request was not cacheable at all. Alongside it, each outcome that is a cache
// LIFECYCLE event gets its own explicit counter (§3.17 names hit, miss, and
// bypass as the outcomes an operator reads). The dedicated counters exist
// because the interesting operational questions — "what is the hit rate?" —
// should not require decomposing a labelled series, and because an explicitly
// named metric survives a change to the reason vocabulary.
func (r *Router) observeCacheOutcome(ctx context.Context, ec *execctx.ExecutionContext, outcome string) {
	if r.cache == nil {
		return
	}
	r.obs.Log.Info(ctx, ec, "gateway.cache", obs.F("outcome", outcome), obs.F("tier", cacheTierExact))
	r.obs.Meter.Count("gateway_cache_total", obs.F("outcome", outcome), obs.F("tier", cacheTierExact))
	if name, ok := explicitCacheMetric[outcome]; ok {
		r.obs.Meter.Count(name, obs.F("tier", cacheTierExact))
	}
}

// explicitCacheMetric maps a cache outcome to its dedicated counter. Only
// lifecycle outcomes appear: an admission reason such as "tools" or
// "passthrough" is a property of the REQUEST, not a cache event, and is served
// by the labelled generic counter. Store and eviction counts come from the
// store itself (they are invisible at the port) via cacheMetrics.
var explicitCacheMetric = map[string]string{
	"hit":    "gateway_cache_hits_total",
	"miss":   "gateway_cache_misses_total",
	"bypass": "gateway_cache_bypasses_total",
}

// cacheTierExact names the only implemented tier ([14 §3.11]).
const cacheTierExact = "exact"
