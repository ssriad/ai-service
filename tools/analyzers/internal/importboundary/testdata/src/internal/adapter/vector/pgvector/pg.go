package pgvector

// Adapter importing another adapter family — illegal ([03 §3.6.3]).
import _ "internal/adapter/llm/openai" // want `illegal import .*adapters must not import each other`

type Store struct{}
