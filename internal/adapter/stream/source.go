package stream

import (
	"context"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/execution"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// DegradingSource implements ports.RunNodeSource with the two-path model of
// [ADR-0042 D3]. It is the single node feed that replay, catch-up, resume, and
// live all pass through before the one projection ([16 §3.1.2]); it yields
// NODES only and never projects.
//
// Redis available (normal): replay the older, un-retained history from the graph
// (D3 "replay from graph"), then catch-up and live from the Redis Stream
// (cross-pod, resumable). Redis unavailable (degraded): replay and catch-up from
// the graph, live from the in-process hub (same-pod, non-resumable). Either way
// the graph is the source of truth and Redis is disposable — a Redis failure
// degrades capability, never correctness ([01 §3.8], [ADR-0042]).
type DegradingSource struct {
	reader ports.GraphReader
	hub    *Hub
	redis  *RedisBuffer // nil disables the Redis path entirely (pure same-pod)
}

// NewDegradingSource composes the graph reader, the in-process hub, and the
// (optional) Redis resume buffer.
func NewDegradingSource(reader ports.GraphReader, hub *Hub, redis *RedisBuffer) *DegradingSource {
	return &DegradingSource{reader: reader, hub: hub, redis: redis}
}

// Nodes yields committed nodes for a run with graph_seq > fromSequence, in
// order, joining replay/catch-up/live with no gap and no duplicate at each seam.
func (s *DegradingSource) Nodes(ctx context.Context, ec *execctx.ExecutionContext, runID string, fromSequence int64) (<-chan execution.Node, error) {
	tenant := ec.Tenant().String()

	if s.redis != nil && s.redis.reachable(ctx) {
		return s.redisPath(ctx, ec, tenant, runID, fromSequence)
	}
	return s.degradedPath(ctx, ec, runID, fromSequence)
}

// redisPath: replay the un-retained older history from the graph, then serve the
// retained window and live tail from the Redis Stream. A resume before the
// retained window returns a typed error — never a silent graph re-stream
// ([ADR-0042 D4]).
func (s *DegradingSource) redisPath(ctx context.Context, ec *execctx.ExecutionContext, tenant, runID string, from int64) (<-chan execution.Node, error) {
	exists, err := s.redis.exists(ctx, tenant, runID)
	if err != nil {
		// Redis reachable but errored on lookup: degrade rather than fail.
		return s.degradedPath(ctx, ec, runID, from)
	}
	if !exists {
		if from > 0 {
			// Resuming a run whose buffer is not retained: window exceeded. The
			// client recovers via GetRun ([16 §3.11], [ADR-0042 D4]).
			return nil, perr.New(perr.FailedPrecondition, "STREAM_RESUME_WINDOW_EXCEEDED",
				perr.T("run_id", runID))
		}
		// Fresh stream of a run with nothing buffered yet (e.g. just starting):
		// wait for live via the Redis tail so cross-pod producers are seen.
	}

	retained, lastID, firstSeq, err := s.redis.retained(ctx, tenant, runID, from)
	if err != nil {
		return s.degradedPath(ctx, ec, runID, from)
	}

	// If the caller wants history older than the retained window, replay that
	// [from, firstSeq) portion from the graph — the durable truth (D3).
	var replay []execution.Node
	if firstSeq > 0 && from < firstSeq-1 {
		graphNodes, gerr := s.reader.RunNodes(ctx, ec, runID)
		if gerr != nil {
			return nil, gerr
		}
		for _, n := range graphNodes {
			if n.GraphSeq > from && n.GraphSeq < firstSeq {
				replay = append(replay, n)
			}
		}
	}

	out := make(chan execution.Node)
	go func() {
		defer close(out)
		last := from
		emit := func(n execution.Node) bool {
			if n.GraphSeq <= last {
				return true // dedup at every seam
			}
			last = n.GraphSeq
			select {
			case out <- n:
				return true
			case <-ctx.Done():
				return false
			}
		}
		for _, n := range replay { // graph replay (older history)
			if !emit(n) {
				return
			}
			if n.Type == execution.NodeOutcome {
				return
			}
		}
		terminal := false
		for _, n := range retained { // Redis catch-up (retained window)
			if !emit(n) {
				return
			}
			if n.Type == execution.NodeOutcome {
				terminal = true
			}
		}
		if terminal {
			return
		}
		// Redis live tail. tail dedups by `last` (nodes with graph_seq > last)
		// and writes straight to out, so the graph→Redis→live seams never
		// duplicate. It returns on terminal or ctx; out is closed after.
		s.redis.tail(ctx, tenant, runID, lastID, last, out)
	}()
	return out, nil
}

// degradedPath: graph replay + catch-up, in-process hub for live (same-pod,
// non-resumable) ([ADR-0042 D3]). This is the current-in-process behavior and
// the fallback whenever Redis is unavailable.
func (s *DegradingSource) degradedPath(ctx context.Context, ec *execctx.ExecutionContext, runID string, from int64) (<-chan execution.Node, error) {
	sub := s.hub.Subscribe(ec.Tenant().String(), runID)
	snapshot, err := s.reader.RunNodes(ctx, ec, runID)
	if err != nil {
		sub.Close()
		return nil, err
	}
	out := make(chan execution.Node)
	go func() {
		defer close(out)
		defer sub.Close()
		last := from
		emit := func(n execution.Node) bool {
			if n.GraphSeq <= last {
				return true
			}
			last = n.GraphSeq
			select {
			case out <- n:
				return true
			case <-ctx.Done():
				return false
			}
		}
		for _, n := range snapshot {
			if !emit(n) {
				return
			}
			if n.Type == execution.NodeOutcome {
				return
			}
		}
		for {
			select {
			case <-ctx.Done():
				return
			case n, ok := <-sub.C():
				if !ok {
					return
				}
				if !emit(n) {
					return
				}
				if n.Type == execution.NodeOutcome {
					return
				}
			}
		}
	}()
	return out, nil
}
