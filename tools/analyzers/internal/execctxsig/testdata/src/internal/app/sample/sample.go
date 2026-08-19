package sample

import (
	"context"

	"internal/platform/execctx"
)

type Result struct{}
type Port interface{ Do() }

// --- compliant ---

type Service struct{}

func (s *Service) Execute(ctx context.Context, ec *execctx.ExecutionContext, id string) (Result, error) {
	return Result{}, nil
}

// Grouped parameters must not fool the position check.
func (s *Service) Grouped(ctx context.Context, ec *execctx.ExecutionContext, a, b string) error {
	return nil
}

// --- violations ---

func (s *Service) MissingExecCtx(ctx context.Context, id string) error { // want `MissingExecCtx: second parameter is not`
	return nil
}

func (s *Service) WrongOrder(ec *execctx.ExecutionContext, ctx context.Context) error { // want `WrongOrder: first parameter is not context`
	return nil
}

func (s *Service) TakesPort(ctx context.Context, p Port) error { // want `TakesPort: second parameter is not`
	return nil
}

// --- exception 1: pure helpers ([25 §8]) ---

func Normalize(s string) string { return s }

func Compare(a, b int) bool { return a < b }

// --- constructors are wiring, not runtime operations ---

func NewService(dep Port) *Service { return &Service{} }

// --- interfaces ---

type CompliantPort interface {
	Resolve(ctx context.Context, ec *execctx.ExecutionContext, q string) (Result, error)
}

type ViolatingPort interface {
	Lookup(ctx context.Context, q string) (Result, error) // want `Lookup: second parameter is not`
}

// --- interface embedding: the case [25] Q1 doubted ---

type Base interface {
	BaseOp(ctx context.Context, ec *execctx.ExecutionContext) error
}

type ViolatingBase interface {
	BadOp(ctx context.Context) error // want `BadOp: takes fewer than two parameters`
}

// Embedding must not re-report embedded methods, and must still check methods
// declared here.
type Derived interface {
	Base
	ViolatingBase
	DerivedOp(ctx context.Context, ec *execctx.ExecutionContext) error
}

type DerivedViolating interface {
	Base
	BadDerived(ctx context.Context) error // want `BadDerived: takes fewer than two parameters`
}

// --- generics: the other case [25] Q1 doubted ---

type Repo[T any] struct{}

func (r *Repo[T]) Save(ctx context.Context, ec *execctx.ExecutionContext, item T) error {
	return nil
}

func (r *Repo[T]) BadSave(ctx context.Context, item T) error { // want `BadSave: second parameter is not`
	return nil
}

func Generic[T any](ctx context.Context, ec *execctx.ExecutionContext, v T) error { return nil }

func BadGeneric[T any](ctx context.Context, v T) error { return nil } // want `BadGeneric: second parameter is not`
