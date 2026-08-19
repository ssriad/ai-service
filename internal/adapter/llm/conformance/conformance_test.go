package conformance

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// recordingT captures Errorf/Fatalf so a negative test can assert that the suite
// REJECTED a non-conformant adapter (and for which reason). Fatalf records and
// panics with a sentinel so a category's early-return-on-fatal is honored without
// aborting the whole negative test.
type recordingT struct {
	msgs []string
}

func (r *recordingT) Helper() {}
func (r *recordingT) Errorf(format string, args ...any) {
	r.msgs = append(r.msgs, fmt.Sprintf(format, args...))
}
func (r *recordingT) Fatalf(format string, args ...any) {
	r.msgs = append(r.msgs, fmt.Sprintf(format, args...))
	panic(fatalSentinel{})
}

type fatalSentinel struct{}

// failed reports whether any failure message contains the substring.
func (r *recordingT) failed(substr string) bool {
	for _, m := range r.msgs {
		if strings.Contains(m, substr) {
			return true
		}
	}
	return false
}

// runGuarded runs the suite, absorbing a Fatalf panic so a negative test sees the
// recorded messages rather than a crash.
func runGuarded(h Harness) *recordingT {
	rt := &recordingT{}
	defer func() { _ = recover() }()
	Run(rt, h)
	return rt
}

// The conformant fake passes the whole suite with zero failures.
func TestConformance_ConformantAdapterPasses(t *testing.T) {
	rt := &recordingT{}
	Run(rt, conformantHarness())
	if len(rt.msgs) != 0 {
		t.Fatalf("conformant adapter produced %d failures:\n%s", len(rt.msgs), strings.Join(rt.msgs, "\n"))
	}
}

// The suite runs cleanly against a real *testing.T too (integration of the
// abstraction with the concrete T).
func TestConformance_RunsAgainstRealT(t *testing.T) {
	Run(t, conformantHarness())
}

// --- Negative verification: each broken adapter must be REJECTED for the right
// reason. A conformance suite that cannot fail is worthless. ---

func TestConformance_RejectsMissingDeploymentInResolution(t *testing.T) {
	h := conformantHarness()
	h.Port = &brokenResolution{h.Port}
	rt := runGuarded(h)
	if !rt.failed("did not record a deployment") {
		t.Fatalf("suite did not reject missing deployment; msgs=%v", rt.msgs)
	}
}

func TestConformance_RejectsInvalidFinishReason(t *testing.T) {
	h := conformantHarness()
	h.Port = &brokenFinish{h.Port}
	rt := runGuarded(h)
	if !rt.failed("not in the canonical taxonomy") {
		t.Fatalf("suite did not reject invalid finish; msgs=%v", rt.msgs)
	}
}

func TestConformance_RejectsDishonestCapability(t *testing.T) {
	h := conformantHarness()
	// Declare a capability the port does not report.
	h.DeclaredCapabilities = model.NewCapabilitySet(
		model.CapStreaming, model.CapToolCalling, model.CapStructuredOutput, model.CapVision,
	)
	rt := runGuarded(h)
	if !rt.failed("declared-but-absent") {
		t.Fatalf("suite did not reject dishonest capability; msgs=%v", rt.msgs)
	}
}

func TestConformance_RejectsUnterminatedStream(t *testing.T) {
	h := conformantHarness()
	h.Port = &brokenTermination{h.Port}
	rt := runGuarded(h)
	if !rt.failed("without a terminal") {
		t.Fatalf("suite did not reject unterminated stream; msgs=%v", rt.msgs)
	}
}

func TestConformance_RejectsPartialToolCallEmission(t *testing.T) {
	h := conformantHarness()
	h.Port = &brokenPartialToolCall{h.Port}
	rt := runGuarded(h)
	if !rt.failed("partial tool-call arguments emitted") {
		t.Fatalf("suite did not reject partial tool call; msgs=%v", rt.msgs)
	}
}

func TestConformance_RejectsUncorrelatedToolCall(t *testing.T) {
	h := conformantHarness()
	h.Port = &brokenToolCorrelation{h.Port}
	rt := runGuarded(h)
	if !rt.failed("never started") {
		t.Fatalf("suite did not reject uncorrelated tool call; msgs=%v", rt.msgs)
	}
}

func TestConformance_RejectsUnknownErrorClass(t *testing.T) {
	h := conformantHarness()
	h.Port = &brokenErrorMapping{h.Port}
	rt := runGuarded(h)
	if !rt.failed("unknown class") {
		t.Fatalf("suite did not reject unknown error class; msgs=%v", rt.msgs)
	}
}

func TestConformance_RejectsLeakedOriginallessError(t *testing.T) {
	h := conformantHarness()
	h.Port = &brokenErrorOriginal{h.Port}
	rt := runGuarded(h)
	if !rt.failed("no preserved original") {
		t.Fatalf("suite did not reject originalless error; msgs=%v", rt.msgs)
	}
}

func TestConformance_RejectsPassthroughCorruption(t *testing.T) {
	h := conformantHarness()
	h.Port = &brokenPassthrough{h.Port}
	rt := runGuarded(h)
	if !rt.failed("passthrough bytes corrupted") {
		t.Fatalf("suite did not reject passthrough corruption; msgs=%v", rt.msgs)
	}
}

func TestConformance_RejectsNondeterministicRequest(t *testing.T) {
	h := conformantHarness()
	h.Port = &brokenDeterminism{base: h.Port}
	rt := runGuarded(h)
	if !rt.failed("different request bytes") {
		t.Fatalf("suite did not reject nondeterministic request; msgs=%v", rt.msgs)
	}
}

// Default EC path (no harness EC) is exercised too.
func TestConformance_DefaultEC(t *testing.T) {
	h := conformantHarness()
	h.EC = nil
	rt := &recordingT{}
	Run(rt, h)
	if len(rt.msgs) != 0 {
		t.Fatalf("default-EC run failed: %v", rt.msgs)
	}
	_ = context.Background()
	_ = execctx.Config{}
}
