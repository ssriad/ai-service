package presenter

import (
	"strings"
	"testing"

	"descriptorspike/internal/catalogue"
	"descriptorspike/internal/descriptor"
)

func cand(handle, id, object, summary string, produces ...string) catalogue.Candidate {
	return catalogue.Candidate{
		Handle: handle,
		Descriptor: descriptor.Descriptor{
			ID: id, Object: object, Summary: summary,
			Description:     "A test capability.",
			SideEffectClass: descriptor.SideEffectRead,
			Effects:         descriptor.Effects{Produces: produces},
		},
	}
}

// The M7 guard must FIRE when an identifier reaches the prompt. A guard that
// never fires is indistinguishable from a broken one, so this is the test that
// makes M7's zero meaningful.
func TestM7Guard_CatchesDescriptorID(t *testing.T) {
	c := cand("h_aaa", "crm.lookup_account@1.0.0", "crm.account",
		"Returns an account. See crm.lookup_account@1.0.0 for details.")
	if _, err := Render("find the account", []catalogue.Candidate{c}); err == nil {
		t.Fatal("M7 guard did not fire on a descriptor ID in the summary")
	} else if !strings.Contains(err.Error(), "M7 VIOLATION") {
		t.Fatalf("wrong error: %v", err)
	}
}

func TestM7Guard_CatchesObject(t *testing.T) {
	// The object names the domain and half the capability; leaking it would
	// let a model select on vocabulary rather than on the description.
	c := cand("h_bbb", "crm.lookup_account@1.0.0", "crm.account",
		"Returns the crm.account record for an identifier.")
	if _, err := Render("find it", []catalogue.Candidate{c}); err == nil {
		t.Fatal("M7 guard did not fire on an object leak")
	}
}

func TestM7Guard_CatchesEffectSymbol(t *testing.T) {
	c := cand("h_ccc", "crm.lookup_account@1.0.0", "crm.account",
		"Produces a crm.account_record for downstream steps.", "crm.account_record")
	if _, err := Render("find it", []catalogue.Candidate{c}); err == nil {
		t.Fatal("M7 guard did not fire on an effect-symbol leak")
	}
}

func TestM7Guard_PassesCleanDescriptor(t *testing.T) {
	c := cand("h_ddd", "crm.lookup_account@1.0.0", "crm.account",
		"Returns the current record for a customer, given an exact identifier.",
		"crm.account_record")
	p, err := Render("find the customer", []catalogue.Candidate{c})
	if err != nil {
		t.Fatalf("clean descriptor rejected: %v", err)
	}
	for _, forbidden := range []string{"crm.lookup_account", "crm.account", "crm.account_record"} {
		if strings.Contains(strings.ToLower(p.Text), forbidden) {
			t.Fatalf("prompt contains %q", forbidden)
		}
	}
	if !strings.Contains(p.Text, "h_ddd") {
		t.Fatal("prompt does not contain the opaque handle")
	}
}

func TestParseSelection(t *testing.T) {
	cands := []catalogue.Candidate{cand("h_111", "a.one@1", "a.one", "one"), cand("h_222", "a.two@1", "a.two", "two")}

	t.Run("none", func(t *testing.T) {
		if s := ParseSelection("NONE", cands); !s.None {
			t.Fatal("NONE not parsed")
		}
	})
	t.Run("unclear", func(t *testing.T) {
		if s := ParseSelection("UNCLEAR", cands); !s.Unclear {
			t.Fatal("UNCLEAR not parsed")
		}
	})
	t.Run("ordered", func(t *testing.T) {
		s := ParseSelection("[h_222]\n[h_111]\n", cands)
		if len(s.Handles) != 2 || s.Handles[0] != "h_222" {
			t.Fatalf("order not preserved: %v", s.Handles)
		}
	})
	t.Run("fabricated handle is counted, not silently dropped", func(t *testing.T) {
		s := ParseSelection("[h_999]", cands)
		if len(s.UnknownHandles) != 1 {
			t.Fatalf("fabricated handle not recorded: %+v", s)
		}
		if len(s.Handles) != 0 {
			t.Fatal("fabricated handle treated as valid")
		}
	})
	t.Run("duplicates collapse", func(t *testing.T) {
		s := ParseSelection("[h_111]\n[h_111]", cands)
		if len(s.Handles) != 1 {
			t.Fatalf("duplicate not collapsed: %v", s.Handles)
		}
	})
}

func TestFingerprint_DetectsEdit(t *testing.T) {
	base := []descriptor.Descriptor{{ID: "a@1", Action: "retrieve", Object: "x.y", Summary: "s", Description: "d"}}
	edited := []descriptor.Descriptor{{ID: "a@1", Action: "retrieve", Object: "x.y", Summary: "s CHANGED", Description: "d"}}
	if Fingerprint(base) == Fingerprint(edited) {
		t.Fatal("fingerprint did not change after a post-hoc summary edit")
	}
}
