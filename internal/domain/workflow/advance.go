// This file computes dependency-graph advancement ([07 §3.6] "Sequential:
// Dependency edges. A node runs when all dependencies are Completed or
// Skipped") — a PURE function over a Definition's Edges and a folded state
// map, deliberately separate from Fold itself: Fold turns HISTORY into
// STATE; ReadyNodes turns STATE into "what should happen next," which the
// caller (an app-layer executor with I/O) turns into actual dispatch
// (appending NodeReady, inserting a workflow_tasks row). No I/O, no clock,
// matching every other file in this package.
//
// Scope, decided explicitly: only dependency-edge satisfaction is computed
// here. condition/switch branch evaluation (deciding WHICH edges are even
// live, [07 §3.6] "Untaken branches are Skipped") is a separate, later
// mechanism this function does not implement — a Pending node with an
// untaken conditional dependency simply never becomes Ready, which is
// correct but incomplete: nothing here marks the untaken branch Skipped.
// That gap is real and intentional, matching how [07 I16]'s own reasoning
// treats an explicitly out-of-scope mechanism as a named gap rather than
// something to guess an implementation for.
package workflow

// ReadyNodes returns the IDs of every Pending node in def whose
// dependencies (per def.Edges, "From" is a prerequisite of "To") are ALL
// Completed or Skipped in states — the newly-advanceable set, in
// definition node order for determinism ([ADR-0000 P9]). A node with no
// incoming edges at all is immediately eligible (the definition's own
// entry point(s)).
func ReadyNodes(def Definition, states map[NodeID]NodeExecution) []NodeID {
	deps := make(map[NodeID][]NodeID, len(def.Nodes()))
	for _, n := range def.Nodes() {
		deps[n.ID()] = nil
	}
	for _, e := range def.Edges() {
		deps[e.To] = append(deps[e.To], e.From)
	}

	var out []NodeID
	for _, n := range def.Nodes() {
		exec, ok := states[n.ID()]
		if !ok || exec.State() != NodeStatePending {
			continue
		}
		if allSatisfied(deps[n.ID()], states) {
			out = append(out, n.ID())
		}
	}
	return out
}

func allSatisfied(dependsOn []NodeID, states map[NodeID]NodeExecution) bool {
	for _, id := range dependsOn {
		exec, ok := states[id]
		if !ok {
			return false
		}
		if exec.State() != NodeStateCompleted && exec.State() != NodeStateSkipped {
			return false
		}
	}
	return true
}
