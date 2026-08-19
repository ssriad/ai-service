package otel

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/airuntime/platform/internal/platform/obs"
)

// captureLogger returns a logger writing JSON to a buffer at the given level.
func captureLogger(level string) (*logger, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	h := slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: parseLevel(level)})
	return &logger{inner: slog.New(h)}, buf
}

func decode(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	if buf.Len() == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatalf("log not valid JSON: %v (%q)", err, buf.String())
	}
	return m
}

// Info logs are structured and carry the correlation set from the ec.
func TestLogger_StructuredWithCorrelation(t *testing.T) {
	l, buf := captureLogger("info")
	l.Info(context.Background(), testEC(t), "grpc.request_ok", obs.F("method", "/svc/Read"))

	m := decode(t, buf)
	if m["msg"] != "grpc.request_ok" {
		t.Fatalf("msg = %v", m["msg"])
	}
	if m["tenant_id"] != "tnt_a" || m["correlation_id"] != "corr-1" {
		t.Fatalf("correlation fields missing: %+v", m)
	}
	if m["method"] != "/svc/Read" {
		t.Fatalf("method field missing: %+v", m)
	}
	if m["level"] != "INFO" {
		t.Fatalf("level = %v", m["level"])
	}
}

// A nil ec (edge) still logs, without correlation fields.
func TestLogger_NilECStillLogs(t *testing.T) {
	l, buf := captureLogger("info")
	l.Info(context.Background(), nil, "grpc.edge", obs.F("method", "/svc/Read"))
	m := decode(t, buf)
	if m["msg"] != "grpc.edge" {
		t.Fatalf("msg = %v", m["msg"])
	}
	if _, ok := m["tenant_id"]; ok {
		t.Fatal("nil-ec log must not carry tenant_id")
	}
}

// Level filtering: an info log is suppressed when the level is error.
func TestLogger_LevelFiltering(t *testing.T) {
	l, buf := captureLogger("error")
	l.Info(context.Background(), testEC(t), "should.be.dropped")
	if buf.Len() != 0 {
		t.Fatalf("info log emitted at error level: %q", buf.String())
	}
	l.Error(context.Background(), testEC(t), "kept")
	if decode(t, buf)["msg"] != "kept" {
		t.Fatal("error log dropped at error level")
	}
}

// The logger's only content-bearing inputs are the typed obs.Field key/values
// and the event name — there is no parameter accepting a payload, prompt, or
// free-text error. This test documents that only expected keys appear, so an
// accidental payload cannot be present.
func TestLogger_OnlyExpectedFieldsPresent(t *testing.T) {
	l, buf := captureLogger("info")
	l.Info(context.Background(), testEC(t), "grpc.request_ok",
		obs.F("method", "/svc/Read"), obs.F("code", "OK"))
	m := decode(t, buf)
	allowed := map[string]bool{
		"time": true, "level": true, "msg": true,
		"tenant_id": true, "run_id": true, "correlation_id": true,
		"trace_id": true, "span_id": true,
		"method": true, "code": true,
	}
	for k := range m {
		if !allowed[k] {
			t.Fatalf("unexpected log field %q — possible content leak: %+v", k, m)
		}
	}
}
