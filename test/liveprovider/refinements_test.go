package liveprovider_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- Verification report ---

// A skipped run must still produce an artifact, and it must say SKIPPED rather
// than passed. An artifact that recorded a skip as a pass would let an
// unverified adapter through a release gate.
func TestReport_SkippedRunIsRecordedAsSkipped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	t.Setenv("LIVE_VERIFICATION_REPORT", path)
	// Ensure no live target is configured.
	t.Setenv("LIVE_OPENAI_BASE_URL", "")
	t.Setenv("LIVE_OPENAI_API_KEY", "")
	t.Setenv("LIVE_OPENAI_WIRE_MODEL", "")

	t.Run("inner", func(t *testing.T) {
		runLive(t, TargetOpenAI) // skips
	})

	got := readReport(t, path)
	if got.Outcome != OutcomeSkipped {
		t.Fatalf("outcome = %q, want skipped", got.Outcome)
	}
	if got.SkipReason == "" {
		t.Error("a skipped report must say why")
	}
	if got.Schema != 1 {
		t.Errorf("schema = %d, want 1", got.Schema)
	}
}

// A passing run records the fields a release gate needs.
func TestReport_PassingRunRecordsProvenance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(openAIHandler))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "report.json")
	t.Setenv("LIVE_VERIFICATION_REPORT", path)
	t.Setenv("LIVE_OPENAI_BASE_URL", srv.URL)
	t.Setenv("LIVE_OPENAI_API_KEY", "sk-secret-value")
	t.Setenv("LIVE_OPENAI_WIRE_MODEL", "test-model")
	t.Setenv("LIVE_ADAPTER_VERSION", "adapter-v9")

	t.Run("inner", func(t *testing.T) {
		runLive(t, TargetOpenAI)
	})

	got := readReport(t, path)
	if got.Outcome != OutcomePassed {
		t.Fatalf("outcome = %q, want passed (failures: %v)", got.Outcome, got.Failures)
	}
	if got.Provider != string(TargetOpenAI) {
		t.Errorf("provider = %q", got.Provider)
	}
	if got.WireModel != "test-model" {
		t.Errorf("wire_model = %q", got.WireModel)
	}
	if got.AdapterVersion != "adapter-v9" {
		t.Errorf("adapter_version = %q", got.AdapterVersion)
	}
	if got.DurationMS < 0 || got.FinishedAt.Before(got.StartedAt) {
		t.Errorf("timings are inconsistent: %+v", got)
	}
	if len(got.DeclaredCapabilities) == 0 {
		t.Error("declared capabilities not recorded")
	}
	// Token counting must be declared unverified on every report, so a clean run
	// never implies coverage that does not exist.
	if !hasUnverified(got, "token_counting") {
		t.Error("token_counting must be recorded as unverified")
	}
}

// The artifact is circulated into tickets and build logs, so it must never
// carry a credential — including via the endpoint.
func TestReport_NeverContainsCredentials(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(openAIHandler))
	defer srv.Close()

	const secret = "sk-super-secret-key"
	path := filepath.Join(t.TempDir(), "report.json")
	t.Setenv("LIVE_VERIFICATION_REPORT", path)
	t.Setenv("LIVE_OPENAI_BASE_URL", srv.URL)
	t.Setenv("LIVE_OPENAI_API_KEY", secret)
	t.Setenv("LIVE_OPENAI_WIRE_MODEL", "test-model")

	t.Run("inner", func(t *testing.T) {
		runLive(t, TargetOpenAI)
	})

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatal("the credential appeared in the verification report")
	}
}

