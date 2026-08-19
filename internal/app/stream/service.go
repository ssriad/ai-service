// Package stream is the application service for streaming (L2, [16]).
//
// It exposes exactly one streaming path: Stream drains a single unified
// RunNodeSource — which joins catch-up (committed) with live (post-commit)
// delivery — and runs each node through the ONE projection, stream.Project
// ([16 §3.1.2]). Replay, catch-up, and live therefore cannot drift: they are the
// same source and the same projection. The service owns no events, creates none,
// and transforms none independently of the graph; it is a projector, not a
// producer.
//
// Deferred behind this boundary ([16], P23): Redis resume buffers, per-subscriber
// entitlement filtering, ADR-0031 redaction, graded backpressure and eviction.
package stream

import (
	"context"

	"github.com/airuntime/platform/internal/app/ports"
	domain "github.com/airuntime/platform/internal/domain/stream"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// Service streams a run's projected events.
type Service struct {
	source ports.RunNodeSource
	obs    obs.Facilities
}

// New constructs the service over a unified node source.
func New(source ports.RunNodeSource, o obs.Facilities) *Service {
	return &Service{source: source, obs: o}
}

// Stream projects a run's committed graph nodes to the caller via send, in
// total order by graph_seq, from fromSequence onward. Every event derives from a
// committed node ([16 I1]); internal and planner-internal nodes are never
// emitted, and unknown node types fail closed — both enforced by stream.Project.
// send is the transport sink; the service stays transport-agnostic. It returns
// when the run reaches a terminal node, the context ends, or send fails.
func (s *Service) Stream(ctx context.Context, ec *execctx.ExecutionContext, runID string, fromSequence int64, send func(domain.Event) error) error {
	ctx, span := s.obs.Trace.Start(ctx, ec, "stream.StreamRun")
	defer span.End()
	span.SetAttr("run_id", runID)

	ch, err := s.source.Nodes(ctx, ec, runID, fromSequence)
	if err != nil {
		return err
	}
	for node := range ch {
		ev, ok := domain.Project(node) // the single projection pipeline
		if !ok {
			continue // recorded but not streamed (internal/planner/unknown)
		}
		if err := send(ev); err != nil {
			return err
		}
		s.obs.Meter.Count("stream_event_sent_total")
	}
	return nil
}
