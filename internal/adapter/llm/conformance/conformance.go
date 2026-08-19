// Package conformance is the reusable provider conformance suite ([15 §3.13],
// [14 §3.15]). Every provider adapter is production-eligible only by PASSING this
// suite unmodified — a new adapter passes the existing suite rather than
// extending it ([15 §3.14 locked decision]). The suite runs entirely over the
// canonical model types and the ports.LLMPort interface; it names no provider
// and makes no transport or HTTP assumption.
//
// It is a non-test package (imported by adapter _test.go files) so the suite is
// shared. Nothing in a production binary imports it — it depends on "testing" and
// is only reachable from tests.
package conformance

import (
	"context"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// TestingT is the subset of *testing.T the suite needs. Abstracting it lets the
// suite's OWN tests drive it with a recording T to assert that a non-conformant
// adapter is REJECTED — a conformance suite that cannot fail is worthless, so
// negative verification is a first-class capability here.
type TestingT interface {
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
	Helper()
}

// Harness is what an adapter provides to be conformance-tested. It exposes the
// port under test plus the ground truth the suite checks the port against: the
// deployment to probe, the capabilities the adapter DECLARES (so honesty can be
// verified), and a valid Complete request to exercise the functional and
// streaming paths. Everything here is canonical — no provider type appears.
type Harness struct {
	// Port is the adapter under test.
	Port ports.LLMPort
	// Deployment is the deployment ID the suite probes for capabilities/health.
	Deployment model.DeploymentID
	// DeclaredCapabilities is what the adapter claims to support; the suite
	// verifies the port actually reports these (capability honesty, [15 I10]).
	DeclaredCapabilities model.CapabilitySet
	// CompleteRequest is a valid buffered-completion request the suite runs.
	CompleteRequest model.CompleteRequest
	// EC builds the ExecutionContext the suite passes to the port. Adapters run
	// under a real ec; the suite provides one so deadline/tenant plumbing is
	// exercised without the suite owning identity.
	EC func() *execctx.ExecutionContext
}

// Run executes every conformance category against the harness ([15 §3.13]). It
// reports failures through t; a fully-conformant adapter produces none. Each
// category is independent so a failure in one does not mask another.
func Run(t TestingT, h Harness) {
	t.Helper()
	ctx := context.Background()

	runFunctional(t, ctx, h)
	runCapabilityHonesty(t, ctx, h)
	runHealth(t, ctx, h)
	runFinishReasons(t, h)
	runUsageAccounting(t, ctx, h)
	runErrorTaxonomy(t, h)
	runRetryFallbackDispositions(t, h)
	runStreaming(t, ctx, h)
	runToolCalling(t, ctx, h)
	runStructuredOutput(t, ctx, h)
	runPassthrough(t, ctx, h)
	runDeterminism(t, ctx, h)
}

// ec is a small helper returning the harness EC or a default tenant-scoped one.
func (h Harness) ec() *execctx.ExecutionContext {
	if h.EC != nil {
		return h.EC()
	}
	e, _ := execctx.Root(execctx.Config{Tenant: "tnt_conformance", Correlation: "conf"})
	return e
}
