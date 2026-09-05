package gateway

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/domain/model"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// recordingFacilities captures signals the router emits, to assert observability
// flows through obs.Facilities only ([23], no OTel in app code). It is a test
// double over the obs ports.
type recordingFacilities struct {
	mu      sync.Mutex
	metrics []string
	logs    []string
	spans   []string
	attrs   map[string]string
	// labelled records each counter emission with its full label set.
	labelled map[string][]map[string]string
	// logFields records each log event's fields, keyed by event name (last
	// emission wins) — for asserting on log CONTENT, not just that an event fired.
	logFields map[string]map[string]string
	// observations records each Observe() call's value, by metric name.
	observations map[string][]float64
}

func newRecordingFacilities() (*recordingFacilities, obs.Facilities) {
	r := &recordingFacilities{attrs: map[string]string{}}
	return r, obs.Facilities{Log: recLog{r}, Trace: recTrace{r}, Meter: recMeter{r}}
}

type recLog struct{ r *recordingFacilities }

func (l recLog) Info(_ context.Context, _ *execctx.ExecutionContext, event string, fields ...obs.Field) {
	l.r.add(&l.r.logs, event)
	l.r.setLogFields(event, fields)
}
func (l recLog) Error(_ context.Context, _ *execctx.ExecutionContext, event string, fields ...obs.Field) {
	l.r.add(&l.r.logs, event)
	l.r.setLogFields(event, fields)
}

func (r *recordingFacilities) setLogFields(event string, fields []obs.Field) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.logFields == nil {
		r.logFields = map[string]map[string]string{}
	}
	m := make(map[string]string, len(fields))
	for _, f := range fields {
		m[f.Key] = f.Value
	}
	r.logFields[event] = m
}

// fieldOf returns the value of a field on the last emission of event, and
// whether it was present.
func (r *recordingFacilities) fieldOf(event, key string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.logFields[event]
	if !ok {
		return "", false
	}
	v, ok := m[key]
	return v, ok
}

type recTrace struct{ r *recordingFacilities }

func (t recTrace) Start(ctx context.Context, _ *execctx.ExecutionContext, name string) (context.Context, obs.Span) {
	t.r.add(&t.r.spans, name)
	return ctx, recSpan{t.r}
}

type recSpan struct{ r *recordingFacilities }

func (s recSpan) End() {}
func (s recSpan) SetAttr(k, v string) {
	s.r.mu.Lock()
	s.r.attrs[k] = v
	s.r.mu.Unlock()
}
func (s recSpan) TraceContext() string { return "" }

type recMeter struct{ r *recordingFacilities }

func (m recMeter) Count(name string, labels ...obs.Field) {
	m.r.add(&m.r.metrics, name)
	m.r.addLabelled(name, labels)
}
func (m recMeter) Observe(name string, millis float64, _ ...obs.Field) {
	m.r.mu.Lock()
	defer m.r.mu.Unlock()
	if m.r.observations == nil {
		m.r.observations = map[string][]float64{}
	}
	m.r.observations[name] = append(m.r.observations[name], millis)
}

// addLabelled records a counter together with its label set, so a test can
// assert on the LABEL a signal carried (e.g. the cache outcome) and not merely
// that the metric was emitted.
func (r *recordingFacilities) addLabelled(name string, labels []obs.Field) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.labelled == nil {
		r.labelled = map[string][]map[string]string{}
	}
	set := make(map[string]string, len(labels))
	for _, l := range labels {
		set[l.Key] = l.Value
	}
	r.labelled[name] = append(r.labelled[name], set)
}

// hasMetricLabel reports whether the named counter was ever emitted carrying
// key=value.
func (r *recordingFacilities) hasMetricLabel(name, key, value string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, set := range r.labelled[name] {
		if set[key] == value {
			return true
		}
	}
	return false
}

// reset clears everything recorded so far, so a test can assert on the signals
// of one specific call.
func (r *recordingFacilities) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.metrics, r.logs, r.spans = nil, nil, nil
	r.labelled = nil
	r.attrs = map[string]string{}
	r.logFields = nil
	r.observations = nil
}

