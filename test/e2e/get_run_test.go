package e2e

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	airuntimev1 "github.com/airuntime/platform/gen/go/airuntime/v1"
	apprun "github.com/airuntime/platform/internal/app/run"
	"github.com/airuntime/platform/internal/domain/execution"
)

// getRunCtx is a deadline-bearing call context carrying the run.read scope.
// Every RPC requires a deadline ([20 §7]); GetRun requires the read scope.
func getRunCtx(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(callCtx("tnt_local", "u", apprun.ScopeReadRun), 3*time.Second)
}

// TestGetRun_CompletedRun: a run with a terminal Outcome node reports Succeeded,
// derived from the graph — no separately persisted run state ([16 §3.11]).
func TestGetRun_CompletedRun(t *testing.T) {
	h := newRunHarness(t)
	defer h.stop()
	ec := serverEC(t)

	appendNode(t, h.store, ec, "run_g", execution.NodeStageTransition, nil)
	appendNode(t, h.store, ec, "run_g", execution.NodePolicyDecision, nil) // internal
	appendNode(t, h.store, ec, "run_g", execution.NodeOutcome, outcomeOK())

	ctx, cancel := getRunCtx(t)
	defer cancel()
	resp, err := h.client.GetRun(ctx, &airuntimev1.GetRunRequest{RunId: "run_g"})
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	run := resp.GetRun()
	if run.GetState() != airuntimev1.RunState_RUN_STATE_SUCCEEDED {
		t.Fatalf("state = %v, want SUCCEEDED", run.GetState())
	}
	if !run.GetTerminal() {
		t.Fatal("run should be terminal")
	}
	// last_sequence is the real graph_seq of the terminal node (3), never renumbered.
	if run.GetLastSequence() != 3 {
		t.Fatalf("last_sequence = %d, want 3", run.GetLastSequence())
	}
}

// TestGetRun_InProgressRun: a run with nodes but no terminal reports Running.
func TestGetRun_InProgressRun(t *testing.T) {
	h := newRunHarness(t)
	defer h.stop()
	ec := serverEC(t)

	appendNode(t, h.store, ec, "run_p", execution.NodeStageTransition, nil)

	ctx, cancel := getRunCtx(t)
	defer cancel()
	resp, err := h.client.GetRun(ctx, &airuntimev1.GetRunRequest{RunId: "run_p"})
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if resp.GetRun().GetState() != airuntimev1.RunState_RUN_STATE_RUNNING {
		t.Fatalf("state = %v, want RUNNING", resp.GetRun().GetState())
	}
	if resp.GetRun().GetTerminal() {
		t.Fatal("in-progress run must not be terminal")
	}
}

// TestGetRun_UnknownRunIsNotFound: an absent run maps to NotFound — the typed
// error a client receives when its stream resume is past the retained window.
func TestGetRun_UnknownRunIsNotFound(t *testing.T) {
	h := newRunHarness(t)
	defer h.stop()

	ctx, cancel := getRunCtx(t)
	defer cancel()
	_, err := h.client.GetRun(ctx, &airuntimev1.GetRunRequest{RunId: "does_not_exist"})
	if status.Code(err) != codes.NotFound {
		t.Fatalf("code = %v, want NotFound", status.Code(err))
	}
}

// TestGetRun_MissingScopeIsDenied: deny by default ([18 §1]).
func TestGetRun_MissingScopeIsDenied(t *testing.T) {
	h := newRunHarness(t)
	defer h.stop()
	ec := serverEC(t)
	appendNode(t, h.store, ec, "run_d", execution.NodeStageTransition, nil)

	ctx, cancel := context.WithTimeout(callCtx("tnt_local", "u" /* no scope */), 3*time.Second)
	defer cancel()
	_, err := h.client.GetRun(ctx, &airuntimev1.GetRunRequest{RunId: "run_d"})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("code = %v, want PermissionDenied", status.Code(err))
	}
}

// TestGetRun_MissingDeadlineIsInvalid: every RPC requires a deadline ([20 §7,
// §15]). A deadline-less request is rejected before any work.
func TestGetRun_MissingDeadlineIsInvalid(t *testing.T) {
	h := newRunHarness(t)
	defer h.stop()
	ec := serverEC(t)
	appendNode(t, h.store, ec, "run_nd", execution.NodeStageTransition, nil)

	// No WithTimeout: the context carries claims but no deadline.
	ctx := callCtx("tnt_local", "u", apprun.ScopeReadRun)
	_, err := h.client.GetRun(ctx, &airuntimev1.GetRunRequest{RunId: "run_nd"})
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("code = %v, want InvalidArgument", status.Code(err))
	}
}

// TestGetRun_FieldMaskRestrictsResponse: a field_mask limits populated fields;
// run_id (resource identity) is always retained ([20 §4]).
func TestGetRun_FieldMaskRestrictsResponse(t *testing.T) {
	h := newRunHarness(t)
	defer h.stop()
	ec := serverEC(t)
	appendNode(t, h.store, ec, "run_m", execution.NodeStageTransition, nil)
	appendNode(t, h.store, ec, "run_m", execution.NodeOutcome, outcomeOK())

	ctx, cancel := getRunCtx(t)
	defer cancel()
	resp, err := h.client.GetRun(ctx, &airuntimev1.GetRunRequest{
		RunId:     "run_m",
		FieldMask: &fieldmaskpb.FieldMask{Paths: []string{"state"}},
	})
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	run := resp.GetRun()
	if run.GetRunId() != "run_m" {
		t.Fatalf("run_id dropped by mask: %q", run.GetRunId())
	}
	if run.GetState() != airuntimev1.RunState_RUN_STATE_SUCCEEDED {
		t.Fatalf("masked-in state missing: %v", run.GetState())
	}
	// last_sequence was not requested, so it is zero-valued.
	if run.GetLastSequence() != 0 {
		t.Fatalf("last_sequence should be masked out, got %d", run.GetLastSequence())
	}
}

// TestGetRun_DeterministicAcrossCalls: two GetRun calls over the same graph
// return an identical derived view ([ADR-0000 P9], [ADR-0021]).
func TestGetRun_DeterministicAcrossCalls(t *testing.T) {
	h := newRunHarness(t)
	defer h.stop()
	ec := serverEC(t)
	appendNode(t, h.store, ec, "run_det", execution.NodeStageTransition, nil)
	appendNode(t, h.store, ec, "run_det", execution.NodeOutcome, outcomeOK())

	ctx, cancel := getRunCtx(t)
	defer cancel()
	a, err := h.client.GetRun(ctx, &airuntimev1.GetRunRequest{RunId: "run_det"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := h.client.GetRun(ctx, &airuntimev1.GetRunRequest{RunId: "run_det"})
	if err != nil {
		t.Fatal(err)
	}
	if a.GetRun().GetState() != b.GetRun().GetState() ||
		a.GetRun().GetTerminal() != b.GetRun().GetTerminal() ||
		a.GetRun().GetLastSequence() != b.GetRun().GetLastSequence() {
		t.Fatalf("non-deterministic: %+v vs %+v", a.GetRun(), b.GetRun())
	}
}
