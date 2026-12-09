package sync

import (
	"context"
	"strings"
	"testing"
	"time"
)

// hangingCommander never finishes a command until its context ends, like
// a git push waiting on a dead network or a prompt nobody sees.
type hangingCommander struct{ argv []string }

func (h *hangingCommander) Output(ctx context.Context, dir, name string, args ...string) ([]byte, []byte, error) {
	<-ctx.Done()
	return nil, nil, ctx.Err()
}
func (h *hangingCommander) CombinedOutput(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	h.argv = append([]string{name}, args...)
	<-ctx.Done()
	return nil, ctx.Err()
}
func (h *hangingCommander) Run(ctx context.Context, dir, name string, args ...string) error {
	<-ctx.Done()
	return ctx.Err()
}
func (h *hangingCommander) OutputStdin(ctx context.Context, dir string, in []byte, name string, args ...string) ([]byte, []byte, error) {
	<-ctx.Done()
	return nil, nil, ctx.Err()
}

// A git call that hangs gives up after gitTimeout with an error that says
// so, instead of blocking its caller (the web holds a lock meanwhile).
func TestGitRunTimesOut(t *testing.T) {
	h := &hangingCommander{}
	oldCmd, oldTimeout := commander, gitTimeout
	commander, gitTimeout = h, 50*time.Millisecond
	t.Cleanup(func() { commander, gitTimeout = oldCmd, oldTimeout })

	start := time.Now()
	err := gitRun("/repo", "push")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("want a timeout error, got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("took %v", time.Since(start))
	}
	if got := strings.Join(h.argv, " "); got != "git -C /repo push" {
		t.Errorf("argv = %q", got)
	}
}
