//go:build race

package engine_test

import "testing"

// slow skips a simulation of many releases with the race detector: it runs in one goroutine, and takes ten times longer.
func slow(t *testing.T) {
	t.Helper()
	t.Skip("a simulation in one goroutine")
}
