package main

import (
	"os"
	"testing"
)

// TestMain points the registry of projects at a throwaway directory: the
// tests create projects by the dozen, and none of them belongs in the list
// of the person running the tests.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "gosei-test-home-")
	if err != nil {
		panic(err)
	}
	_ = os.Setenv("GOSEI_HOME", home)
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}
