// Package catalog decodes model catalog reference data into validated
// model.Catalog snapshots, behind the ports.CatalogSource seam ([14 §3.3.1]).
//
// The catalog is PLATFORM reference data, identical across tenants ([14 I19]):
// which models exist and what they can do. Which models a tenant may USE is
// tenant configuration and comes from ConfigurationProvider — nothing in this
// package is tenant-aware, and nothing here reads a tenant.
//
// Two sources are provided, matching the two properties [14 §3.3.1] asks for:
// Embedded ships a catalog WITH the platform, so a deployment boots with valid
// reference data and no external dependency; File loads one from disk, so a
// catalog can be corrected "without a deployment". Both share this decoder, so
// they cannot diverge in what they accept.
//
// The document format is deliberately INTERNAL. [14] specifies the catalog's
// FIELDS but no file format, so the format is an implementation detail behind
// the port — not a published contract. It carries a schema version so a future
// format change is explicit rather than silently reinterpreted.
package catalog

import (
	"bytes"
	"sort"
	"strconv"

	"gopkg.in/yaml.v3"

	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/money"
)

// SchemaVersion is the catalog DOCUMENT format version. A document must declare
// it, and it must match: a format change then fails loudly at load instead of
// being reinterpreted under new rules against old data — the same discipline the
// cache key version applies ([14 §3.16] makes catalog changes a configuration
// act, which is only safe if a mismatched document is rejected).
const SchemaVersion = 1

// document is the wire shape of a catalog file. It is a private type: the
// format is an internal detail of this adapter, and no domain or application
// type is ever decoded directly from bytes ([03 §3.9] — no wire format above
// the adapter boundary).
type document struct {
	SchemaVersion int        `yaml:"schema_version"`
	Version       string     `yaml:"version"`
	Models        []docModel `yaml:"models"`
}

// docModel is one catalog entry as authored.
type docModel struct {
	ID            string     `yaml:"id"`
	Family        string     `yaml:"family"`
	Version       string     `yaml:"version"`
	Capabilities  []string   `yaml:"capabilities"`
	ContextWindow int        `yaml:"context_window"`
	MaxOutput     int        `yaml:"max_output"`
	Tokenizer     string     `yaml:"tokenizer"`
	QualityTier   int        `yaml:"quality_tier"`
	Availability  string     `yaml:"availability"`
	Region        string     `yaml:"region"`
	DataHandling  string     `yaml:"data_handling"`
	Pricing       docPricing `yaml:"pricing"`
	Deployments   []string   `yaml:"deployments"`
}

// docPricing carries per-million rates as INTEGER minor units.
type docPricing struct {
	Version               string `yaml:"version"`
	Currency              string `yaml:"currency"`
	InputPerMillion       int64  `yaml:"input_per_million"`
	OutputPerMillion      int64  `yaml:"output_per_million"`
	CachedInputPerMillion int64  `yaml:"cached_input_per_million"`
	ReasoningPerMillion   int64  `yaml:"reasoning_per_million"`
}

