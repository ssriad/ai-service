package config

import (
	"context"
	"sync"

	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// recordingFacilities captures the signals the resolver emits, so tests assert
// on observability rather than assuming it. It also retains every FIELD VALUE,
// which is what makes the "no configuration value is ever logged" check
// possible ([01 I20]).
type recordingFacilities struct {
	mu      sync.Mutex
	logs    []string
	metrics []string
	fields  []string
}

func newRecordingFacilities() (*recordingFacilities, obs.Facilities) {
	r := &recordingFacilities{}
	return r, obs.Facilities{Log: recLog{r}, Trace: recTrace{r}, Meter: recMeter{r}}
}

type recLog struct{ r *recordingFacilities }

func (l recLog) Info(_ context.Context, _ *execctx.ExecutionContext, event string, fields ...obs.Field) {
	l.r.record(&l.r.logs, event, fields)
}

func (l recLog) Error(_ context.Context, _ *execctx.ExecutionContext, event string, fields ...obs.Field) {
	l.r.record(&l.r.logs, event, fields)
}

type recTrace struct{ r *recordingFacilities }

func (t recTrace) Start(ctx context.Context, _ *execctx.ExecutionContext, _ string) (context.Context, obs.Span) {
	return ctx, recSpan{t.r}
}

type recSpan struct{ r *recordingFacilities }

func (s recSpan) End() {}
func (s recSpan) SetAttr(_, value string) {
	s.r.mu.Lock()
	s.r.fields = append(s.r.fields, value)
	s.r.mu.Unlock()
}
func (s recSpan) TraceContext() string { return "" }

type recMeter struct{ r *recordingFacilities }

func (m recMeter) Count(name string, labels ...obs.Field) {
	m.r.record(&m.r.metrics, name, labels)
}

func (m recMeter) Observe(string, float64, ...obs.Field) {}

func (r *recordingFacilities) record(dst *[]string, name string, fields []obs.Field) {
	r.mu.Lock()
	defer r.mu.Unlock()
	*dst = append(*dst, name)
	for _, f := range fields {
		r.fields = append(r.fields, f.Value)
	}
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

func (r *recordingFacilities) hasLog(event string) bool   { return r.has(r.logs, event) }
func (r *recordingFacilities) hasMetric(name string) bool { return r.has(r.metrics, name) }

// fieldValues returns every value that reached a log field, metric label, or
// span attribute.
func (r *recordingFacilities) fieldValues() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.fields...)
}
