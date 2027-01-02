//go:build !race

package sim_test

import "testing"

// slow skips a simulation of many releases with the race detector: it runs in one goroutine, and takes ten times longer.
func slow(*testing.T) {}
