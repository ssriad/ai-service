package execution

// Clean domain identifiers.
type Run struct{ ID string }
type Budget struct{ Tokens int64 }

// Whole-word matching must not false-positive on these:
type Coordinator struct{}       // contains "ordinator" not "order"
func Reorder(items []int) {}      // contains "order" only as a substring
type Ordinal struct{}             // "ordinal" — must not match "order"
type Accountant struct{}          // "accountant" — must not match "account" as a whole word

// Violations:
type Order struct{}               // want `identifier "Order" is a business-domain term`
type CustomerRecord struct{}      // want `identifier "CustomerRecord" is a business-domain term`
func ProcessPayment() {}          // want `identifier "ProcessPayment" is a business-domain term`
