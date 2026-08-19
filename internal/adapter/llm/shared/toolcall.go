package shared

import "github.com/airuntime/platform/internal/domain/model"

// ToolCallCorrelator maps provider-specific tool-call IDs to platform-generated
// IDs so provider IDs never surface above the adapter ([15 §3.8, I13], [09
// §3.14]). The architecture specifies the PROPERTY (platform-generated; provider
// IDs mapped internally and never surfaced) but no ID format; this type provides
// the specified correlation mechanism and delegates minting to the platform's
// existing ID authority (internal/platform/ids) via the injected mint function —
// it invents no ID-generation algorithm ([increment constraint]).
//
// A correlator is scoped to ONE request/stream (tool-call IDs correlate a call
// with its result within a single interaction, [06 §3.4.1]). It is NOT safe for
// concurrent use by multiple goroutines: a single adapter stream is consumed by
// one goroutine, which is the correlator's usage. This is documented rather than
// synchronized because adding a mutex to a single-consumer object is cost without
// benefit; concurrent use is a caller error the stream contract already forbids.
type ToolCallCorrelator struct {
	// mint produces a fresh platform tool-call ID. Injected so the correlator
	// depends on the platform ID seam by function, not by import of a concrete
	// generator — and so tests can supply a deterministic minter.
	mint func() string
	// providerToPlatform maps a provider call ID to the platform ID assigned to
	// it, so a fragment or result referencing the provider ID resolves to the
	// stable platform ID.
	providerToPlatform map[string]string
}

// NewToolCallCorrelator constructs a correlator with the given ID minter. The
// minter is the platform's ID authority (e.g. func() string { return
// ids.New("tc") }); the correlator never generates IDs itself.
func NewToolCallCorrelator(mint func() string) *ToolCallCorrelator {
	return &ToolCallCorrelator{
		mint:               mint,
		providerToPlatform: make(map[string]string),
	}
}

// Platform returns the platform ID for a provider call ID, assigning a fresh one
// on first sight and returning the same one on subsequent sightings (so a call's
// start, deltas, and result all correlate). The provider ID is used only as a
// lookup key here and never appears in the returned model types.
func (c *ToolCallCorrelator) Platform(providerID string) string {
	if id, ok := c.providerToPlatform[providerID]; ok {
		return id
	}
	id := c.mint()
	c.providerToPlatform[providerID] = id
	return id
}

// Relabel returns a copy of a tool call with its ID replaced by the platform ID
// for the given provider ID — the single point where a provider-sourced call is
// made safe to surface ([15 §3.8]). The input is not mutated.
func (c *ToolCallCorrelator) Relabel(providerID string, call model.ToolCall) model.ToolCall {
	call.ID = c.Platform(providerID)
	return call
}

// Known reports whether a provider ID has been assigned a platform ID — used by
// the conformance suite to assert that every surfaced tool call went through the
// correlator (no provider ID leaked).
func (c *ToolCallCorrelator) Known(providerID string) bool {
	_, ok := c.providerToPlatform[providerID]
	return ok
}