func (r *recordingFacilities) add(dst *[]string, v string) {
	r.mu.Lock()
	*dst = append(*dst, v)
	r.mu.Unlock()
}

func (r *recordingFacilities) has(list []string, want string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func TestRouter_EmitsObservabilityOnSuccess(t *testing.T) {
	rec, facilities := newRecordingFacilities()
	cat := &fakeCatalog{ordered: []model.ModelInfo{modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling)}}
	adapters, _ := NewAdapterRegistry(Registration{Provider: "p1", Adapter: &recordingAdapter{tag: "d1"}, Deployments: []model.DeploymentID{"d1"}})
	r, _ := NewRouter(cat, adapters, facilities)

	if _, err := r.Complete(context.Background(), ec(), model.CompleteRequest{Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}}, Common: model.Common{Target: model.Target{Requirement: &model.Requirement{}}}}); err != nil {
		t.Fatal(err)
	}
	if !rec.has(rec.spans, "gateway.Complete") {
		t.Fatalf("no span started: %v", rec.spans)
	}
	if !rec.has(rec.logs, "gateway.routed") {
		t.Fatalf("no routed log: %v", rec.logs)
	}
	if !rec.has(rec.metrics, "gateway_route_total") || !rec.has(rec.metrics, "gateway_dispatch_total") {
		t.Fatalf("missing metrics: %v", rec.metrics)
	}
	rec.mu.Lock()
	dep := rec.attrs["deployment"]
	rec.mu.Unlock()
	if dep != "d1" {
		t.Fatalf("span deployment attr = %q, want d1", dep)
	}
}

func TestRouter_EmitsFailoverObservability(t *testing.T) {
	rec, facilities := newRecordingFacilities()
	primary := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	backup := &scriptedAdapter{tag: "d2"}
	mi := model.ModelInfo{ID: "m1", Capabilities: model.NewCapabilitySet(model.CapToolCalling), ContextWindow: 128_000, Availability: model.AvailabilityGA, Deployments: []model.DeploymentID{"d1", "d2"}}
	cat := &fakeCatalog{ordered: []model.ModelInfo{mi}}
	adr, _ := NewAdapterRegistry(
		Registration{Provider: "p1", Adapter: primary, Deployments: []model.DeploymentID{"d1"}},
		Registration{Provider: "p2", Adapter: backup, Deployments: []model.DeploymentID{"d2"}})
	r, _ := NewRouterWithPolicy(cat, adr, DefaultFallbackPolicy(), facilities)

	if _, err := r.Complete(context.Background(), ec(), anyReq()); err != nil {
		t.Fatal(err)
	}
	// Primary failure is logged, the failover success is logged + metered.
	if !rec.has(rec.logs, "gateway.dispatch_failed") {
		t.Fatalf("no dispatch-failed log: %v", rec.logs)
	}
	if !rec.has(rec.logs, "gateway.failover_succeeded") {
		t.Fatalf("no failover-succeeded log: %v", rec.logs)
	}
	if !rec.has(rec.metrics, "gateway_failover_total") {
		t.Fatalf("no failover metric: %v", rec.metrics)
	}
}

func TestRouter_EmitsFailoverTerminalOnContentPolicy(t *testing.T) {
	rec, facilities := newRecordingFacilities()
	primary := &scriptedAdapter{tag: "d1", err: provErr(model.ErrContentPolicy, "content_filter")}
	backup := &scriptedAdapter{tag: "d2"}
	mi := model.ModelInfo{ID: "m1", Capabilities: model.NewCapabilitySet(model.CapToolCalling), ContextWindow: 128_000, Availability: model.AvailabilityGA, Deployments: []model.DeploymentID{"d1", "d2"}}
	cat := &fakeCatalog{ordered: []model.ModelInfo{mi}}
	adr, _ := NewAdapterRegistry(
		Registration{Provider: "p1", Adapter: primary, Deployments: []model.DeploymentID{"d1"}},
		Registration{Provider: "p2", Adapter: backup, Deployments: []model.DeploymentID{"d2"}})
	r, _ := NewRouterWithPolicy(cat, adr, DefaultFallbackPolicy(), facilities)

	if _, err := r.Complete(context.Background(), ec(), anyReq()); err == nil {
		t.Fatal("expected content-policy propagation")
	}
	if !rec.has(rec.logs, "gateway.failover_terminal") {
		t.Fatalf("no failover-terminal log: %v", rec.logs)
	}
}

