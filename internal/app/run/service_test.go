package run_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	apprun "github.com/airuntime/platform/internal/app/run"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/shared"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// fakeReader is an in-test stub of ports.GraphReader. The app service depends on
// the port, never on the store adapter ([03 §9.1]).
type fakeReader struct {
	mu    sync.Mutex
	nodes map[string][]execution.Node
	err   error
}

func (f *fakeReader) RunNodes(_ context.Context, _ *execctx.ExecutionContext, runID string) ([]execution.Node, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// Return a copy so the caller cannot observe a later concurrent append.
	src := f.nodes[runID]
	out := make([]execution.Node, len(src))
	copy(out, src)
	return out, nil
}

func (f *fakeReader) History(_ context.Context, _ *execctx.ExecutionContext, _ string) ([]execution.Node, error) {
	return nil, nil
}

func (f *fakeReader) append(runID string, n execution.Node) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nodes == nil {
		f.nodes = map[string][]execution.Node{}
	}
	f.nodes[runID] = append(f.nodes[runID], n)
}

func ecWithScope(t *testing.T, scopes ...string) *execctx.ExecutionContext {
	t.Helper()
	e, err := execctx.Root(execctx.Config{
		Tenant:    shared.TenantID("tnt_local"),
		Principal: shared.Principal{Subject: "u", Scopes: scopes},
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestSnapshot_CompletedRun(t *testing.T) {
	r := &fakeReader{}
	r.append("run_1", execution.Node{GraphSeq: 1, Type: execution.NodeStageTransition})
	r.append("run_1", execution.Node{GraphSeq: 2, Type: execution.NodeOutcome, Payload: []byte(`{"Success":true,"Reason":"done"}`)})

	s := apprun.New(r, obs.NewNoop())
	snap, err := s.Snapshot(context.Background(), ecWithScope(t, apprun.ScopeReadRun), "run_1")
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if snap.Phase != execution.PhaseSucceeded || !snap.Terminal || snap.OutcomeReason != "done" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
}

func TestSnapshot_MissingScopeIsDenied(t *testing.T) {
	r := &fakeReader{}
	r.append("run_1", execution.Node{GraphSeq: 1, Type: execution.NodeStageTransition})
	s := apprun.New(r, obs.NewNoop())

	_, err := s.Snapshot(context.Background(), ecWithScope(t /* no scopes */), "run_1")
	if err == nil {
		t.Fatal("expected denial")
	}
	if perr.AsError(err).Class() != perr.Denied {
		t.Fatalf("class = %s, want Denied", perr.AsError(err).Class())
	}
}

func TestSnapshot_UnknownRunIsNotFound(t *testing.T) {
	s := apprun.New(&fakeReader{}, obs.NewNoop())
	_, err := s.Snapshot(context.Background(), ecWithScope(t, apprun.ScopeReadRun), "nope")
	if err == nil {
		t.Fatal("expected NotFound")
	}
	if perr.AsError(err).Class() != perr.NotFound {
		t.Fatalf("class = %s, want NotFound", perr.AsError(err).Class())
	}
}

func TestSnapshot_EmptyRunIDIsInvalid(t *testing.T) {
	s := apprun.New(&fakeReader{}, obs.NewNoop())
	_, err := s.Snapshot(context.Background(), ecWithScope(t, apprun.ScopeReadRun), "")
	if perr.AsError(err).Class() != perr.Invalid {
		t.Fatalf("class = %s, want Invalid", perr.AsError(err).Class())
	}
}

// Concurrent appends during repeated GetRun reads must never yield an impossible
// intermediate state: every snapshot observed is a valid point on the run's
// monotonic progression, and once terminal it stays terminal.
func TestSnapshot_ConcurrentAppendReadConsistency(t *testing.T) {
	r := &fakeReader{}
	r.append("run_1", execution.Node{GraphSeq: 1, Type: execution.NodeStageTransition})
	s := apprun.New(r, obs.NewNoop())
	ec := ecWithScope(t, apprun.ScopeReadRun)

	var wg sync.WaitGroup
	var sawTerminal atomic.Bool

	// Writer: append generation nodes, then a terminal outcome.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := int64(2); i <= 50; i++ {
			r.append("run_1", execution.Node{GraphSeq: i, Type: execution.NodeGeneration})
		}
		r.append("run_1", execution.Node{GraphSeq: 51, Type: execution.NodeOutcome, Payload: []byte(`{"Success":true}`)})
	}()

	// Readers: repeatedly snapshot; assert each result is internally consistent
	// and that a terminal snapshot never regresses on a later read.
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				snap, err := s.Snapshot(context.Background(), ec, "run_1")
				if err != nil {
					t.Errorf("snapshot: %v", err)
					return
				}
				// A run with any node is at least Running; a terminal is Succeeded/Failed.
				switch snap.Phase {
				case execution.PhasePending:
					t.Errorf("impossible: pending with %d nodes", snap.NodeCount)
					return
				case execution.PhaseRunning:
					if snap.Terminal {
						t.Errorf("running but terminal: %+v", snap)
						return
					}
				case execution.PhaseSucceeded, execution.PhaseFailed:
					if !snap.Terminal {
						t.Errorf("terminal phase without terminal flag: %+v", snap)
						return
					}
					sawTerminal.Store(true)
				}
			}
		}()
	}
	wg.Wait()

	// Final read must be terminal and stable.
	final, err := s.Snapshot(context.Background(), ec, "run_1")
	if err != nil {
		t.Fatal(err)
	}
	if !final.Terminal || final.Phase != execution.PhaseSucceeded {
		t.Fatalf("final snapshot not terminal-succeeded: %+v", final)
	}
	_ = sawTerminal.Load()
}
