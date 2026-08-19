package liveprovider_test

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"time"
)

// A live verification run produces a machine-readable artifact ([15 §3.13]:
// live runs are what declare an adapter production-ready, so the evidence has to
// outlive the terminal scrollback that produced it).
//
// The report is written only when LIVE_VERIFICATION_REPORT names a path, so an
// ordinary offline run writes nothing.
//
// It contains NO credential and NO response content: the endpoint is redacted
// and only counts, codes, and timings are recorded. A release-approval artifact
// is copied into tickets and build logs, so it must be safe to circulate.

// Outcome is a verification run's result.
type Outcome string

const (
	// OutcomePassed means every executed category conformed.
	OutcomePassed Outcome = "passed"
	// OutcomeFailed means at least one category reported a failure.
	OutcomeFailed Outcome = "failed"
	// OutcomeSkipped means the target was not configured, so nothing ran. It is
	// distinct from "passed" on purpose — a skipped run is not evidence.
	OutcomeSkipped Outcome = "skipped"
)

// Report is the verification artifact for one target.
type Report struct {
	// Schema version of this artifact, so a consumer can detect a format change
	// rather than silently misreading fields.
	Schema int `json:"schema"`

	Provider string `json:"provider"`
	// Endpoint is REDACTED: scheme and host only. A full URL can carry a key in a
	// query string, and the host is the part that matters for correlation.
	Endpoint string `json:"endpoint"`
	// WireModel is the provider's own model name, recorded because a provider-side
	// model change is a prime cause of a regression that is otherwise unexplained.
	WireModel string `json:"wire_model"`
	// AdapterVersion identifies the adapter build under test.
	AdapterVersion string `json:"adapter_version"`
	// ProviderAPIVersion is the provider's declared API version or equivalent
	// response metadata, so a regression caused by a PROVIDER-side change can be
	// correlated against the run that first saw it.
	ProviderAPIVersion string `json:"provider_api_version,omitempty"`
	// ProviderResponseModel is the model name the provider ECHOED back. It can
	// differ from WireModel — an alias resolving to a different model is exactly
	// the silent substitution worth recording.
	ProviderResponseModel string `json:"provider_response_model,omitempty"`

	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	DurationMS int64     `json:"duration_ms"`

	Outcome Outcome `json:"outcome"`
	// SkipReason explains a skipped run, so an artifact showing no coverage says
	// why rather than leaving it to be inferred.
	SkipReason string `json:"skip_reason,omitempty"`

	// DeclaredCapabilities is what the deployment claimed, which is what the
	// honesty category checked.
	DeclaredCapabilities []string `json:"declared_capabilities"`
	// UnverifiedCategories names conformance categories the suite cannot verify,
	// with the reason. Recording them is the point: an artifact claiming a clean
	// run must not imply coverage that does not exist.
	UnverifiedCategories []UnverifiedCategory `json:"unverified_categories,omitempty"`
	// Failures are the suite's reported failures, verbatim from the test output.
	Failures []string `json:"failures,omitempty"`
	// TransportRetries counts pre-response connection retries (§ runner retry
	// policy), so a run that only succeeded after network trouble is visible
	// rather than looking identical to a clean one.
	TransportRetries int `json:"transport_retries"`
}

// UnverifiedCategory records a specified conformance category that did not run.
type UnverifiedCategory struct {
	Category string `json:"category"`
	Reason   string `json:"reason"`
}

// reportSchema is this artifact's format version.
const reportSchema = 1

// unverifiedTokenCounting is the one category [15 §3.13] specifies that the
// suite cannot check. Recorded on every report so the artifact never overstates
// coverage: no canonical tokenizer exists, and inventing an estimate would
// contradict the ruling that deferred it.
var unverifiedTokenCounting = UnverifiedCategory{
	Category: "token_counting",
	Reason:   "no canonical tokenizer exists; estimate-vs-actual tolerance cannot be verified ([15 §3.13])",
}

// redactEndpoint reduces a URL to scheme and host. A full URL may carry
// credentials in userinfo or a query string, and neither belongs in an artifact
// that gets circulated.
func redactEndpoint(raw string) string {
	if raw == "" {
		return ""
	}
	scheme := ""
	rest := raw
	if i := strings.Index(raw, "://"); i >= 0 {
		scheme, rest = raw[:i+3], raw[i+3:]
	}
	// Drop any userinfo (user:pass@host) outright.
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		rest = rest[at+1:]
	}
	// Keep host only: cut path, query, and fragment.
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	return scheme + rest
}

// capabilityNames renders a capability set as sorted strings, so two reports of
// the same deployment are byte-comparable rather than differing by set order.
func capabilityNames(caps []string) []string {
	out := append([]string(nil), caps...)
	sort.Strings(out)
	return out
}

// writeReport persists the artifact when a path is configured. A write failure
// is returned rather than ignored: a release gate that silently produced no
// evidence would be worse than one that failed loudly.
func writeReport(r Report) error {
	path := os.Getenv("LIVE_VERIFICATION_REPORT")
	if path == "" {
		return nil
	}
	r.Schema = reportSchema
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}
