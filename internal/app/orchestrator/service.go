// Package orchestrator is the Stage Runner ([06 §3.2]) — the deterministic
// engine that executes a run's pipeline. It is NOT an agent: it does not
// decide what to do, only runs the sequence a plan or a fixed composition
// specifies ([06 §3.1]).
//
// Scope of this increment, decided explicitly (see the package's own
// increment notes, not guessed): the FULL reference pipeline is 16 stages
// ([06 §3.4]) with a bounded tool-calling loop, a middleware chain, a
// composition resolver, and stages (Knowledge Retrieval, Memory Operations,
// Behavior Resolution, full Prompt Construction) that do not exist yet as
// components. This package builds the smallest REAL slice that exercises
// the plugin/tool pipeline this platform has built through M4 end to end:
//
//	Request Normalization -> Planning (Direct strategy only) ->
//	Capability Resolution -> Tool Planning (minimal, single-step) ->
//	Tool Execution -> Response Finalization -> Persistence
//
// Skipped stages (2 Context Loading, 3 Behavior Resolution, 7 Knowledge
// Retrieval, 8 Memory Operations, 9 Prompt Construction, 10 Provider
// Routing, 11 LLM Execution, 12 Response Validation, 14 Post-processing)
// are NOT stubbed — they are simply absent from this run's composition,
// which [06 §3.6.3]'s own closure rule permits for enrichment-class stages
// and Composition Resolver did not exist to validate against for
// safety-class ones. This means the engine here runs a NARROWER pipeline
// than the full reference composition, not a full composition with fake
// stages standing in. A model-driven turn (the LLM Execution loop) is
// explicitly out of scope: this increment proves "a request resolves and
// dispatches a real plugin capability, recorded on a real Execution
// Graph," which is the piece M4's plugin work had no caller for.
//
// L2 application layer: orchestrates domain packages (plan, capreg,
// execution) and ports (UnitOfWork, GraphReader); no I/O, no gRPC types.
package orchestrator

import (
	"context"
	"encoding/json"

	"github.com/airuntime/platform/internal/app/ports"
	apptoolexec "github.com/airuntime/platform/internal/app/toolexec"
	"github.com/airuntime/platform/internal/domain/audit"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/capreg"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/plan"
	"github.com/airuntime/platform/internal/domain/tool"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
	"github.com/airuntime/platform/internal/platform/obs"
)

// ScopeStartRun is the authorization scope required to start a run
// ([18 §3.4]), mirroring internal/app/run.ScopeReadRun's own discipline —
// deny by default, checked by the service, never assumed by the transport.
const ScopeStartRun = "run.start"

// CapabilityRegistrySource mirrors internal/app/pluginhost's own port —
// declared again here rather than imported, matching the "port per
// consumer, not a shared interface package" discipline
// internal/adapter/pluginhost.PluginDispatcher already established for the
// identical situation.
type CapabilityRegistrySource interface {
	Snapshot() capreg.Registry
}

// ToolInvoker is the port to real tool dispatch
// (internal/app/toolexec.Service.Invoke) — an interface, not a direct
// struct dependency, so this package stays testable against a fake and so
// a future increment could swap in a different execution strategy without
// changing this file's orchestration logic.
type ToolInvoker interface {
	Invoke(ctx context.Context, ec *execctx.ExecutionContext, req apptoolexec.InvokeRequest) (apptoolexec.InvokeOutcome, error)
}

// Service runs the minimal pipeline described in the package doc comment.
type Service struct {
	uow       ports.UnitOfWork
	registry  CapabilityRegistrySource
	tools     ToolInvoker
	completer ModelCompleter
	newRunID  func() string
	obs       obs.Facilities
}

// New constructs the service. completer may be nil — StartTurn (the
// model-driven mode, model_turn.go) is then unavailable, while StartRun's
// existing direct-dispatch mode is unaffected; mirrors how HostServer
// leaves an unconfigured surface Unimplemented rather than serving a
// partial one.
func New(uow ports.UnitOfWork, registry CapabilityRegistrySource, tools ToolInvoker, completer ModelCompleter, o obs.Facilities) (*Service, error) {
	if uow == nil {
		return nil, perr.New(perr.Invalid, "ORCHESTRATOR_UOW_REQUIRED")
	}
	if registry == nil {
		return nil, perr.New(perr.Invalid, "ORCHESTRATOR_REGISTRY_REQUIRED")
	}
	if tools == nil {
		return nil, perr.New(perr.Invalid, "ORCHESTRATOR_TOOLS_REQUIRED")
	}
	return &Service{uow: uow, registry: registry, tools: tools, completer: completer, newRunID: func() string { return ids.New("run") }, obs: o}, nil
}

