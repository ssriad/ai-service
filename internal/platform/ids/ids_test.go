package ids

import (
	"sort"
	"testing"
)

func TestNew_StrictlyMonotonicWithinProcess(t *testing.T) {
	const n = 100000
	prev := ""
	for i := 0; i < n; i++ {
		id := New("run")
		if id <= prev {
			t.Fatalf("id not strictly increasing at %d: %q then %q", i, prev, id)
		}
		prev = id
	}
}

func TestNew_LexicalSortMatchesCreationSequence(t *testing.T) {
	ids := make([]string, 1000)
	for i := range ids {
		ids[i] = New("evt")
	}
	sorted := make([]string, len(ids))
	copy(sorted, ids)
	sort.Strings(sorted)
	for i := range ids {
		if ids[i] != sorted[i] {
			t.Fatalf("creation order != lexical order at %d", i)
		}
	}
}

func TestNew_CarriesPrefix(t *testing.T) {
	if got := New("conv"); got[:5] != "conv_" {
		t.Fatalf("missing prefix: %q", got)
	}
}
