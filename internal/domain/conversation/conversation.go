// Package conversation is the Conversation aggregate ([02 §3.3, A1]).
// Pure domain: invariants enforced at construction, no I/O, no context.
package conversation

import (
	"github.com/airuntime/platform/internal/domain/shared"
)

// State is the conversation lifecycle ([02 §3.4.2]-adjacent).
type State string

const (
	StateActive State = "active"
	StateClosed State = "closed"
)

// Conversation is a durable, ordered sequence of turns ([02 §3.2.1]).
type Conversation struct {
	ID        string
	TenantID  shared.TenantID
	Subject   string
	State     State
	TurnCount int
}

// New constructs a Conversation, enforcing the tenant invariant ([02 I1]).
func New(id string, tenant shared.TenantID, subject string) (*Conversation, error) {
	if tenant.Empty() {
		return nil, shared.ErrNoTenant
	}
	return &Conversation{
		ID:       id,
		TenantID: tenant,
		Subject:  subject,
		State:    StateActive,
	}, nil
}

// Close transitions to a terminal state. A closed conversation accepts no new
// turns ([02 §3.3.2]).
func (c *Conversation) Close() {
	c.State = StateClosed
}

// Active reports whether new turns may be added.
func (c *Conversation) Active() bool { return c.State == StateActive }
