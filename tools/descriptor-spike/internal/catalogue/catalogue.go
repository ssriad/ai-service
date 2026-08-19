// Package catalogue implements A6 §8's selection path: structural filtering,
// semantic ranking, and opaque-handle allocation.
//
// The handle mechanism is what makes SPIKE-01's M7 metric structural rather
// than aspirational: a model that is never shown an identifier cannot emit one.
package catalogue

import (
	"crypto/rand"
	"encoding/hex"
	"math"
	"sort"
	"strings"

	"descriptorspike/internal/descriptor"
)

// Embedder produces a vector for a text. Implementations: a deterministic
// hash embedder for calibration and offline runs, and a provider-backed one
// for real evaluation (A8 §9).
type Embedder interface {
	Embed(texts []string) ([][]float32, error)
	Name() string
}

// Requirement is what the planner asks for. It is deliberately shaped like a
// query, not an identifier: a Requirement that can match exactly one
// capability is a name in disguise (A6 §4.1).
type Requirement struct {
	Query           string // the goal text, or a derived query
	Actions         []descriptor.Action
	SideEffectMax   descriptor.SideEffectClass // "" = unconstrained
	RequiredSymbols []string                   // must be in Produces
	Domain          string                     // "" = all domains (merged catalogue)
}

// Ablation controls which schema features participate, per SPIKE-01 §10.
// One code path, five variants — copies would not be comparable.
type Ablation struct {
	Name               string
	NoDisambiguation   bool // A1
	NoEffects          bool // A2
	NoExamples         bool // A3
	FreeTextOnly       bool // A4 — no action/object/effects; description only
	NoStructuralFilter bool // A5
}

var AblationFull = Ablation{Name: "full"}

var AllAblations = []Ablation{
	AblationFull,
	{Name: "A1_no_disambiguation", NoDisambiguation: true},
	{Name: "A2_no_effects", NoEffects: true},
	{Name: "A3_no_examples", NoExamples: true},
	{Name: "A4_free_text_only", FreeTextOnly: true, NoEffects: true, NoDisambiguation: true, NoStructuralFilter: true},
	{Name: "A5_no_structural_filter", NoStructuralFilter: true},
}

// Candidate is a ranked descriptor with its opaque handle.
type Candidate struct {
	Handle     string // per-request, meaningless outside it
	Descriptor descriptor.Descriptor
	Score      float64
	Rank       int
}

// Catalogue is an indexed descriptor set.
type Catalogue struct {
	descriptors []descriptor.Descriptor
	vectors     map[string][]float32 // descriptor ID -> embedding
	embedder    Embedder
	ablation    Ablation
}

// New indexes a descriptor set under one ablation. Embeddings are computed
// once at index time, not per query (A6 §3.3.3).
func New(ds []descriptor.Descriptor, e Embedder, ab Ablation) (*Catalogue, error) {
	c := &Catalogue{
		descriptors: ds,
		vectors:     make(map[string][]float32, len(ds)),
		embedder:    e,
		ablation:    ab,
	}

	texts := make([]string, len(ds))
	for i, d := range ds {
		if ab.FreeTextOnly {
			// A4: a single paragraph, as if the schema were just prose.
			texts[i] = d.Description
			continue
		}
		texts[i] = d.EmbeddingText(!ab.NoDisambiguation, !ab.NoExamples)
	}

	vecs, err := e.Embed(texts)
	if err != nil {
		return nil, err
	}
	for i, d := range ds {
		c.vectors[d.ID] = vecs[i]
	}
	return c, nil
}

// Resolve runs A6 §8's path: authorization and structural filtering, then
// semantic ranking, then handle allocation. Handles are fresh per call.
func (c *Catalogue) Resolve(req Requirement, topN int) ([]Candidate, error) {
	pool := c.descriptors

	if !c.ablation.NoStructuralFilter {
		pool = c.structuralFilter(pool, req)
	} else if req.Domain != "" {
		// Domain scoping is not a schema feature; it is catalogue selection,
		// so it survives the A5 ablation.
		pool = filterDomain(pool, req.Domain)
	}

	if len(pool) == 0 {
		return nil, nil
	}

	qv, err := c.embedder.Embed([]string{req.Query})
	if err != nil {
		return nil, err
	}

	scored := make([]Candidate, 0, len(pool))
	for _, d := range pool {
		scored = append(scored, Candidate{
			Descriptor: d,
			Score:      cosine(qv[0], c.vectors[d.ID]),
		})
	}

	// Deterministic: score desc, then ID asc as a total tiebreak, so two runs
	// over the same index produce identical ordering.
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].Score != scored[j].Score {
			return scored[i].Score > scored[j].Score
		}
		return scored[i].Descriptor.ID < scored[j].Descriptor.ID
	})

	if topN > 0 && len(scored) > topN {
		scored = scored[:topN]
	}
	for i := range scored {
		scored[i].Rank = i + 1
		scored[i].Handle = newHandle()
	}
	return scored, nil
}

