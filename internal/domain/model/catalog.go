package model

import (
	"sort"

	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/money"
)

// Catalog is an immutable snapshot of the platform's model reference data ([14
// §3.3, §3.3.1]). It is platform-owned and identical across tenants ([14 I19]):
// which models a tenant may use is tenant configuration and lives elsewhere.
//
// A Catalog is a pure value: constructed once, validated at construction, and
// only queried thereafter. It holds no mutable state and no I/O, so a snapshot
// is safe to share across goroutines without synchronization — "refreshable"
// ([14 §3.3.1]) means atomically swapping one immutable snapshot for another
// (the registry's job), never mutating a live one.
type Catalog struct {
	// version identifies this catalog revision, so a routing/cost decision is
	// traceable to the reference data that produced it. Unexported: immutable.
	version string
	// byID indexes entries by logical ModelID for O(1) Get. Unexported so the
	// snapshot cannot be mutated after construction.
	byID map[ModelID]ModelInfo
	// ordered is the entries in stable ModelID order, so List/Match iteration is
	// deterministic and independent of map iteration order.
	ordered []ModelInfo
}

// NewCatalog builds and validates a catalog snapshot from the given entries. It
// rejects every invalid state the architecture defines (§validate below);
// validation is total, so a constructed Catalog is always internally consistent.
// The input slice is copied, so the caller may reuse or mutate it afterward
// without affecting the snapshot.
func NewCatalog(version string, entries []ModelInfo) (Catalog, error) {
	if version == "" {
		return Catalog{}, perr.New(perr.Invalid, "CATALOG_VERSION_REQUIRED")
	}

	byID := make(map[ModelID]ModelInfo, len(entries))
	ordered := make([]ModelInfo, 0, len(entries))
	for _, e := range entries {
		if err := validateEntry(e); err != nil {
			return Catalog{}, err
		}
		if _, dup := byID[e.ID]; dup {
			return Catalog{}, perr.New(perr.Invalid, "CATALOG_DUPLICATE_MODEL_ID",
				perr.I("model_id", e.ID.String()))
		}
		clone := cloneModelInfo(e)
		byID[e.ID] = clone
		ordered = append(ordered, clone) // built from the input slice, never a map range
	}
	// Stable order by ModelID: deterministic, independent of input order and of
	// map iteration (ordered is built from the input slice above, not a map).
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })

	return Catalog{version: version, byID: byID, ordered: ordered}, nil
}

// Version returns the catalog revision identifier.
func (c Catalog) Version() string { return c.version }

// Len returns the number of models in the catalog.
func (c Catalog) Len() int { return len(c.ordered) }

// Get returns the entry for a logical model ID. ok is false when the model is
// not in the catalog. The returned ModelInfo is a copy — a caller mutating its
// Deployments slice cannot corrupt the snapshot.
func (c Catalog) Get(id ModelID) (ModelInfo, bool) {
	e, ok := c.byID[id]
	if !ok {
		return ModelInfo{}, false
	}
	return cloneModelInfo(e), true
}

// List returns every entry in stable ModelID order. Each is a copy; the returned
// slice is freshly allocated, so mutating it does not affect the snapshot.
func (c Catalog) List() []ModelInfo {
	out := make([]ModelInfo, len(c.ordered))
	for i, e := range c.ordered {
		out[i] = cloneModelInfo(e)
	}
	return out
}

// Match returns every catalog model that structurally satisfies a requirement
// ([14 §3.14, I3]), in stable ModelID order. This is the registry's
// deterministic requirement→model resolution — it produces the candidate SET; it
// does NOT choose a winner or select a deployment by live health/latency/cost,
// which is routing ([14 §3.7], a later increment). Retired models are excluded:
// a retired model is not a routable candidate.
func (c Catalog) Match(r Requirement) []ModelInfo {
	var out []ModelInfo
	for _, e := range c.ordered { // ordered => deterministic
		if e.Availability == AvailabilityRetired {
			continue
		}
		if e.Satisfies(r) {
			out = append(out, cloneModelInfo(e))
		}
	}
	return out
}

// Deployments returns the deployment IDs serving a model, in stable order. ok is
// false when the model is not in the catalog. This is deployment REFERENCE DATA;
// selecting among deployments by live signals is routing, not the registry.
func (c Catalog) Deployments(id ModelID) ([]DeploymentID, bool) {
	e, ok := c.byID[id]
	if !ok {
		return nil, false
	}
	out := make([]DeploymentID, len(e.Deployments))
	copy(out, e.Deployments)
	return out, true
}

