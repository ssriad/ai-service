package grpcapi

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	airuntimev1 "github.com/airuntime/platform/gen/go/airuntime/v1"
	apporchestrator "github.com/airuntime/platform/internal/app/orchestrator"
	"github.com/airuntime/platform/internal/app/ports"
	apprun "github.com/airuntime/platform/internal/app/run"
	appstream "github.com/airuntime/platform/internal/app/stream"
	appworkflowexec "github.com/airuntime/platform/internal/app/workflowexec"
	"github.com/airuntime/platform/internal/domain/capability"
	execdom "github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/model"
	streamdom "github.com/airuntime/platform/internal/domain/stream"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// RunServer implements the generated RunServiceServer ([20 §3]). StartRun,
// StreamRun, and GetRun are pure transport: they build the ExecutionContext,
// invoke the use case, and map the domain result onto the wire. They never
// create, transform, or own state independently of the Execution Graph
// ([16 §3.1.2], [ADR-0021]).
type RunServer struct {
	airuntimev1.UnimplementedRunServiceServer
	orchestrator  *apporchestrator.Service
	stream        *appstream.Service
	runs          *apprun.Service
	workflowExec  *appworkflowexec.Service
	platformAudit ports.PlatformAuditWriter
	obs           obs.Facilities
}

// NewRunServer wires the adapter to the orchestrator, streaming, run-read,
// and workflow-executor services. orchestrator may be nil — StartRun is
// then unavailable ([20 §14] "a service the deployment does not run
// returns Unimplemented," matching how a deployment without NATS_URL
// leaves the entire plugin host absent rather than serving a partial
// surface). workflowExec may be nil the same way — CancelRun/
// ResolveApproval are then unavailable, matching a deployment with no
// durable-workflow support configured. platformAudit records the
// [23 §3.8] auth-decision denial contextFrom can itself produce (no
// tenant claim resolved at all — [A5 §4.8b], [ADR-0043]).
func NewRunServer(orchestrator *apporchestrator.Service, stream *appstream.Service, runs *apprun.Service,
	workflowExec *appworkflowexec.Service, platformAudit ports.PlatformAuditWriter, o obs.Facilities) *RunServer {
	return &RunServer{orchestrator: orchestrator, stream: stream, runs: runs, workflowExec: workflowExec, platformAudit: platformAudit, obs: o}
}

// Register attaches the service to a gRPC server.
func (s *RunServer) Register(g *grpc.Server) {
	airuntimev1.RegisterRunServiceServer(g, s)
}

// StartRun begins a run via internal/app/orchestrator.Service — the Stage
// Runner's minimal real pipeline ([06 §3.4], see that package's own doc
// comment for this increment's exact scope). Two mutually exclusive modes
// share this one RPC ([04 §3.9] "the consumer calls StartRun either
// way"): direct-dispatch (requirement_kind set) and model-driven
// (prompt set) — StartRunRequest's own field comments state which fields
// belong to which mode. Pure transport either way: map the wire request,
// invoke the use case, map the outcome back.
func (s *RunServer) StartRun(ctx context.Context, req *airuntimev1.StartRunRequest) (*airuntimev1.StartRunResponse, error) {
	ec, err := auditedContext(ctx, s.platformAudit, s.obs, "StartRun")
	if err != nil {
		return nil, toStatus(nil, err)
	}
	if s.orchestrator == nil {
		return nil, toStatus(ec, perr.New(perr.Unimplemented, "START_RUN_NOT_CONFIGURED"))
	}

	if req.GetPrompt() != "" {
		return s.startTurn(ctx, ec, req)
	}
	return s.startDirectDispatch(ctx, ec, req)
}

// startDirectDispatch implements StartRun's original mode: resolve one
// fixed capability requirement and dispatch it.
func (s *RunServer) startDirectDispatch(ctx context.Context, ec *execctx.ExecutionContext, req *airuntimev1.StartRunRequest) (*airuntimev1.StartRunResponse, error) {
	kind, err := capabilityKindFromWire(req.GetRequirementKind())
	if err != nil {
		return nil, toStatus(ec, err)
	}
	var sideEffect capability.SideEffectClass
	if req.GetRequiredSideEffect() != airuntimev1.SideEffectClass_SIDE_EFFECT_CLASS_UNSPECIFIED {
		sideEffect, err = sideEffectClassFromWire(req.GetRequiredSideEffect())
		if err != nil {
			return nil, toStatus(ec, err)
		}
	}

	out, err := s.orchestrator.StartRun(ctx, ec, apporchestrator.StartRequest{
		Intent: req.GetIntent(), RequirementKind: kind,
		RequirementSemanticIntent: req.GetRequirementSemanticIntent(), RequirementTags: req.GetRequirementTags(),
		RequiredSideEffect: sideEffect, Arguments: req.GetArguments(),
		BudgetTokens: req.GetBudgetTokens(), BudgetCostMicros: req.GetBudgetCostMicros(),
	})
	if err != nil {
		return nil, toStatus(ec, err)
	}

	resp := &airuntimev1.StartRunResponse{RunId: out.RunID, Success: out.Success, RejectionReason: out.RejectionReason}
	if out.Success {
		resp.Result = out.Result.Payload()
	} else if out.RejectionReason == "" {
		resp.FailureCategory = string(out.Failure.Category)
	}
	return resp, nil
}