// The endpoint is reduced to scheme+host: a URL can carry a key in userinfo or
// a query string.
func TestRedactEndpoint_StripsCredentialsAndPath(t *testing.T) {
	table := []struct{ in, want string }{
		{"https://user:pass@api.example.com/v1/chat?key=secret", "https://api.example.com"},
		{"https://api.example.com/v1", "https://api.example.com"},
		{"http://localhost:8080/path", "http://localhost:8080"},
		{"", ""},
	}
	for _, tc := range table {
		if got := redactEndpoint(tc.in); got != tc.want {
			t.Errorf("redactEndpoint(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// The provider's echoed model is recorded, so an alias silently resolving
// elsewhere is correlatable after the fact.
func TestReport_RecordsProviderResponseMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(openAIHandler))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "report.json")
	t.Setenv("LIVE_VERIFICATION_REPORT", path)
	t.Setenv("LIVE_ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("LIVE_ANTHROPIC_API_KEY", "k")
	t.Setenv("LIVE_ANTHROPIC_WIRE_MODEL", "test-model")
	t.Setenv("LIVE_ANTHROPIC_VERSION", "2099-01-01")

	srvAnthropic := httptest.NewServer(http.HandlerFunc(anthropicHandler))
	defer srvAnthropic.Close()
	t.Setenv("LIVE_ANTHROPIC_BASE_URL", srvAnthropic.URL)

	t.Run("inner", func(t *testing.T) {
		runLive(t, TargetAnthropic)
	})

	got := readReport(t, path)
	if got.ProviderAPIVersion != "2099-01-01" {
		t.Errorf("provider_api_version = %q, want the configured version", got.ProviderAPIVersion)
	}
	if got.ProviderResponseModel == "" {
		t.Error("provider_response_model not captured")
	}
}

// --- Structured events ---

func TestEvents_EmittedForCompletedRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(openAIHandler))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "events.jsonl")
	t.Setenv("LIVE_VERIFICATION_EVENTS", path)
	t.Setenv("LIVE_OPENAI_BASE_URL", srv.URL)
	t.Setenv("LIVE_OPENAI_API_KEY", "k")
	t.Setenv("LIVE_OPENAI_WIRE_MODEL", "test-model")

	t.Run("inner", func(t *testing.T) {
		runLive(t, TargetOpenAI)
	})

	names := readEventNames(t, path)
	if !contains(names, "verification.started") {
		t.Error("no verification.started event")
	}
	if !contains(names, "verification.completed") {
		t.Errorf("no verification.completed event; got %v", names)
	}
}

func TestEvents_SkippedRunEmitsSkipEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	t.Setenv("LIVE_VERIFICATION_EVENTS", path)
	t.Setenv("LIVE_OPENAI_BASE_URL", "")
	t.Setenv("LIVE_OPENAI_API_KEY", "")
	t.Setenv("LIVE_OPENAI_WIRE_MODEL", "")

	t.Run("inner", func(t *testing.T) {
		runLive(t, TargetOpenAI)
	})

	names := readEventNames(t, path)
	if !contains(names, "verification.skipped") {
		t.Errorf("no verification.skipped event; got %v", names)
	}
	if contains(names, "verification.started") {
		t.Error("a skipped run must not report having started")
	}
}

// Event fields must render deterministically, or two runs of the same shape
// produce diffs that are noise.
func TestRenderFields_Deterministic(t *testing.T) {
	fields := map[string]string{"z": "1", "a": "2", "m": "3"}
	first := renderFields(fields)
	for i := 0; i < 50; i++ {
		if got := renderFields(fields); got != first {
			t.Fatalf("field rendering is not deterministic: %q vs %q", got, first)
		}
	}
	if first != "a=2 m=3 z=1" {
		t.Fatalf("unexpected rendering: %q", first)
	}
}

// --- Transient transport retry ---

// Only pre-response transport failures are eligible. An application-level or
// provider error must never be retried, or the conformance semantics break.
func TestIsTransientTransportError_OnlyPreResponseFailures(t *testing.T) {
	eligible := []struct {
		name string
		err  error
	}{
		{"dns", &net.DNSError{Err: "no such host"}},
		{"dial", &net.OpError{Op: "dial", Err: errors.New("connection refused")}},
	}
	for _, tc := range eligible {
		if !isTransientTransportError(tc.err) {
			t.Errorf("%s should be retryable", tc.name)
		}
	}

	ineligible := []struct {
		name string
		err  error
	}{
		{"nil", nil},
		{"application error", errors.New("provider returned 400")},
		{"read after connect", &net.OpError{Op: "read", Err: errors.New("reset")}},
		{"context cancelled", context.Canceled},
		{"deadline exceeded", context.DeadlineExceeded},
	}
	for _, tc := range ineligible {
		if isTransientTransportError(tc.err) {
			t.Errorf("%s must NOT be retryable", tc.name)
		}
	}
}

