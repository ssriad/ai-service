package liveprovider_test

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/airuntime/platform/internal/adapter/llm/conformance"
)

// Structured events for a verification run, so verification history is
// consumable the same way the rest of the platform's signals are ([23]).
//
// These are written as JSON lines rather than through obs.Facilities on purpose:
// a verification run is a CI/release activity, not a request path. It has no
// ExecutionContext, no tenant, and no correlation ID, and manufacturing a fake
// one to satisfy the logging facade would put a fictitious tenant into
// operational telemetry. The event SHAPE matches the platform's conventions —
// an event name plus bounded string fields, never free-form content.

// event is one structured verification event.
type event struct {
	Event  string            `json:"event"`
	TimeMS int64             `json:"time_ms"`
	Fields map[string]string `json:"fields,omitempty"`
}

// eventLog collects events, mirrors them to test output, and optionally appends
// them to a file for CI collection.
type eventLog struct {
	t *testing.T

	mu     sync.Mutex
	events []event
}

func newEventLog(t *testing.T) *eventLog {
	return &eventLog{t: t}
}

// emit records an event. Fields carry identifiers, counts, and reasons only —
// never a credential, an endpoint with userinfo, or response content.
func (l *eventLog) emit(name string, fields map[string]string) {
	e := event{
		Event:  name,
		TimeMS: time.Now().UTC().UnixMilli(),
		Fields: fields,
	}

	l.mu.Lock()
	l.events = append(l.events, e)
	l.mu.Unlock()

	// Always visible in test output, so a run is self-describing even when no
	// event file is configured.
	l.t.Logf("event=%s %s", name, renderFields(fields))

	path := os.Getenv("LIVE_VERIFICATION_EVENTS")
	if path == "" {
		return
	}
	data, err := json.Marshal(e)
	if err != nil {
		l.t.Errorf("marshalling verification event: %v", err)
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		l.t.Errorf("opening verification event log: %v", err)
		return
	}
	defer f.Close()
	if _, err := f.Write(append(data, '\n')); err != nil {
		l.t.Errorf("writing verification event: %v", err)
	}
}

// names returns the emitted event names in order, for assertions.
func (l *eventLog) names() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.events))
	for i, e := range l.events {
		out[i] = e.Event
	}
	return out
}

// renderFields formats fields deterministically, so two runs of the same shape
// produce comparable output rather than differing by map order.
func renderFields(fields map[string]string) string {
	if len(fields) == 0 {
		return ""
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := ""
	for i, k := range keys {
		if i > 0 {
			out += " "
		}
		out += k + "=" + fields[k]
	}
	return out
}

// failureCollector wraps the test's TestingT so conformance failures land in the
// report as well as in test output.
//
// It forwards every call, so the test still fails exactly as it would without
// it — the collector observes, it does not suppress. A wrapper that swallowed a
// failure to "handle" it in the report would turn a failing suite green.
type failureCollector struct {
	T *testing.T

	mu   sync.Mutex
	msgs []string
}

var _ conformance.TestingT = (*failureCollector)(nil)

func (c *failureCollector) Helper() { c.T.Helper() }

func (c *failureCollector) Errorf(format string, args ...any) {
	c.record(fmt.Sprintf(format, args...))
	c.T.Errorf(format, args...)
}

func (c *failureCollector) Fatalf(format string, args ...any) {
	c.record(fmt.Sprintf(format, args...))
	c.T.Fatalf(format, args...)
}

func (c *failureCollector) record(msg string) {
	c.mu.Lock()
	c.msgs = append(c.msgs, msg)
	c.mu.Unlock()
}

func (c *failureCollector) failures() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.msgs...)
}
