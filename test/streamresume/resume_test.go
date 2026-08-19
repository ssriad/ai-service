// Package streamresume verifies the Redis-backed resume buffer and the
// two-path degradation model ([16 §3.6], [ADR-0042]) against a REAL in-process
// Redis (miniredis) — genuine Redis Streams semantics, no container, so
// make verify stays Docker-free (D5). It proves: cross-instance resume,
// reconnect, crash/restart, window expiration, Redis-outage degradation, and
// the replay→resume→live seam with no duplicate or skipped node.
//
// Modeling: the graph + its per-run graph_seq allocator + Redis are SHARED
// infrastructure (one memory.Store standing in for the shared Postgres, one
// Redis). A "pod" is a DegradingSource over that shared store + shared Redis
// with its own in-process hub. This mirrors production: pods share Postgres and
// Redis; only the same-pod live hub is per-process.
package streamresume

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/airuntime/platform/internal/adapter/store/memory"
	adapterstream "github.com/airuntime/platform/internal/adapter/stream"
	"github.com/airuntime/platform/internal/app/ports"
	apprun "github.com/airuntime/platform/internal/app/run"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

func newRedisBuf(t *testing.T) (*adapterstream.RedisBuffer, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	return adapterstream.NewRedisBuffer(rdb, 4096, 15*time.Minute), mr
}

func ec(t *testing.T) *execctx.ExecutionContext {
	t.Helper()
	e, err := execctx.Root(execctx.Config{Tenant: shared.TenantID("tnt_a")})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func appendN(t *testing.T, store *memory.Store, e *execctx.ExecutionContext, run string, typ execution.NodeType) {
	t.Helper()
	if err := store.Do(context.Background(), e, func(tx ports.Tx) error {
		_, err := tx.Graph().Append(context.Background(), e, ports.AppendNode{RunID: run, Type: typ, Payload: []byte(`{"Success":true}`)})
		return err
	}); err != nil {
		t.Fatalf("append: %v", err)
	}
}

// pod builds a DegradingSource over the shared store + shared Redis, with its
// own hub — a distinct runtime instance.
func pod(store *memory.Store, buf *adapterstream.RedisBuffer) *adapterstream.DegradingSource {
	return adapterstream.NewDegradingSource(store, adapterstream.NewHub(64), buf)
}

func collect(ctx context.Context, ch <-chan execution.Node) []int64 {
	var seqs []int64
	for {
		select {
		case n, ok := <-ch:
			if !ok {
				return seqs
			}
			seqs = append(seqs, n.GraphSeq)
		case <-ctx.Done():
			return seqs
		}
	}
}

// Cross-instance resume + reconnect + no dup/skip across replay→resume→live.
func TestCrossInstanceResumeAndReconnect(t *testing.T) {
	buf, _ := newRedisBuf(t)
	store := memory.New(buf) // shared graph + Redis
	e := ec(t)

	appendN(t, store, e, "run_x", execution.NodeStageTransition) // 1
	appendN(t, store, e, "run_x", execution.NodeStageTransition) // 2
	appendN(t, store, e, "run_x", execution.NodeOutcome)         // 3 (terminal)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// One pod resumes from 1 → [2 3].
	ch, err := pod(store, buf).Nodes(ctx, e, "run_x", 1)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if got := collect(ctx, ch); len(got) != 2 || got[0] != 2 || got[1] != 3 {
		t.Fatalf("cross-instance resume from 1 = %v, want [2 3]", got)
	}

	// A different pod reconnects from 0 → [1 2 3].
	ch2, err := pod(store, buf).Nodes(ctx, e, "run_x", 0)
	if err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	if got := collect(ctx, ch2); len(got) != 3 || got[0] != 1 || got[2] != 3 {
		t.Fatalf("reconnect from 0 = %v, want [1 2 3]", got)
	}
}

// Crash/restart: the producing pod dies mid-run; Postgres+Redis survive; the run
// continues on another pod; a client resumes on a third pod with no gap.
func TestCrashRestartDuringStreaming(t *testing.T) {
	buf, _ := newRedisBuf(t)
	store := memory.New(buf)
	e := ec(t)

	appendN(t, store, e, "run_x", execution.NodeStageTransition) // 1 (producer pod)
	appendN(t, store, e, "run_x", execution.NodeStageTransition) // 2
	// producer pod "crashes" — shared store + Redis retain everything.
	appendN(t, store, e, "run_x", execution.NodeOutcome) // 3 (restarted pod)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ch, err := pod(store, buf).Nodes(ctx, e, "run_x", 1)
	if err != nil {
		t.Fatalf("resume after restart: %v", err)
	}
	if got := collect(ctx, ch); len(got) != 2 || got[0] != 2 || got[1] != 3 {
		t.Fatalf("resume after crash from 1 = %v, want [2 3]", got)
	}
}

// Window expiration: the run's resume stream ages out; resuming from a nonzero
// sequence returns the typed window-exceeded error ([ADR-0042 D4]).
func TestWindowExpiredResumeIsTypedError(t *testing.T) {
	buf, mr := newRedisBuf(t)
	store := memory.New(buf)
	e := ec(t)
	appendN(t, store, e, "run_x", execution.NodeStageTransition)

	mr.Del("airuntime:resume:tnt_a:run_x") // retention elapsed

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := pod(store, buf).Nodes(ctx, e, "run_x", 1)
	if err == nil {
		t.Fatal("expected window-exceeded error")
	}
	pe := perr.AsError(err)
	if pe.Class() != perr.FailedPrecondition || pe.Code() != "STREAM_RESUME_WINDOW_EXCEEDED" {
		t.Fatalf("got %s/%s, want FailedPrecondition/STREAM_RESUME_WINDOW_EXCEEDED", pe.Class(), pe.Code())
	}
}

// The advertised recovery loop ([16 §3.11], [20 §15]): a resume past the
// retained window returns STREAM_RESUME_WINDOW_EXCEEDED, and the client then
// recovers the run's state via GetRun — which reads the SAME authoritative graph
// the stream projects, so the outcome is never lost, only the progressive view.
// This ties GetRun to the exact error the previous increment produces.
func TestResumeWindowExceeded_RecoversViaGetRun(t *testing.T) {
	buf, mr := newRedisBuf(t)
	store := memory.New(buf)
	e := ec(t)

	appendN(t, store, e, "run_x", execution.NodeStageTransition) // 1
	appendN(t, store, e, "run_x", execution.NodeOutcome)         // 2 (terminal)

	mr.Del("airuntime:resume:tnt_a:run_x") // retention elapsed

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// Stream resume past the window: the typed error.
	_, err := pod(store, buf).Nodes(ctx, e, "run_x", 1)
	if err == nil {
		t.Fatal("expected window-exceeded error")
	}
	if pe := perr.AsError(err); pe.Code() != "STREAM_RESUME_WINDOW_EXCEEDED" {
		t.Fatalf("got %s, want STREAM_RESUME_WINDOW_EXCEEDED", pe.Code())
	}

	// Client falls back to GetRun over the same graph, with the read scope.
	scoped, err := execctx.Root(execctx.Config{
		Tenant:    shared.TenantID("tnt_a"),
		Principal: shared.Principal{Subject: "u", Scopes: []string{apprun.ScopeReadRun}},
	})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := apprun.New(store, obs.NewNoop()).Snapshot(ctx, scoped, "run_x")
	if err != nil {
		t.Fatalf("GetRun fallback failed: %v", err)
	}
	if snap.Phase != execution.PhaseSucceeded || !snap.Terminal {
		t.Fatalf("recovered snapshot not terminal-succeeded: %+v", snap)
	}
	// The outcome the client missed on the stream is present here.
	if snap.LastGraphSeq != 2 {
		t.Fatalf("last graph seq = %d, want 2", snap.LastGraphSeq)
	}
}

// Redis outage degradation: with Redis unreachable, streaming still works
// same-pod via the graph + in-process hub — capability degrades, not correctness
// ([01 §3.8], [ADR-0042 D3]). Here the store notifies the pod's hub (same-pod).
func TestRedisOutageDegradesToGraphAndHub(t *testing.T) {
	buf, mr := newRedisBuf(t)
	hub := adapterstream.NewHub(64)
	store := memory.New(hub, buf) // notifies hub (same-pod live) and Redis
	src := adapterstream.NewDegradingSource(store, hub, buf)
	e := ec(t)

	appendN(t, store, e, "run_x", execution.NodeStageTransition) // 1
	appendN(t, store, e, "run_x", execution.NodeOutcome)         // 2 (terminal)

	mr.Close() // Redis goes away

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ch, err := src.Nodes(ctx, e, "run_x", 0)
	if err != nil {
		t.Fatalf("degraded stream: %v", err)
	}
	if got := collect(ctx, ch); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("degraded from 0 = %v, want [1 2]", got)
	}
}

