// Package workflow is the Workflow Engine's definition model ([07 §3.2],
// [07 §3.4], [07 §3.5]) — the pure, L1 domain contracts for a durable
// execution graph. A workflow Definition is DATA the engine interprets, not
// code ([ADR-0022], [07 §3.2]): there is no user code in the replay path,
// so there is no user code that can be non-deterministic.
//
// Scope, decided explicitly (this increment): the DEFINITION model and its
// STRUCTURAL validation only — well-formed graph, closed-set node types,
// dangling-reference checks, acyclic dependencies, and the two bounds
// checkable without live data (loop iteration count, fan-out width, [07
// I11]). Deliberately NOT here, matching plan.Plan's own split between
// structural construction and its separate, caller-supplied
// ValidationReport: the idempotency-key-required check ([07 I7]) and the
// destructive-requires-compensation check ([07 I8]) both need live
// knowledge of the resolved capability's declared properties (idempotent,
// side-effect class) that this package — matching capreg/toolreg's "this
// package doesn't fetch" discipline — does not have. Those become a
// separate, later increment's DefinitionValidationReport, mirroring
// plan.ValidationReport exactly.
//
// Also NOT here: persistence, execution, scheduling, leasing, suspension,
// the generic API. This package has no I/O and no clock — it is data plus
// pure functions over that data.
//
// Import boundary ([07 I16], [03 §9.1]): this package MUST NOT import
// internal/domain/plan (the planner has no import path to execution
// machinery, and workflow has no import path back to the planner — the
// two are peers, not a hierarchy). It imports internal/domain/capability
// (for Kind/SideEffectClass vocabulary, the same "requirement not
// identity" pattern plan.Requirement and tool.ExecutionCharacteristics
// already use) and internal/domain/tool (for RetryPolicy/TimeoutPolicy —
// reused rather than redefined, since a workflow node's retry/timeout
// shape is identical to a tool's own declared shape, [07 §3.4] "Inherited
// if unset").
package workflow