func TestRouter_EmitsObservabilityOnFailure(t *testing.T) {
	rec, facilities := newRecordingFacilities()
	cat := &fakeCatalog{ordered: nil} // nothing matches
	adapters, _ := NewAdapterRegistry()
	r, _ := NewRouter(cat, adapters, facilities)

	if _, err := r.Complete(context.Background(), ec(), model.CompleteRequest{Messages: []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart("hi")}}}, Common: model.Common{Target: model.Target{Requirement: &model.Requirement{}}}}); err == nil {
		t.Fatal("expected route failure")
	}
	if !rec.has(rec.logs, "gateway.route_failed") {
		t.Fatalf("no failure log: %v", rec.logs)
	}
	if !rec.has(rec.metrics, "gateway_route_total") {
		t.Fatalf("no route metric on failure: %v", rec.metrics)
	}
}

// --- [14 §3.17] "routing decision and strategy... which deployments were
// considered and why this one won" / [23 §3.16] Model group "routing decisions
// with rejected candidates" ---

func TestRouter_RoutedLogRecordsRejectedDeploymentsWithReasons(t *testing.T) {
	rec, facilities := newRecordingFacilities()
	// d1 has NO registered adapter (rejected: no_adapter_registered); d2 is
	// selected as primary; d3 IS registered and is behind d2 in declared order
	// (rejected: not_primary_in_declared_order — a same-model failover
	// candidate, still "considered").
	winner := &scriptedAdapter{tag: "d2"}
	spare := &scriptedAdapter{tag: "d3"}
	mi := model.ModelInfo{
		ID: "m1", Capabilities: model.NewCapabilitySet(model.CapToolCalling),
		ContextWindow: 128_000, Availability: model.AvailabilityGA,
		Deployments: []model.DeploymentID{"d1", "d2", "d3"},
	}
	cat := &fakeCatalog{ordered: []model.ModelInfo{mi}}
	adr, _ := NewAdapterRegistry(
		Registration{Provider: "p2", Adapter: winner, Deployments: []model.DeploymentID{"d2"}},
		Registration{Provider: "p3", Adapter: spare, Deployments: []model.DeploymentID{"d3"}})
	r, _ := NewRouter(cat, adr, facilities)

	if _, err := r.Complete(context.Background(), ec(), anyReq()); err != nil {
		t.Fatal(err)
	}

	count, ok := rec.fieldOf("gateway.routed", "rejected_count")
	if !ok || count != "2" {
		t.Fatalf("rejected_count = %q, ok=%v, want 2 (d1 no-adapter + d3 not-primary)", count, ok)
	}
	// Both rejects must be present with their reason, not just a count.
	var sawNoAdapter, sawNotPrimary bool
	for i := 0; i < 2; i++ {
		v, ok := rec.fieldOf("gateway.routed", "reject_"+itoa(i))
		if !ok {
			t.Fatalf("reject_%d missing", i)
		}
		if v == "m1/d1:no_adapter_registered" {
			sawNoAdapter = true
		}
		if v == "m1/d3:not_primary_in_declared_order" {
			sawNotPrimary = true
		}
	}
	if !sawNoAdapter || !sawNotPrimary {
		t.Fatalf("missing expected reject reasons: no_adapter=%v not_primary=%v", sawNoAdapter, sawNotPrimary)
	}
}

