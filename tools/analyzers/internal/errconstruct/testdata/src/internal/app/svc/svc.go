package svc

import (
	"errors"
	"fmt"
)

// --- violations ---

func A() error {
	return errors.New("something failed") // want `errors.New constructs a free-text error`
}

func B(id string) error {
	return fmt.Errorf("failed for %s", id) // want `fmt.Errorf interpolates into a message`
}

// --- allowed: fmt used for non-error formatting ---

func Format(n int) string {
	return fmt.Sprintf("count=%d", n)
}
