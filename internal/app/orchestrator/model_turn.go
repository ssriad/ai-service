// model_turn.go is StartRun's SECOND mode: a real model-driven turn
// ([06 §3.4.1]'s bounded tool-calling loop), alongside model_turn.go's
// sibling service.go's existing "resolve one fixed capability requirement
// and dispatch it" (Direct planning) mode. StartRequest.Prompt selects
// this path; the two modes are NOT unified into one, because they answer
// different questions — Direct dispatch has no model call and no
// decision to make about WHICH capability to use (the caller already
// named it); a model-driven turn's entire point is that the model decides
// whether, and which, capabilities to invoke, from a menu this file
// builds.
//
// Stages added here: 9 Prompt Construction (minimal — no Context Loading,
// Knowledge Retrieval, or Memory Operations exist yet to draw on; a
// single user-turn prompt plus the accumulating tool-call/tool-result
// history), 10 Provider Routing + 11 LLM Execution (delegated almost
// entirely to internal/app/gateway.Router.Complete, built and wired in M3
// with exactly this call in mind — model.ToolCall/model.ToolResult's own
// doc comments already cite "[06 §3.4.1]"), 12 Response Validation
// (structural only: a completion must carry SOME content or tool calls;
// semantic/safety validation needs infrastructure [18] that does not
// exist yet, a named gap, not a silent one).
package orchestrator

import (
	"context"
	"encoding/json"

	"github.com/airuntime/platform/internal/app/ports"
	apptoolexec "github.com/airuntime/platform/internal/app/toolexec"
	"github.com/airuntime/platform/internal/domain/audit"
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/execution"
	"github.com/airuntime/platform/internal/domain/model"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/obs"
)

// ModelCompleter is the port to real model dispatch
// (internal/app/gateway.Router.Complete) — an interface, not a direct
// struct dependency, matching ToolInvoker's own reasoning in service.go.
type ModelCompleter interface {
	Complete(ctx context.Context, ec *execctx.ExecutionContext, req model.CompleteRequest) (model.CompleteResponse, error)
}

// MaxLoopIterations bounds the tool-calling loop independent of budget or
// deadline — [06 §3.4.1] "bounded by three independent limits: iteration
// count, remaining token/cost budget, and remaining deadline." A fixed
// platform constant, not per-request configurable, matching
// [ADR-0000 P6] "everything bounded" — an unbounded-by-default loop is
// never a valid state to construct.
const MaxLoopIterations = 8

// generationPayload is the Generation node's shape ([06 §3.7.1]'s table:
// "model, prompt hash, token counts, cost, finish reason, output
// digest") — narrowed to what this pipeline slice can cheaply compute; no
// prompt/output hashing yet (a later increment's concern once replay
// needs it, [06 §3.14]).
type generationPayload struct {
	Iteration     int    `json:"iteration"`
	FinishReason  string `json:"finish_reason"`
	InputTokens   int    `json:"input_tokens"`
	OutputTokens  int    `json:"output_tokens"`
	ToolCallCount int    `json:"tool_call_count,omitempty"`
}

// StartTurnRequest is StartRun's model-driven-turn input.
type StartTurnRequest struct {
	// Prompt is the user's message — selecting this mode over the direct-
	// dispatch StartRequest.
	Prompt string
	// AvailableCapabilityKinds names which of the nine capability kinds
	// ([05 §3.1]) are exposed to the model as candidate tools — tenant/
	// request scoped, never "every capability that exists" by default
	// ([ADR-0000 P8] fail closed).
	AvailableCapabilityKinds []capability.Kind

	// ModelRequirement expresses what the selected model must support
	// ([14 §3.4]) — e.g. tool calling. Provider Routing selects BY this
	// requirement, never by naming a provider or model directly
	// ([06 §3.13]).
	ModelRequirement model.Requirement

	BudgetTokens     int64
	BudgetCostMicros int64
}

// TurnOutcome is StartRun's model-driven-turn result.
type TurnOutcome struct {
	RunID   string
	Success bool
	// BudgetExhausted is a DISTINCT terminal state from Failed — "nothing
	// went wrong, a bound was reached" ([02 §3.4.1], already reserved on
	// the wire as RUN_STATE_BUDGET_EXHAUSTED since this package's own
	// StartRun RPC was added). Mutually exclusive with Success.
	BudgetExhausted bool
	// FinalText is the model's final, non-tool-call response content —
	// meaningful only when Success is true.
	FinalText string
	// Iterations is how many LLM Execution calls the loop actually made.
	Iterations      int
	RejectionReason string
}

