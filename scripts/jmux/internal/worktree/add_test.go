package worktree_test

import (
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"jmux/internal/worktree"
)

func TestGuard(t *testing.T) {
	tests := map[string]struct {
		interrupt bool
		existing  bool
		halfMade  bool
		wantErr   string
		wantKept  bool
	}{
		"finished add is kept":             {wantKept: true},
		"interrupted add is removed":       {interrupt: true, wantErr: "cancelled, worktree removed"},
		"half-made add git can't remove":   {interrupt: true, halfMade: true, wantErr: "cancelled, worktree removed"},
		"existing worktree is never taken": {interrupt: true, existing: true, wantKept: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			bare, _, _, git := scratchRepo(t, "session")
			path := filepath.Join(bare, "feature")
			if tt.existing {
				git(bare, "worktree", "add", "-q", "-b", "feature", path, "history")
				// Unguarded, the signal would kill the test binary.
				t.Cleanup(ignoreInterrupt())
			}

			err := worktree.Guard(bare, path, func() error {
				if !tt.existing {
					git(bare, "worktree", "add", "-q", "-b", "feature", path, "history")
				}
				if tt.halfMade {
					if err := os.Remove(filepath.Join(path, ".git")); err != nil {
						t.Fatal(err)
					}
				}
				if tt.interrupt {
					if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
						t.Fatal(err)
					}
					time.Sleep(200 * time.Millisecond)
				}
				return nil
			})

			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tt.wantErr {
				t.Errorf("Guard error = %q, want %q", got, tt.wantErr)
			}
			_, statErr := os.Stat(path)
			if kept := statErr == nil; kept != tt.wantKept {
				t.Errorf("worktree kept = %v, want %v", kept, tt.wantKept)
			}
			if listed := strings.Contains(git(bare, "worktree", "list", "--porcelain"), "worktree "+path+"\n"); listed != tt.wantKept {
				t.Errorf("worktree listed = %v, want %v", listed, tt.wantKept)
			}
		})
	}
}

func ignoreInterrupt() func() {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT)
	return func() { signal.Stop(sig) }
}
