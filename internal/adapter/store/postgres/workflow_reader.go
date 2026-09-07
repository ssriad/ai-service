package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/airuntime/platform/internal/app/workflowexec"
	"github.com/airuntime/platform/internal/domain/workflow"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// WorkflowReader implements workflowexec.DefinitionReader and
// workflowexec.WaitReader — tenant-scoped, RLS-bound reads (the
// airuntime_app pool, [A5]), unlike WorkflowTaskReader's own deliberately
// cross-tenant BYPASSRLS pool. Both are called only AFTER the executor
// already knows which tenant's instance it is resuming (via
// InstanceLookup below), matching Store.History/RunPrincipal's own
// reasoning. workflowexec.InstanceReader is deliberately NOT implemented
// here — see InstanceLookup's own doc comment for why that ONE lookup
// cannot be RLS-scoped.
type WorkflowReader struct {
	pool *pgxpool.Pool
}

// NewWorkflowReader wraps an airuntime_app pool.
func NewWorkflowReader(pool *pgxpool.Pool) *WorkflowReader {
	return &WorkflowReader{pool: pool}
}

// Definition reads a workflow definition's stored graph
// (workflow_definitions.graph, [A5 §4.5]) and decodes it back into the
// pure domain shape, re-validating structure on every read
// ([07 I17]).
func (r *WorkflowReader) Definition(ctx context.Context, ec *execctx.ExecutionContext, definitionID string) (workflow.Definition, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return workflow.Definition{}, perr.New(perr.Unavailable, "TX_BEGIN_FAILED")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := bindTenant(ctx, tx, ec); err != nil {
		return workflow.Definition{}, err
	}

	var graph []byte
	err = tx.QueryRow(ctx, `SELECT graph FROM workflow_definitions WHERE id = $1`, definitionID).Scan(&graph)
	if err != nil {
		if err == pgx.ErrNoRows {
			return workflow.Definition{}, perr.New(perr.NotFound, "WORKFLOW_DEFINITION_NOT_FOUND")
		}
		return workflow.Definition{}, perr.New(perr.Unavailable, "WORKFLOW_DEFINITION_READ_FAILED")
	}
	return workflow.DecodeDefinition(graph)
}

// Wait reads a node's registered wait (workflow_waits, migration 0012).
func (r *WorkflowReader) Wait(ctx context.Context, ec *execctx.ExecutionContext, instanceID, nodeID string) (workflowexec.WaitInfo, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return workflowexec.WaitInfo{}, perr.New(perr.Unavailable, "TX_BEGIN_FAILED")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := bindTenant(ctx, tx, ec); err != nil {
		return workflowexec.WaitInfo{}, err
	}

	var kind string
	var correlationKey *string
	var fireAt *time.Time
	var detail []byte
	var resolvedAt *time.Time
	err = tx.QueryRow(ctx,
		`SELECT kind, correlation_key, fire_at, detail, resolved_at FROM workflow_waits WHERE instance_id = $1 AND node_id = $2`,
		instanceID, nodeID).Scan(&kind, &correlationKey, &fireAt, &detail, &resolvedAt)
	if err != nil {
		if err == pgx.ErrNoRows {
			return workflowexec.WaitInfo{}, perr.New(perr.NotFound, "WORKFLOW_WAIT_NOT_FOUND")
		}
		return workflowexec.WaitInfo{}, perr.New(perr.Unavailable, "WORKFLOW_WAIT_READ_FAILED")
	}
	info := workflowexec.WaitInfo{Kind: kind, Detail: detail, Resolved: resolvedAt != nil}
	if correlationKey != nil {
		info.CorrelationKey = *correlationKey
	}
	if fireAt != nil {
		info.FireAt = *fireAt
	}
	return info, nil
}

var _ workflowexec.DefinitionReader = (*WorkflowReader)(nil)
var _ workflowexec.WaitReader = (*WorkflowReader)(nil)
