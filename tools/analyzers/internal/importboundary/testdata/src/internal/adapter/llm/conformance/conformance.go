package conformance

// The single reusable conformance suite every LLM adapter passes. Shared by
// architectural intent ([15 §3.14]), like adapter/llm/shared — importing it is
// not adapter-to-adapter coupling.
func Run() {}
