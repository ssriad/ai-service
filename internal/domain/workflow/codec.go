// This file is Definition's JSON wire codec — the shape persisted in
// workflow_definitions.graph JSONB ([A5 §4.5]) and read back by
// internal/app/workflowexec's DefinitionReader port. Decoding routes
// through NewDefinition/NewNode (the validating constructors), never
// through a raw struct literal, so a definition round-tripped from
// storage is held to the exact same structural checks ([07 I17] "A
// definition MUST pass validation regardless of source") as one just
// constructed in memory.
package workflow

import (
	"encoding/json"

	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/tool"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

type bindingWire struct {
	FromNode          NodeID `json:"from_node,omitempty"`
	OutputKey         string `json:"output_key,omitempty"`
	FromWorkflowInput string `json:"from_workflow_input,omitempty"`
	Literal           []byte `json:"literal,omitempty"`
}

type onFailureWire struct {
	Action  FailureAction `json:"action"`
	RouteTo NodeID        `json:"route_to,omitempty"`
}

type retryWire struct {
	Attempts         int      `json:"attempts,omitempty"`
	BackoffMillis    int64    `json:"backoff_millis,omitempty"`
	JitterFraction   float64  `json:"jitter_fraction,omitempty"`
	RetryableClasses []string `json:"retryable_classes,omitempty"`
}

type timeoutWire struct {
	DefaultMillis   int64 `json:"default_millis,omitempty"`
	MaxMillis       int64 `json:"max_millis,omitempty"`
	CallerMayExtend bool  `json:"caller_may_extend,omitempty"`
}

type nodeWire struct {
	ID   NodeID   `json:"id"`
	Type NodeType `json:"type"`

	Inputs       map[string]bindingWire `json:"inputs,omitempty"`
	OutputSchema []byte                 `json:"output_schema,omitempty"`

	Retry   retryWire   `json:"retry,omitempty"`
	Timeout timeoutWire `json:"timeout,omitempty"`

	HasCompensation  bool     `json:"has_compensation,omitempty"`
	CompensationKind string   `json:"compensation_kind,omitempty"`
	CompensationTags []string `json:"compensation_tags,omitempty"`

	IdempotencyKey string        `json:"idempotency_key,omitempty"`
	OnFailure      onFailureWire `json:"on_failure"`

	LoopMaxIterations int64 `json:"loop_max_iterations,omitempty"`
	FanOutMaxWidth    int64 `json:"fan_out_max_width,omitempty"`
	TimerMaxHorizonMs int64 `json:"timer_max_horizon_ms,omitempty"`

	CapabilityKind           string   `json:"capability_kind,omitempty"`
	CapabilityTags           []string `json:"capability_tags,omitempty"`
	CapabilitySideEffect     string   `json:"capability_side_effect,omitempty"`
	CapabilityRequiredScopes []string `json:"capability_required_scopes,omitempty"`
}

type edgeWire struct {
	From NodeID `json:"from"`
	To   NodeID `json:"to"`
}

type definitionWire struct {
	ID          DefinitionID `json:"id"`
	Source      Source       `json:"source"`
	ContentHash string       `json:"content_hash,omitempty"`
	Nodes       []nodeWire   `json:"nodes"`
	Edges       []edgeWire   `json:"edges,omitempty"`
}

// EncodeDefinition renders d as the JSON stored in workflow_definitions.graph.
func EncodeDefinition(d Definition) ([]byte, error) {
	nodes := d.Nodes()
	wireNodes := make([]nodeWire, 0, len(nodes))
	for _, n := range nodes {
		inputs := n.Inputs()
		var wireInputs map[string]bindingWire
		if len(inputs) > 0 {
			wireInputs = make(map[string]bindingWire, len(inputs))
			for k, b := range inputs {
				wireInputs[k] = bindingWire{
					FromNode: b.FromNode, OutputKey: b.OutputKey,
					FromWorkflowInput: b.FromWorkflowInput, Literal: b.Literal,
				}
			}
		}
		retry := n.Retry()
		timeout := n.Timeout()
		wireNodes = append(wireNodes, nodeWire{
			ID: n.ID(), Type: n.Type(),
			Inputs: wireInputs, OutputSchema: n.OutputSchema(),
			Retry: retryWire{
				Attempts: retry.Attempts, BackoffMillis: retry.BackoffMillis,
				JitterFraction: retry.JitterFraction, RetryableClasses: retry.RetryableClasses,
			},
			Timeout: timeoutWire{
				DefaultMillis: timeout.DefaultMillis, MaxMillis: timeout.MaxMillis,
				CallerMayExtend: timeout.CallerMayExtend,
			},
			HasCompensation: n.HasCompensation(), CompensationKind: string(n.CompensationKind()),
			CompensationTags:  n.CompensationTags(),
			IdempotencyKey:    n.IdempotencyKey(),
			OnFailure:         onFailureWire{Action: n.OnFailure().Action, RouteTo: n.OnFailure().RouteTo},
			LoopMaxIterations: n.LoopMaxIterations(), FanOutMaxWidth: n.FanOutMaxWidth(),
			TimerMaxHorizonMs: n.TimerMaxHorizonMs(),
			CapabilityKind:    string(n.CapabilityKind()), CapabilityTags: n.CapabilityTags(),
			CapabilitySideEffect:     string(n.CapabilitySideEffect()),
			CapabilityRequiredScopes: n.CapabilityRequiredScopes(),
		})
	}
	edges := d.Edges()
	wireEdges := make([]edgeWire, 0, len(edges))
	for _, e := range edges {
		wireEdges = append(wireEdges, edgeWire{From: e.From, To: e.To})
	}
	return json.Marshal(definitionWire{
		ID: d.ID(), Source: d.Source(), ContentHash: d.ContentHash(),
		Nodes: wireNodes, Edges: wireEdges,
	})
}

// DecodeDefinition parses workflow_definitions.graph back into a
// Definition, routing through NewNode/NewDefinition so every structural
// invariant is re-checked on every read, not just at write time.
func DecodeDefinition(data []byte) (Definition, error) {
	var w definitionWire
	if err := json.Unmarshal(data, &w); err != nil {
		return Definition{}, perr.New(perr.Invalid, "WORKFLOW_DEFINITION_DECODE_FAILED")
	}
	nodes := make([]Node, 0, len(w.Nodes))
	for _, nw := range w.Nodes {
		inputs := make(map[string]Binding, len(nw.Inputs))
		for k, bw := range nw.Inputs {
			inputs[k] = Binding{
				FromNode: bw.FromNode, OutputKey: bw.OutputKey,
				FromWorkflowInput: bw.FromWorkflowInput, Literal: bw.Literal,
			}
		}
		n, err := NewNode(NodeConfig{
			ID: nw.ID, Type: nw.Type,
			Inputs: inputs, OutputSchema: nw.OutputSchema,
			Retry: tool.RetryPolicy{
				Attempts: nw.Retry.Attempts, BackoffMillis: nw.Retry.BackoffMillis,
				JitterFraction: nw.Retry.JitterFraction, RetryableClasses: nw.Retry.RetryableClasses,
			},
			Timeout: tool.TimeoutPolicy{
				DefaultMillis: nw.Timeout.DefaultMillis, MaxMillis: nw.Timeout.MaxMillis,
				CallerMayExtend: nw.Timeout.CallerMayExtend,
			},
			HasCompensation: nw.HasCompensation, CompensationKind: capability.Kind(nw.CompensationKind),
			CompensationTags:  nw.CompensationTags,
			IdempotencyKey:    nw.IdempotencyKey,
			OnFailure:         OnFailurePolicy{Action: nw.OnFailure.Action, RouteTo: nw.OnFailure.RouteTo},
			LoopMaxIterations: nw.LoopMaxIterations, FanOutMaxWidth: nw.FanOutMaxWidth,
			TimerMaxHorizonMs: nw.TimerMaxHorizonMs,
			CapabilityKind:    capability.Kind(nw.CapabilityKind), CapabilityTags: nw.CapabilityTags,
			CapabilitySideEffect:     capability.SideEffectClass(nw.CapabilitySideEffect),
			CapabilityRequiredScopes: nw.CapabilityRequiredScopes,
		})
		if err != nil {
			return Definition{}, err
		}
		nodes = append(nodes, n)
	}
	edges := make([]Edge, 0, len(w.Edges))
	for _, ew := range w.Edges {
		edges = append(edges, Edge{From: ew.From, To: ew.To})
	}
	return NewDefinition(DefinitionConfig{
		ID: w.ID, Source: w.Source, ContentHash: w.ContentHash,
		Nodes: nodes, Edges: edges,
	})
}
