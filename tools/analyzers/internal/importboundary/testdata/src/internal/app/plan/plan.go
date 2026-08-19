package plan

// Application importing an adapter — illegal ([03 §9.1]).
import _ "internal/adapter/vector/pgvector" // want `illegal import .*application must not import an adapter`

type Planner struct{}