// startTurn implements StartRun's model-driven mode
// (internal/app/orchestrator.Service.StartTurn, [06 §3.4.1]'s bounded
// tool-calling loop).
func (s *RunServer) startTurn(ctx context.Context, ec *execctx.ExecutionContext, req *airuntimev1.StartRunRequest) (*airuntimev1.StartRunResponse, error) {
	kinds := make([]capability.Kind, 0, len(req.GetAvailableCapabilityKinds()))
	for _, k := range req.GetAvailableCapabilityKinds() {
		mapped, err := capabilityKindFromWire(k)
		if err != nil {
			return nil, toStatus(ec, err)
		}
		kinds = append(kinds, mapped)
	}

	out, err := s.orchestrator.StartTurn(ctx, ec, apporchestrator.StartTurnRequest{
		Prompt: req.GetPrompt(), AvailableCapabilityKinds: kinds,
		ModelRequirement: model.Requirement{Capabilities: []model.Capability{model.CapToolCalling}},
		BudgetTokens:     req.GetBudgetTokens(), BudgetCostMicros: req.GetBudgetCostMicros(),
	})
	if err != nil {
		return nil, toStatus(ec, err)
	}

	return &airuntimev1.StartRunResponse{
		RunId: out.RunID, Success: out.Success, RejectionReason: out.RejectionReason,
		FinalText: out.FinalText, BudgetExhausted: out.BudgetExhausted, Iterations: int32(out.Iterations),
	}, nil
}

// capabilityKindFromWire / sideEffectClassFromWire map the closed sets
// TOTAL in the inbound direction: an unmapped wire value is a typed
// error rather than a silently-dropped requirement, mirroring
// internal/adapter/pluginhost.kindFromWire's identical discipline for the
// plugin wire — this is a SEPARATE mapping over a SEPARATE enum
// (airuntime.v1.CapabilityKind, not airuntime.plugin.v1's), per the
// classification boundary the two proto packages observe.
func capabilityKindFromWire(k airuntimev1.CapabilityKind) (capability.Kind, error) {
	switch k {
	case airuntimev1.CapabilityKind_CAPABILITY_KIND_TOOL:
		return capability.KindTool, nil
	case airuntimev1.CapabilityKind_CAPABILITY_KIND_KNOWLEDGE_SOURCE:
		return capability.KindKnowledgeSource, nil
	case airuntimev1.CapabilityKind_CAPABILITY_KIND_PROMPT:
		return capability.KindPrompt, nil
	case airuntimev1.CapabilityKind_CAPABILITY_KIND_AGENT:
		return capability.KindAgent, nil
	case airuntimev1.CapabilityKind_CAPABILITY_KIND_EVENT_HANDLER:
		return capability.KindEventHandler, nil
	case airuntimev1.CapabilityKind_CAPABILITY_KIND_MEMORY_PROVIDER:
		return capability.KindMemoryProvider, nil
	case airuntimev1.CapabilityKind_CAPABILITY_KIND_POLICY:
		return capability.KindPolicy, nil
	case airuntimev1.CapabilityKind_CAPABILITY_KIND_WORKFLOW_NODE:
		return capability.KindWorkflowNode, nil
	case airuntimev1.CapabilityKind_CAPABILITY_KIND_VALIDATOR:
		return capability.KindValidator, nil
	default:
		return "", perr.New(perr.Invalid, "START_RUN_CAPABILITY_KIND_UNKNOWN")
	}
}

