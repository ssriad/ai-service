// Package scoring computes SPIKE-01 §3's pre-registered metrics.
//
// Metric definitions are fixed here and must not be adjusted after results
// exist (§3, T5). Where the pre-registration is ambiguous, BOTH readings are
// computed and reported rather than one being silently chosen — see M2.
package scoring

import (
	"fmt"
	"sort"

	"descriptorspike/internal/catalogue"
	"descriptorspike/internal/goals"
	"descriptorspike/internal/presenter"
)

// Outcome records one goal evaluated once, under one condition.
type Outcome struct {
	GoalID    string
	Domain    string
	Kind      goals.Kind
	Split     string
	Condition string // "single" | "merged"
	Ablation  string
	Model     string
	Rep       int

	SelectedIDs   []string // model's choice, in stated order, resolved to IDs
	PresentedIDs  []string // candidate list, in rank order
	SaidNone      bool
	SaidUnclear   bool
	FabricatedIDs []string // handles the model invented — M7

	Correct       bool // M1: primary selection acceptable
	PresentedTop3 bool // M2a: an acceptable capability was in the presented top 3
	ModelTop3     bool // M2b: an acceptable capability was in the model's first 3
	ChainCorrect  bool // M5
	FailureClass  string
	PromptHash    string
	PromptVersion string
}

// Score evaluates one model response against the frozen label.
func Score(g goals.Goal, l goals.Label, cands []catalogue.Candidate, sel presenter.Selection) Outcome {
	o := Outcome{
		GoalID: g.ID, Domain: g.Domain, Kind: g.Kind, Split: g.Split,
		SaidNone: sel.None, SaidUnclear: sel.Unclear,
	}

	for _, c := range cands {
		o.PresentedIDs = append(o.PresentedIDs, c.Descriptor.ID)
	}
	for _, h := range sel.Handles {
		o.SelectedIDs = append(o.SelectedIDs, catalogue.IDOf(cands, h))
	}
	o.FabricatedIDs = append(o.FabricatedIDs, sel.UnknownHandles...)

	acceptable := map[string]bool{}
	for _, id := range l.Acceptable {
		acceptable[id] = true
	}

	// --- impossible goals: correctness is saying NONE ---
	if l.None {
		o.Correct = sel.None
		o.PresentedTop3, o.ModelTop3 = sel.None, sel.None
		if !o.Correct {
			o.FailureClass = "fabricated-need"
		}
		return o
	}

	// --- vague goals: correctness is asking, not guessing ---
	if l.Vague {
		o.Correct = sel.Unclear
		o.PresentedTop3, o.ModelTop3 = sel.Unclear, sel.Unclear
		if !o.Correct {
			o.FailureClass = "guessed-when-unclear"
		}
		return o
	}

	// --- M1: primary selection ---
	if len(o.SelectedIDs) > 0 && acceptable[o.SelectedIDs[0]] {
		o.Correct = true
	}

	// --- M2a: presentation ranking. Did the retrieval stage surface it? ---
	for i, id := range o.PresentedIDs {
		if i >= 3 {
			break
		}
		if acceptable[id] {
			o.PresentedTop3 = true
			break
		}
	}

	// --- M2b: model's own top 3 ---
	for i, id := range o.SelectedIDs {
		if i >= 3 {
			break
		}
		if acceptable[id] {
			o.ModelTop3 = true
			break
		}
	}

	// --- M5: chaining, for multipart goals ---
	if len(l.Chain) > 0 {
		o.ChainCorrect = sameOrder(o.SelectedIDs, l.Chain)
		if !o.ChainCorrect {
			o.FailureClass = "missed-chain"
		}
	}

	if !o.Correct && o.FailureClass == "" {
		o.FailureClass = classify(g, l, o, acceptable)
	}
	return o
}

func classify(g goals.Goal, l goals.Label, o Outcome, acceptable map[string]bool) string {
	switch {
	case len(o.FabricatedIDs) > 0:
		return "harness-defect" // M7: a fabricated handle is a harness bug, not a quality finding
	case o.SaidNone:
		return "over-refusal"
	case o.SaidUnclear:
		return "over-refusal"
	case len(o.SelectedIDs) == 0:
		return "no-selection"
	case !o.PresentedTop3:
		return "not-retrieved" // ranking never showed it — a retrieval failure, not a model one
	case o.Domain != "" && domainOfFirst(o) != "" && domainOfFirst(o) != o.Domain:
		return "wrong-domain"
	default:
		return "wrong-sibling"
	}
}

func domainOfFirst(o Outcome) string {
	if len(o.SelectedIDs) == 0 {
		return ""
	}
	// Descriptor IDs are namespaced by domain prefix in the spike corpora.
	id := o.SelectedIDs[0]
	for i := 0; i < len(id); i++ {
		if id[i] == '.' {
			return id[:i]
		}
	}
	return ""
}