// StartRequest is one StartRun call's input — [06 §3.4] stage 1's "Turn
// input," narrowed to what the Direct planning strategy needs: a single
// capability requirement to satisfy, since "no decomposition, a single
// step" ([08 §3.7]) means there is exactly one Task and one Requirement in
// the produced Plan.
type StartRequest struct {
	// Intent is the normalized, natural-language description of what this
	// run should accomplish ([08 §3.3] Goal level) — opaque to this
	// package, carried into the Plan's Goal.
	Intent string
	// RequirementKind/SemanticIntent/Tags/RequiredSideEffect describe the
	// ONE capability requirement Direct planning produces — the same
	// fields plan.RequirementConfig itself takes, so a caller composing a
	// StartRequest is stating exactly what the plan will contain, not a
	// separate shape this package translates.
	RequirementKind           capability.Kind
	RequirementSemanticIntent string
	RequirementTags           []string
	RequiredSideEffect        capability.SideEffectClass

	// Arguments are the opaque JSON arguments for the resolved capability's
	// invocation — this minimal pipeline has no Prompt Construction stage
	// to derive them from a model call, so the caller supplies them
	// directly (the same "caller resolves and passes in" discipline
	// capreg.ScopeContext and toolreg.RuntimeConditions already use).
	Arguments []byte

	BudgetTokens     int64
	BudgetCostMicros int64
	// TenantPreference, when set, is checked first by capreg.Pin's
	// conflict-resolution order ([05 §3.3.4] rule 1) — carried through
	// unchanged from ResolveRequest's own field.
	TenantPreference capability.ID
}

// Outcome is StartRun's total result — mirrors InvokeOutcome/Decision's
// "total, typed decision" shape used throughout this platform: exactly one
// of Result or Failure is meaningful, never both, and StartRun never
// returns a bare Go error for a run-level failure (only for a platform
// precondition such as a missing dependency or an unauthorized caller).
type Outcome struct {
	RunID   string
	Success bool
	Result  tool.Result
	Failure tool.Failure
	// RejectionReason is set when the run aborts before ever reaching Tool
	// Execution (no candidate capability, invalid request) — distinct from
	// Failure, which is a TOOL-level outcome ([09 §3.11]'s structured
	// failure), because "nothing could be resolved" and "the resolved tool
	// failed" are different facts an auditor needs to tell apart.
	RejectionReason string
}

// --- Execution Graph node payloads ---
//
// JSON-encoded, matching execution.OutcomePayload's own convention (the
// only payload shape the replay reducer already decodes,
// internal/domain/execution/replay.go) — no other node type had an
// established wire shape before this increment; these are the FIRST
// written, kept minimal and additive rather than mirroring [06 §3.7.1]'s
// full illustrative field list, since only what THIS pipeline slice
// produces needs a shape yet.

type stageTransitionPayload struct {
	Stage      string `json:"stage"`
	DurationMs int64  `json:"duration_ms"`
	Outcome    string `json:"outcome"`
}

type capabilityDecisionPayload struct {
	RequirementKind string `json:"requirement_kind"`
	CandidateCount  int    `json:"candidate_count"`
	RejectedCount   int    `json:"rejected_count"`
	ChosenPlugin    string `json:"chosen_plugin"`
	ChosenVersion   string `json:"chosen_version"`
	CapabilityID    string `json:"capability_id"`
}

type toolSelectionPayload struct {
	CapabilityID string `json:"capability_id"`
}

type invocationPayload struct {
	Failed          bool   `json:"failed"`
	FailureCategory string `json:"failure_category,omitempty"`
	DurationMs      int64  `json:"duration_ms,omitempty"`
	CostMicros      int64  `json:"cost_micros,omitempty"`
}

