package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// validDoc is a minimal well-formed catalog document. Tests derive variants from
// it so each asserts one deviation.
const validDoc = `
schema_version: 1
version: "test-1"
models:
  - id: general.balanced.v1
    family: general
    version: "1"
    capabilities: [streaming, tool_calling]
    context_window: 128000
    max_output: 16384
    tokenizer: cl100k-compatible
    quality_tier: 70
    availability: generally_available
    region: multi
    data_handling: no_training
    pricing:
      version: "2026-07-29"
      currency: USD
      input_per_million: 250
      output_per_million: 1000
      cached_input_per_million: 25
      reasoning_per_million: 0
    deployments: [openai_default]
`

func mustDecode(t *testing.T, doc string) model.Catalog {
	t.Helper()
	c, err := Decode([]byte(doc))
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	return c
}

func decodeErrCode(t *testing.T, doc string) string {
	t.Helper()
	_, err := Decode([]byte(doc))
	if err == nil {
		t.Fatal("expected a decode error")
	}
	return perr.AsError(err).Code()
}

// --- The embedded catalog ---

// The embedded document is fixed at compile time, so if it does not decode the
// BINARY is wrong. This test is what makes that a build-time failure.
func TestEmbedded_Decodes(t *testing.T) {
	c, err := NewEmbedded().Load()
	if err != nil {
		t.Fatalf("the embedded catalog does not decode: %v", err)
	}
	if c.Version() == "" {
		t.Fatal("embedded catalog has no version")
	}
	if c.Len() == 0 {
		t.Fatal("embedded catalog is empty")
	}
}

// Every embedded model must be structurally routable: a GA model with no
// deployment can never be selected, which is a catalog defect rather than a
// routing one.
func TestEmbedded_GAModelsHaveDeployments(t *testing.T) {
	c, err := NewEmbedded().Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, mi := range c.List() {
		if mi.Availability == model.AvailabilityGA && len(mi.Deployments) == 0 {
			t.Errorf("GA model %s has no deployment", mi.ID)
		}
	}
}

// The catalog must name no provider ([14 I19], [ADR-0000 P2]): a logical model
// ID that embeds a provider name would leak the provider into routing.
func TestEmbedded_ModelIDsAreProviderAgnostic(t *testing.T) {
	c, err := NewEmbedded().Load()
	if err != nil {
		t.Fatal(err)
	}
	// Provider brand names must not appear in a LOGICAL model id. Deployment ids
	// are adapter-configuration names and are exempt.
	banned := []string{"openai", "anthropic", "gpt", "claude", "azure", "bedrock"}
	for _, mi := range c.List() {
		id := strings.ToLower(mi.ID.String())
		for _, b := range banned {
			if strings.Contains(id, b) {
				t.Errorf("logical model id %q names a provider (%q)", mi.ID, b)
			}
		}
	}
}

// --- Decoding: happy path ---

func TestDecode_MapsEveryField(t *testing.T) {
	c := mustDecode(t, validDoc)
	mi, ok := c.Get("general.balanced.v1")
	if !ok {
		t.Fatal("model missing from decoded catalog")
	}
	if mi.Family != "general" || mi.Version != "1" {
		t.Errorf("identity not mapped: %+v", mi)
	}
	if mi.ContextWindow != 128000 || mi.MaxOutput != 16384 {
		t.Errorf("window not mapped: %d/%d", mi.ContextWindow, mi.MaxOutput)
	}
	if mi.Tokenizer != "cl100k-compatible" {
		t.Errorf("tokenizer not mapped: %q", mi.Tokenizer)
	}
	if mi.QualityTier != 70 {
		t.Errorf("quality tier not mapped: %d", mi.QualityTier)
	}
	if mi.Availability != model.AvailabilityGA {
		t.Errorf("availability not mapped: %q", mi.Availability)
	}
	if mi.DataHandling != model.DataHandlingNoTraining {
		t.Errorf("data handling not mapped: %q", mi.DataHandling)
	}
	if !mi.Capabilities.Has(model.CapStreaming) || !mi.Capabilities.Has(model.CapToolCalling) {
		t.Error("capabilities not mapped")
	}
	if len(mi.Deployments) != 1 || mi.Deployments[0] != "openai_default" {
		t.Errorf("deployments not mapped: %v", mi.Deployments)
	}
}

// Rates are integer minor units per million — exact, never floating point.
func TestDecode_PricingIsExactIntegerMoney(t *testing.T) {
	c := mustDecode(t, validDoc)
	mi, _ := c.Get("general.balanced.v1")

	if mi.Pricing.Version != "2026-07-29" {
		t.Errorf("pricing version not mapped: %q", mi.Pricing.Version)
	}
	if got := mi.Pricing.InputPerMillion; got.Currency() != "USD" || got.Minor() != 250 {
		t.Errorf("input rate = %s/%d, want USD/250", got.Currency(), got.Minor())
	}
	if got := mi.Pricing.OutputPerMillion; got.Minor() != 1000 {
		t.Errorf("output rate minor = %d, want 1000", got.Minor())
	}
	if got := mi.Pricing.CachedInputPerMillion; got.Minor() != 25 {
		t.Errorf("cached rate minor = %d, want 25", got.Minor())
	}
}