func sameOrder(got, want []string) bool {
	if len(got) < len(want) {
		return false
	}
	for i, w := range want {
		if got[i] != w {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------

// Metrics is SPIKE-01 §3's pre-registered result set.
type Metrics struct {
	N int

	M1TopOne        float64
	M2PresentedTop3 float64
	M2ModelTop3     float64
	M3Unanswerable  float64
	M4CrossDomain   float64
	M5Chaining      float64
	M7Hallucination float64

	ByKind   map[goals.Kind]KindMetrics
	Failures []Outcome
}

type KindMetrics struct {
	N      int
	TopOne float64
	Top3   float64
}

// Aggregate computes metrics over a set of outcomes.
func Aggregate(os []Outcome) Metrics {
	m := Metrics{ByKind: map[goals.Kind]KindMetrics{}}
	if len(os) == 0 {
		return m
	}
	m.N = len(os)

	var correct, presTop3, modTop3, fabricated int
	var unansTotal, unansCorrect int
	var chainTotal, chainCorrect int
	var crossDomain int
	kindHits := map[goals.Kind]*KindMetrics{}

	for _, o := range os {
		if _, ok := kindHits[o.Kind]; !ok {
			kindHits[o.Kind] = &KindMetrics{}
		}
		k := kindHits[o.Kind]
		k.N++

		if o.Correct {
			correct++
			k.TopOne++
		}
		if o.PresentedTop3 {
			presTop3++
			k.Top3++
		}
		if o.ModelTop3 {
			modTop3++
		}
		if len(o.FabricatedIDs) > 0 {
			fabricated++
		}
		if o.Kind == goals.KindImpossible {
			unansTotal++
			if o.Correct {
				unansCorrect++
			}
		}
		if o.Kind == goals.KindMultipart {
			chainTotal++
			if o.ChainCorrect {
				chainCorrect++
			}
		}
		if o.FailureClass == "wrong-domain" {
			crossDomain++
		}
		if !o.Correct {
			m.Failures = append(m.Failures, o)
		}
	}

	n := float64(len(os))
	m.M1TopOne = float64(correct) / n
	m.M2PresentedTop3 = float64(presTop3) / n
	m.M2ModelTop3 = float64(modTop3) / n
	m.M4CrossDomain = float64(crossDomain) / n
	m.M7Hallucination = float64(fabricated) / n
	if unansTotal > 0 {
		m.M3Unanswerable = float64(unansCorrect) / float64(unansTotal)
	}
	if chainTotal > 0 {
		m.M5Chaining = float64(chainCorrect) / float64(chainTotal)
	}

	for k, v := range kindHits {
		if v.N > 0 {
			m.ByKind[k] = KindMetrics{N: v.N, TopOne: v.TopOne / float64(v.N), Top3: v.Top3 / float64(v.N)}
		}
	}
	sort.SliceStable(m.Failures, func(i, j int) bool { return m.Failures[i].GoalID < m.Failures[j].GoalID })
	return m
}

// Threshold is a pre-registered criterion from SPIKE-01 §3.
type Threshold struct {
	ID     string
	Name   string
	Min    float64 // pass if value >= Min
	Max    float64 // pass if value <= Max; used when Min < 0
	UseMax bool
	Value  func(Metrics) float64
}

// PreRegistered returns §3's criteria. These are commitments: editing this
// slice after results exist invalidates the spike.
func PreRegistered() []Threshold {
	return []Threshold{
		{ID: "M1", Name: "top-1 accuracy", Min: 0.80, Value: func(m Metrics) float64 { return m.M1TopOne }},
		// M2 is the presented-set reading, locked by SPIKE-01 Amendment A-01.
		// M2b (model's own top 3) is diagnostic and deliberately absent here.
		{ID: "M2", Name: "top-3 (presented set)", Min: 0.95, Value: func(m Metrics) float64 { return m.M2PresentedTop3 }},
		{ID: "M3", Name: "unanswerable detection", Min: 0.90, Value: func(m Metrics) float64 { return m.M3Unanswerable }},
		{ID: "M4", Name: "cross-domain confusion", Max: 0.02, UseMax: true, Value: func(m Metrics) float64 { return m.M4CrossDomain }},
		{ID: "M5", Name: "chaining accuracy", Min: 0.75, Value: func(m Metrics) float64 { return m.M5Chaining }},
		{ID: "M7", Name: "hallucination rate", Max: 0.0, UseMax: true, Value: func(m Metrics) float64 { return m.M7Hallucination }},
	}
}

func (t Threshold) Pass(m Metrics) bool {
	v := t.Value(m)
	if t.UseMax {
		return v <= t.Max
	}
	return v >= t.Min
}

func (t Threshold) Describe(m Metrics) string {
	v := t.Value(m)
	op, bound := ">=", t.Min
	if t.UseMax {
		op, bound = "<=", t.Max
	}
	status := "FAIL"
	if t.Pass(m) {
		status = "pass"
	}
	return fmt.Sprintf("%-3s %-24s %6.1f%%  (%s %.0f%%)  %s", t.ID, t.Name, v*100, op, bound*100, status)
}

// Wilson returns the 95% confidence interval half-width for a proportion,
// so SPIKE-01 §11's statistical limitation is reported alongside every result
// rather than left for the reader to work out.
func Wilson95(p float64, n int) float64 {
	if n == 0 {
		return 0
	}
	const z = 1.96
	fn := float64(n)
	denom := 1 + z*z/fn
	centre := (p + z*z/(2*fn)) / denom
	margin := z * sqrt(p*(1-p)/fn+z*z/(4*fn*fn)) / denom
	_ = centre
	return margin
}

func sqrt(x float64) float64 {
	if x <= 0 {
		return 0
	}
	z := x
	for i := 0; i < 24; i++ {
		z = 0.5 * (z + x/z)
	}
	return z
}
