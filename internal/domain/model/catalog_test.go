package model

import (
	"testing"

	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/money"
)

// validEntry is a minimal, valid GA model entry the tests mutate to exercise
// each rejection path.
func validEntry(id ModelID) ModelInfo {
	rate, _ := money.New("USD", 300)
	return ModelInfo{
		ID:            id,
		Family:        "fam",
		Version:       "1",
		Capabilities:  NewCapabilitySet(CapStreaming, CapToolCalling),
		ContextWindow: 128_000,
		MaxOutput:     8_000,
		Tokenizer:     "tok",
		Pricing:       Pricing{Version: "p1", InputPerMillion: rate, OutputPerMillion: rate},
		QualityTier:   5,
		Availability:  AvailabilityGA,
		Region:        "us",
		Deployments:   []DeploymentID{"dep_a", "dep_b"},
	}
}

func mustCatalog(t *testing.T, entries ...ModelInfo) Catalog {
	t.Helper()
	c, err := NewCatalog("v1", entries)
	if err != nil {
		t.Fatalf("NewCatalog: %v", err)
	}
	return c
}

func assertRejected(t *testing.T, code string, entries ...ModelInfo) {
	t.Helper()
	_, err := NewCatalog("v1", entries)
	if err == nil {
		t.Fatalf("expected rejection %s, got nil", code)
	}
	if got := perr.AsError(err).Code(); got != code {
		t.Fatalf("rejection code = %s, want %s", got, code)
	}
}

// --- Construction / version ---

func TestNewCatalog_VersionRequired(t *testing.T) {
	if _, err := NewCatalog("", nil); perr.AsError(err).Code() != "CATALOG_VERSION_REQUIRED" {
		t.Fatalf("code = %s", perr.AsError(err).Code())
	}
}

func TestNewCatalog_EmptyIsValid(t *testing.T) {
	c := mustCatalog(t)
	if c.Len() != 0 || c.Version() != "v1" {
		t.Fatalf("empty catalog = %+v", c)
	}
}

// --- Every validation rejection path ---

func TestValidate_DuplicateModelID(t *testing.T) {
	assertRejected(t, "CATALOG_DUPLICATE_MODEL_ID", validEntry("m1"), validEntry("m1"))
}

func TestValidate_ModelIDRequired(t *testing.T) {
	e := validEntry("")
	assertRejected(t, "CATALOG_MODEL_ID_REQUIRED", e)
}

func TestValidate_ContextWindowInvalid(t *testing.T) {
	e := validEntry("m1")
	e.ContextWindow = 0
	assertRejected(t, "CATALOG_CONTEXT_WINDOW_INVALID", e)
	e.ContextWindow = -1
	assertRejected(t, "CATALOG_CONTEXT_WINDOW_INVALID", e)
}

func TestValidate_MaxOutputInvalid(t *testing.T) {
	e := validEntry("m1")
	e.MaxOutput = -1
	assertRejected(t, "CATALOG_MAX_OUTPUT_INVALID", e)
}

func TestValidate_MaxOutputExceedsContext(t *testing.T) {
	e := validEntry("m1")
	e.MaxOutput = e.ContextWindow + 1
	assertRejected(t, "CATALOG_MAX_OUTPUT_EXCEEDS_CONTEXT", e)
}

func TestValidate_QualityTierInvalid(t *testing.T) {
	e := validEntry("m1")
	e.QualityTier = -1
	assertRejected(t, "CATALOG_QUALITY_TIER_INVALID", e)
}

func TestValidate_AvailabilityInvalid(t *testing.T) {
	e := validEntry("m1")
	e.Availability = Availability("bogus")
	assertRejected(t, "CATALOG_AVAILABILITY_INVALID", e)
}

func TestValidate_DataHandlingInvalid(t *testing.T) {
	e := validEntry("m1")
	e.DataHandling = DataHandling("bogus")
	assertRejected(t, "CATALOG_DATA_HANDLING_INVALID", e)
}

func TestValidate_GAModelNeedsDeployment(t *testing.T) {
	e := validEntry("m1")
	e.Deployments = nil
	assertRejected(t, "CATALOG_GA_MODEL_NEEDS_DEPLOYMENT", e)
}

func TestValidate_NonGAModelMayHaveNoDeployment(t *testing.T) {
	e := validEntry("m1")
	e.Availability = AvailabilityPreview
	e.Deployments = nil
	if _, err := NewCatalog("v1", []ModelInfo{e}); err != nil {
		t.Fatalf("preview model with no deployment should be valid: %v", err)
	}
}

func TestValidate_DeploymentIDEmpty(t *testing.T) {
	e := validEntry("m1")
	e.Deployments = []DeploymentID{"dep_a", ""}
	assertRejected(t, "CATALOG_DEPLOYMENT_ID_EMPTY", e)
}

func TestValidate_DeploymentIDDuplicate(t *testing.T) {
	e := validEntry("m1")
	e.Deployments = []DeploymentID{"dep_a", "dep_a"}
	assertRejected(t, "CATALOG_DEPLOYMENT_ID_DUPLICATE", e)
}

func TestValidate_PricingNegative(t *testing.T) {
	e := validEntry("m1")
	neg, _ := money.New("USD", -1)
	e.Pricing.OutputPerMillion = neg
	assertRejected(t, "CATALOG_PRICING_NEGATIVE", e)
}