func TestRouter_RoutedLogRecordsBreakerOpenAsRejectReason(t *testing.T) {
	failing := &scriptedAdapter{tag: "d1", err: provErr(model.ErrRateLimited, "429")}
	backup := &scriptedAdapter{tag: "d2"}
	clk := newSteppableClock()
	r, rec := resilientRouterWithPolicy(t, DefaultFallbackPolicy(), testBreakerPolicy(), failing, backup)

	// Open d1's breaker via 3 consecutive failures (each fails over to d2).
	for i := 0; i < 3; i++ {
		if _, err := r.Complete(context.Background(), ecWithClock(clk), anyReq()); err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	rec.reset()

	// Now route again: d1 is open and must be reported as a rejected candidate.
	if _, err := r.Complete(context.Background(), ecWithClock(clk), anyReq()); err != nil {
		t.Fatal(err)
	}
	found := false
	for i := 0; i < 5; i++ {
		v, ok := rec.fieldOf("gateway.routed", "reject_"+itoa(i))
		if !ok {
			break
		}
		if v == "m1/d1:breaker_open" {
			found = true
		}
	}
	if !found {
		t.Fatal("breaker_open was not recorded as a rejected-candidate reason in the routing log")
	}
}

func TestRouter_NoRejectedCandidates_ZeroCount(t *testing.T) {
	rec, facilities := newRecordingFacilities()
	cat := &fakeCatalog{ordered: []model.ModelInfo{modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling)}}
	adapters, _ := NewAdapterRegistry(Registration{Provider: "p1", Adapter: &recordingAdapter{tag: "d1"}, Deployments: []model.DeploymentID{"d1"}})
	r, _ := NewRouter(cat, adapters, facilities)

	if _, err := r.Complete(context.Background(), ec(), anyReq()); err != nil {
		t.Fatal(err)
	}
	count, ok := rec.fieldOf("gateway.routed", "rejected_count")
	if !ok || count != "0" {
		t.Fatalf("rejected_count = %q, ok=%v, want 0 (single deployment, nothing rejected)", count, ok)
	}
}

// --- [14 §3.17]/[15 §3.10] queue vs processing latency split ---

func TestRouter_RecordsQueueAndProcessingLatencySeparately(t *testing.T) {
	rec, facilities := newRecordingFacilities()
	cat := &fakeCatalog{ordered: []model.ModelInfo{modelInfo("m1", []model.DeploymentID{"d1"}, model.CapToolCalling)}}
	adapters, _ := NewAdapterRegistry(Registration{Provider: "p1", Adapter: &recordingAdapter{tag: "d1"}, Deployments: []model.DeploymentID{"d1"}})
	r, _ := NewRouter(cat, adapters, facilities)

	if _, err := r.Complete(context.Background(), ec(), anyReq()); err != nil {
		t.Fatal(err)
	}

	rec.mu.Lock()
	queue, hasQueue := rec.observations["gateway_queue_latency_ms"]
	proc, hasProc := rec.observations["gateway_processing_latency_ms"]
	rec.mu.Unlock()

	if !hasQueue || len(queue) != 1 {
		t.Fatalf("queue latency not recorded exactly once: %v", queue)
	}
	if !hasProc || len(proc) != 1 {
		t.Fatalf("processing latency not recorded exactly once: %v", proc)
	}
	// These are two DIFFERENT metrics — the whole point is that they are
	// separable, not that their values differ in this no-contention test.
}

// A shed request still waited for its slot — that wait IS queue latency, and is
// exactly the signal an operator needs to size the pool correctly.
func TestRouter_QueueLatencyRecordedEvenWhenShed(t *testing.T) {
	blocking := &blockingAdapter{tag: "d1", release: make(chan struct{})}
	blocking.block(true)
	res := testBulkheadPolicy(1, 0, 10*time.Millisecond)
	r, rec := routerForPorts(t, res, FallbackPolicy{}, namedPort{"d1", blocking})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = r.Complete(context.Background(), ec(), anyReq())
	}()
	waitFor(t, func() bool { return blocking.inFlight() == 1 })

	_, err := r.Complete(context.Background(), ec(), anyReq())
	if err == nil {
		t.Fatal("expected a shed")
	}
	rec.mu.Lock()
	queue := rec.observations["gateway_queue_latency_ms"]
	rec.mu.Unlock()
	if len(queue) == 0 {
		t.Fatal("a shed request's queue wait was not recorded")
	}
	close(blocking.release)
	wg.Wait()
}
