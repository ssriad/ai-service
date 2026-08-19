package liveprovider_test

import (
	"context"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/adapter/llm/conformance"
	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// Live-provider conformance ([15 §3.13], [14 I15]).
//
// These tests SKIP unless a target is explicitly configured. Skipping rather
// than failing is deliberate: `go test ./...` must stay green offline and in a
// CI job without secrets, and a live run spends real money, so it has to be an
// opt-in act. The risk of skip-by-default is a test that quietly does nothing
// forever, so each test REPORTS what it exercised (redacted) — a skip says why
// it skipped, and a run says which endpoint and model it ran against.

// TestOpenAI_LiveConformance runs the shared suite against a live
// OpenAI-compatible endpoint.
func TestOpenAI_LiveConformance(t *testing.T) {
	runLive(t, TargetOpenAI)
}

// TestAnthropic_LiveConformance runs the same suite against a live
// Anthropic-compatible endpoint. Same suite, no provider exemption ([14 I15]).
func TestAnthropic_LiveConformance(t *testing.T) {
	runLive(t, TargetAnthropic)
}

// runLive builds the real adapter over the real transport and runs the shared
// conformance suite, unmodified — producing a verification artifact and
// structured events around it.
func runLive(t *testing.T, target Target) {
	t.Helper()

	settings := SettingsFor(target)
	events := newEventLog(t)

	report := Report{
		Provider:             string(target),
		Endpoint:             redactEndpoint(settings.BaseURL),
		WireModel:            settings.WireModel,
		AdapterVersion:       adapterVersion(),
		DeclaredCapabilities: capabilityNames(capabilityStrings(settings.Capabilities())),
		UnverifiedCategories: []UnverifiedCategory{unverifiedTokenCounting},
		StartedAt:            time.Now().UTC(),
	}

	if !settings.Configured() {
		reason := "target not configured"
		report.Outcome, report.SkipReason = OutcomeSkipped, reason
		finishReport(t, &report, events)
		t.Skipf("live %s conformance skipped: set LIVE_%s_BASE_URL, _API_KEY and _WIRE_MODEL to run",
			target, strings.ToUpper(shortName(target)))
	}

	events.emit("verification.started", map[string]string{
		"provider": string(target),
		"endpoint": report.Endpoint,
		"model":    settings.WireModel,
	})
	t.Logf("running live conformance against %s", settings.Redacted())

	// The WHOLE run is bounded, not merely each request. A per-request timeout
	// still permits an unbounded run if enough requests each take almost the
	// limit, which is exactly the indefinite hang a CI gate must not have.
	ctx, cancel := context.WithTimeout(context.Background(), runBudget())
	defer cancel()

	// Goroutine baseline BEFORE anything is built, so the adapter's own
	// connection pool is included in what must be released.
	baseline := goroutineSnapshot()

	n := 0
	adapter, err := BuildAdapter(settings, func() string {
		n++
		return "live_call_" + strconv.Itoa(n)
	})
	if err != nil {
		report.Outcome = OutcomeFailed
		report.Failures = []string{"adapter construction: " + err.Error()}
		finishReport(t, &report, events)
		t.Fatalf("building the live adapter failed: %v", err)
	}

	// Pre-flight reachability probe, and the ONLY retried call ([14 §3.8.3]:
	// retry is safe only before a request has been sent). It also captures the
	// provider's echoed metadata for the report.
	retries, meta, probeErr := probeEndpoint(ctx, adapter, settings)
	report.TransportRetries = retries
	report.ProviderAPIVersion = meta.apiVersion
	report.ProviderResponseModel = meta.responseModel
	if probeErr != nil {
		report.Outcome = OutcomeFailed
		report.Failures = []string{"pre-flight probe: " + probeErr.Error()}
		finishReport(t, &report, events)
		t.Fatalf("endpoint unreachable after %d transport retries: %v", retries, probeErr)
	}

	// The suite itself runs UNRETRIED and unmodified ([14 I15], [15 §3.9.1]).
	collector := &failureCollector{T: t}
	conformance.Run(collector, conformance.Harness{
		Port:                 adapter,
		Deployment:           settings.Deployment,
		DeclaredCapabilities: settings.Capabilities(),
		CompleteRequest:      liveRequest(),
		EC:                   liveEC,
	})

	report.Failures = append(report.Failures, collector.failures()...)
	if len(report.Failures) > 0 {
		report.Outcome = OutcomeFailed
	} else {
		report.Outcome = OutcomePassed
	}

	// Resource hygiene ([15 §3.13]): the run must release what it acquired.
	if got := waitForGoroutines(baseline+leakTolerance, 5*time.Second); got > baseline+leakTolerance {
		t.Errorf("goroutine leak: %d goroutines after the run, baseline %d (tolerance %d)\nlive frames:\n%s",
			got, baseline, leakTolerance, strings.Join(summarizeStacks(goroutineDump()), "\n"))
	}

	finishReport(t, &report, events)
}

// probeMeta is the provider metadata a pre-flight probe recovers.
type probeMeta struct {
	apiVersion    string
	responseModel string
}

// probeEndpoint performs one minimal completion to confirm the endpoint is
// reachable, retrying ONLY pre-response transport failures.
//
// It doubles as metadata capture: the model the provider echoes back is the
// cheapest signal that an alias now resolves somewhere else, which is a common
// cause of an otherwise unexplained regression.
func probeEndpoint(ctx context.Context, adapter ports.LLMPort, s Settings) (int, probeMeta, error) {
	var meta probeMeta
	retries, err := retryTransient(ctx, defaultRetryPolicy(), func() error {
		resp, callErr := adapter.Complete(ctx, liveEC(), liveRequest())
		if callErr != nil {
			return callErr
		}
		meta.responseModel = resp.Resolution.Model.String()
		meta.apiVersion = s.APIVersion
		return nil
	})
	return retries, meta, err
}

// runBudget bounds an entire verification run.
func runBudget() time.Duration {
	return timeoutOr("LIVE_VERIFICATION_BUDGET", 10*time.Minute)
}

// adapterVersion identifies the build under test, so a report can be correlated
// with the code that produced it.
func adapterVersion() string {
	if v := os.Getenv("LIVE_ADAPTER_VERSION"); v != "" {
		return v
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				return s.Value
			}
		}
	}
	return "unknown"
}

