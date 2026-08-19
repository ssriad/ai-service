package descriptor

import "testing"

func base() Descriptor {
	return Descriptor{
		ID: "d.thing@1.0.0", Kind: "tool", Version: "1.0.0",
		Action: ActionRetrieve, Object: "d.thing",
		Effects:         Effects{Produces: []string{"d.thing"}},
		SideEffectClass: SideEffectRead, Idempotent: true,
		Summary:     "Returns a thing by identifier.",
		Description: "Fetches one thing. Fails if it does not exist.",
		Examples:    []Example{{Note: "one"}, {Note: "two"}},
	}
}

func hasRule(fs []Finding, rule string) bool {
	for _, f := range fs {
		if f.Rule == rule {
			return true
		}
	}
	return false
}

func TestValidBaseline(t *testing.T) {
	if fs := Validate([]Descriptor{base()}); HasErrors(fs) {
		t.Fatalf("valid descriptor rejected: %v", fs)
	}
}

func TestBannedNonVerbs(t *testing.T) {
	d := base()
	d.Action = "process"
	if !hasRule(Validate([]Descriptor{d}), "action.banned") {
		t.Fatal("banned non-verb accepted — everything would end up using it")
	}
}

func TestCapabilityNameInTextRejected(t *testing.T) {
	d := base()
	d.Disambiguation = Disambiguation{DoNotUseWhen: []string{"use crm.search_accounts@2 instead"}}
	if !hasRule(Validate([]Descriptor{d}), "text.capability_name") {
		t.Fatal("capability identifier in disambiguation accepted — P17 violated via the back door")
	}
}

func TestSiblingsRequireDisambiguation(t *testing.T) {
	a, b := base(), base()
	b.ID = "d.thing_search@1.0.0"
	if fs := Validate([]Descriptor{a, b}); !hasRule(fs, "disambiguation.required") {
		t.Fatal("siblings sharing action+object accepted without disambiguation")
	}
}

func TestNearDuplicateSymbolsAdvisory(t *testing.T) {
	a, b := base(), base()
	b.ID = "d.other@1.0.0"
	b.Action = ActionSearch
	b.Effects = Effects{Produces: []string{"d.thing_record"}}
	fs := Validate([]Descriptor{a, b})
	if !hasRule(fs, "symbols.near_duplicate") {
		t.Fatal("near-duplicate symbols not surfaced — chaining would silently fail")
	}
	if HasErrors(fs) {
		t.Fatal("near-duplicate symbols must be advisory, not blocking")
	}
}

func TestSummaryLengthEnforced(t *testing.T) {
	d := base()
	for len(d.Summary) <= maxSummaryLen {
		d.Summary += "x"
	}
	if !hasRule(Validate([]Descriptor{d}), "summary.length") {
		t.Fatal("over-length summary accepted")
	}
}