// A model whose rates are not published may omit the currency entirely.
func TestDecode_ZeroPricingWithoutCurrency(t *testing.T) {
	doc := strings.Replace(validDoc, `      currency: USD
      input_per_million: 250
      output_per_million: 1000
      cached_input_per_million: 25
      reasoning_per_million: 0`, `      input_per_million: 0
      output_per_million: 0`, 1)
	c := mustDecode(t, doc)
	if _, ok := c.Get("general.balanced.v1"); !ok {
		t.Fatal("a model with unpublished rates must still load")
	}
}

// A rate without a currency is not a price.
func TestDecode_RateWithoutCurrencyRejected(t *testing.T) {
	doc := strings.Replace(validDoc, "      currency: USD\n", "", 1)
	if code := decodeErrCode(t, doc); code != "CATALOG_PRICING_CURRENCY_REQUIRED" {
		t.Fatalf("got %q", code)
	}
}

// --- Determinism ---

// Authoring order must not affect the snapshot: the catalog is a function of
// content, not of how the file was written ([ADR-0000 P9]).
func TestDecode_AuthoringOrderIrrelevant(t *testing.T) {
	twoModels := `
schema_version: 1
version: "test-1"
models:
  - id: %s
    capabilities: [streaming]
    context_window: 1000
    availability: generally_available
    deployments: [d1]
  - id: %s
    capabilities: [streaming]
    context_window: 1000
    availability: generally_available
    deployments: [d2]
`
	forward := mustDecode(t, sprintf(twoModels, "a.model.v1", "b.model.v1"))
	reversed := mustDecode(t, sprintf(twoModels, "b.model.v1", "a.model.v1"))

	fl, rl := forward.List(), reversed.List()
	if len(fl) != len(rl) {
		t.Fatalf("different lengths: %d vs %d", len(fl), len(rl))
	}
	for i := range fl {
		if fl[i].ID != rl[i].ID {
			t.Fatalf("order differs at %d: %s vs %s", i, fl[i].ID, rl[i].ID)
		}
	}
}

// Repeated decoding of identical bytes yields an identical snapshot.
func TestDecode_Deterministic(t *testing.T) {
	first := mustDecode(t, validDoc)
	for i := 0; i < 50; i++ {
		got := mustDecode(t, validDoc)
		if got.Version() != first.Version() || got.Len() != first.Len() {
			t.Fatalf("non-deterministic decode at %d", i)
		}
		a, b := first.List(), got.List()
		for j := range a {
			if a[j].ID != b[j].ID || !a[j].Pricing.InputPerMillion.Equal(b[j].Pricing.InputPerMillion) {
				t.Fatalf("entry %d differs on iteration %d", j, i)
			}
		}
	}
}

// --- Rejection: fail closed ---

func TestDecode_EmptyDocument(t *testing.T) {
	if code := decodeErrCode(t, ""); code != "CATALOG_EMPTY" {
		t.Fatalf("got %q", code)
	}
}

func TestDecode_SchemaVersionMismatch(t *testing.T) {
	doc := strings.Replace(validDoc, "schema_version: 1", "schema_version: 2", 1)
	if code := decodeErrCode(t, doc); code != "CATALOG_SCHEMA_VERSION_MISMATCH" {
		t.Fatalf("got %q", code)
	}
}

// A document with no schema version is rejected rather than assumed current.
func TestDecode_MissingSchemaVersion(t *testing.T) {
	doc := strings.Replace(validDoc, "schema_version: 1", "", 1)
	if code := decodeErrCode(t, doc); code != "CATALOG_SCHEMA_VERSION_MISMATCH" {
		t.Fatalf("got %q", code)
	}
}

// An unknown field is an error, not a silent default — the mechanism that stops
// a typo from producing a confidently wrong catalog ([14 Q1]).
func TestDecode_UnknownFieldRejected(t *testing.T) {
	doc := strings.Replace(validDoc, "    tokenizer: cl100k-compatible",
		"    tokeniser: cl100k-compatible", 1)
	if code := decodeErrCode(t, doc); code != "CATALOG_MALFORMED" {
		t.Fatalf("got %q", code)
	}
}

func TestDecode_MalformedYAML(t *testing.T) {
	if code := decodeErrCode(t, "schema_version: 1\nmodels: [oops"); code != "CATALOG_MALFORMED" {
		t.Fatalf("got %q", code)
	}
}

// An unknown capability must not be silently dropped: the model would then
// advertise less than its catalog claims and routing would reject work it can do.
func TestDecode_UnknownCapabilityRejected(t *testing.T) {
	doc := strings.Replace(validDoc, "[streaming, tool_calling]", "[streaming, telepathy]", 1)
	if code := decodeErrCode(t, doc); code != "CATALOG_UNKNOWN_CAPABILITY" {
		t.Fatalf("got %q", code)
	}
}

