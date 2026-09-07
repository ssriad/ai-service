package workflow

import (
	"testing"

	"github.com/airuntime/platform/internal/domain/capability"
	"github.com/airuntime/platform/internal/domain/tool"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

func validNode(t *testing.T, id NodeID, typ NodeType) Node {
	t.Helper()
	cfg := NodeConfig{ID: id, Type: typ, OnFailure: OnFailurePolicy{Action: OnFailureFail}}
	switch typ {
	case NodeLoop:
		cfg.LoopMaxIterations = 10
	case NodeFanOut:
		cfg.FanOutMaxWidth = 5
	case NodeTimer:
		cfg.TimerMaxHorizonMs = 60_000
	case NodeCapability:
		cfg.CapabilityKind = capability.KindTool
	case NodeWaitApproval, NodeWaitEvent:
		cfg.Timeout = tool.TimeoutPolicy{DefaultMillis: 86_400_000}
	}
	n, err := NewNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func minimalValidDefinitionConfig(t *testing.T) DefinitionConfig {
	t.Helper()
	return DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{validNode(t, "n1", NodeNoop)},
	}
}

// --- NodeType ---

func TestAllNodeTypes_HasSixteenEntries(t *testing.T) {
	got := AllNodeTypes()
	if len(got) != 16 {
		t.Fatalf("expected 16 node types ([07 §3.5]'s catalogue), got %d: %+v", len(got), got)
	}
	seen := make(map[NodeType]bool, len(got))
	for _, ty := range got {
		if seen[ty] {
			t.Fatalf("duplicate node type in AllNodeTypes: %q", ty)
		}
		seen[ty] = true
	}
}

func TestNodeType_UnknownIsRejected(t *testing.T) {
	_, err := NewNode(NodeConfig{ID: "n1", Type: "not_a_real_type", OnFailure: OnFailurePolicy{Action: OnFailureFail}})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_TYPE_UNKNOWN" {
		t.Fatalf("expected WORKFLOW_NODE_TYPE_UNKNOWN, got %v", err)
	}
}

// --- NewNode ---

func TestNewNode_RequiresID(t *testing.T) {
	_, err := NewNode(NodeConfig{Type: NodeNoop, OnFailure: OnFailurePolicy{Action: OnFailureFail}})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_ID_REQUIRED" {
		t.Fatalf("expected WORKFLOW_NODE_ID_REQUIRED, got %v", err)
	}
}

func TestNewNode_RejectsUnknownOnFailureAction(t *testing.T) {
	_, err := NewNode(NodeConfig{ID: "n1", Type: NodeNoop, OnFailure: OnFailurePolicy{Action: "not_real"}})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_ON_FAILURE_UNKNOWN" {
		t.Fatalf("expected WORKFLOW_NODE_ON_FAILURE_UNKNOWN, got %v", err)
	}
}

func TestNewNode_RouteActionRequiresRouteTarget(t *testing.T) {
	_, err := NewNode(NodeConfig{ID: "n1", Type: NodeNoop, OnFailure: OnFailurePolicy{Action: OnFailureRoute}})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_ROUTE_TARGET_REQUIRED" {
		t.Fatalf("expected WORKFLOW_NODE_ROUTE_TARGET_REQUIRED, got %v", err)
	}
}

func TestNewNode_NonRouteActionRejectsRouteTarget(t *testing.T) {
	_, err := NewNode(NodeConfig{
		ID: "n1", Type: NodeNoop,
		OnFailure: OnFailurePolicy{Action: OnFailureFail, RouteTo: "n2"},
	})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_ROUTE_TARGET_WITHOUT_ROUTE" {
		t.Fatalf("expected WORKFLOW_NODE_ROUTE_TARGET_WITHOUT_ROUTE, got %v", err)
	}
}

func TestNewNode_RouteActionWithTargetSucceeds(t *testing.T) {
	n, err := NewNode(NodeConfig{
		ID: "n1", Type: NodeNoop,
		OnFailure: OnFailurePolicy{Action: OnFailureRoute, RouteTo: "n2"},
	})
	if err != nil {
		t.Fatalf("valid route config rejected: %v", err)
	}
	if n.OnFailure().RouteTo != "n2" {
		t.Fatal("expected RouteTo to round-trip")
	}
}