// Decode parses catalog bytes into a validated snapshot.
//
// It performs only WIRE-level checks — the document is well-formed, its schema
// version matches, and every enum string names a known member. Everything that
// is a DOMAIN rule (context window positive, GA models have deployments, no
// duplicate IDs, no mixed pricing currencies) is left to model.NewCatalog, whose
// validation is already total. Re-checking those here would duplicate the
// invariants in a second place that could drift from the first.
//
// Decoding is deterministic: the document's model order is normalized by sorting
// on model ID before construction, so two byte-identical documents always
// produce an identical snapshot regardless of authoring order, and no map is
// ever iterated ([ADR-0000 P9]).
func Decode(data []byte) (model.Catalog, error) {
	var doc document
	// Decoding is STRICT (KnownFields): an unrecognized field is an error rather
	// than being silently dropped. A typo'd field name in reference data that
	// silently defaults is exactly how a catalog becomes confidently wrong while
	// looking fine ([14 Q1] — the failure nothing else detects).
	if err := strictUnmarshal(data, &doc); err != nil {
		return model.Catalog{}, err
	}

	if doc.SchemaVersion != SchemaVersion {
		return model.Catalog{}, perr.New(perr.Invalid, "CATALOG_SCHEMA_VERSION_MISMATCH",
			perr.I("want", itoa(SchemaVersion)), perr.I("got", itoa(doc.SchemaVersion)))
	}

	entries := make([]model.ModelInfo, 0, len(doc.Models))
	for _, m := range doc.Models {
		caps, err := decodeCapabilities(m.Capabilities, m.ID)
		if err != nil {
			return model.Catalog{}, err
		}
		availability, err := decodeAvailability(m.Availability, m.ID)
		if err != nil {
			return model.Catalog{}, err
		}
		pricing, err := decodePricing(m.Pricing, m.ID)
		if err != nil {
			return model.Catalog{}, err
		}
		dataHandling, err := decodeDataHandling(m.DataHandling, m.ID)
		if err != nil {
			return model.Catalog{}, err
		}

		deployments := make([]model.DeploymentID, 0, len(m.Deployments))
		for _, d := range m.Deployments {
			deployments = append(deployments, model.DeploymentID(d))
		}

		entries = append(entries, model.ModelInfo{
			ID:            model.ModelID(m.ID),
			Family:        m.Family,
			Version:       m.Version,
			Capabilities:  caps,
			ContextWindow: m.ContextWindow,
			MaxOutput:     m.MaxOutput,
			Tokenizer:     m.Tokenizer,
			Pricing:       pricing,
			QualityTier:   model.QualityTier(m.QualityTier),
			Availability:  availability,
			Region:        m.Region,
			DataHandling:  dataHandling,
			Deployments:   deployments,
		})
	}

	// Normalize authoring order so the snapshot is a pure function of the
	// document's CONTENT, not of how it was written.
	sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })

	// Domain validation is total and lives in one place; this is where a catalog
	// with an invalid entry is rejected.
	return model.NewCatalog(doc.Version, entries)
}