// finishReport stamps the timings, emits the terminal event, and writes the
// artifact.
func finishReport(t *testing.T, r *Report, events *eventLog) {
	t.Helper()
	r.FinishedAt = time.Now().UTC()
	r.DurationMS = r.FinishedAt.Sub(r.StartedAt).Milliseconds()

	switch r.Outcome {
	case OutcomeSkipped:
		events.emit("verification.skipped", map[string]string{
			"provider": r.Provider, "reason": r.SkipReason,
		})
	case OutcomeFailed:
		events.emit("verification.failed", map[string]string{
			"provider": r.Provider, "failures": strconv.Itoa(len(r.Failures)),
			"duration_ms": strconv.FormatInt(r.DurationMS, 10),
		})
	default:
		events.emit("verification.completed", map[string]string{
			"provider": r.Provider, "duration_ms": strconv.FormatInt(r.DurationMS, 10),
			"transport_retries": strconv.Itoa(r.TransportRetries),
		})
	}

	if err := writeReport(*r); err != nil {
		// A release gate that silently produced no evidence is worse than one that
		// fails loudly.
		t.Errorf("writing the verification report failed: %v", err)
	}
}

// capabilityStrings renders a capability set for the report.
func capabilityStrings(caps model.CapabilitySet) []string {
	list := caps.List()
	out := make([]string, 0, len(list))
	for _, c := range list {
		out = append(out, string(c))
	}
	return out
}

// liveRequest is a minimal, cheap, deterministic completion. It is deliberately
// tiny: a live run costs real money per execution, and the suite's purpose is to
// verify the CONTRACT, not the model's eloquence. Temperature 0 keeps repeated
// runs as comparable as a provider allows.
func liveRequest() model.CompleteRequest {
	zero := 0.0
	maxTokens := 16
	return model.CompleteRequest{
		Messages: []model.Message{{
			Role:  model.RoleUser,
			Parts: []model.ContentPart{model.TextPart("Reply with the single word: ok")},
		}},
		Common: model.Common{
			Params: model.GenerationParams{
				Temperature:     &zero,
				MaxOutputTokens: &maxTokens,
			},
		},
	}
}

func liveEC() *execctx.ExecutionContext {
	e, err := execctx.Root(execctx.Config{
		Tenant:      "tnt_live_conformance",
		Correlation: "live-conformance",
	})
	if err != nil {
		panic(err)
	}
	return e
}

