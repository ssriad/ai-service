package memory

import (
	"context"
	"sync"

	"github.com/airuntime/platform/internal/app/ports"
	"github.com/airuntime/platform/internal/domain/audit"
	"github.com/airuntime/platform/internal/platform/execctx"
)

// PlatformAudit is the in-memory PlatformAuditWriter ([A5 §4.8b], [ADR-0043])
// — tenant-less audit records for plugin admission and pre-tenant-resolution
// denials.
type PlatformAudit struct {
	mu      sync.Mutex
	records []audit.PlatformRecord
}

// NewPlatformAudit returns an empty writer.
func NewPlatformAudit() *PlatformAudit {
	return &PlatformAudit{}
}

var _ ports.PlatformAuditWriter = (*PlatformAudit)(nil)

func (p *PlatformAudit) Record(ctx context.Context, ec *execctx.ExecutionContext, r audit.PlatformRecord) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.records = append(p.records, r)
	return nil
}

// Records returns a copy of the committed platform audit records, for tests
// to assert completeness on.
func (p *PlatformAudit) Records() []audit.PlatformRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]audit.PlatformRecord, len(p.records))
	copy(out, p.records)
	return out
}