// StartTurn implements the model-driven mode of [06 §3.4]'s pipeline:
// Prompt Construction -> (Provider Routing -> LLM Execution -> Response
// Validation -> [Tool Execution])* -> Response Finalization ->
// Persistence, bounded per [06 §3.4.1].
func (s *Service) StartTurn(ctx context.Context, ec *execctx.ExecutionContext, req StartTurnRequest) (TurnOutcome, error) {
	ctx, span := s.obs.Trace.Start(ctx, ec, "orchestrator.StartTurn")
	defer span.End()

	if !ec.Principal().HasScope(ScopeStartRun) {
		s.obs.Log.Error(ctx, ec, "orchestrator.start_turn.denied")
		s.auditAuthDecision(ctx, ec, map[string]string{"rpc": "StartRun", "scope": ScopeStartRun}, "scope_required")
		return TurnOutcome{}, perr.New(perr.Denied, "SCOPE_REQUIRED", perr.I("scope", ScopeStartRun))
	}
	if s.completer == nil {
		return TurnOutcome{}, perr.New(perr.Unimplemented, "START_TURN_NOT_CONFIGURED")
	}
	if req.Prompt == "" {
		return TurnOutcome{}, perr.New(perr.Invalid, "ORCHESTRATOR_PROMPT_REQUIRED")
	}
	if len(req.AvailableCapabilityKinds) == 0 {
		return TurnOutcome{}, perr.New(perr.Invalid, "ORCHESTRATOR_AVAILABLE_CAPABILITY_KINDS_REQUIRED")
	}

	runID := s.newRunID()
	span.SetAttr("run_id", runID)

	var outcome TurnOutcome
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
		abortTurn := func(stage, reason string) error {
			outcome = TurnOutcome{RunID: runID, RejectionReason: reason}
			return s.abort(ctx, ec, tx, runID, parentID, stage, reason)
		}

		if err := appendStage("request_normalization", "ok"); err != nil {
			return err
		}

		// --- Stage 9 (first pass): build the tool menu from every ACTIVE,
		// authorized capability of an allowed kind — [06 §3.4.1]'s loop
		// then re-presents the SAME menu each iteration; the menu itself
		// does not change mid-run (a mid-run admission change is a hot-plug
		// concern this pipeline slice does not react to, [05 §3.4.1]). ---
		tools, toolByName := s.buildToolMenu(ec, req.AvailableCapabilityKinds)
		if len(tools) == 0 {
			return abortTurn("prompt_construction", "no_capability_available")
		}
		if err := appendStage("prompt_construction", "ok"); err != nil {
			return err
		}

		messages := []model.Message{{Role: model.RoleUser, Parts: []model.ContentPart{model.TextPart(req.Prompt)}}}
		remainingCostMicros := req.BudgetCostMicros

		for iteration := 1; iteration <= MaxLoopIterations; iteration++ {
			remainingDeadlineMs := deadlineMsRemaining(ctx, ec)
			if remainingCostMicros <= 0 || remainingDeadlineMs <= 0 {
				outcome = TurnOutcome{RunID: runID, BudgetExhausted: true, Iterations: iteration - 1}
				return s.abortBudgetExhausted(ctx, ec, tx, runID, parentID, "llm_execution")
			}

			// --- Stage 10 + 11: Provider Routing + LLM Execution ---
			resp, err := s.completer.Complete(ctx, ec, model.CompleteRequest{
				Common:   model.Common{Target: model.Target{Requirement: &req.ModelRequirement}},
				Messages: messages, Tools: tools,
			})
			if err != nil {
				return err
			}

			genPayload, _ := json.Marshal(generationPayload{
				Iteration: iteration, FinishReason: string(resp.Finish),
				InputTokens: resp.Usage.InputTokens, OutputTokens: resp.Usage.OutputTokens,
				ToolCallCount: countToolCalls(resp.Content),
			})
			genNode, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
				RunID: runID, Type: execution.NodeGeneration, Stage: "llm_execution", ParentNodeID: parentID, Payload: genPayload,
			})
			if err != nil {
				return err
			}
			parentID = genNode.ID
			if err := appendStage("llm_execution", "ok"); err != nil {
				return err
			}
			remainingCostMicros -= costMicros(resp.Cost)

			// --- Stage 12: Response Validation (structural only) ---
			if len(resp.Content) == 0 {
				return abortTurn("response_validation", "empty_completion")
			}
			if err := appendStage("response_validation", "ok"); err != nil {
				return err
			}

			if resp.Finish.Terminal() {
				text := extractText(resp.Content)
				if err := s.finalizeTurn(ctx, ec, tx, runID, parentID, text); err != nil {
					return err
				}
				outcome = TurnOutcome{RunID: runID, Success: true, FinalText: text, Iterations: iteration}
				return nil
			}

			// --- Stage 13: Tool Execution, once per requested call ---
			assistantMsg := model.Message{Role: model.RoleAssistant, Parts: resp.Content}
			messages = append(messages, assistantMsg)

			toolResults, err := s.executeToolCalls(ctx, ec, tx, runID, &parentID, resp.Content, toolByName, remainingCostMicros, remainingDeadlineMs)
			if err != nil {
				return err
			}
			messages = append(messages, model.Message{Role: model.RoleTool, Parts: toolResultParts(toolResults)})
		}

		// Iteration bound reached without a terminal finish reason.
		outcome = TurnOutcome{RunID: runID, BudgetExhausted: true, Iterations: MaxLoopIterations}
		return s.abortBudgetExhausted(ctx, ec, tx, runID, parentID, "llm_execution")
	})
	if txErr != nil {
		s.obs.Log.Error(ctx, ec, "orchestrator.start_turn.failed", obs.F("err", perr.AsError(txErr).Code()))
		s.obs.Meter.Count("orchestrator_turn_total", obs.F("outcome", "error"))
		return TurnOutcome{}, txErr
	}
	s.obs.Meter.Count("orchestrator_turn_total", obs.F("outcome", turnOutcomeLabel(outcome)))
	return outcome, nil
}