// StartRun implements [06 §3.4]'s pipeline, narrowed to this increment's
// scope (see the package doc comment). Every stage's contribution is
// recorded as a real Execution Graph node in ONE transaction with the run
// itself — [06 §3.7.2] "Complete: every decision the runtime made is a
// node," honored from the very first stage rather than added later.
func (s *Service) StartRun(ctx context.Context, ec *execctx.ExecutionContext, req StartRequest) (Outcome, error) {
	ctx, span := s.obs.Trace.Start(ctx, ec, "orchestrator.StartRun")
	defer span.End()

	if !ec.Principal().HasScope(ScopeStartRun) {
		s.obs.Log.Error(ctx, ec, "orchestrator.start_run.denied")
		s.auditAuthDecision(ctx, ec, map[string]string{"rpc": "StartRun", "scope": ScopeStartRun}, "scope_required")
		return Outcome{}, perr.New(perr.Denied, "SCOPE_REQUIRED", perr.I("scope", ScopeStartRun))
	}

	// --- Stage 1: Request Normalization ([06 §3.5] "Validate and
	// canonicalize the request into a Run with a budget") ---
	if req.Intent == "" {
		return Outcome{}, perr.New(perr.Invalid, "ORCHESTRATOR_INTENT_REQUIRED")
	}
	if req.RequirementKind == "" {
		return Outcome{}, perr.New(perr.Invalid, "ORCHESTRATOR_REQUIREMENT_KIND_REQUIRED")
	}
	runID := s.newRunID()
	span.SetAttr("run_id", runID)

	var outcome Outcome
	txErr := s.uow.Do(ctx, ec, func(tx ports.Tx) error {
		if err := tx.Runs().OpenRun(ctx, ec, ports.RunRecord{ID: runID, CorrelationID: ec.Correlation(), Mode: "chat"}); err != nil {
			return err
		}
		var parentID string
		appendStage := func(stage string, outcomeLabel string) error {
			payload, _ := json.Marshal(stageTransitionPayload{Stage: stage, Outcome: outcomeLabel})
			n, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
				RunID: runID, Type: execution.NodeStageTransition, Stage: stage, ParentNodeID: parentID, Payload: payload,
			})
			if err != nil {
				return err
			}
			parentID = n.ID
			return nil
		}

		if err := appendStage("request_normalization", "ok"); err != nil {
			return err
		}

		// --- Stage 4: Planning (Direct strategy only, [08 §3.7] "no
		// decomposition, a single step") ---
		requirement, planErr := plan.NewRequirement(plan.RequirementConfig{
			ID: "r1", Kind: req.RequirementKind, SemanticIntent: req.RequirementSemanticIntent,
			Tags: req.RequirementTags, RequiredSideEffect: req.RequiredSideEffect,
		})
		if planErr != nil {
			outcome = Outcome{RunID: runID, RejectionReason: "plan_invalid"}
			return s.abort(ctx, ec, tx, runID, parentID, "planning", "plan_invalid")
		}
		if err := appendStage("planning", "ok"); err != nil {
			return err
		}

		// --- Stage 5: Capability Resolution ([05 §3.3.2]/[05 §3.3.4]) ---
		scope := capreg.ScopeContext{AllPluginsEnabled: true, GrantedScopes: ec.Principal().Scopes}
		result := s.registry.Snapshot().Resolve(requirement, scope)
		winner, ok := capreg.Pin(result.Candidates, req.TenantPreference)

		decision := capabilityDecisionPayload{
			RequirementKind: string(req.RequirementKind), CandidateCount: len(result.Candidates), RejectedCount: len(result.Rejected),
		}
		if ok {
			decision.ChosenPlugin, decision.ChosenVersion = string(winner.PluginName), string(winner.Version)
			decision.CapabilityID = winner.Descriptor.ID().String()
		}
		decisionPayload, _ := json.Marshal(decision)
		decisionNode, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
			RunID: runID, Type: execution.NodeCapabilityDecision, Stage: "capability_resolution", ParentNodeID: parentID, Payload: decisionPayload,
		})
		if err != nil {
			return err
		}
		parentID = decisionNode.ID

		capResolutionResource := map[string]string{"requirement_kind": string(req.RequirementKind)}
		if !ok {
			if err := s.recordAudit(ctx, ec, tx, audit.EventCapabilityResolution, audit.Deny, capResolutionResource, "no_capability_satisfies_requirement", runID); err != nil {
				return err
			}
			outcome = Outcome{RunID: runID, RejectionReason: "no_capability_satisfies_requirement"}
			return s.abort(ctx, ec, tx, runID, parentID, "capability_resolution", "no_capability_satisfies_requirement")
		}
		capResolutionResource["capability_id"] = winner.Descriptor.ID().String()
		if err := s.recordAudit(ctx, ec, tx, audit.EventCapabilityResolution, audit.Allow, capResolutionResource, "", runID); err != nil {
			return err
		}
		if err := appendStage("capability_resolution", "ok"); err != nil {
			return err
		}

		// --- Stage 6: Tool Planning ([08 §3.4.2] "determines the SHAPE of
		// execution" — for a single, non-chained step this is a fixed,
		// trivial shape: one invocation, no parallelism, no approval gate
		// beyond what the tool's own policy evaluation applies at
		// dispatch time) ---
		if err := appendStage("tool_planning", "ok"); err != nil {
			return err
		}

		// --- Stage 13: Tool Execution ([09 §3.6.1]) ---
		selectionPayload, _ := json.Marshal(toolSelectionPayload{CapabilityID: winner.Descriptor.ID().String()})
		selectionNode, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
			RunID: runID, Type: execution.NodeToolSelection, Stage: "tool_execution", ParentNodeID: parentID, Payload: selectionPayload,
		})
		if err != nil {
			return err
		}
		parentID = selectionNode.ID

		invokeOutcome, err := s.tools.Invoke(ctx, ec, apptoolexec.InvokeRequest{
			CapabilityID: winner.Descriptor.ID(), Descriptor: winner.Descriptor, Arguments: req.Arguments,
			RemainingCostMicros: req.BudgetCostMicros, RemainingDeadlineMs: deadlineMsRemaining(ctx, ec),
		})
		if err != nil {
			return err
		}
		invocationResource := map[string]string{"capability_id": winner.Descriptor.ID().String()}
		invocationDecision, invocationReason := audit.Allow, ""
		if invokeOutcome.Failed {
			invocationDecision, invocationReason = audit.Deny, string(invokeOutcome.Failure.Category)
		}
		if err := s.recordAudit(ctx, ec, tx, audit.EventInvocation, invocationDecision, invocationResource, invocationReason, runID); err != nil {
			return err
		}

		invPayload, _ := json.Marshal(invocationPayload{
			Failed: invokeOutcome.Failed, FailureCategory: string(invokeOutcome.Failure.Category),
			DurationMs: invokeOutcome.Result.DurationMillis(), CostMicros: invokeOutcome.Result.CostMicros(),
		})
		invNode, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
			RunID: runID, Type: execution.NodeInvocation, Stage: "tool_execution", ParentNodeID: parentID, Payload: invPayload,
		})
		if err != nil {
			return err
		}
		parentID = invNode.ID
		if err := appendStage("tool_execution", outcomeLabel(invokeOutcome.Failed)); err != nil {
			return err
		}

		// --- Stage 15/16: Response Finalization + Persistence ([06 §3.5]:
		// "Aggregate output, attach usage" / "Durably record the turn,
		// graph, and usage" — both fold into ONE Outcome node here, since
		// this pipeline has no separate response-aggregation state beyond
		// the single invocation's own result) ---
		op := execution.OutcomePayload{Success: !invokeOutcome.Failed, Reason: outcomeReason(invokeOutcome)}
		opBytes, _ := json.Marshal(op)
		if _, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
			RunID: runID, Type: execution.NodeOutcome, Stage: "persistence", ParentNodeID: parentID, Payload: opBytes,
		}); err != nil {
			return err
		}

		outcome = Outcome{RunID: runID, Success: !invokeOutcome.Failed, Result: invokeOutcome.Result, Failure: invokeOutcome.Failure}
		return nil
	})
	if txErr != nil {
		s.obs.Log.Error(ctx, ec, "orchestrator.start_run.failed", obs.F("err", perr.AsError(txErr).Code()))
		s.obs.Meter.Count("orchestrator_run_total", obs.F("outcome", "error"))
		return Outcome{}, txErr
	}

	s.obs.Meter.Count("orchestrator_run_total", obs.F("outcome", runOutcomeLabel(outcome)))
	return outcome, nil
}

