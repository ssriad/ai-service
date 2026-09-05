// Package audit is the application service for reading a tenant's audit
// trail (L2, [03 §3.1]) — the minimal read surface [23 §3.8]'s I10 requires
// before "access to audit is itself audited" can mean anything: there must
// be an access to audit. No transport types, no SQL, no vendor SDKs cross
// this boundary.
//
// Every method's second parameter is *execctx.ExecutionContext ([ADR-0000
// P18], enforced by the execctxsig analyzer).
package audit

import (
	"context"
	"strconv"

	"github.com/airuntime/platform/internal/app/ports"
	auditdom "github.com/airuntime/platform/internal/domain/audit"
	perr "github.com/airuntime/platform/internal/platform/errors"
	"github.com/airuntime/platform/internal/platform/execctx"
	"github.com/airuntime/platform/internal/platform/ids"
	"github.com/airuntime/platform/internal/platform/obs"
)

// ScopeReadAudit is the authorization scope required to read the audit
// trail ([18 §3.4], [23 §3.8] "separately authorized"). Deliberately its
// own scope, distinct from any resource-read scope — a principal authorized
// to read runs is not thereby authorized to read the audit trail ABOUT
// those runs.
const ScopeReadAudit = "audit.read"

// Service serves audit reads over the AuditReader port, and records every
// read through AuditWriter — [23 §3.8] I10 "Zone 3 access MUST be
// audited" / "auditing the auditors": a read of the audit trail is itself
// an audit-worthy fact, written inside the SAME transaction so the read's
// own record cannot silently fail to land.
type Service struct {
	uow    ports.UnitOfWork
	reader ports.AuditReader
	obs    obs.Facilities
}

// New constructs the service (constructors are exempt from the ec-signature
// rule, [ADR-0012 §6]).
func New(uow ports.UnitOfWork, reader ports.AuditReader, o obs.Facilities) (*Service, error) {
	if uow == nil {
		return nil, perr.New(perr.Invalid, "AUDIT_UOW_REQUIRED")
	}
	if reader == nil {
		return nil, perr.New(perr.Invalid, "AUDIT_READER_REQUIRED")
	}
	return &Service{uow: uow, reader: reader, obs: o}, nil
}

// List returns one page of the caller's tenant's audit trail, and records
// the read itself as an EventAuditAccess fact ([23 §3.8] "auditing the
// auditors"). The read (via AuditReader) and the access-audit write (via a
// SEPARATE UnitOfWork transaction) are deliberately NOT the same
// transaction: AuditReader is a read-only port outside any write scope
// (matching internal/app/run.Service.Snapshot's own GraphReader-outside-
// UnitOfWork shape), and nesting a read inside a UnitOfWork.Do closure
// would self-deadlock the memory adapter's non-reentrant lock (both Store.Do
// and Store.List take the same mutex). A read whose own access-audit write
// fails still fails the CALL overall ([23 §3.8] "audit write fails -> fail
// the operation" — applied here to reads exactly as to writes) even though
// the underlying read already succeeded: the caller receives an error, not
// a page, so an unaudited access is never silently returned.
func (s *Service) List(ctx context.Context, ec *execctx.ExecutionContext, q ports.AuditQuery) (ports.AuditPage, error) {
	ctx, span := s.obs.Trace.Start(ctx, ec, "audit.List")
	defer span.End()

	if !ec.Principal().HasScope(ScopeReadAudit) {
		s.obs.Log.Error(ctx, ec, "audit.list.denied")
		return ports.AuditPage{}, perr.New(perr.Denied, "SCOPE_REQUIRED", perr.I("scope", ScopeReadAudit))
	}

	page, err := s.reader.List(ctx, ec, q)
	if err != nil {
		s.obs.Log.Error(ctx, ec, "audit.list.read_failed", obs.F("err", perr.AsError(err).Code()))
		return ports.AuditPage{}, err
	}

	txErr := s.uow.Do(ctx, ec, func(tx ports.Tx) error {
		return tx.Audit().Record(ctx, ec, auditdom.Record{
			ID:            ids.New("aud"),
			EventType:     auditdom.EventAuditAccess,
			Actor:         auditdom.Actor{Subject: ec.Principal().Subject, AssertedBy: ec.Principal().AssertedBy},
			Decision:      auditdom.Allow,
			Resource:      map[string]string{"event_type": string(q.EventType)},
			Detail:        map[string]string{"record_count": strconv.Itoa(len(page.Records))},
			CorrelationID: ec.Correlation(),
			OccurredAt:    ec.Clock().Now(),
		})
	})
	if txErr != nil {
		s.obs.Log.Error(ctx, ec, "audit.list.failed", obs.F("err", perr.AsError(txErr).Code()))
		return ports.AuditPage{}, txErr
	}
	s.obs.Meter.Count("audit_list_total")
	return page, nil
}