func TestRetryTransient_RetriesThenSucceeds(t *testing.T) {
	calls := 0
	retries, err := retryTransient(context.Background(),
		retryPolicy{MaxAttempts: 3, Backoff: time.Millisecond},
		func() error {
			calls++
			if calls < 3 {
				return &net.OpError{Op: "dial", Err: errors.New("refused")}
			}
			return nil
		})
	if err != nil {
		t.Fatalf("expected success: %v", err)
	}
	if calls != 3 || retries != 2 {
		t.Fatalf("calls=%d retries=%d, want 3/2", calls, retries)
	}
}

// A non-transient error stops immediately — one attempt, no retry.
func TestRetryTransient_DoesNotRetryApplicationErrors(t *testing.T) {
	calls := 0
	retries, err := retryTransient(context.Background(),
		retryPolicy{MaxAttempts: 5, Backoff: time.Millisecond},
		func() error {
			calls++
			return errors.New("provider rejected the request")
		})
	if err == nil {
		t.Fatal("expected the error to propagate")
	}
	if calls != 1 || retries != 0 {
		t.Fatalf("an application error was retried: calls=%d retries=%d", calls, retries)
	}
}

func TestRetryTransient_BoundedByMaxAttempts(t *testing.T) {
	calls := 0
	_, err := retryTransient(context.Background(),
		retryPolicy{MaxAttempts: 3, Backoff: time.Millisecond},
		func() error {
			calls++
			return &net.DNSError{Err: "no such host"}
		})
	if err == nil {
		t.Fatal("expected exhaustion")
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want exactly MaxAttempts (3)", calls)
	}
}

// A cancelled context stops the loop rather than sleeping through a deadline.
func TestRetryTransient_HonoursContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	calls := 0
	_, err := retryTransient(ctx, retryPolicy{MaxAttempts: 5, Backoff: time.Hour},
		func() error {
			calls++
			return &net.DNSError{Err: "no such host"}
		})
	if err == nil {
		t.Fatal("expected the cancelled context to stop the loop")
	}
	if calls != 1 {
		t.Fatalf("calls = %d; a cancelled context must stop after the first attempt", calls)
	}
}

// The retry count reaches the report, so a run that only succeeded after
// network trouble is distinguishable from a clean one.
func TestReport_RecordsTransportRetries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	t.Setenv("LIVE_VERIFICATION_REPORT", path)
	srv := httptest.NewServer(http.HandlerFunc(openAIHandler))
	defer srv.Close()
	t.Setenv("LIVE_OPENAI_BASE_URL", srv.URL)
	t.Setenv("LIVE_OPENAI_API_KEY", "k")
	t.Setenv("LIVE_OPENAI_WIRE_MODEL", "test-model")

	t.Run("inner", func(t *testing.T) {
		runLive(t, TargetOpenAI)
	})

	got := readReport(t, path)
	if got.TransportRetries != 0 {
		t.Fatalf("a healthy endpoint must need no retries, got %d", got.TransportRetries)
	}
}

// --- Resource hygiene ---

// A completed run must release its goroutines. This is the assertion that
// catches a leaked connection reader or stream goroutine.
func TestLiveRun_LeavesNoLeakedGoroutines(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(openAIHandler))
	defer srv.Close()

	t.Setenv("LIVE_OPENAI_BASE_URL", srv.URL)
	t.Setenv("LIVE_OPENAI_API_KEY", "k")
	t.Setenv("LIVE_OPENAI_WIRE_MODEL", "test-model")

	baseline := goroutineSnapshot()
	t.Run("inner", func(t *testing.T) {
		runLive(t, TargetOpenAI)
	})

	if got := waitForGoroutines(baseline+leakTolerance, 5*time.Second); got > baseline+leakTolerance {
		t.Fatalf("goroutines leaked across the run: %d vs baseline %d\n%s",
			got, baseline, strings.Join(summarizeStacks(goroutineDump()), "\n"))
	}
}

// --- Helpers ---

func readReport(t *testing.T, path string) Report {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the report: %v", err)
	}
	var r Report
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("parsing the report: %v", err)
	}
	return r
}

func readEventNames(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading events: %v", err)
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var e event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("parsing event %q: %v", line, err)
		}
		names = append(names, e.Event)
	}
	return names
}

func hasUnverified(r Report, category string) bool {
	for _, u := range r.UnverifiedCategories {
		if u.Category == category {
			return true
		}
	}
	return false
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