// abort appends a terminal Outcome node recording a pre-execution
// rejection — [06 §3.12] "safety: abort the run with a typed outcome" —
// and sets the enclosing StartRun's return value via the outcome closure
// variable convention every branch above shares.
func (s *Service) abort(ctx context.Context, ec *execctx.ExecutionContext, tx ports.Tx, runID, parentID, stage, reason string) error {
	op := execution.OutcomePayload{Success: false, Reason: reason}
	opBytes, _ := json.Marshal(op)
	_, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
		RunID: runID, Type: execution.NodeOutcome, Stage: stage, ParentNodeID: parentID, Payload: opBytes,
	})
	return err
}

// recordAudit writes a tenant-bound audit record ([23 §3.8] "Capability
// resolution and every invocation") inside the CALLER's already-open
// UnitOfWork transaction, so the audited decision and its audit record
// commit atomically ([23 §3.8] "audit write fails -> fail the operation").
// Returning its error to the caller (who returns it from the transaction
// closure) is what makes that literal: an AuditWriter failure aborts the
// whole transaction, so nothing it would have recorded is left published
// without a matching audit fact.
func (s *Service) recordAudit(ctx context.Context, ec *execctx.ExecutionContext, tx ports.Tx, eventType audit.EventType, decision audit.Decision, resource map[string]string, reason, runID string) error {
	detail := map[string]string{}
	if reason != "" {
		detail["reason"] = reason
	}
	return tx.Audit().Record(ctx, ec, audit.Record{
		ID:            ids.New("aud"),
		EventType:     eventType,
		Actor:         audit.Actor{Subject: ec.Principal().Subject, AssertedBy: ec.Principal().AssertedBy},
		Decision:      decision,
		Resource:      resource,
		Detail:        detail,
		RunID:         runID,
		CorrelationID: ec.Correlation(),
		OccurredAt:    ec.Clock().Now(),
	})
}

