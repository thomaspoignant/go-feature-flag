package controller_test

import (
	"os"
	"testing"
	"time"
)

// TestMain runs the tests of the package in a time zone that is not UTC. It is set before any goroutine reads it.
func TestMain(m *testing.M) {
	time.Local = time.FixedZone("CET", 3600)
	os.Exit(m.Run())
}
