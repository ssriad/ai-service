package catalogue

import (
	"testing"

	"descriptorspike/internal/descriptor"
)

type fixedEmbedder struct{}

func (fixedEmbedder) Name() string { return "fixed" }
func (fixedEmbedder) Embed(ts []string) ([][]float32, error) {
	out := make([][]float32, len(ts))
	for i, t := range ts {
		out[i] = []float32{float32(len(t) % 7), float32(len(t) % 5), 1}
	}
	return out, nil
}

func mk(id, obj string, a descriptor.Action, produces, requires []string) descriptor.Descriptor {
	return descriptor.Descriptor{
		ID: id, Domain: "d", Action: a, Object: obj,
		Summary: "s " + id, Description: "d " + id,
		SideEffectClass: descriptor.SideEffectRead,
		Effects:         descriptor.Effects{Produces: produces, Requires: requires},
	}
}

func TestHandlesAreOpaqueAndUnique(t *testing.T) {
	ds := []descriptor.Descriptor{
		mk("a@1", "d.one", descriptor.ActionRetrieve, []string{"d.one"}, nil),
		mk("b@1", "d.two", descriptor.ActionSearch, []string{"d.two"}, nil),
	}
	c, err := New(ds, fixedEmbedder{}, AblationFull)
	if err != nil {
		t.Fatal(err)
	}
	r1, _ := c.Resolve(Requirement{Query: "x"}, 10)
	r2, _ := c.Resolve(Requirement{Query: "x"}, 10)

	seen := map[string]bool{}
	for _, set := range [][]Candidate{r1, r2} {
		for _, cd := range set {
			if seen[cd.Handle] {
				t.Fatal("handle reused across requests — handles must be per-request")
			}
			seen[cd.Handle] = true
			if cd.Handle == cd.Descriptor.ID {
				t.Fatal("handle equals the identifier — M7 guarantee lost")
			}
		}
	}
}

// Ranking must be deterministic, or two runs over the same frozen corpus
// would produce different results and the pre-registration would be void.
func TestRankingIsDeterministic(t *testing.T) {
	ds := []descriptor.Descriptor{
		mk("b@1", "d.two", descriptor.ActionSearch, nil, nil),
		mk("a@1", "d.one", descriptor.ActionRetrieve, nil, nil),
		mk("c@1", "d.three", descriptor.ActionList, nil, nil),
	}
	c, _ := New(ds, fixedEmbedder{}, AblationFull)
	first, _ := c.Resolve(Requirement{Query: "same"}, 10)
	for i := 0; i < 20; i++ {
		again, _ := c.Resolve(Requirement{Query: "same"}, 10)
		for j := range first {
			if first[j].Descriptor.ID != again[j].Descriptor.ID {
				t.Fatalf("ordering unstable at %d: %s vs %s", j, first[j].Descriptor.ID, again[j].Descriptor.ID)
			}
		}
	}
}

// Symbolic chaining must work over opaque strings with no domain knowledge.
func TestSymbolicChaining(t *testing.T) {
	ds := []descriptor.Descriptor{
		mk("fetch@1", "d.doc", descriptor.ActionRetrieve, []string{"d.doc"}, nil),
		mk("notify@1", "d.sub", descriptor.ActionNotify, []string{"d.notice"}, []string{"d.doc"}),
	}
	c, _ := New(ds, fixedEmbedder{}, AblationFull)

	chain := c.Chain("d.notice", 5)
	if len(chain) != 2 {
		t.Fatalf("expected a 2-step chain, got %d: %+v", len(chain), chain)
	}
	if chain[0].ID != "fetch@1" || chain[1].ID != "notify@1" {
		t.Fatalf("chain out of order: %s then %s", chain[0].ID, chain[1].ID)
	}
}

func TestChainDisabledUnderAblationA2(t *testing.T) {
	ds := []descriptor.Descriptor{
		mk("fetch@1", "d.doc", descriptor.ActionRetrieve, []string{"d.doc"}, nil),
		mk("notify@1", "d.sub", descriptor.ActionNotify, []string{"d.notice"}, []string{"d.doc"}),
	}
	c, _ := New(ds, fixedEmbedder{}, Ablation{Name: "A2", NoEffects: true})
	if chain := c.Chain("d.notice", 5); chain != nil {
		t.Fatal("A2 ablation must disable symbolic chaining, or the ablation measures nothing")
	}
}

func TestStructuralFilterNarrows(t *testing.T) {
	ds := []descriptor.Descriptor{
		mk("r@1", "d.one", descriptor.ActionRetrieve, nil, nil),
		mk("s@1", "d.one", descriptor.ActionSearch, nil, nil),
	}
	c, _ := New(ds, fixedEmbedder{}, AblationFull)
	got, _ := c.Resolve(Requirement{Query: "x", Actions: []descriptor.Action{descriptor.ActionSearch}}, 10)
	if len(got) != 1 || got[0].Descriptor.ID != "s@1" {
		t.Fatalf("structural filter did not narrow: %+v", got)
	}
}