func sideEffectClassFromWire(c airuntimev1.SideEffectClass) (capability.SideEffectClass, error) {
	switch c {
	case airuntimev1.SideEffectClass_SIDE_EFFECT_CLASS_READ:
		return capability.EffectRead, nil
	case airuntimev1.SideEffectClass_SIDE_EFFECT_CLASS_WRITE:
		return capability.EffectWrite, nil
	case airuntimev1.SideEffectClass_SIDE_EFFECT_CLASS_DESTRUCTIVE:
		return capability.EffectDestructive, nil
	case airuntimev1.SideEffectClass_SIDE_EFFECT_CLASS_EXTERNAL_EFFECT:
		return capability.EffectExternal, nil
	default:
		return "", perr.New(perr.Invalid, "START_RUN_SIDE_EFFECT_CLASS_UNKNOWN")
	}
}

// StreamRun server-streams a run's events. It resumes from from_sequence and
// carries the real graph_seq in each event, never renumbering ([16 §3.3, §3.4.2]).
func (s *RunServer) StreamRun(req *airuntimev1.StreamRunRequest, srv grpc.ServerStreamingServer[airuntimev1.StreamRunResponse]) error {
	ctx := srv.Context()
	ec, err := auditedContext(ctx, s.platformAudit, s.obs, "StreamRun")
	if err != nil {
		return toStatus(nil, err)
	}
	err = s.stream.Stream(ctx, ec, req.GetRunId(), req.GetFromSequence(), func(ev streamdom.Event) error {
		return srv.Send(&airuntimev1.StreamRunResponse{Event: toWireEvent(ev)})
	})
	if err != nil {
		return toStatus(ec, err)
	}
	return nil
}

// GetRun returns a point-in-time snapshot of a run, derived from the Execution
// Graph ([16 §3.11], [ADR-0021]). Pure transport: invoke the run-read use case
// and map the domain snapshot onto the wire. Deadline enforcement is centralized
// in the interceptor stack ([20 §7, §10], interceptors.go), not here.
func (s *RunServer) GetRun(ctx context.Context, req *airuntimev1.GetRunRequest) (*airuntimev1.GetRunResponse, error) {
	ec, err := auditedContext(ctx, s.platformAudit, s.obs, "GetRun")
	if err != nil {
		return nil, toStatus(nil, err)
	}
	snap, err := s.runs.Snapshot(ctx, ec, req.GetRunId())
	if err != nil {
		return nil, toStatus(ec, err)
	}
	return &airuntimev1.GetRunResponse{Run: applyRunMask(toWireRun(req.GetRunId(), snap), req.GetFieldMask())}, nil
}

// CancelRun cancels a run's durable workflow instance ([07 §3.14] Cancel
// mode). Pure transport: build the ExecutionContext, invoke
// workflowexec.Service.CancelRun, map the outcome. See that method's own
// doc comment for this increment's exact scope (only a currently-Waiting
// node cancels immediately; a running one returns Unimplemented).
func (s *RunServer) CancelRun(ctx context.Context, req *airuntimev1.CancelRunRequest) (*airuntimev1.CancelRunResponse, error) {
	ec, err := auditedContext(ctx, s.platformAudit, s.obs, "CancelRun")
	if err != nil {
		return nil, toStatus(nil, err)
	}
	if s.workflowExec == nil {
		return nil, toStatus(ec, perr.New(perr.Unimplemented, "CANCEL_RUN_NOT_CONFIGURED"))
	}
	if err := s.workflowExec.CancelRun(ctx, ec, req.GetRunId(), req.GetReason()); err != nil {
		return nil, toStatus(ec, err)
	}
	return &airuntimev1.CancelRunResponse{Cancelled: true}, nil
}

// ResolveApproval delivers a human decision on a wait_approval node
// ([09 §3.9.1]) — pure transport over
// workflowexec.Service.ResolveApprovalForRun.
func (s *RunServer) ResolveApproval(ctx context.Context, req *airuntimev1.ResolveApprovalRequest) (*airuntimev1.ResolveApprovalResponse, error) {
	ec, err := auditedContext(ctx, s.platformAudit, s.obs, "ResolveApproval")
	if err != nil {
		return nil, toStatus(nil, err)
	}
	if s.workflowExec == nil {
		return nil, toStatus(ec, perr.New(perr.Unimplemented, "RESOLVE_APPROVAL_NOT_CONFIGURED"))
	}
	if err := s.workflowExec.ResolveApprovalForRun(ctx, ec, req.GetRunId(), req.GetStepId(), req.GetApproved(), req.GetApprover()); err != nil {
		return nil, toStatus(ec, err)
	}
	return &airuntimev1.ResolveApprovalResponse{Resumed: req.GetApproved()}, nil
}

