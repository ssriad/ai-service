package openai

// Importing the shared LLM infrastructure is permitted: adapter/llm/shared
// (vendor-neutral mechanics) and adapter/llm/conformance (the single suite every
// adapter passes) are shared by architectural intent, not adapter coupling.
import (
	_ "internal/adapter/llm/conformance"
	_ "internal/adapter/llm/shared"
)

type Client struct{}
