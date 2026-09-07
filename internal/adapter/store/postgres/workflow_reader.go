package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/airuntime/platform/internal/app/workflowexec"
	"github.com/airuntime/platform/internal/domain/workflow"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// WorkflowReader implements workflowexec.InstanceReader and
// workflowexec.DefinitionReader — tenant-scoped, RLS-bound reads (the
// airuntime_app pool, [A5]), unlike WorkflowTaskReader's own
// deliberately cross-tenant BYPASSRLS pool. The executor already knows
// which tenant's instance it is resuming ([07 §3.9.4]) before either
// method is called, matching Store.History/RunPrincipal's own reasoning.
type WorkflowReader struct {
	pool *pgxpool.Pool
}

// NewWorkflowReader wraps an airuntime_app pool.
func NewWorkflowReader(pool *pgxpool.Pool) *WorkflowReader {
	return &WorkflowReader{pool: pool}
}

// Instance reads a workflow instance's own durable metadata
// (workflow_instances, [A5 §4.5]) — tenant, originating run, and pinned
// definition.
func (r *WorkflowReader) Instance(ctx context.Context, ec *execctx.ExecutionContext, instanceID string) (workflowexec.InstanceInfo, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return workflowexec.InstanceInfo{}, perr.New(perr.Unavailable, "TX_BEGIN_FAILED")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := bindTenant(ctx, tx, ec); err != nil {
		return workflowexec.InstanceInfo{}, err
	}

	var tenantID string
	var originatingRunID, definitionID *string
	err = tx.QueryRow(ctx,
		`SELECT tenant_id, originating_run_id, definition_id FROM workflow_instances WHERE id = $1`, instanceID).
		Scan(&tenantID, &originatingRunID, &definitionID)
	if err != nil {
		if err == pgx.ErrNoRows {
			return workflowexec.InstanceInfo{}, perr.New(perr.NotFound, "WORKFLOW_INSTANCE_NOT_FOUND")
		}
		return workflowexec.InstanceInfo{}, perr.New(perr.Unavailable, "WORKFLOW_INSTANCE_READ_FAILED")
	}
	if originatingRunID == nil {
		return workflowexec.InstanceInfo{}, perr.New(perr.DataLoss, "WORKFLOW_INSTANCE_ORIGINATING_RUN_NOT_RECORDED")
	}
	if definitionID == nil {
		return workflowexec.InstanceInfo{}, perr.New(perr.DataLoss, "WORKFLOW_INSTANCE_DEFINITION_NOT_RECORDED")
	}
	return workflowexec.InstanceInfo{
		TenantID: tenantID, OriginatingRunID: *originatingRunID, DefinitionID: *definitionID,
	}, nil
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

var _ workflowexec.InstanceReader = (*WorkflowReader)(nil)
var _ workflowexec.DefinitionReader = (*WorkflowReader)(nil)