func TestNewNode_SelfBindingIsRejected(t *testing.T) {
	_, err := NewNode(NodeConfig{
		ID: "n1", Type: NodeNoop, OnFailure: OnFailurePolicy{Action: OnFailureFail},
		Inputs: map[string]Binding{"x": {FromNode: "n1", OutputKey: "y"}},
	})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_SELF_BINDING" {
		t.Fatalf("expected WORKFLOW_NODE_SELF_BINDING, got %v", err)
	}
}

func TestNewNode_BindingWithNoSourceIsRejected(t *testing.T) {
	_, err := NewNode(NodeConfig{
		ID: "n1", Type: NodeNoop, OnFailure: OnFailurePolicy{Action: OnFailureFail},
		Inputs: map[string]Binding{"x": {}},
	})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_BINDING_AMBIGUOUS" {
		t.Fatalf("expected WORKFLOW_NODE_BINDING_AMBIGUOUS for a binding with no source, got %v", err)
	}
}

func TestNewNode_BindingWithMultipleSourcesIsRejected(t *testing.T) {
	_, err := NewNode(NodeConfig{
		ID: "n1", Type: NodeNoop, OnFailure: OnFailurePolicy{Action: OnFailureFail},
		Inputs: map[string]Binding{"x": {FromNode: "n2", OutputKey: "y", Literal: []byte("1")}},
	})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_BINDING_AMBIGUOUS" {
		t.Fatalf("expected WORKFLOW_NODE_BINDING_AMBIGUOUS for a binding with two sources, got %v", err)
	}
}

func TestNewNode_BindingFromWorkflowInputSucceeds(t *testing.T) {
	n, err := NewNode(NodeConfig{
		ID: "n1", Type: NodeNoop, OnFailure: OnFailurePolicy{Action: OnFailureFail},
		Inputs: map[string]Binding{"x": {FromWorkflowInput: "customer_id"}},
	})
	if err != nil {
		t.Fatalf("valid workflow-input binding rejected: %v", err)
	}
	if n.Inputs()["x"].FromWorkflowInput != "customer_id" {
		t.Fatal("expected FromWorkflowInput to round-trip")
	}
}

// --- [07 I11]: bounded loop / fan-out / timer ---

func TestNewNode_LoopWithoutBoundIsRejected(t *testing.T) {
	_, err := NewNode(NodeConfig{ID: "n1", Type: NodeLoop, OnFailure: OnFailurePolicy{Action: OnFailureFail}})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_LOOP_BOUND_REQUIRED" {
		t.Fatalf("expected WORKFLOW_NODE_LOOP_BOUND_REQUIRED ([07 I11]), got %v", err)
	}
}

func TestNewNode_FanOutWithoutBoundIsRejected(t *testing.T) {
	_, err := NewNode(NodeConfig{ID: "n1", Type: NodeFanOut, OnFailure: OnFailurePolicy{Action: OnFailureFail}})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_FAN_OUT_BOUND_REQUIRED" {
		t.Fatalf("expected WORKFLOW_NODE_FAN_OUT_BOUND_REQUIRED ([07 I11]), got %v", err)
	}
}

func TestNewNode_TimerWithoutHorizonIsRejected(t *testing.T) {
	_, err := NewNode(NodeConfig{ID: "n1", Type: NodeTimer, OnFailure: OnFailurePolicy{Action: OnFailureFail}})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_TIMER_HORIZON_REQUIRED" {
		t.Fatalf("expected WORKFLOW_NODE_TIMER_HORIZON_REQUIRED, got %v", err)
	}
}

func TestNewNode_WaitApprovalWithoutTimeoutIsRejected(t *testing.T) {
	_, err := NewNode(NodeConfig{ID: "n1", Type: NodeWaitApproval, OnFailure: OnFailurePolicy{Action: OnFailureFail}})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_WAIT_TIMEOUT_REQUIRED" {
		t.Fatalf("expected WORKFLOW_NODE_WAIT_TIMEOUT_REQUIRED, got %v", err)
	}
}

func TestNewNode_WaitEventWithoutTimeoutIsRejected(t *testing.T) {
	_, err := NewNode(NodeConfig{ID: "n1", Type: NodeWaitEvent, OnFailure: OnFailurePolicy{Action: OnFailureFail}})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_WAIT_TIMEOUT_REQUIRED" {
		t.Fatalf("expected WORKFLOW_NODE_WAIT_TIMEOUT_REQUIRED, got %v", err)
	}
}

func TestNewNode_WaitApprovalWithTimeoutSucceeds(t *testing.T) {
	validNode(t, "n1", NodeWaitApproval)
	validNode(t, "n1", NodeWaitEvent)
}