import (
	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/tool"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// NodeID identifies one node within a Definition — unique within the
// definition, stable across versions where semantics are unchanged
// ([07 §3.4] "id").
type NodeID string

// DefinitionID is a workflow definition's identity: wfd_<name>@<version>
// for static/hybrid, wfd_gen_<sha256> for generated ([07 §3.3],
// [A5 §4.5]). Opaque here — this package does not parse or validate the
// format, matching capability.ID's own opacity.
type DefinitionID string

// NodeType is the closed set of 16 node types ([07 §3.5]). "Deliberately
// generic. No node type encodes a business concept" ([ADR-0000 P1]).
type NodeType string

const (
	NodeCapability    NodeType = "capability"
	NodeSequence      NodeType = "sequence"
	NodeParallel      NodeType = "parallel"
	NodeCondition     NodeType = "condition"
	NodeSwitch        NodeType = "switch"
	NodeLoop          NodeType = "loop"
	NodeFanOut        NodeType = "fan_out"
	NodeFanIn         NodeType = "fan_in"
	NodeWaitEvent     NodeType = "wait_event"
	NodeWaitApproval  NodeType = "wait_approval"
	NodeTimer         NodeType = "timer"
	NodeChildWorkflow NodeType = "child_workflow"
	NodeSignal        NodeType = "signal"
	NodeSet           NodeType = "set"
	NodeFail          NodeType = "fail"
	NodeNoop          NodeType = "noop"
)

// AllNodeTypes is the closed set in a stable order, for deterministic
// iteration and exhaustiveness tests — matching capability.AllKinds's own
// convention.
func AllNodeTypes() []NodeType {
	return []NodeType{
		NodeCapability, NodeSequence, NodeParallel, NodeCondition, NodeSwitch,
		NodeLoop, NodeFanOut, NodeFanIn, NodeWaitEvent, NodeWaitApproval,
		NodeTimer, NodeChildWorkflow, NodeSignal, NodeSet, NodeFail, NodeNoop,
	}
}

func (t NodeType) valid() bool {
	for _, k := range AllNodeTypes() {
		if t == k {
			return true
		}
	}
	return false
}

// Source names where a Definition came from ([07 §3.3]) — the three
// definition sources sharing one execution model.
type Source string

const (
	SourceStatic    Source = "static"
	SourceGenerated Source = "generated"
	SourceHybrid    Source = "hybrid"
)

func (s Source) valid() bool {
	switch s {
	case SourceStatic, SourceGenerated, SourceHybrid:
		return true
	default:
		return false
	}
}

// FailureAction is the closed set of on_failure behaviors ([07 §3.4]).
type FailureAction string

const (
	OnFailureFail       FailureAction = "fail"
	OnFailureContinue   FailureAction = "continue"
	OnFailureCompensate FailureAction = "compensate"
	OnFailureRoute      FailureAction = "route"
)

func (a FailureAction) valid() bool {
	switch a {
	case OnFailureFail, OnFailureContinue, OnFailureCompensate, OnFailureRoute:
		return true
	default:
		return false
	}
}

// OnFailurePolicy declares what happens when a node fails ([07 §3.4]
// "on_failure: fail · continue · compensate · route(edge)"). RouteTo is
// meaningful only when Action is OnFailureRoute — the node to route to.
type OnFailurePolicy struct {
	Action  FailureAction
	RouteTo NodeID // "" unless Action == OnFailureRoute
}

// Binding names where a node's input comes from ([07 §3.4] "inputs:
// literal, from another node's output path, or from workflow input") —
// three sources, exactly one populated. Mirrors plan.Binding's shape,
// extended with the workflow-input source plan.Binding does not need
// (a Plan Step's inputs only ever come from another step or a literal;
// a workflow Definition's nodes may also bind directly to the
// definition's own declared input).
type Binding struct {
	// FromNode is the producing node, or "" if this binding is not
	// node-sourced.
	FromNode NodeID
	// OutputKey names which part of the producing node's output this binds
	// to — opaque, matched against that node's declared output schema by a
	// later validator.
	OutputKey string
	// FromWorkflowInput names a field of the workflow's own input, or ""
	// if this binding is not input-sourced.
	FromWorkflowInput string
	// Literal carries a definition-time constant when neither FromNode nor
	// FromWorkflowInput is set.
	Literal []byte
}

func (b Binding) sourceCount() int {
	n := 0
	if b.FromNode != "" {
		n++
	}
	if b.FromWorkflowInput != "" {
		n++
	}
	if len(b.Literal) > 0 {
		n++
	}
	return n
}

// Edge is a dependency between two nodes ([07 §3.4] "dependencies: Edges.
// Absent edge ⇒ eligible for parallel execution").
type Edge struct {
	From NodeID
	To   NodeID
}

// Node is one definition node — every element of [07 §3.4]'s node contract
// except lifecycle_state, which is per-INSTANCE, per-node runtime state
// ([07 §3.4.1]), not part of the definition.
type Node struct {
	id  NodeID
	typ NodeType

	inputs       map[string]Binding
	outputSchema []byte // opaque JSON Schema, same opacity convention as capability/tool

	retry   tool.RetryPolicy
	timeout tool.TimeoutPolicy

	// Compensation is an optional CAPABILITY REQUIREMENT that undoes this
	// node ([07 §3.4], [07 §3.11]) — kind/tags, never a concrete tool,
	// matching tool.ExecutionCharacteristics.CompensationKind/Tags's own
	// "requirement not identity" pattern ([05 §3.2.2]). This package
	// cannot import internal/domain/plan for plan.Requirement ([07 I16]),
	// so the shape is inlined here instead, exactly as
	// ExecutionCharacteristics already does for the same reason.
	hasCompensation  bool
	compensationKind capability.Kind
	compensationTags []string

	// idempotencyKey is an expression over inputs, evaluated deterministically
	// at execution time ([07 §3.9.3]) — required for a capability node whose
	// resolved tool is non-idempotent. THIS package cannot check that
	// requirement (it has no live tool data, [07 I7]'s "required for
	// non-idempotent capability nodes" needs a later validator); it only
	// carries the field.
	idempotencyKey string

	onFailure OnFailurePolicy

	// Type-specific bounds — meaningful only for the node type named,
	// structurally checkable now (no live data needed), so validated here
	// ([07 I11] "Every loop MUST declare a bound").
	loopMaxIterations int64 // required > 0 when typ == NodeLoop
	fanOutMaxWidth    int64 // required > 0 when typ == NodeFanOut
	timerMaxHorizonMs int64 // required > 0 when typ == NodeTimer

	// capabilityKind/Tags/SideEffect/RequiredScopes are meaningful only
	// when typ == NodeCapability — the requirement this node resolves
	// against at execution time ([07 §3.5] "the implementation resolves
	// at execution", [09 §3.6]). Same inlined-requirement pattern as
	// Compensation above, for the same import-boundary reason.
	capabilityKind           capability.Kind
	capabilityTags           []string
	capabilitySideEffect     capability.SideEffectClass
	capabilityRequiredScopes []string
}

// NodeConfig is NewNode's input.
type NodeConfig struct {
	ID   NodeID
	Type NodeType

	Inputs       map[string]Binding
	OutputSchema []byte

	Retry   tool.RetryPolicy
	Timeout tool.TimeoutPolicy

	HasCompensation  bool
	CompensationKind capability.Kind
	CompensationTags []string

	IdempotencyKey string
	OnFailure      OnFailurePolicy

	LoopMaxIterations int64
	FanOutMaxWidth    int64
	TimerMaxHorizonMs int64

	CapabilityKind           capability.Kind
	CapabilityTags           []string
	CapabilitySideEffect     capability.SideEffectClass
	CapabilityRequiredScopes []string
}

// NewNode constructs a Node, enforcing the checks expressible without live
// tool/capability registry data.
func NewNode(cfg NodeConfig) (Node, error) {
	if cfg.ID == "" {
		return Node{}, perr.New(perr.Invalid, "WORKFLOW_NODE_ID_REQUIRED")
	}
	if !cfg.Type.valid() {
		return Node{}, perr.New(perr.Invalid, "WORKFLOW_NODE_TYPE_UNKNOWN", perr.P("node_id", string(cfg.ID)))
	}
	if !cfg.OnFailure.Action.valid() {
		return Node{}, perr.New(perr.Invalid, "WORKFLOW_NODE_ON_FAILURE_UNKNOWN", perr.P("node_id", string(cfg.ID)))
	}
	if cfg.OnFailure.Action == OnFailureRoute && cfg.OnFailure.RouteTo == "" {
		return Node{}, perr.New(perr.Invalid, "WORKFLOW_NODE_ROUTE_TARGET_REQUIRED", perr.P("node_id", string(cfg.ID)))
	}
	if cfg.OnFailure.Action != OnFailureRoute && cfg.OnFailure.RouteTo != "" {
		return Node{}, perr.New(perr.Invalid, "WORKFLOW_NODE_ROUTE_TARGET_WITHOUT_ROUTE", perr.P("node_id", string(cfg.ID)))
	}
	for arg, b := range cfg.Inputs {
		if b.FromNode == cfg.ID {
			return Node{}, perr.New(perr.Invalid, "WORKFLOW_NODE_SELF_BINDING",
				perr.P("node_id", string(cfg.ID)), perr.I("arg", arg))
		}
		if b.sourceCount() != 1 {
			return Node{}, perr.New(perr.Invalid, "WORKFLOW_NODE_BINDING_AMBIGUOUS",
				perr.P("node_id", string(cfg.ID)), perr.I("arg", arg))
		}
	}
	// [07 I11]: every loop and fan-out MUST declare a bound — structurally
	// checkable now, so checked here rather than deferred to the later
	// validation report.
	if cfg.Type == NodeLoop && cfg.LoopMaxIterations <= 0 {
		return Node{}, perr.New(perr.Invalid, "WORKFLOW_NODE_LOOP_BOUND_REQUIRED", perr.P("node_id", string(cfg.ID)))
	}
	if cfg.Type == NodeFanOut && cfg.FanOutMaxWidth <= 0 {
		return Node{}, perr.New(perr.Invalid, "WORKFLOW_NODE_FAN_OUT_BOUND_REQUIRED", perr.P("node_id", string(cfg.ID)))
	}
	if cfg.Type == NodeTimer && cfg.TimerMaxHorizonMs <= 0 {
		return Node{}, perr.New(perr.Invalid, "WORKFLOW_NODE_TIMER_HORIZON_REQUIRED", perr.P("node_id", string(cfg.ID)))
	}
	if cfg.Type == NodeCapability && cfg.CapabilityKind == "" {
		return Node{}, perr.New(perr.Invalid, "WORKFLOW_NODE_CAPABILITY_KIND_REQUIRED", perr.P("node_id", string(cfg.ID)))
	}
	// [07 §3.12] "Timers are bounded by a maximum horizon" extends to
	// every wait kind, not just `timer` explicitly — [07 §3.10.3]'s own
	// table lists "Per wait: Timer, event, and approval waits each have
	// their own [timeout]" as a distinct bound from the per-node/per-
	// instance ones, and [ADR-0000 P6] "everything bounded" means an
	// unbounded wait_approval/wait_event is exactly the unbounded-bill/
	// unbounded-suspension case that invariant exists to prevent. Reuses
	// the same Timeout().DefaultMillis field every node already declares
	// ([07 §3.4] "Inherited if unset" — this package does not invent a
	// SEPARATE wait-specific timeout field), rather than a NodeTimer-only
	// dedicated field, since [09 §3.9.1]'s own default (24h) is a
	// data-fed policy-inheritance value this pure package never computes.
	if (cfg.Type == NodeWaitApproval || cfg.Type == NodeWaitEvent) && cfg.Timeout.DefaultMillis <= 0 {
		return Node{}, perr.New(perr.Invalid, "WORKFLOW_NODE_WAIT_TIMEOUT_REQUIRED", perr.P("node_id", string(cfg.ID)))
	}

	return Node{
		id: cfg.ID, typ: cfg.Type,
		inputs: cloneBindings(cfg.Inputs), outputSchema: cloneBytes(cfg.OutputSchema),
		retry: cfg.Retry, timeout: cfg.Timeout,
		hasCompensation: cfg.HasCompensation, compensationKind: cfg.CompensationKind,
		compensationTags: cloneStrings(cfg.CompensationTags),
		idempotencyKey:   cfg.IdempotencyKey, onFailure: cfg.OnFailure,
		loopMaxIterations: cfg.LoopMaxIterations, fanOutMaxWidth: cfg.FanOutMaxWidth,
		timerMaxHorizonMs: cfg.TimerMaxHorizonMs,
		capabilityKind:    cfg.CapabilityKind, capabilityTags: cloneStrings(cfg.CapabilityTags),
		capabilitySideEffect:     cfg.CapabilitySideEffect,
		capabilityRequiredScopes: cloneStrings(cfg.CapabilityRequiredScopes),
	}, nil
}

func (n Node) ID() NodeID                        { return n.id }
func (n Node) Type() NodeType                    { return n.typ }
func (n Node) Inputs() map[string]Binding        { return cloneBindings(n.inputs) }
func (n Node) OutputSchema() []byte              { return cloneBytes(n.outputSchema) }
func (n Node) Retry() tool.RetryPolicy           { return n.retry }
func (n Node) Timeout() tool.TimeoutPolicy       { return n.timeout }
func (n Node) HasCompensation() bool             { return n.hasCompensation }
func (n Node) CompensationKind() capability.Kind { return n.compensationKind }
func (n Node) CompensationTags() []string        { return cloneStrings(n.compensationTags) }
func (n Node) IdempotencyKey() string            { return n.idempotencyKey }
func (n Node) OnFailure() OnFailurePolicy        { return n.onFailure }
func (n Node) LoopMaxIterations() int64          { return n.loopMaxIterations }
func (n Node) FanOutMaxWidth() int64             { return n.fanOutMaxWidth }
func (n Node) TimerMaxHorizonMs() int64          { return n.timerMaxHorizonMs }
func (n Node) CapabilityKind() capability.Kind   { return n.capabilityKind }
func (n Node) CapabilityTags() []string          { return cloneStrings(n.capabilityTags) }
func (n Node) CapabilitySideEffect() capability.SideEffectClass {
	return n.capabilitySideEffect
}
func (n Node) CapabilityRequiredScopes() []string { return cloneStrings(n.capabilityRequiredScopes) }

// Definition is a workflow's declarative graph ([07 §3.2], [07 §3.3],
// [A5 §4.5] workflow_definitions). Immutable once constructed via
// NewDefinition; a new Definition value is the only way to represent a
// change ([07 §3.15] "running workflows continue on the version they
// started with").
type Definition struct {
	id          DefinitionID
	source      Source
	contentHash string // required when source == generated ([07 §3.3])
	nodes       []Node
	edges       []Edge
}

// DefinitionConfig is NewDefinition's input.
type DefinitionConfig struct {
	ID          DefinitionID
	Source      Source
	ContentHash string
	Nodes       []Node
	Edges       []Edge
}

// NewDefinition constructs a Definition, enforcing structural
// well-formedness ([07 §3.3] "Definition validation: well-formed graph ·
// reachability · type compatibility · bounded loops") — the STRUCTURAL
// half only; see the package doc comment for what is deliberately deferred
// to a later, data-fed validator.
func NewDefinition(cfg DefinitionConfig) (Definition, error) {
	if cfg.ID == "" {
		return Definition{}, perr.New(perr.Invalid, "WORKFLOW_DEFINITION_ID_REQUIRED")
	}
	if !cfg.Source.valid() {
		return Definition{}, perr.New(perr.Invalid, "WORKFLOW_DEFINITION_SOURCE_UNKNOWN", perr.P("definition_id", string(cfg.ID)))
	}
	if cfg.Source == SourceGenerated && cfg.ContentHash == "" {
		return Definition{}, perr.New(perr.Invalid, "WORKFLOW_DEFINITION_CONTENT_HASH_REQUIRED", perr.P("definition_id", string(cfg.ID)))
	}
	if len(cfg.Nodes) == 0 {
		return Definition{}, perr.New(perr.Invalid, "WORKFLOW_DEFINITION_EMPTY", perr.P("definition_id", string(cfg.ID)))
	}

	nodeIDs := make(map[NodeID]bool, len(cfg.Nodes))
	for _, n := range cfg.Nodes {
		if nodeIDs[n.id] {
			return Definition{}, perr.New(perr.Invalid, "WORKFLOW_NODE_ID_DUPLICATE", perr.P("node_id", string(n.id)))
		}
		nodeIDs[n.id] = true
	}
	for arg, n := range cfg.Nodes {
		_ = arg
		for key, b := range n.inputs {
			if b.FromNode != "" && !nodeIDs[b.FromNode] {
				return Definition{}, perr.New(perr.Invalid, "WORKFLOW_NODE_DANGLING_BINDING",
					perr.P("node_id", string(n.id)), perr.I("arg", key), perr.P("from_node", string(b.FromNode)))
			}
		}
		if n.onFailure.Action == OnFailureRoute && !nodeIDs[n.onFailure.RouteTo] {
			return Definition{}, perr.New(perr.Invalid, "WORKFLOW_NODE_DANGLING_ROUTE",
				perr.P("node_id", string(n.id)), perr.P("route_to", string(n.onFailure.RouteTo)))
		}
	}
	for i, e := range cfg.Edges {
		if !nodeIDs[e.From] || !nodeIDs[e.To] {
			return Definition{}, perr.New(perr.Invalid, "WORKFLOW_EDGE_DANGLING", perr.I("edge_index", itoa(i)))
		}
		if e.From == e.To {
			return Definition{}, perr.New(perr.Invalid, "WORKFLOW_EDGE_SELF_REFERENCE", perr.P("node_id", string(e.From)))
		}
	}
	if err := checkAcyclic(cfg.Nodes, cfg.Edges); err != nil {
		return Definition{}, err
	}

	return Definition{
		id: cfg.ID, source: cfg.Source, contentHash: cfg.ContentHash,
		nodes: cloneNodes(cfg.Nodes), edges: cloneEdges(cfg.Edges),
	}, nil
}

// checkAcyclic verifies the node dependency graph has no cycle
// ([07 §3.3] "Definition validation... well-formed graph"). Plain DFS with
// a visiting-set, deterministic since Nodes/Edges are ordered slices.
func checkAcyclic(nodes []Node, edges []Edge) error {
	deps := make(map[NodeID][]NodeID, len(nodes))
	for _, n := range nodes {
		deps[n.id] = nil // ensure every node has an entry, even with no edges
	}
	for _, e := range edges {
		deps[e.To] = append(deps[e.To], e.From)
	}
	const (
		unvisited = 0
		visiting  = 1
		done      = 2
	)
	state := make(map[NodeID]int, len(nodes))
	var visit func(NodeID) error
	visit = func(id NodeID) error {
		switch state[id] {
		case done:
			return nil
		case visiting:
			return perr.New(perr.Invalid, "WORKFLOW_GRAPH_CYCLE", perr.P("node_id", string(id)))
		}
		state[id] = visiting
		for _, dep := range deps[id] {
			if err := visit(dep); err != nil {
				return err
			}
		}
		state[id] = done
		return nil
	}
	for _, n := range nodes {
		if err := visit(n.id); err != nil {
			return err
		}
	}
	return nil
}

func (d Definition) ID() DefinitionID    { return d.id }
func (d Definition) Source() Source      { return d.source }
func (d Definition) ContentHash() string { return d.contentHash }
func (d Definition) Nodes() []Node       { return cloneNodes(d.nodes) }
func (d Definition) Edges() []Edge       { return cloneEdges(d.edges) }

func cloneNodes(n []Node) []Node {
	if n == nil {
		return nil
	}
	out := make([]Node, len(n))
	for i, x := range n {
		out[i] = Node{
			id: x.id, typ: x.typ,
			inputs: cloneBindings(x.inputs), outputSchema: cloneBytes(x.outputSchema),
			retry: x.retry, timeout: x.timeout,
			hasCompensation: x.hasCompensation, compensationKind: x.compensationKind,
			compensationTags: cloneStrings(x.compensationTags),
			idempotencyKey:   x.idempotencyKey, onFailure: x.onFailure,
			loopMaxIterations: x.loopMaxIterations, fanOutMaxWidth: x.fanOutMaxWidth,
			timerMaxHorizonMs: x.timerMaxHorizonMs,
			capabilityKind:    x.capabilityKind, capabilityTags: cloneStrings(x.capabilityTags),
			capabilitySideEffect:     x.capabilitySideEffect,
			capabilityRequiredScopes: cloneStrings(x.capabilityRequiredScopes),
		}
	}
	return out
}

func cloneEdges(e []Edge) []Edge {
	if e == nil {
		return nil
	}
	out := make([]Edge, len(e))
	copy(out, e)
	return out
}

func cloneBindings(b map[string]Binding) map[string]Binding {
	if b == nil {
		return nil
	}
	out := make(map[string]Binding, len(b))
	for k, v := range b {
		cp := v
		cp.Literal = cloneBytes(v.Literal)
		out[k] = cp
	}
	return out
}

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}

func cloneStrings(s []string) []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s))
	copy(out, s)
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
