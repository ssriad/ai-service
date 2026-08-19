package main

// The composition root wires concrete adapters, so vendor names are allowed
// here ([ADR-0000 P2] exempts the wiring layer, like the import-boundary rule).
type openaiWiring struct{}

func newJetstreamPublisher() *openaiWiring { return &openaiWiring{} }
