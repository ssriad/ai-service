package orch

// Vendor name in an application package: banned.
type OpenAIRouter struct{} // want `identifier "OpenAIRouter" contains vendor name "openai"`

// A clean application identifier.
type Orchestrator struct{}