// Availability is never defaulted: an omitted value would route a preview or
// retired model as generally available.
func TestDecode_MissingAvailabilityRejected(t *testing.T) {
	doc := strings.Replace(validDoc, "    availability: generally_available\n", "", 1)
	if code := decodeErrCode(t, doc); code != "CATALOG_UNKNOWN_AVAILABILITY" {
		t.Fatalf("got %q", code)
	}
}

func TestDecode_UnknownAvailabilityRejected(t *testing.T) {
	doc := strings.Replace(validDoc, "generally_available", "probably_fine", 1)
	if code := decodeErrCode(t, doc); code != "CATALOG_UNKNOWN_AVAILABILITY" {
		t.Fatalf("got %q", code)
	}
}

func TestDecode_UnknownDataHandlingRejected(t *testing.T) {
	doc := strings.Replace(validDoc, "data_handling: no_training", "data_handling: whatever", 1)
	if code := decodeErrCode(t, doc); code != "CATALOG_UNKNOWN_DATA_HANDLING" {
		t.Fatalf("got %q", code)
	}
}

// Empty data handling is legitimate — it means unconstrained.
func TestDecode_EmptyDataHandlingAllowed(t *testing.T) {
	doc := strings.Replace(validDoc, "    data_handling: no_training\n", "", 1)
	c := mustDecode(t, doc)
	mi, _ := c.Get("general.balanced.v1")
	if mi.DataHandling != model.DataHandlingUnspecified {
		t.Fatalf("data handling = %q, want unspecified", mi.DataHandling)
	}
}

// Domain validation still applies through NewCatalog — the decoder does not
// re-implement it, so this proves the two are actually connected.
func TestDecode_DomainValidationApplies(t *testing.T) {
	doc := strings.Replace(validDoc, "context_window: 128000", "context_window: 0", 1)
	if _, err := Decode([]byte(doc)); err == nil {
		t.Fatal("a zero context window must be rejected by domain validation")
	}
	dup := validDoc + strings.TrimPrefix(validDoc, "\nschema_version: 1\nversion: \"test-1\"\nmodels:")
	if _, err := Decode([]byte(dup)); err == nil {
		t.Fatal("expected rejection of a malformed/duplicated document")
	}
}

func TestDecode_MissingCatalogVersionRejected(t *testing.T) {
	doc := strings.Replace(validDoc, "version: \"test-1\"", "", 1)
	if _, err := Decode([]byte(doc)); err == nil {
		t.Fatal("a catalog without a version must be rejected")
	}
}

// --- FileSource ---

func TestFileSource_LoadsFromDisk(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "catalog.yaml")
	if err := os.WriteFile(path, []byte(validDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := NewFile(path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := src.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Version() != "test-1" {
		t.Fatalf("version = %q", c.Version())
	}
}

// Each Load re-reads, so an edited file is picked up by a refresh — the property
// that makes the catalog correctable without a deployment ([14 §3.3.1]).
func TestFileSource_RereadsOnEachLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "catalog.yaml")
	if err := os.WriteFile(path, []byte(validDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	src, _ := NewFile(path)
	if _, err := src.Load(); err != nil {
		t.Fatal(err)
	}

	edited := strings.Replace(validDoc, `version: "test-1"`, `version: "test-2"`, 1)
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := src.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Version() != "test-2" {
		t.Fatalf("edit not observed: version = %q", c.Version())
	}
}

func TestNewFile_RequiresPath(t *testing.T) {
	if _, err := NewFile(""); perr.AsError(err).Code() != "CATALOG_PATH_REQUIRED" {
		t.Fatalf("got %v", err)
	}
}

func TestFileSource_MissingFile(t *testing.T) {
	src, _ := NewFile(filepath.Join(t.TempDir(), "absent.yaml"))
	_, err := src.Load()
	if perr.AsError(err).Code() != "CATALOG_FILE_UNREADABLE" {
		t.Fatalf("got %v", err)
	}
}

// A malformed file yields an error and NO catalog, so the registry keeps its
// previous snapshot rather than being blanked ([14 §5]).
func TestFileSource_MalformedYieldsNoCatalog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "catalog.yaml")
	if err := os.WriteFile(path, []byte("schema_version: 1\nmodels: [broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	src, _ := NewFile(path)
	c, err := src.Load()
	if err == nil {
		t.Fatal("expected an error")
	}
	if c.Len() != 0 {
		t.Fatal("a failed load must not return a partial catalog")
	}
}

// sprintf is a tiny local helper so the test file does not import fmt solely
// for one call site.
func sprintf(format string, args ...any) string {
	out := format
	for _, a := range args {
		out = strings.Replace(out, "%s", a.(string), 1)
	}
	return out
}
