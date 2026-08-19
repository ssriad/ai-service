package dec

import (
	"math/rand"
	"strings"
	"time"
)

// --- violations ---

func UseTime() int64 {
	return time.Now().Unix() // want `time.Now\(\) in a decision path breaks replay`
}

func UseRand() int {
	return rand.Intn(10) // want `math/rand in a decision path breaks replay`
}

func OrderSensitiveAppend(m map[string]int) []string {
	var out []string
	for k := range m { // want `map iteration whose result order matters breaks replay`
		out = append(out, k)
	}
	return out
}

func OrderSensitiveBuilder(m map[string]string) string {
	var b strings.Builder
	for _, v := range m { // want `map iteration whose result order matters breaks replay`
		b.WriteString(v)
	}
	return b.String()
}

// --- allowed ---

// Reading a map to compute an order-independent aggregate is fine.
func Sum(m map[string]int) int {
	total := 0
	for _, v := range m {
		total += v
	}
	return total
}

// Ranging a slice is always order-defined.
func SliceRange(s []int) []int {
	var out []int
	for _, v := range s {
		out = append(out, v)
	}
	return out
}