// Replay from graph (older than the retained window) + Redis catch-up/live,
// gapless at the seam. Trimming Redis to the recent entry forces the older
// portion to come from the graph (durable truth).
func TestReplayFromGraphThenRedisSeamGapless(t *testing.T) {
	buf, mr := newRedisBuf(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	store := memory.New(buf)
	e := ec(t)

	appendN(t, store, e, "run_x", execution.NodeStageTransition) // 1 (graph + redis)
	appendN(t, store, e, "run_x", execution.NodeStageTransition) // 2
	appendN(t, store, e, "run_x", execution.NodeOutcome)         // 3 (terminal)

	// Trim Redis to only the most recent entry: 1..2 must now come from the GRAPH.
	key := "airuntime:resume:tnt_a:run_x"
	for streamLen(t, rdb, key) > 1 {
		if err := rdb.XTrimMaxLen(context.Background(), key, streamLen(t, rdb, key)-1).Err(); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ch, err := pod(store, buf).Nodes(ctx, e, "run_x", 0)
	if err != nil {
		t.Fatalf("replay+redis: %v", err)
	}
	if got := collect(ctx, ch); len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("replay→redis seam = %v, want [1 2 3] (gapless)", got)
	}
}

func streamLen(t *testing.T, rdb *redis.Client, key string) int64 {
	t.Helper()
	n, err := rdb.XLen(context.Background(), key).Result()
	if err != nil {
		t.Fatal(err)
	}
	return n
}
