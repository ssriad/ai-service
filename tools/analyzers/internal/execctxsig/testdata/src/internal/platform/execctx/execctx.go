package execctx

// ExecutionContext stands in for the real type ([ADR-0012]).
type ExecutionContext struct {
	TenantID string
}