func shortName(t Target) string {
	if t == TargetAnthropic {
		return "anthropic"
	}
	return "openai"
}

// --- Configuration-handling tests (these DO run offline) ---
//
// The live runs above are skipped without credentials, so the logic that decides
// WHETHER to run, and that keeps credentials out of output, is tested here
// unconditionally. Otherwise the only untested code would be the code that
// handles secrets.

func TestSettings_ConfiguredRequiresEveryField(t *testing.T) {
	full := Settings{BaseURL: "https://x", APIKey: "k", WireModel: "m"}
	if !full.Configured() {
		t.Fatal("a fully-specified target must be considered configured")
	}

	table := []struct {
		name string
		s    Settings
	}{
		{"no base url", Settings{APIKey: "k", WireModel: "m"}},
		{"no api key", Settings{BaseURL: "https://x", WireModel: "m"}},
		{"no wire model", Settings{BaseURL: "https://x", APIKey: "k"}},
		{"empty", Settings{}},
	}
	for _, tc := range table {
		if tc.s.Configured() {
			t.Errorf("%s: a half-configured target must be treated as absent, not attempted", tc.name)
		}
	}
}

// A credential must never appear in output — not even partially. Test output is
// routinely pasted into issues and CI logs.
func TestSettings_RedactedNeverLeaksCredential(t *testing.T) {
	const secret = "sk-live-abcdef0123456789"
	s := Settings{
		Target:    TargetOpenAI,
		BaseURL:   "https://api.example.com",
		APIKey:    secret,
		WireModel: "some-model",
	}
	out := s.Redacted()

	if strings.Contains(out, secret) {
		t.Fatal("the full credential appeared in redacted output")
	}
	// A partially-revealed key is still a leaked key: no non-trivial substring of
	// the secret may survive.
	for size := 6; size <= len(secret); size++ {
		if strings.Contains(out, secret[:size]) {
			t.Fatalf("a %d-character prefix of the credential survived redaction", size)
		}
	}
	// The non-secret context must still be present, or the log is useless.
	if !strings.Contains(out, "api.example.com") || !strings.Contains(out, "some-model") {
		t.Fatalf("redaction removed the diagnostic context too: %q", out)
	}
}

// An unconfigured target must fail to build with a typed error rather than
// producing a half-built adapter that fails later against a real endpoint.
func TestBuildAdapter_UnconfiguredIsRefused(t *testing.T) {
	_, err := BuildAdapter(Settings{Target: TargetOpenAI}, func() string { return "id" })
	if err == nil {
		t.Fatal("an unconfigured target must not build")
	}
}

func TestBuildAdapter_UnknownTargetIsRefused(t *testing.T) {
	_, err := BuildAdapter(Settings{
		Target: "not_a_provider", BaseURL: "https://x", APIKey: "k", WireModel: "m",
	}, func() string { return "id" })
	if err == nil {
		t.Fatal("an unknown target must not build")
	}
}

// Declared capabilities must come from the closed set: an unrecognized name is
// dropped, because declaring a capability the platform does not model would make
// the suite's honesty check meaningless.
func TestSettings_CapabilitiesRejectUnknownNames(t *testing.T) {
	t.Setenv("LIVE_OPENAI_CAPABILITIES", "streaming,telepathy,tool_calling")

	caps := SettingsFor(TargetOpenAI).Capabilities()
	if !caps.Has(model.CapStreaming) || !caps.Has(model.CapToolCalling) {
		t.Fatal("known capabilities were dropped")
	}
	for _, c := range caps.List() {
		if string(c) == "telepathy" {
			t.Fatal("an unknown capability name was admitted")
		}
	}
}

// Live settings must read only LIVE_-namespaced variables, so a live run can
// never pick up the credentials the running service itself uses.
func TestSettingsFor_UsesOnlyLiveNamespacedEnv(t *testing.T) {
	// Service-level credentials, which must be ignored entirely.
	t.Setenv("OPENAI_BASE_URL", "https://service.example.com")
	t.Setenv("OPENAI_API_KEY", "service-key")
	t.Setenv("OPENAI_WIRE_MODEL", "service-model")

	got := SettingsFor(TargetOpenAI)
	if got.Configured() {
		t.Fatal("live settings picked up the service's own credentials; a live run must be an explicit act")
	}
}
