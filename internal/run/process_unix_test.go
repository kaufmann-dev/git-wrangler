//go:build !windows

package run

import (
	"context"
	"strings"
	"testing"
)

func TestRunDetachesChildFromTerminal(t *testing.T) {
	stdout, stderr, err := RealRunner{}.Run(context.Background(), "", nil, "sh", "-c", "(exec </dev/tty) 2>/dev/null && echo attached || echo detached")
	if err != nil {
		t.Fatalf("run failed: %v: %s", err, stderr)
	}
	if got := strings.TrimSpace(stdout); got != "detached" {
		t.Fatalf("child is %s, want detached: a credential prompt would stop it until the timeout", got)
	}
}