func TestNewNode_CapabilityWithoutKindIsRejected(t *testing.T) {
	_, err := NewNode(NodeConfig{ID: "n1", Type: NodeCapability, OnFailure: OnFailurePolicy{Action: OnFailureFail}})
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_CAPABILITY_KIND_REQUIRED" {
		t.Fatalf("expected WORKFLOW_NODE_CAPABILITY_KIND_REQUIRED, got %v", err)
	}
}

func TestNewNode_BoundedLoopFanOutTimerSucceed(t *testing.T) {
	for _, typ := range []NodeType{NodeLoop, NodeFanOut, NodeTimer, NodeCapability} {
		validNode(t, "n1", typ) // fails the test via t.Fatal if construction errors
	}
}

// --- Node accessor immutability ---

func TestNode_AccessorsReturnCopiesNotAliases(t *testing.T) {
	n, err := NewNode(NodeConfig{
		ID: "n1", Type: NodeNoop, OnFailure: OnFailurePolicy{Action: OnFailureFail},
		Inputs:           map[string]Binding{"x": {Literal: []byte("orig")}},
		CompensationTags: []string{"a", "b"},
	})
	if err != nil {
		t.Fatal(err)
	}

	inputs := n.Inputs()
	b := inputs["x"]
	b.Literal[0] = 'X'
	if string(n.Inputs()["x"].Literal) != "orig" {
		t.Fatal("mutating an accessor's returned Binding.Literal leaked into the Node")
	}

	tags := n.CompensationTags()
	tags[0] = "mutated"
	if n.CompensationTags()[0] != "a" {
		t.Fatal("mutating an accessor's returned CompensationTags slice leaked into the Node")
	}
}

// --- NewDefinition ---

func TestNewDefinition_ValidConfigSucceeds(t *testing.T) {
	d, err := NewDefinition(minimalValidDefinitionConfig(t))
	if err != nil {
		t.Fatalf("valid definition rejected: %v", err)
	}
	if d.ID() != "wfd_test@1" || d.Source() != SourceStatic {
		t.Fatalf("unexpected definition identity: %+v", d)
	}
}

func TestNewDefinition_RequiresID(t *testing.T) {
	cfg := minimalValidDefinitionConfig(t)
	cfg.ID = ""
	_, err := NewDefinition(cfg)
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_DEFINITION_ID_REQUIRED" {
		t.Fatalf("expected WORKFLOW_DEFINITION_ID_REQUIRED, got %v", err)
	}
}

func TestNewDefinition_RejectsUnknownSource(t *testing.T) {
	cfg := minimalValidDefinitionConfig(t)
	cfg.Source = "not_real"
	_, err := NewDefinition(cfg)
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_DEFINITION_SOURCE_UNKNOWN" {
		t.Fatalf("expected WORKFLOW_DEFINITION_SOURCE_UNKNOWN, got %v", err)
	}
}

func TestNewDefinition_GeneratedRequiresContentHash(t *testing.T) {
	cfg := minimalValidDefinitionConfig(t)
	cfg.Source = SourceGenerated
	_, err := NewDefinition(cfg)
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_DEFINITION_CONTENT_HASH_REQUIRED" {
		t.Fatalf("expected WORKFLOW_DEFINITION_CONTENT_HASH_REQUIRED, got %v", err)
	}
	cfg.ContentHash = "deadbeef"
	if _, err := NewDefinition(cfg); err != nil {
		t.Fatalf("generated definition with a content hash should be accepted: %v", err)
	}
}

func TestNewDefinition_RejectsEmptyNodeSet(t *testing.T) {
	cfg := minimalValidDefinitionConfig(t)
	cfg.Nodes = nil
	_, err := NewDefinition(cfg)
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_DEFINITION_EMPTY" {
		t.Fatalf("expected WORKFLOW_DEFINITION_EMPTY, got %v", err)
	}
}

func TestNewDefinition_RejectsDuplicateNodeIDs(t *testing.T) {
	cfg := minimalValidDefinitionConfig(t)
	cfg.Nodes = []Node{validNode(t, "n1", NodeNoop), validNode(t, "n1", NodeNoop)}
	_, err := NewDefinition(cfg)
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_ID_DUPLICATE" {
		t.Fatalf("expected WORKFLOW_NODE_ID_DUPLICATE, got %v", err)
	}
}