func (c *Catalogue) structuralFilter(pool []descriptor.Descriptor, req Requirement) []descriptor.Descriptor {
	out := make([]descriptor.Descriptor, 0, len(pool))
	for _, d := range pool {
		if req.Domain != "" && d.Domain != req.Domain {
			continue
		}
		if len(req.Actions) > 0 && !containsAction(req.Actions, d.Action) {
			continue
		}
		if req.SideEffectMax != "" && sideEffectRank(d.SideEffectClass) > sideEffectRank(req.SideEffectMax) {
			continue
		}
		if !c.ablation.NoEffects && len(req.RequiredSymbols) > 0 {
			if !producesAll(d, req.RequiredSymbols) {
				continue
			}
		}
		out = append(out, d)
	}
	return out
}

// Chain performs backward symbolic chaining over opaque symbols (A6 §3.2).
// The platform matches strings; it never interprets them. Returns an ordered
// chain whose last element produces the goal symbol, or nil.
func (c *Catalogue) Chain(goalSymbol string, maxDepth int) []descriptor.Descriptor {
	if c.ablation.NoEffects {
		return nil
	}
	available := map[string]bool{}
	var chain []descriptor.Descriptor
	target := []string{goalSymbol}

	for depth := 0; depth < maxDepth && len(target) > 0; depth++ {
		var next []string
		progressed := false
		for _, sym := range target {
			if available[sym] {
				continue
			}
			producer := c.findProducer(sym, chain)
			if producer == nil {
				continue
			}
			chain = append([]descriptor.Descriptor{*producer}, chain...)
			available[sym] = true
			next = append(next, producer.Effects.Requires...)
			progressed = true
		}
		if !progressed {
			break
		}
		target = next
	}
	if len(chain) == 0 {
		return nil
	}
	return chain
}

func (c *Catalogue) findProducer(symbol string, exclude []descriptor.Descriptor) *descriptor.Descriptor {
	excluded := map[string]bool{}
	for _, d := range exclude {
		excluded[d.ID] = true
	}
	// Stable order so chaining is deterministic.
	sorted := append([]descriptor.Descriptor{}, c.descriptors...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	for i := range sorted {
		if excluded[sorted[i].ID] {
			continue
		}
		for _, p := range sorted[i].Effects.Produces {
			if p == symbol {
				return &sorted[i]
			}
		}
	}
	return nil
}

// Descriptors returns the indexed set (for M7 scanning).
func (c *Catalogue) Descriptors() []descriptor.Descriptor { return c.descriptors }

// ---------------------------------------------------------------------------

// newHandle allocates an opaque, per-request token. It carries no information
// about the capability it stands for — that is the entire point.
func newHandle() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic("spike: entropy unavailable: " + err.Error())
	}
	return "h_" + hex.EncodeToString(b)
}

func cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

func containsAction(as []descriptor.Action, a descriptor.Action) bool {
	for _, x := range as {
		if x == a {
			return true
		}
	}
	return false
}

func producesAll(d descriptor.Descriptor, syms []string) bool {
	have := map[string]bool{}
	for _, p := range d.Effects.Produces {
		have[p] = true
	}
	for _, s := range syms {
		if !have[s] {
			return false
		}
	}
	return true
}

func filterDomain(ds []descriptor.Descriptor, domain string) []descriptor.Descriptor {
	out := make([]descriptor.Descriptor, 0, len(ds))
	for _, d := range ds {
		if d.Domain == domain {
			out = append(out, d)
		}
	}
	return out
}

func sideEffectRank(s descriptor.SideEffectClass) int {
	switch s {
	case descriptor.SideEffectRead:
		return 0
	case descriptor.SideEffectWrite:
		return 1
	case descriptor.SideEffectExternalEffect:
		return 2
	case descriptor.SideEffectDestructive:
		return 3
	}
	return 99
}

// SplitDomains groups a catalogue by domain, for the single-domain condition.
func SplitDomains(ds []descriptor.Descriptor) map[string][]descriptor.Descriptor {
	out := map[string][]descriptor.Descriptor{}
	for _, d := range ds {
		out[d.Domain] = append(out[d.Domain], d)
	}
	for k := range out {
		sort.SliceStable(out[k], func(i, j int) bool { return out[k][i].ID < out[k][j].ID })
	}
	return out
}

// DomainOf resolves a handle back to its descriptor's domain. Used only by the
// scorer, never by anything that constructs a prompt.
func DomainOf(cands []Candidate, handle string) string {
	for _, c := range cands {
		if c.Handle == handle {
			return c.Descriptor.Domain
		}
	}
	return ""
}

// IDOf resolves a handle to a capability ID. Scorer-only, for the same reason.
func IDOf(cands []Candidate, handle string) string {
	for _, c := range cands {
		if c.Handle == handle {
			return c.Descriptor.ID
		}
	}
	return ""
}

// KnownHandle reports whether a handle was actually presented. A model
// returning an unknown handle is fabricating, which M7 counts.
func KnownHandle(cands []Candidate, handle string) bool {
	return IDOf(cands, handle) != ""
}

func init() {
	// Guard against a refactor that makes handles derivable from the ID.
	// If this ever fires, M7's structural guarantee has been lost.
	h1, h2 := newHandle(), newHandle()
	if h1 == h2 || !strings.HasPrefix(h1, "h_") {
		panic("spike: handle allocation is not opaque and unique")
	}
}
