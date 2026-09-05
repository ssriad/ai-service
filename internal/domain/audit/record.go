// Package audit is the audit-record domain ([18 §3.13.2], [23 §3.8], [A5
// §4.8]/[§4.8b]). Two shapes exist: Record (tenant-bound, one tenant's
// authn/authz decisions, capability resolution, invocation, and admission
// facts) and PlatformRecord (tenant-less — plugin admission and any denial
// occurring before a tenant claim resolves, [ADR-0043]).
//
// Pure domain (L1): no I/O, no context, no clock. Callers supply OccurredAt
// from execctx.Clock() ([ADR-0000 P9]).
package audit

import "time"

// Decision is the closed outcome taxonomy — both are recorded, never only
// the failures ([18 §3.12], [23 §3.8]: "a pattern of denials is an attack
// indicator; a trail recording only successes cannot show an attempted
// breach").
type Decision string

const (
	Allow Decision = "allow"
	Deny  Decision = "deny"
)

// EventType is the closed audit-event taxonomy ([23 §3.8]'s "Recorded |
// Always" table). Adding a type is additive; consumers tolerate unknown
// types the same way execution.NodeType does.
type EventType string

const (
	EventAuthDecision         EventType = "auth_decision"
	EventCapabilityResolution EventType = "capability_resolution"
	EventInvocation           EventType = "invocation"
	EventPluginAdmission      EventType = "plugin_admission"
	EventAuditAccess          EventType = "audit_access"
)

// Actor identifies who performed the audited action. For a tenant request
// this is the asserted principal; for a platform action (admission) it is a
// stable platform identity, never a tenant's.
type Actor struct {
	Subject    string
	AssertedBy string
}

// Record is one tenant-bound audit fact ([A5 §4.8]).
type Record struct {
	ID            string
	TenantID      string
	EventType     EventType
	Actor         Actor
	Decision      Decision
	Resource      map[string]string
	Detail        map[string]string
	RunID         string
	CorrelationID string
	TraceID       string
	OccurredAt    time.Time
}

// PlatformRecord is one tenant-less audit fact ([A5 §4.8b], [ADR-0043]) —
// plugin admission/quarantine/removal, or a denial recorded before any
// tenant claim resolved.
type PlatformRecord struct {
	ID            string
	EventType     EventType
	Actor         Actor
	Decision      Decision
	Resource      map[string]string
	Detail        map[string]string
	RunID         string
	CorrelationID string
	TraceID       string
	OccurredAt    time.Time
}
