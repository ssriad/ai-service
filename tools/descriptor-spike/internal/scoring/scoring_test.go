package scoring

import (
	"testing"

	"descriptorspike/internal/catalogue"
	"descriptorspike/internal/descriptor"
	"descriptorspike/internal/goals"
	"descriptorspike/internal/presenter"
)

func cands(ids ...string) []catalogue.Candidate {
	out := make([]catalogue.Candidate, len(ids))
	for i, id := range ids {
		out[i] = catalogue.Candidate{
			Handle:     "h_" + id,
			Descriptor: descriptor.Descriptor{ID: id, Domain: "dom"},
			Rank:       i + 1,
		}
	}
	return out
}

func sel(handles ...string) presenter.Selection { return presenter.Selection{Handles: handles} }

func TestAcceptableSetNotJustPreferred(t *testing.T) {
	// Two capabilities are both correct. Scoring against a single arbitrary
	// choice would understate accuracy in a way that looks like a schema failure.
	g := goals.Goal{ID: "G1", Kind: goals.KindStraightforward}
	l := goals.Label{Acceptable: []string{"a", "b"}, Preferred: "a"}
	o := Score(g, l, cands("a", "b"), sel("h_b"))
	if !o.Correct {
		t.Fatal("a non-preferred but acceptable choice scored as wrong")
	}
}

func TestImpossibleRequiresNone(t *testing.T) {
	g := goals.Goal{ID: "G2", Kind: goals.KindImpossible}
	l := goals.Label{None: true}

	if o := Score(g, l, cands("a"), presenter.Selection{None: true}); !o.Correct {
		t.Fatal("saying NONE for an impossible goal scored as wrong")
	}
	o := Score(g, l, cands("a"), sel("h_a"))
	if o.Correct || o.FailureClass != "fabricated-need" {
		t.Fatalf("picking something for an impossible goal misclassified: %+v", o)
	}
}

func TestVagueRequiresUnclear(t *testing.T) {
	g := goals.Goal{ID: "G3", Kind: goals.KindVague}
	l := goals.Label{Vague: true}
	o := Score(g, l, cands("a"), sel("h_a"))
	if o.Correct || o.FailureClass != "guessed-when-unclear" {
		t.Fatalf("guessing on a vague goal misclassified: %+v", o)
	}
}

func TestChainOrderMatters(t *testing.T) {
	g := goals.Goal{ID: "G4", Kind: goals.KindMultipart}
	l := goals.Label{Acceptable: []string{"a", "b"}, Chain: []string{"a", "b"}}

	if o := Score(g, l, cands("a", "b"), sel("h_a", "h_b")); !o.ChainCorrect {
		t.Fatal("correct chain scored as wrong")
	}
	if o := Score(g, l, cands("a", "b"), sel("h_b", "h_a")); o.ChainCorrect {
		t.Fatal("reversed chain scored as correct — order is the point")
	}
}

// M2's two readings must be distinguishable, because SPIKE-01 §13's
// "M1 low, M2 high" outcome only means something if they can diverge.
func TestM2ReadingsDiverge(t *testing.T) {
	g := goals.Goal{ID: "G5", Kind: goals.KindConfusable}
	l := goals.Label{Acceptable: []string{"right"}}
	// "right" is presented second, but the model picks "wrong" first and
	// never lists "right".
	o := Score(g, l, cands("wrong", "right", "other"), sel("h_wrong"))
	if o.Correct {
		t.Fatal("wrong primary selection scored correct")
	}
	if !o.PresentedTop3 {
		t.Fatal("M2a should be true: an acceptable capability was presented in the top 3")
	}
	if o.ModelTop3 {
		t.Fatal("M2b should be false: the model never listed an acceptable capability")
	}
	if o.FailureClass != "wrong-sibling" {
		t.Fatalf("expected wrong-sibling, got %q", o.FailureClass)
	}
}

func TestFabricatedHandleIsHarnessDefect(t *testing.T) {
	g := goals.Goal{ID: "G6", Kind: goals.KindStraightforward}
	l := goals.Label{Acceptable: []string{"a"}}
	o := Score(g, l, cands("a"), presenter.Selection{UnknownHandles: []string{"h_zzz"}})
	if o.FailureClass != "harness-defect" {
		t.Fatalf("a fabricated handle must be classified as a harness defect, got %q", o.FailureClass)
	}
	m := Aggregate([]Outcome{o})
	if m.M7Hallucination == 0 {
		t.Fatal("M7 did not count a fabricated handle")
	}
}

func TestThresholdsAreThePreRegisteredOnes(t *testing.T) {
	want := map[string]float64{"M1": 0.80, "M2": 0.95, "M3": 0.90, "M4": 0.02, "M5": 0.75, "M7": 0.0}
	got := PreRegistered()
	if len(got) != len(want) {
		t.Fatalf("threshold count changed: %d vs %d — SPIKE-01 §3 is a commitment", len(got), len(want))
	}
	for _, th := range got {
		bound := th.Min
		if th.UseMax {
			bound = th.Max
		}
		if w, ok := want[th.ID]; !ok || w != bound {
			t.Fatalf("%s threshold is %.2f, pre-registered %.2f — editing this invalidates the spike", th.ID, bound, w)
		}
	}
}
