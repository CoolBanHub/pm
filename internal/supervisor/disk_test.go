package supervisor

import (
	"path/filepath"
	"testing"
)

func TestDiskSpace(t *testing.T) {
	used, total := DiskSpace(t.TempDir())
	if total <= 0 {
		t.Fatalf("disk total = %d, want > 0", total)
	}
	if used < 0 || used > total {
		t.Fatalf("disk used = %d, want between 0 and %d", used, total)
	}
	if used, total := DiskSpace(filepath.Join(t.TempDir(), "missing")); used != 0 || total != 0 {
		t.Fatalf("disk space of a missing path = %d, %d, want 0, 0", used, total)
	}
}