// strictUnmarshal decodes YAML, rejecting any field the document declares that
// the schema does not know.
func strictUnmarshal(data []byte, out *document) error {
	if len(data) == 0 {
		return perr.New(perr.Invalid, "CATALOG_EMPTY")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(out); err != nil {
		// The parser's message may quote document content, so it is an INTERNAL
		// detail, never a tenant-facing one ([A7 §3.8]).
		return perr.New(perr.Invalid, "CATALOG_MALFORMED", perr.I("origin", err.Error()))
	}
	return nil
}

// itoa renders an int for an error attribute.
func itoa(n int) string { return strconv.Itoa(n) }

// decodeCapabilities maps capability strings onto the closed capability set. An
// unknown capability is an ERROR, not a skipped entry: silently dropping one
// would make a model advertise less than its catalog claims, and routing would
// then reject requests the model can actually serve.
func decodeCapabilities(names []string, modelID string) (model.CapabilitySet, error) {
	caps := make([]model.Capability, 0, len(names))
	for _, n := range names {
		c, ok := knownCapability(n)
		if !ok {
			return model.CapabilitySet{}, perr.New(perr.Invalid, "CATALOG_UNKNOWN_CAPABILITY",
				perr.I("model_id", modelID), perr.I("capability", n))
		}
		caps = append(caps, c)
	}
	return model.NewCapabilitySet(caps...), nil
}

// knownCapability resolves a capability name against the closed set ([14 §3.3]).
// A switch rather than a map: the compiler then flags nothing silently, the
// lookup is order-free, and the closed set is visible in one place.
func knownCapability(n string) (model.Capability, bool) {
	switch model.Capability(n) {
	case model.CapStreaming:
		return model.CapStreaming, true
	case model.CapVision:
		return model.CapVision, true
	case model.CapAudioInput:
		return model.CapAudioInput, true
	case model.CapAudioOutput:
		return model.CapAudioOutput, true
	case model.CapToolCalling:
		return model.CapToolCalling, true
	case model.CapParallelToolCalls:
		return model.CapParallelToolCalls, true
	case model.CapStructuredOutput:
		return model.CapStructuredOutput, true
	case model.CapJSONMode:
		return model.CapJSONMode, true
	case model.CapGrammarConstraints:
		return model.CapGrammarConstraints, true
	case model.CapReasoningEffort:
		return model.CapReasoningEffort, true
	case model.CapPromptCaching:
		return model.CapPromptCaching, true
	case model.CapBatch:
		return model.CapBatch, true
	default:
		return "", false
	}
}

// decodeAvailability maps the availability string onto the closed set. An empty
// value is NOT defaulted to generally-available: defaulting would let a preview
// or deprecated model be routed as GA because a field was omitted.
func decodeAvailability(s, modelID string) (model.Availability, error) {
	switch model.Availability(s) {
	case model.AvailabilityGA:
		return model.AvailabilityGA, nil
	case model.AvailabilityPreview:
		return model.AvailabilityPreview, nil
	case model.AvailabilityDeprecated:
		return model.AvailabilityDeprecated, nil
	case model.AvailabilityRetired:
		return model.AvailabilityRetired, nil
	default:
		return "", perr.New(perr.Invalid, "CATALOG_UNKNOWN_AVAILABILITY",
			perr.I("model_id", modelID), perr.I("availability", s))
	}
}

// decodeDataHandling maps the data-handling posture onto its closed set ([14
// §3.3 data_handling]). An empty value is legitimate — it means unconstrained —
// unlike availability, where a default would misreport a model's lifecycle.
func decodeDataHandling(s, modelID string) (model.DataHandling, error) {
	switch model.DataHandling(s) {
	case model.DataHandlingUnspecified:
		return model.DataHandlingUnspecified, nil
	case model.DataHandlingNoRetention:
		return model.DataHandlingNoRetention, nil
	case model.DataHandlingNoTraining:
		return model.DataHandlingNoTraining, nil
	default:
		return "", perr.New(perr.Invalid, "CATALOG_UNKNOWN_DATA_HANDLING",
			perr.I("model_id", modelID), perr.I("data_handling", s))
	}
}

// decodePricing builds the per-million rate block. Rates are authored as INTEGER
// minor units (e.g. cents) per million tokens — never as a decimal — because a
// float rate would reintroduce exactly the rounding the money package exists to
// prevent, and a cost figure derived from it could not be reconciled against a
// provider invoice ([14 §3.9]).
func decodePricing(p docPricing, modelID string) (model.Pricing, error) {
	if p.Currency == "" {
		// A rate without a currency is not a price. Only a fully-zero pricing block
		// (a model whose rates are not published) may omit it.
		if p.InputPerMillion == 0 && p.OutputPerMillion == 0 &&
			p.CachedInputPerMillion == 0 && p.ReasoningPerMillion == 0 {
			return model.Pricing{Version: p.Version}, nil
		}
		return model.Pricing{}, perr.New(perr.Invalid, "CATALOG_PRICING_CURRENCY_REQUIRED",
			perr.I("model_id", modelID))
	}

	input, err := amount(p.Currency, p.InputPerMillion, modelID)
	if err != nil {
		return model.Pricing{}, err
	}
	output, err := amount(p.Currency, p.OutputPerMillion, modelID)
	if err != nil {
		return model.Pricing{}, err
	}
	cached, err := amount(p.Currency, p.CachedInputPerMillion, modelID)
	if err != nil {
		return model.Pricing{}, err
	}
	reasoning, err := amount(p.Currency, p.ReasoningPerMillion, modelID)
	if err != nil {
		return model.Pricing{}, err
	}

	return model.Pricing{
		Version:               p.Version,
		InputPerMillion:       input,
		OutputPerMillion:      output,
		CachedInputPerMillion: cached,
		ReasoningPerMillion:   reasoning,
	}, nil
}

// amount builds one money value, translating a construction failure into a
// catalog error naming the offending model.
func amount(currency string, minor int64, modelID string) (money.Amount, error) {
	a, err := money.New(currency, minor)
	if err != nil {
		return money.Amount{}, perr.New(perr.Invalid, "CATALOG_PRICING_INVALID",
			perr.I("model_id", modelID), perr.I("currency", currency))
	}
	return a, nil
}
