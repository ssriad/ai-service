// Package model provides the selector and embedder interfaces plus the
// deterministic implementations used for harness calibration.
//
// Calibration runs offline (A8 §5, SPIKE-01 §18.3): a deterministic embedder
// and a rule-based selector make harness defects reproducible, which is what
// lets M7 be driven to zero before any real domain data is spent.
package model

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"strings"

	"descriptorspike/internal/catalogue"
)

// Selector is the model under test.
type Selector interface {
	Select(ctx context.Context, prompt string) (string, error)
	Name() string
}

// ---------------------------------------------------------------------------
// Deterministic embedder — calibration and offline runs
// ---------------------------------------------------------------------------

// HashEmbedder produces stable, meaningless vectors from token hashes. Useful
// precisely because it is meaningless: retrieval MECHANICS (filtering,
// ordering, handle allocation, scoring) are exercised without a network call
// or a cent of spend. Retrieval QUALITY needs a real embedder.
type HashEmbedder struct{ Dim int }

func (h HashEmbedder) Name() string { return "hash-deterministic" }

func (h HashEmbedder) Embed(texts []string) ([][]float32, error) {
	dim := h.Dim
	if dim == 0 {
		dim = 256
	}
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, dim)
		for _, tok := range tokenize(t) {
			sum := sha256.Sum256([]byte(tok))
			idx := int(binary.BigEndian.Uint32(sum[0:4])) % dim
			if idx < 0 {
				idx += dim
			}
			sign := float32(1)
			if sum[4]%2 == 1 {
				sign = -1
			}
			v[idx] += sign
		}
		out[i] = v
	}
	return out, nil
}

func tokenize(s string) []string {
	s = strings.ToLower(s)
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9')
	})
	out := fields[:0]
	for _, f := range fields {
		if len(f) > 2 {
			out = append(out, f)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Deterministic selector — calibration only
// ---------------------------------------------------------------------------

// RankSelector always picks the top-ranked candidate. It is not a model and
// makes no judgement; it exists to prove the harness end to end — prompt
// rendering, M7 scanning, parsing, and scoring — with zero non-determinism.
//
// Any M7 violation observed under RankSelector is unambiguously a harness
// defect, which is exactly why calibration uses it (SPIKE-01 §18.3).
type RankSelector struct {
	Candidates func() []catalogue.Candidate
	SayNoneOn  func(prompt string) bool
}

func (r RankSelector) Name() string { return "rank-deterministic" }

func (r RankSelector) Select(_ context.Context, prompt string) (string, error) {
	if r.SayNoneOn != nil && r.SayNoneOn(prompt) {
		return "NONE", nil
	}
	cands := r.Candidates()
	if len(cands) == 0 {
		return "NONE", nil
	}
	var b strings.Builder
	for i, c := range cands {
		if i >= 3 {
			break
		}
		b.WriteString("[")
		b.WriteString(c.Handle)
		b.WriteString("]\n")
	}
	return b.String(), nil
}

// ---------------------------------------------------------------------------
// Provider-backed selector — real evaluation
// ---------------------------------------------------------------------------

// HTTPSelector is the shape a real provider adapter takes. It is deliberately
// minimal: the spike harness is not the platform gateway (14/15), and coupling
// it to one would make the spike depend on unbuilt code.
//
// Two implementations are needed for SPIKE-01 §8.3's two-provider requirement.
type HTTPSelector struct {
	ModelName string
	Complete  func(ctx context.Context, prompt string) (string, error)
}

func (h HTTPSelector) Name() string { return h.ModelName }

func (h HTTPSelector) Select(ctx context.Context, prompt string) (string, error) {
	return h.Complete(ctx, prompt)
}
