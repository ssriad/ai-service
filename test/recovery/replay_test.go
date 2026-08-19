package recovery

import (
	"context"
	"testing"

	"github.com/airuntime/platform/internal/adapter/store/memory"
	appconv "github.com/airuntime/platform/internal/app/conversation"
	appexec "github.com/airuntime/platform/internal/app/execution"
	execdom "github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

func startedEC(t *testing.T) *execctx.ExecutionContext {
	t.Helper()
	e, err := execctx.Root(execctx.Config{
		Tenant:      tenant("tnt_local"),
		Correlation: "corr",
		Principal:   principalWith(appconv.ScopeStartConversation),
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// TestReplay_ReproducesStateAfterRestartWithoutSideEffects is the core
// architectural promise ([ADR-0021]): a durable timeline's runtime state can be
// rebuilt deterministically from its persisted Execution Graph after a process
// restart, and replay produces NO new side effects (no additional outbox events).
func TestReplay_ReproducesStateAfterRestartWithoutSideEffects(t *testing.T) {
	ctx := context.Background()

	// --- process 1: run the request, persist the graph, enqueue the event ---
	store := memory.New()
	convSvc := appconv.New(store, obs.NewNoop())
	ec := startedEC(t)
	conv, err := convSvc.Start(ctx, ec, "hello")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	eventsAfterRun := len(store.Events())
	if eventsAfterRun != 1 {
		t.Fatalf("run produced %d events, want 1", eventsAfterRun)
	}

	// Live state derived immediately after the run.
	live, err := replayState(ctx, store, ec, conv.ID)
	if err != nil {
		t.Fatalf("live replay: %v", err)
	}
	if live.Phase != execdom.PhaseSucceeded || !live.Terminal {
		t.Fatalf("live state unexpected: %+v", live)
	}

	// --- process 2: a FRESH replay service over the same persisted store, with
	// no in-memory carryover, simulating a restart. ---
	replaySvc := appexec.New(store, obs.NewNoop())
	recovered, err := replaySvc.Replay(ctx, ec, conv.ID)
	if err != nil {
		t.Fatalf("recovered replay: %v", err)
	}

	// Deterministic reproduction: identical state.
	if recovered != live {
		t.Fatalf("replay diverged after restart: live=%+v recovered=%+v", live, recovered)
	}
	if recovered.LastHistorySeq != 2 || recovered.NodeCount != 2 {
		t.Fatalf("unexpected recovered shape: %+v", recovered)
	}

	// No duplicate side effects: replay must not enqueue anything.
	if got := len(store.Events()); got != eventsAfterRun {
		t.Fatalf("replay produced side effects: events %d -> %d", eventsAfterRun, got)
	}

	// Replay is repeatable and stable.
	again, err := replaySvc.Replay(ctx, ec, conv.ID)
	if err != nil {
		t.Fatalf("second replay: %v", err)
	}
	if again != recovered {
		t.Fatalf("replay not idempotent: %+v vs %+v", again, recovered)
	}
	if got := len(store.Events()); got != eventsAfterRun {
		t.Fatalf("repeated replay produced side effects: %d", got)
	}
}

func replayState(ctx context.Context, store *memory.Store, ec *execctx.ExecutionContext, instanceID string) (execdom.RunState, error) {
	svc := appexec.New(store, obs.NewNoop())
	return svc.Replay(ctx, ec, instanceID)
}
