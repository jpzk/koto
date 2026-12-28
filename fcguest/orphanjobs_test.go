package main

import (
	"os"
	"path/filepath"
	"testing"
)

// After a VM restart a job still marked running is dead and must say so. The
// sweep opened the marker with a file mode but without O_CREAT, which openat2
// refuses (EINVAL), so it skipped every job without a word.
func TestReconcileRelabelsDeadJobs(t *testing.T) {
	jobs := t.TempDir()
	want := map[string]string{"running": "orphaned\n", "done": "done\n"}
	for st := range want {
		d := filepath.Join(jobs, st)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "status"), []byte(st+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reconcileOrphanJobs(jobs)
	for st, w := range want {
		if b, _ := os.ReadFile(filepath.Join(jobs, st, "status")); string(b) != w {
			t.Errorf("status %q became %q, want %q", st, b, w)
		}
	}
}
