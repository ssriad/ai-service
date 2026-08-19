package ports

import (
	"context"

	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// PluginInstancePort is the outbound seam to ONE running plugin instance
// ([05 §3.5], [05 §3.7.1] "each plugin VERSION is its own deployment and its
// own process"). One port value corresponds to one instance — never a
// plugin identity in the abstract — matching version pinning: a caller
// holding a PluginInstancePort is always talking to the exact instance a
// binding was pinned to at planning time ([05 §3.7.2]).
//
// The concrete gRPC client (internal/adapter/pluginhost) implements this;
// nothing above this boundary names gRPC, mTLS, or a wire type — mirroring
// LLMPort's own boundary discipline ([15 §3.2]) for provider adapters.
type PluginInstancePort interface {
	// Handshake retrieves the plugin's manifest and full capability set
	// ([05 §3.2.1]). Called once per instance at startup, before any
	// capability is admitted.
	Handshake(ctx context.Context, ec *execctx.ExecutionContext, hostABI int) (PluginManifest, error)

	// Health polls the instance's self-reported status ([05 §3.4]) — one
	// input to the lifecycle state machine, alongside the breaker's own
	// observation of call failures (the two are combined by the caller, not
	// by this port).
	Health(ctx context.Context, ec *execctx.ExecutionContext) (PluginHealth, error)

	// Invoke dispatches one capability invocation against this instance.
	// arguments are opaque bytes, ALREADY validated against the target
	// capability's input_schema by the caller ([09 §3.6.1] "Argument
	// validation precedes policy evaluation") — this port does not validate.
	Invoke(ctx context.Context, ec *execctx.ExecutionContext, req PluginInvocation) ([]byte, error)
}

// PluginManifest is the port-level view of a Handshake result — the subset
// internal/domain/capreg.Manifest needs plus the admitted capability set,
// kept separate from the wire message so nothing above this port imports a
// generated protobuf type ([03 §9.1]).
type PluginManifest struct {
	Name         string
	DisplayName  string
	Publisher    string
	Version      string
	ABIVersion   int
	MinHostABI   int
	MaxHostABI   int
	Capabilities []capability.Descriptor
}

// PluginHealth is the port-level view of a Health result.
type PluginHealth struct {
	Live   bool
	Ready  bool
	Detail string
}

// PluginInvocation is one capability dispatch's input. CapabilityVersion
// pins the exact contract version resolved at planning time
// ([05 §3.7.2]); Arguments are opaque, pre-validated bytes.
type PluginInvocation struct {
	CapabilityID      capability.ID
	CapabilityVersion string
	Arguments         []byte
	Context           NarrowedContext
}

// PluginSource is the discovery/admission-input port ([05 §3.12.1]):
// "every source funnels into one admission path." LocalSource (filesystem,
// dev-only), OCISource, and MarketplaceSource are all implementations of
// this ONE interface — the Lifecycle Manager (internal/app/lifecycle) is
// identical regardless of which is configured, which is what makes "add
// the marketplace later" true rather than aspirational.
type PluginSource interface {
	// Discover returns every artifact this source currently offers for
	// admission. Called once per admission pass — this port has no
	// subscription/watch concept; polling cadence is the Lifecycle
	// Manager's concern, not the source's.
	Discover(ctx context.Context, ec *execctx.ExecutionContext) ([]DiscoveredPlugin, error)
}

// DiscoveredPlugin is one artifact a PluginSource offers: the manifest and
// provenance the source pre-declares ([05 §3.4.1] "SRC->>LM: artifact +
// signature + manifest" — BEFORE the instance is even started), plus an
// ALREADY-CONNECTED port to the instance the Lifecycle Manager will
// handshake and health-probe to confirm the declaration is real. How that
// connection was established (insecure local dial for LocalSource today;
// mTLS for a later source) is entirely the PluginSource implementation's
// concern — the Lifecycle Manager only ever sees the port.
type DiscoveredPlugin struct {
	Manifest   PluginManifest
	Provenance Provenance
	Conn       PluginInstancePort
}

// Provenance is [05 §3.12.2]'s signature/publisher/SBOM/attestation
// record. SignatureVerified is the ONLY field the Lifecycle Manager acts
// on today (T1 admission gates on it); the rest are carried through and
// recorded for audit but not yet enforced — SBOM scanning and
// build-provenance policy are marketplace/T4-T5 concerns ([05 §3.13]) this
// increment does not implement. See SignatureVerifier's own doc comment
// for why signature verification itself is a named extension point rather
// than a real Sigstore/cosign integration.
type Provenance struct {
	SignatureVerified bool
	PublisherIdentity string
	SBOMReference     string
	BuildAttestation  string
}

// NarrowedContext is the port-level view of what crosses the plugin
// boundary from ExecutionContext ([05 §3.6]'s field-by-field table). Fields
// the table marks "Never" (raw claims, memory handle) have NO field here —
// the same structural-omission guarantee the wire message
// (airuntime.plugin.v1.NarrowedContext) makes, carried through to this
// port so a caller cannot accidentally thread a forbidden field in from
// above even before it reaches the adapter.
type NarrowedContext struct {
	TenantID           string
	PrincipalSubject   string
	GrantedScopes      []string
	CorrelationID      string
	TraceID            string
	DeadlineUnixMillis int64
	BudgetCostMicros   int64
	RecursionDepth     int
}