// buildToolMenu enumerates every ACTIVE, principal-authorized capability
// of an allowed kind — the same routability ([05 §3.4] Routable()) and
// authorization (HasScopes, [05 §3.3.2] step 3 "before anything is
// returned") checks capreg.Registry.Resolve applies for ONE requirement,
// applied here across every allowed kind at once, since a model-driven
// turn has no single fixed requirement to resolve against.
func (s *Service) buildToolMenu(ec *execctx.ExecutionContext, kinds []capability.Kind) ([]model.ToolDefinition, map[string]capability.Descriptor) {
	allowed := make(map[capability.Kind]bool, len(kinds))
	for _, k := range kinds {
		allowed[k] = true
	}
	granted := ec.Principal().Scopes

	var tools []model.ToolDefinition
	byName := make(map[string]capability.Descriptor)
	for _, v := range s.registry.Snapshot().Versions() {
		if !v.State().Routable() {
			continue
		}
		for _, d := range v.Capabilities() {
			if !allowed[d.Kind()] || !d.HasScopes(granted) {
				continue
			}
			name := d.ID().String()
			if _, dup := byName[name]; dup {
				continue // the SAME capability ID from more than one plugin version — keep the first, matching Pin's own "first candidate wins a tie" spirit without a full conflict-resolution pass here.
			}
			byName[name] = d
			tools = append(tools, model.ToolDefinition{Name: name, Description: d.Summary(), Parameters: d.InputSchema()})
		}
	}
	return tools, byName
}

// executeToolCalls dispatches every tool call the model requested in ONE
// generation, recording a ToolSelection + Invocation node pair per call —
// [09 §3.7.1] chain semantics ("parallel_safe... only if declared") are
// NOT applied here; calls are dispatched sequentially, the always-safe
// default when a tool's own concurrency declaration is not consulted
// (a later increment's concern, not invented here).
func (s *Service) executeToolCalls(ctx context.Context, ec *execctx.ExecutionContext, tx ports.Tx, runID string, parentID *string, content []model.ContentPart, byName map[string]capability.Descriptor, remainingCostMicros, remainingDeadlineMs int64) ([]model.ToolResult, error) {
	var results []model.ToolResult
	for _, part := range content {
		if part.Kind != model.PartToolCall {
			continue
		}
		call := part.ToolCall
		descriptor, known := byName[call.Name]

		selectionPayload, _ := json.Marshal(toolSelectionPayload{CapabilityID: call.Name})
		selNode, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
			RunID: runID, Type: execution.NodeToolSelection, Stage: "tool_execution", ParentNodeID: *parentID, Payload: selectionPayload,
		})
		if err != nil {
			return nil, err
		}
		*parentID = selNode.ID

		if !known {
			// The model named a tool outside its own menu — never dispatched
			// ([04 I8]-adjacent discipline: never trust what the caller
			// asserts about what it may invoke). Reported back to the model
			// as a tool error so it can recover, not a run-level failure.
			if err := s.recordAudit(ctx, ec, tx, audit.EventCapabilityResolution, audit.Deny,
				map[string]string{"tool_name": call.Name}, "unknown_tool", runID); err != nil {
				return nil, err
			}
			results = append(results, model.ToolResult{CallID: call.ID, IsError: true,
				Content: []model.ContentPart{model.TextPart("unknown tool: " + call.Name)}})
			continue
		}
		if err := s.recordAudit(ctx, ec, tx, audit.EventCapabilityResolution, audit.Allow,
			map[string]string{"capability_id": descriptor.ID().String()}, "", runID); err != nil {
			return nil, err
		}

		invokeOutcome, err := s.tools.Invoke(ctx, ec, apptoolexec.InvokeRequest{
			CapabilityID: descriptor.ID(), Descriptor: descriptor, Arguments: call.Arguments,
			RemainingCostMicros: remainingCostMicros, RemainingDeadlineMs: remainingDeadlineMs,
		})
		if err != nil {
			return nil, err
		}
		invocationDecision, invocationReason := audit.Allow, ""
		if invokeOutcome.Failed {
			invocationDecision, invocationReason = audit.Deny, string(invokeOutcome.Failure.Category)
		}
		if err := s.recordAudit(ctx, ec, tx, audit.EventInvocation, invocationDecision,
			map[string]string{"capability_id": descriptor.ID().String()}, invocationReason, runID); err != nil {
			return nil, err
		}

		invPayload, _ := json.Marshal(invocationPayload{
			Failed: invokeOutcome.Failed, FailureCategory: string(invokeOutcome.Failure.Category),
			DurationMs: invokeOutcome.Result.DurationMillis(), CostMicros: invokeOutcome.Result.CostMicros(),
		})
		invNode, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
			RunID: runID, Type: execution.NodeInvocation, Stage: "tool_execution", ParentNodeID: *parentID, Payload: invPayload,
		})
		if err != nil {
			return nil, err
		}
		*parentID = invNode.ID

		if invokeOutcome.Failed {
			results = append(results, model.ToolResult{CallID: call.ID, IsError: true,
				Content: []model.ContentPart{model.TextPart(string(invokeOutcome.Failure.Category))}})
			continue
		}
		results = append(results, model.ToolResult{CallID: call.ID, Content: []model.ContentPart{{Kind: model.PartText, Text: string(invokeOutcome.Result.Payload())}}})
	}
	return results, nil
}

