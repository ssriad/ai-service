package report

import (
	"fmt"
	"io"
	"sort"
	"time"

	"descriptorspike/internal/goals"
	"descriptorspike/internal/scoring"
)

// Provenance is SPIKE-01 §9's provenance block. It exists so a post-hoc edit
// to descriptors, goals, or labels is detectable rather than invisible.
type Provenance struct {
	DescriptorsHash string
	GoalsHash       string
	HarnessVersion  string
	PromptVersion   string
	Embedder        string
	Model           string
	Condition       string
	Ablation        string
	Split           string
	HoldoutRuns     int
	GeneratedAt     time.Time
}

// Render writes the §9 results template.
func Render(w io.Writer, p Provenance, m scoring.Metrics, mixWarnings []string) {
	fmt.Fprintf(w, "# SPIKE-01 Results\n\n")

	fmt.Fprintf(w, "## Provenance\n\n")
	fmt.Fprintf(w, "| Field | Value |\n|---|---|\n")
	fmt.Fprintf(w, "| descriptors_hash | `%s` |\n", short(p.DescriptorsHash))
	fmt.Fprintf(w, "| goals_hash | `%s` |\n", short(p.GoalsHash))
	fmt.Fprintf(w, "| harness_version | %s |\n", p.HarnessVersion)
	fmt.Fprintf(w, "| prompt_version | %s |\n", p.PromptVersion)
	fmt.Fprintf(w, "| embedder | %s |\n", p.Embedder)
	fmt.Fprintf(w, "| model | %s |\n", p.Model)
	fmt.Fprintf(w, "| condition | %s |\n", p.Condition)
	fmt.Fprintf(w, "| ablation | %s |\n", p.Ablation)
	fmt.Fprintf(w, "| split | %s |\n", p.Split)
	fmt.Fprintf(w, "| **holdout_evaluation_count** | **%d** %s |\n", p.HoldoutRuns, holdoutNote(p))
	fmt.Fprintf(w, "| generated_at | %s |\n\n", p.GeneratedAt.UTC().Format(time.RFC3339))

	if len(mixWarnings) > 0 {
		fmt.Fprintf(w, "> ⚠️ **Goal-set drift from the pre-registered distribution:**\n")
		for _, warn := range mixWarnings {
			fmt.Fprintf(w, "> - %s\n", warn)
		}
		fmt.Fprintf(w, "\n")
	}

	fmt.Fprintf(w, "## Primary metrics\n\n```\n")
	for _, t := range scoring.PreRegistered() {
		fmt.Fprintf(w, "%s\n", t.Describe(m))
	}
	fmt.Fprintf(w, "```\n\n")

	ci := scoring.Wilson95(m.M1TopOne, m.N)
	fmt.Fprintf(w, "**Statistical note.** n=%d; 95%% CI on top-1 ≈ ±%.1f pp. ", m.N, ci*100)
	if m.N < 60 {
		fmt.Fprintf(w, "**Below SPIKE-01 §11's recommended holdout size — the verdict must use "+
			"\"no evidence of fundamental failure\" language, not \"validated\".**\n\n")
	} else {
		fmt.Fprintf(w, "Sufficient for the verdict language in §13.\n\n")
	}

	fmt.Fprintf(w, "## M2 readings\n\n")
	fmt.Fprintf(w, "**M2 = M2a**, locked by SPIKE-01 Amendment A-01. M2b is diagnostic only: "+
		"no threshold, no part in the decision table.\n\n")
	fmt.Fprintf(w, "| Reading | Value | Role |\n|---|---|---|\n")
	fmt.Fprintf(w, "| **M2a** — acceptable capability in the **presented** top 3 | **%.1f%%** | **Pre-registered criterion (≥95%%)** |\n", m.M2PresentedTop3*100)
	fmt.Fprintf(w, "| M2b — acceptable capability in the **model's** first 3 | %.1f%% | Diagnostic only |\n\n", m.M2ModelTop3*100)

	// The interesting divergence, spelled out rather than left to the reader.
	if m.M2PresentedTop3 >= 0.95 && m.M2ModelTop3 < 0.80 {
		fmt.Fprintf(w, "> **Note.** M2a is high and M2b is low: the right capability was **presented "+
			"and not chosen**. That points at descriptor clarity — most likely `disambiguation` "+
			"([A6 §3.4.1]) — rather than at ranking.\n\n")
	} else if m.M2PresentedTop3 < 0.95 {
		fmt.Fprintf(w, "> **Note.** M2a is below threshold: the right capability was often **never "+
			"presented**. That is a retrieval or ranking problem ([08 Q1]), not a descriptor problem.\n\n")
	}

	fmt.Fprintf(w, "## By goal class\n\n| Class | n | Top-1 | Top-3 (presented) |\n|---|---|---|---|\n")
	kinds := make([]goals.Kind, 0, len(m.ByKind))
	for k := range m.ByKind {
		kinds = append(kinds, k)
	}
	sort.Slice(kinds, func(i, j int) bool { return kinds[i] < kinds[j] })
	for _, k := range kinds {
		v := m.ByKind[k]
		fmt.Fprintf(w, "| %s | %d | %.1f%% | %.1f%% |\n", k, v.N, v.TopOne*100, v.Top3*100)
	}
	fmt.Fprintf(w, "\n")

	fmt.Fprintf(w, "## Error analysis — every failure\n\n")
	if len(m.Failures) == 0 {
		fmt.Fprintf(w, "None.\n\n")
	} else {
		fmt.Fprintf(w, "| Goal | Kind | Expected | Selected | Category |\n|---|---|---|---|---|\n")
		for _, f := range m.Failures {
			sel := "—"
			if len(f.SelectedIDs) > 0 {
				sel = f.SelectedIDs[0]
			} else if f.SaidNone {
				sel = "NONE"
			} else if f.SaidUnclear {
				sel = "UNCLEAR"
			}
			exp := "—"
			if len(f.PresentedIDs) > 0 {
				exp = "(see labels)"
			}
			fmt.Fprintf(w, "| %s | %s | %s | %s | %s |\n", f.GoalID, f.Kind, exp, sel, f.FailureClass)
		}
		fmt.Fprintf(w, "\n")
	}

	if m.M7Hallucination > 0 {
		fmt.Fprintf(w, "> 🛑 **M7 is non-zero.** Per SPIKE-01 §3, this is a harness or presentation "+
			"defect, **not a quality finding**. Fix it before interpreting any other metric.\n\n")
	}

	fmt.Fprintf(w, "## Verdict\n\nApply SPIKE-01 §13's table. Do not adjust thresholds.\n")
}

func holdoutNote(p Provenance) string {
	if p.Split != "holdout" {
		return ""
	}
	if p.HoldoutRuns == 1 {
		return "✅"
	}
	return "⚠️ **must be 1 — result downgraded to indicative**"
}

func short(h string) string {
	if len(h) > 16 {
		return h[:16]
	}
	return h
}
