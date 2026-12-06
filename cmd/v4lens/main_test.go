package main

import (
	"errors"
	"os/exec"
	"testing"
)

// The restart passes no arguments: it was requested from a visible dialog,
// so --background must not be carried over.
func TestRelaunchStartsExecutableWithoutArguments(t *testing.T) {
	var got *exec.Cmd

	err := relaunch("/opt/v4lens/v4lens", func(cmd *exec.Cmd) error {
		got = cmd

		return nil
	})
	if err != nil {
		t.Fatalf("relaunch: %v", err)
	}

	if got == nil || got.Path != "/opt/v4lens/v4lens" || len(got.Args) != 1 {
		t.Fatalf("started %+v, want the bare executable", got)
	}
}

func TestRelaunchReportsStartFailure(t *testing.T) {
	errStart := errors.New("exec format error")

	err := relaunch("/opt/v4lens/v4lens", func(*exec.Cmd) error { return errStart })
	if !errors.Is(err, errStart) {
		t.Fatalf("relaunch error = %v, want the start failure", err)
	}
}

func TestResolveExecutable(t *testing.T) {
	path, err := resolveExecutable()
	if err != nil || path == "" {
		t.Fatalf("resolveExecutable = %q, %v", path, err)
	}
}
