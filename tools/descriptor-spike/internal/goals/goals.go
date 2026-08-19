// Package goals loads the request set and its frozen ground-truth labels.
//
// Goals and labels are authored separately from descriptors (SPIKE-01 §5) and
// hashed before any run (§7.4), so a post-hoc edit is detectable.
package goals

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
)

// Kind is the required distribution from SPIKE-01 §7.2.
type Kind string

const (
	KindStraightforward Kind = "straightforward"
	KindConfusable      Kind = "confusable"
	KindMultipart       Kind = "multipart"
	KindImpossible      Kind = "impossible"
	KindVague           Kind = "vague"
)

var AllKinds = []Kind{KindStraightforward, KindConfusable, KindMultipart, KindImpossible, KindVague}

// RequiredMix per 100 goals (SPIKE-01 §7.2). Checked at load: a set that
// drifts from the declared distribution would quietly change what is measured.
var RequiredMix = map[Kind]int{
	KindStraightforward: 35,
	KindConfusable:      25,
	KindMultipart:       20,
	KindImpossible:      15,
	KindVague:           5,
}

type Goal struct {
	ID     string `yaml:"id" json:"id"`
	Domain string `yaml:"-" json:"domain"`
	Kind   Kind   `yaml:"kind" json:"kind"`
	Text   string `yaml:"text" json:"text"`
	Note   string `yaml:"note,omitempty" json:"note,omitempty"`
	Split  string `yaml:"-" json:"split"` // dev | holdout
}

// Label is the frozen ground truth. Acceptable holds every capability that
// would genuinely satisfy the goal — allowing a set rather than one answer
// stops a correct-but-unlisted choice from scoring as a schema failure
// (SPIKE-01 §7.3).
type Label struct {
	GoalID     string   `yaml:"goal_id" json:"goal_id"`
	Acceptable []string `yaml:"acceptable" json:"acceptable"`
	Preferred  string   `yaml:"preferred,omitempty" json:"preferred,omitempty"`
	Chain      []string `yaml:"chain,omitempty" json:"chain,omitempty"` // ordered, for multipart
	None       bool     `yaml:"none,omitempty" json:"none,omitempty"`
	Vague      bool     `yaml:"vague,omitempty" json:"vague,omitempty"`
}

type Set struct {
	Domain string
	Goals  []Goal
	Labels map[string]Label
}

// ValidateMix reports drift from the declared distribution. Returned as
// findings rather than an error: a pilot set of 20 is legitimate, and the
// operator should see the drift rather than be blocked by it.
func (s Set) ValidateMix() []string {
	var out []string
	counts := map[Kind]int{}
	for _, g := range s.Goals {
		counts[g.Kind]++
	}
	total := len(s.Goals)
	if total != 100 {
		out = append(out, fmt.Sprintf("%s: %d goals, pre-registration specifies 100", s.Domain, total))
	}
	for _, k := range AllKinds {
		want := RequiredMix[k]
		if total != 100 {
			want = want * total / 100
		}
		if counts[k] != want {
			out = append(out, fmt.Sprintf("%s: %d %s goals, expected %d", s.Domain, counts[k], k, want))
		}
	}
	for _, g := range s.Goals {
		if _, ok := s.Labels[g.ID]; !ok {
			out = append(out, fmt.Sprintf("%s: goal %s has no label", s.Domain, g.ID))
		}
	}
	return out
}

// Stratify assigns dev/holdout deterministically, preserving the kind mix in
// both splits (SPIKE-01 §4.1). Deterministic so the split cannot be reshuffled
// until it flatters a result.
func (s *Set) Stratify(devPerHundred int) {
	byKind := map[Kind][]int{}
	for i, g := range s.Goals {
		byKind[g.Kind] = append(byKind[g.Kind], i)
	}
	for _, k := range AllKinds {
		idx := byKind[k]
		sort.Slice(idx, func(a, b int) bool { return s.Goals[idx[a]].ID < s.Goals[idx[b]].ID })
		devCount := len(idx) * devPerHundred / 100
		// With small corpora integer division sends every goal to holdout,
		// leaving no dev split for harness work. Guarantee one where the kind
		// has enough goals to spare it. Real 100-goal sets are unaffected.
		if devCount == 0 && len(idx) >= 2 && devPerHundred > 0 {
			devCount = 1
		}
		for n, i := range idx {
			if n < devCount {
				s.Goals[i].Split = "dev"
			} else {
				s.Goals[i].Split = "holdout"
			}
		}
	}
}

// Fingerprint hashes goals and labels together for the provenance block.
func (s Set) Fingerprint() string {
	ids := make([]string, 0, len(s.Goals))
	byID := map[string]Goal{}
	for _, g := range s.Goals {
		ids = append(ids, g.ID)
		byID[g.ID] = g
	}
	sort.Strings(ids)

	h := sha256.New()
	for _, id := range ids {
		g := byID[id]
		l := s.Labels[id]
		fmt.Fprintf(h, "%s|%s|%s|%v|%s|%v|%v|%v\n",
			g.ID, g.Kind, g.Text, l.Acceptable, l.Preferred, l.Chain, l.None, l.Vague)
	}
	return hex.EncodeToString(h.Sum(nil))
}
