package otel_test

import (
	"os/exec"
	"strings"
	"testing"
)

// TestOTelConfinedToAdapter enforces [23 I18]: OpenTelemetry SDK types must not
// appear outside the telemetry adapter. The importboundary analyzer does not ban
// third-party packages by layer, so this is the enforcement gate for I18: the
// application and domain layers must not transitively depend on OpenTelemetry.
// Everything above the adapter depends solely on obs.Facilities.
func TestOTelConfinedToAdapter(t *testing.T) {
	for _, pattern := range []string{
		"github.com/airuntime/platform/internal/app/...",
		"github.com/airuntime/platform/internal/domain/...",
	} {
		out, err := exec.Command("go", "list", "-deps", pattern).Output()
		if err != nil {
			t.Fatalf("go list %s: %v", pattern, err)
		}
		for _, dep := range strings.Split(string(out), "\n") {
			if strings.Contains(dep, "go.opentelemetry.io") {
				t.Fatalf("%s transitively imports OpenTelemetry (%s) — violates [23 I18]; "+
					"observability must reach these layers only through obs.Facilities", pattern, dep)
			}
		}
	}
}