// toWireRun maps a derived run snapshot onto the wire contract. The snapshot is
// a derived view; this mapping copies it, it does not persist or transform it.
func toWireRun(runID string, snap execdom.Snapshot) *airuntimev1.Run {
	r := &airuntimev1.Run{
		RunId:         runID,
		State:         wireRunState(snap.Phase, snap.Terminal),
		Terminal:      snap.Terminal,
		LastSequence:  snap.LastGraphSeq,
		OutcomeReason: snap.OutcomeReason,
	}
	if !snap.OccurredAt.IsZero() {
		r.OccurredAt = timestamppb.New(snap.OccurredAt)
	}
	return r
}

// wireRunState maps the derived domain phase to the wire enum ([02 §3.4.1]). The
// anti-corruption boundary: the domain owns the phase taxonomy, the wire owns
// the enum. A snapshot derived from today's committed nodes reports only the
// phases those nodes can establish; the enum reserves richer terminal states for
// the orchestration that will produce them, reported additively then.
func wireRunState(p execdom.Phase, _ bool) airuntimev1.RunState {
	switch p {
	case execdom.PhasePending:
		return airuntimev1.RunState_RUN_STATE_PENDING
	case execdom.PhaseRunning:
		return airuntimev1.RunState_RUN_STATE_RUNNING
	case execdom.PhaseSucceeded:
		return airuntimev1.RunState_RUN_STATE_SUCCEEDED
	case execdom.PhaseFailed:
		return airuntimev1.RunState_RUN_STATE_FAILED
	default:
		return airuntimev1.RunState_RUN_STATE_UNSPECIFIED
	}
}

// applyRunMask restricts the Run to the caller's field_mask ([20 §4]). run_id is
// always retained as the resource identity. An absent or empty mask returns the
// full Run.
func applyRunMask(r *airuntimev1.Run, mask *fieldmaskpb.FieldMask) *airuntimev1.Run {
	if mask == nil || len(mask.GetPaths()) == 0 {
		return r
	}
	keep := map[string]bool{"run_id": true}
	for _, p := range mask.GetPaths() {
		keep[p] = true
	}
	out := &airuntimev1.Run{RunId: r.GetRunId()}
	if keep["state"] {
		out.State = r.GetState()
	}
	if keep["terminal"] {
		out.Terminal = r.GetTerminal()
	}
	if keep["last_sequence"] {
		out.LastSequence = r.GetLastSequence()
	}
	if keep["outcome_reason"] {
		out.OutcomeReason = r.GetOutcomeReason()
	}
	if keep["occurred_at"] {
		out.OccurredAt = r.GetOccurredAt()
	}
	return out
}

// toWireEvent maps a projected domain event onto the wire contract. The
// sequence is the real graph_seq, carried verbatim.
func toWireEvent(ev streamdom.Event) *airuntimev1.RunEvent {
	return &airuntimev1.RunEvent{
		RunId:      ev.RunID,
		Sequence:   ev.Sequence,
		Type:       wireEventType(ev.Type),
		Stage:      ev.Stage,
		OccurredAt: timestamppb.New(ev.OccurredAt),
	}
}

// wireEventType maps the domain event type (a string taxonomy) to the wire enum.
// This is the anti-corruption boundary: the domain owns the taxonomy, the wire
// owns the enum, and this is the only place they meet.
func wireEventType(t streamdom.EventType) airuntimev1.RunEventType {
	switch t {
	case streamdom.EventRunStarted:
		return airuntimev1.RunEventType_RUN_EVENT_TYPE_RUN_STARTED
	case streamdom.EventRunCompleted:
		return airuntimev1.RunEventType_RUN_EVENT_TYPE_RUN_COMPLETED
	case streamdom.EventRunFailed:
		return airuntimev1.RunEventType_RUN_EVENT_TYPE_RUN_FAILED
	case streamdom.EventStageCompleted:
		return airuntimev1.RunEventType_RUN_EVENT_TYPE_STAGE_COMPLETED
	case streamdom.EventContentComplete:
		return airuntimev1.RunEventType_RUN_EVENT_TYPE_CONTENT_COMPLETE
	case streamdom.EventToolSelected:
		return airuntimev1.RunEventType_RUN_EVENT_TYPE_TOOL_SELECTED
	case streamdom.EventToolCompleted:
		return airuntimev1.RunEventType_RUN_EVENT_TYPE_TOOL_COMPLETED
	case streamdom.EventApprovalRequested:
		return airuntimev1.RunEventType_RUN_EVENT_TYPE_APPROVAL_REQUESTED
	case streamdom.EventError:
		return airuntimev1.RunEventType_RUN_EVENT_TYPE_ERROR
	default:
		return airuntimev1.RunEventType_RUN_EVENT_TYPE_UNSPECIFIED
	}
}