func TestNewDefinition_RejectsDanglingBinding(t *testing.T) {
	n, err := NewNode(NodeConfig{
		ID: "n1", Type: NodeNoop, OnFailure: OnFailurePolicy{Action: OnFailureFail},
		Inputs: map[string]Binding{"x": {FromNode: "does_not_exist", OutputKey: "y"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefinitionConfig{ID: "wfd_test@1", Source: SourceStatic, Nodes: []Node{n}}
	_, err = NewDefinition(cfg)
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_DANGLING_BINDING" {
		t.Fatalf("expected WORKFLOW_NODE_DANGLING_BINDING, got %v", err)
	}
}

func TestNewDefinition_RejectsDanglingRoute(t *testing.T) {
	n, err := NewNode(NodeConfig{
		ID: "n1", Type: NodeNoop,
		OnFailure: OnFailurePolicy{Action: OnFailureRoute, RouteTo: "does_not_exist"},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefinitionConfig{ID: "wfd_test@1", Source: SourceStatic, Nodes: []Node{n}}
	_, err = NewDefinition(cfg)
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_NODE_DANGLING_ROUTE" {
		t.Fatalf("expected WORKFLOW_NODE_DANGLING_ROUTE, got %v", err)
	}
}

func TestNewDefinition_RejectsDanglingEdge(t *testing.T) {
	cfg := minimalValidDefinitionConfig(t)
	cfg.Edges = []Edge{{From: "n1", To: "does_not_exist"}}
	_, err := NewDefinition(cfg)
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_EDGE_DANGLING" {
		t.Fatalf("expected WORKFLOW_EDGE_DANGLING, got %v", err)
	}
}

func TestNewDefinition_RejectsSelfReferencingEdge(t *testing.T) {
	cfg := minimalValidDefinitionConfig(t)
	cfg.Edges = []Edge{{From: "n1", To: "n1"}}
	_, err := NewDefinition(cfg)
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_EDGE_SELF_REFERENCE" {
		t.Fatalf("expected WORKFLOW_EDGE_SELF_REFERENCE, got %v", err)
	}
}

func TestNewDefinition_AcceptsValidDAG(t *testing.T) {
	cfg := DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{
			validNode(t, "n1", NodeNoop),
			validNode(t, "n2", NodeNoop),
			validNode(t, "n3", NodeNoop),
		},
		Edges: []Edge{{From: "n1", To: "n2"}, {From: "n2", To: "n3"}},
	}
	if _, err := NewDefinition(cfg); err != nil {
		t.Fatalf("valid DAG rejected: %v", err)
	}
}

func TestNewDefinition_RejectsDirectCycle(t *testing.T) {
	cfg := DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{validNode(t, "n1", NodeNoop), validNode(t, "n2", NodeNoop)},
		Edges: []Edge{{From: "n1", To: "n2"}, {From: "n2", To: "n1"}},
	}
	_, err := NewDefinition(cfg)
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_GRAPH_CYCLE" {
		t.Fatalf("expected WORKFLOW_GRAPH_CYCLE for a direct cycle, got %v", err)
	}
}

func TestNewDefinition_RejectsIndirectCycle(t *testing.T) {
	cfg := DefinitionConfig{
		ID: "wfd_test@1", Source: SourceStatic,
		Nodes: []Node{
			validNode(t, "n1", NodeNoop), validNode(t, "n2", NodeNoop), validNode(t, "n3", NodeNoop),
		},
		Edges: []Edge{{From: "n1", To: "n2"}, {From: "n2", To: "n3"}, {From: "n3", To: "n1"}},
	}
	_, err := NewDefinition(cfg)
	if err == nil || perr.AsError(err).Code() != "WORKFLOW_GRAPH_CYCLE" {
		t.Fatalf("expected WORKFLOW_GRAPH_CYCLE for an indirect (3-node) cycle, got %v", err)
	}
}

// --- Definition accessor immutability ---

func TestDefinition_AccessorsReturnCopiesNotAliases(t *testing.T) {
	cfg := minimalValidDefinitionConfig(t)
	cfg.Edges = []Edge{}
	d, err := NewDefinition(cfg)
	if err != nil {
		t.Fatal(err)
	}
	nodes := d.Nodes()
	nodes[0] = validNode(t, "mutated", NodeNoop)
	if d.Nodes()[0].ID() != "n1" {
		t.Fatal("mutating the accessor's returned Nodes slice leaked into the Definition")
	}
}