func TestValidate_PricingCurrencyMixed(t *testing.T) {
	e := validEntry("m1")
	eur, _ := money.New("EUR", 300)
	e.Pricing.OutputPerMillion = eur // input is USD
	assertRejected(t, "CATALOG_PRICING_CURRENCY_MIXED", e)
}

func TestValidate_PricingZeroRatesAllowed(t *testing.T) {
	e := validEntry("m1")
	e.Pricing.CachedInputPerMillion = money.Amount{} // unset/zero
	e.Pricing.ReasoningPerMillion = money.Amount{}
	if _, err := NewCatalog("v1", []ModelInfo{e}); err != nil {
		t.Fatalf("zero cached/reasoning rates should be valid: %v", err)
	}
}

// --- Queries ---

func TestCatalog_GetAndList(t *testing.T) {
	c := mustCatalog(t, validEntry("m2"), validEntry("m1"))
	if _, ok := c.Get("nope"); ok {
		t.Fatal("Get of missing model returned ok")
	}
	mi, ok := c.Get("m1")
	if !ok || mi.ID != "m1" {
		t.Fatalf("Get m1 = %+v, ok=%v", mi, ok)
	}
	// List is in stable ModelID order regardless of input order.
	list := c.List()
	if len(list) != 2 || list[0].ID != "m1" || list[1].ID != "m2" {
		t.Fatalf("List order = %v, want [m1 m2]", []ModelID{list[0].ID, list[1].ID})
	}
}

func TestCatalog_Deployments(t *testing.T) {
	c := mustCatalog(t, validEntry("m1"))
	deps, ok := c.Deployments("m1")
	if !ok || len(deps) != 2 || deps[0] != "dep_a" || deps[1] != "dep_b" {
		t.Fatalf("deployments = %v, ok=%v", deps, ok)
	}
	if _, ok := c.Deployments("nope"); ok {
		t.Fatal("Deployments of missing model returned ok")
	}
}

// --- Deterministic matching ---

func TestCatalog_Match_Deterministic(t *testing.T) {
	// Two models satisfy tool-calling; one does not.
	toolModel := func(id ModelID) ModelInfo {
		e := validEntry(id)
		e.Capabilities = NewCapabilitySet(CapStreaming, CapToolCalling)
		return e
	}
	noTool := validEntry("m_notool")
	noTool.Capabilities = NewCapabilitySet(CapStreaming)

	c := mustCatalog(t, toolModel("m_b"), noTool, toolModel("m_a"))
	req := Requirement{Capabilities: []Capability{CapToolCalling}}

	first := c.Match(req)
	if len(first) != 2 || first[0].ID != "m_a" || first[1].ID != "m_b" {
		t.Fatalf("match = %v, want [m_a m_b] in stable order",
			[]ModelID{idsOf(first)[0], idsOf(first)[1]})
	}
	// Repeated matches are identical (map-order independence).
	for i := 0; i < 100; i++ {
		got := c.Match(req)
		if len(got) != 2 || got[0].ID != "m_a" || got[1].ID != "m_b" {
			t.Fatal("non-deterministic match ordering")
		}
	}
}

func TestCatalog_Match_ExcludesRetired(t *testing.T) {
	retired := validEntry("m_retired")
	retired.Availability = AvailabilityRetired
	c := mustCatalog(t, retired, validEntry("m_live"))
	got := c.Match(Requirement{})
	if len(got) != 1 || got[0].ID != "m_live" {
		t.Fatalf("retired model not excluded from match: %v", idsOf(got))
	}
}

func TestCatalog_Match_EmptyWhenNoneSatisfy(t *testing.T) {
	c := mustCatalog(t, validEntry("m1"))
	got := c.Match(Requirement{Capabilities: []Capability{CapBatch}})
	if len(got) != 0 {
		t.Fatalf("expected no matches, got %v", idsOf(got))
	}
}

// --- Immutability ---

func TestCatalog_ImmutableAgainstInputMutation(t *testing.T) {
	entries := []ModelInfo{validEntry("m1")}
	c := mustCatalog(t, entries...)
	// Mutate the caller's slice and the entry's deployment slice after building.
	entries[0].ID = "hacked"
	entries[0].Deployments[0] = "hacked_dep"
	mi, _ := c.Get("m1")
	if mi.ID != "m1" || mi.Deployments[0] != "dep_a" {
		t.Fatal("catalog mutated via caller's input slice")
	}
}

func TestCatalog_ImmutableAgainstReturnedMutation(t *testing.T) {
	c := mustCatalog(t, validEntry("m1"))
	got, _ := c.Get("m1")
	got.Deployments[0] = "hacked" // mutate the returned copy
	again, _ := c.Get("m1")
	if again.Deployments[0] != "dep_a" {
		t.Fatal("mutating a returned entry corrupted the snapshot")
	}
	// List copies too.
	list := c.List()
	list[0].Deployments[0] = "hacked"
	third, _ := c.Get("m1")
	if third.Deployments[0] != "dep_a" {
		t.Fatal("mutating a List() entry corrupted the snapshot")
	}
}

func idsOf(entries []ModelInfo) []ModelID {
	out := make([]ModelID, len(entries))
	for i, e := range entries {
		out[i] = e.ID
	}
	return out
}
