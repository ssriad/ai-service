package exec

// Domain importing an adapter — illegal.
import _ "internal/adapter/vector/pgvector" // want `illegal import .*domain may import only`

type Run struct{}