// finalizeTurn appends the terminal Outcome node — Stages 15/16 folded
// into one node, the same convention service.go's direct-dispatch path
// already uses.
func (s *Service) finalizeTurn(ctx context.Context, ec *execctx.ExecutionContext, tx ports.Tx, runID, parentID, finalText string) error {
	op := execution.OutcomePayload{Success: true, Reason: "completed"}
	opBytes, _ := json.Marshal(op)
	_, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
		RunID: runID, Type: execution.NodeOutcome, Stage: "persistence", ParentNodeID: parentID, Payload: opBytes,
	})
	return err
}

// abortBudgetExhausted appends a terminal Outcome node for the
// BudgetExhausted terminal state ([02 §3.4.1]) — distinct from abort's
// Success:false, since "nothing went wrong, a bound was reached" must be
// distinguishable in the graph from an actual failure.
func (s *Service) abortBudgetExhausted(ctx context.Context, ec *execctx.ExecutionContext, tx ports.Tx, runID, parentID, stage string) error {
	op := execution.OutcomePayload{Success: false, Reason: "budget_exhausted"}
	opBytes, _ := json.Marshal(op)
	_, err := tx.Graph().Append(ctx, ec, ports.AppendNode{
		RunID: runID, Type: execution.NodeOutcome, Stage: stage, ParentNodeID: parentID, Payload: opBytes,
	})
	return err
}

func turnOutcomeLabel(o TurnOutcome) string {
	if o.RejectionReason != "" {
		return "rejected"
	}
	if o.BudgetExhausted {
		return "budget_exhausted"
	}
	if o.Success {
		return "success"
	}
	return "failed"
}

func countToolCalls(parts []model.ContentPart) int {
	n := 0
	for _, p := range parts {
		if p.Kind == model.PartToolCall {
			n++
		}
	}
	return n
}

func extractText(parts []model.ContentPart) string {
	var out string
	for _, p := range parts {
		if p.Kind == model.PartText {
			out += p.Text
		}
	}
	return out
}

func toolResultParts(results []model.ToolResult) []model.ContentPart {
	out := make([]model.ContentPart, len(results))
	for i, r := range results {
		out[i] = model.ContentPart{Kind: model.PartToolResult, ToolResult: &r}
	}
	return out
}

// costMicros converts a model.Cost to the platform's micros convention.
// NARROWED: assumes a 2-decimal (cents-equivalent) minor-unit currency —
// true for USD/EUR/GBP, the deployments this platform targets today, but
// NOT general ISO 4217 (some currencies have 0 or 3 decimal places).
// money.Amount deliberately carries no currency-exponent table of its own
// ("no exchange rates... those are other layers' concerns," its own
// package doc comment) — a full table is a separate, later increment, not
// invented here. Named, not silent.
func costMicros(c model.Cost) int64 {
	return c.Amount.Minor() * 10000
}