// auditAuthDecision records the [23 §3.8] "Authentication and authorization
// decisions, including denials" fact for a scope-gate check that runs
// BEFORE StartRun/StartTurn open their own UnitOfWork transaction ([18 I15]
// "denials MUST be audited as completely as approvals"). ec is already
// tenant-bound (Root-derived) at this point — the caller passed a real
// gRPC request — so this always goes to the tenant-scoped audit_records
// table via a standalone one-statement transaction, never
// platform_audit_records ([A5 §4.8b] is reserved for the genuinely
// tenant-less case: no ec at all). A write failure is logged but does not
// itself block the caller's own Denied return: the operation being audited
// here was ALREADY refused (the scope check failed) before this call, so
// there is no not-yet-taken action left to gate — unlike lifecycle
// admission's Allow path, this is not a "fail the operation" situation.
func (s *Service) auditAuthDecision(ctx context.Context, ec *execctx.ExecutionContext, resource map[string]string, reason string) {
	err := s.uow.Do(ctx, ec, func(tx ports.Tx) error {
		return tx.Audit().Record(ctx, ec, audit.Record{
			ID:            ids.New("aud"),
			EventType:     audit.EventAuthDecision,
			Actor:         audit.Actor{Subject: ec.Principal().Subject, AssertedBy: ec.Principal().AssertedBy},
			Decision:      audit.Deny,
			Resource:      resource,
			Detail:        map[string]string{"reason": reason},
			RunID:         ec.RunID(),
			CorrelationID: ec.Correlation(),
			OccurredAt:    ec.Clock().Now(),
		})
	})
	if err != nil {
		s.obs.Log.Error(ctx, ec, "orchestrator.audit_write_failed", obs.F("event_type", string(audit.EventAuthDecision)))
	}
}

func outcomeLabel(failed bool) string {
	if failed {
		return "failed"
	}
	return "ok"
}

func runOutcomeLabel(o Outcome) string {
	if o.RejectionReason != "" {
		return "rejected"
	}
	if o.Success {
		return "success"
	}
	return "failed"
}

func outcomeReason(o apptoolexec.InvokeOutcome) string {
	if o.Failed {
		return string(o.Failure.Category)
	}
	return "completed"
}

// noDeadlineSetMs is returned by deadlineMsRemaining when the caller's
// context carries no deadline at all. NOT zero: toolreg.Resolve's own
// check is `tool.Timeout().DefaultMillis > cond.RemainingDeadlineMs`
// ([09 §3.6.1] step 4) — every tool has a MANDATORY positive default
// timeout ([ADR-0000 P6], enforced at tool.New construction), so a bare
// zero would make every tool compare as exceeding "remaining" and be
// rejected, silently inverting "no deadline" into "no time at all." In
// real gRPC traffic this never happens (grpcapi.Interceptors.checkDeadline
// rejects a request with no deadline BEFORE it reaches StartRun,
// DEADLINE_REQUIRED) — this constant only matters for a caller that
// invokes orchestrator.Service directly, bypassing that interceptor
// (exactly what this package's own tests do). A large-but-finite bound,
// not a true sentinel/infinity, keeps [ADR-0000 P6] "everything bounded"
// honest even in that path.
const noDeadlineSetMs = 24 * 60 * 60 * 1000 // 24h

// deadlineMsRemaining reads the caller's own context deadline — the same
// "deadline lives on context.Context, not ExecutionContext" pattern
// internal/adapter/pluginhost.narrowedContextFrom and
// grpcapi.Interceptors.checkDeadline both already apply — and measures
// "now" via ec.Clock(), the ONE sanctioned time source in internal/app
// ([25 §9]; time.Now() is banned here by the determinism analyzer, the
// same rule that bans it in internal/domain).
func deadlineMsRemaining(ctx context.Context, ec *execctx.ExecutionContext) int64 {
	dl, ok := ctx.Deadline()
	if !ok {
		return noDeadlineSetMs
	}
	ms := dl.Sub(ec.Clock().Now()).Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}