// validateEntry rejects every invalid model entry the architecture defines
// ([14 §3.3]). Validation is exhaustive and conservative: a catalog that would
// produce wrong routing or wrong cost figures is rejected at construction rather
// than producing "confidently wrong numbers" ([14 Q1]) at query time.
func validateEntry(e ModelInfo) error {
	if e.ID.Empty() {
		return perr.New(perr.Invalid, "CATALOG_MODEL_ID_REQUIRED")
	}
	if e.ContextWindow <= 0 {
		return perr.New(perr.Invalid, "CATALOG_CONTEXT_WINDOW_INVALID",
			perr.I("model_id", e.ID.String()))
	}
	if e.MaxOutput < 0 {
		return perr.New(perr.Invalid, "CATALOG_MAX_OUTPUT_INVALID",
			perr.I("model_id", e.ID.String()))
	}
	if e.MaxOutput > e.ContextWindow {
		return perr.New(perr.Invalid, "CATALOG_MAX_OUTPUT_EXCEEDS_CONTEXT",
			perr.I("model_id", e.ID.String()))
	}
	if e.QualityTier < 0 {
		return perr.New(perr.Invalid, "CATALOG_QUALITY_TIER_INVALID",
			perr.I("model_id", e.ID.String()))
	}
	if !validAvailability(e.Availability) {
		return perr.New(perr.Invalid, "CATALOG_AVAILABILITY_INVALID",
			perr.I("model_id", e.ID.String()))
	}
	if e.DataHandling != DataHandlingUnspecified && !validDataHandling(e.DataHandling) {
		return perr.New(perr.Invalid, "CATALOG_DATA_HANDLING_INVALID",
			perr.I("model_id", e.ID.String()))
	}
	// A generally-available model must be reachable — it needs at least one
	// deployment ([14 §3.2]: deployments are how a model is reached). Preview and
	// deprecated models may exist without one (being staged or wound down);
	// retired models are excluded from matching regardless.
	if e.Availability == AvailabilityGA && len(e.Deployments) == 0 {
		return perr.New(perr.Invalid, "CATALOG_GA_MODEL_NEEDS_DEPLOYMENT",
			perr.I("model_id", e.ID.String()))
	}
	if err := validateDeployments(e); err != nil {
		return err
	}
	if err := validatePricing(e); err != nil {
		return err
	}
	return nil
}

// validateDeployments rejects empty or duplicate deployment IDs.
func validateDeployments(e ModelInfo) error {
	seen := make(map[DeploymentID]bool, len(e.Deployments))
	for _, d := range e.Deployments {
		if d == "" {
			return perr.New(perr.Invalid, "CATALOG_DEPLOYMENT_ID_EMPTY",
				perr.I("model_id", e.ID.String()))
		}
		if seen[d] {
			return perr.New(perr.Invalid, "CATALOG_DEPLOYMENT_ID_DUPLICATE",
				perr.I("model_id", e.ID.String()), perr.I("deployment_id", d.String()))
		}
		seen[d] = true
	}
	return nil
}

// validatePricing rejects negative rates and mixed currencies within one model's
// pricing — a cost computed from inconsistent currencies would be meaningless
// ([14 §3.9]). Zero rates are permitted (a provider that does not distinguish
// cached or reasoning tokens leaves those zero).
func validatePricing(e ModelInfo) error {
	p := e.Pricing
	rates := []struct {
		name string
		amt  money.Amount
	}{
		{"input", p.InputPerMillion},
		{"output", p.OutputPerMillion},
		{"cached_input", p.CachedInputPerMillion},
		{"reasoning", p.ReasoningPerMillion},
	}

	currency := ""
	for _, r := range rates {
		if r.amt.Minor() < 0 {
			return perr.New(perr.Invalid, "CATALOG_PRICING_NEGATIVE",
				perr.I("model_id", e.ID.String()), perr.I("rate", r.name))
		}
		c := r.amt.Currency()
		if c == "" {
			continue // an unset rate imposes no currency constraint
		}
		if currency == "" {
			currency = c
		} else if c != currency {
			return perr.New(perr.Invalid, "CATALOG_PRICING_CURRENCY_MIXED",
				perr.I("model_id", e.ID.String()),
				perr.I("expected", currency), perr.I("got", c))
		}
	}
	return nil
}

func validAvailability(a Availability) bool {
	switch a {
	case AvailabilityGA, AvailabilityPreview, AvailabilityDeprecated, AvailabilityRetired:
		return true
	default:
		return false
	}
}

func validDataHandling(d DataHandling) bool {
	switch d {
	case DataHandlingNoRetention, DataHandlingNoTraining:
		return true
	default:
		return false
	}
}

// cloneModelInfo returns a deep-enough copy that a caller cannot mutate the
// snapshot through the returned value. The only reference field is the
// Deployments slice; Capabilities is an immutable value object already, and
// everything else is a value. Copying the slice makes the entry safe to hand out.
func cloneModelInfo(e ModelInfo) ModelInfo {
	if e.Deployments != nil {
		deps := make([]DeploymentID, len(e.Deployments))
		copy(deps, e.Deployments)
		e.Deployments = deps
	}
	return e
}
