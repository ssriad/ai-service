package relaywire

// Non-test file in a non-adapter, non-cmd package: vendor names are banned.
type jetstreamThing struct{} // want `identifier "jetstreamThing" contains vendor name "jetstream"`

// Clean identifier.
type Thing struct{}
