package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRunVersion(t *testing.T) {
	var out, errw bytes.Buffer
	if code := run([]string{"version"}, &out, &errw, nil); code != 0 || strings.TrimSpace(out.String()) != version {
		t.Fatalf("код %d, вывод %q", code, out.String())
	}
}

func TestRunApplyPassesItsCode(t *testing.T) {
	for _, want := range []int{0, 1, 3, 4} {
		calls := 0
		code := run([]string{"apply"}, &bytes.Buffer{}, &bytes.Buffer{}, func(context.Context) int { calls++; return want })
		if code != want || calls != 1 {
			t.Fatalf("код %d вызовов %d, want %d и 1", code, calls, want)
		}
	}
}

func TestRunUnknownCommandPrintsUsageWithBothCommands(t *testing.T) {
	for _, args := range [][]string{nil, {"run"}, {"rebuild"}, {"apply", "--dry"}, {"version", "x"}} {
		var errw bytes.Buffer
		called := false
		code := run(args, &bytes.Buffer{}, &errw, func(context.Context) int { called = true; return 0 })
		if code != 2 || called || !strings.Contains(errw.String(), "version") || !strings.Contains(errw.String(), "apply") {
			t.Fatalf("%v: код %d, apply вызван %v, stderr %q", args, code, called, errw.String())
		}
	}
}
