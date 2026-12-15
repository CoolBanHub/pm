//go:build darwin

package supervisor

import (
	"os"
	"path/filepath"
	"testing"
)

// footprintDirectories lists the report directories left behind in the temp
// directory, which grows by one on every poll if a measurement does not clean
// up after itself.
func footprintDirectories(t *testing.T) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(os.TempDir(), "pm-footprint-*"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

func TestGPUMemoryByPIDLeavesNoReportBehind(t *testing.T) {
	if !gpuMemoryAvailable() {
		t.Skip("footprint is not installed")
	}
	before := footprintDirectories(t)

	if usage := gpuMemoryByPID([]int{os.Getpid(), 1}); usage == nil {
		t.Fatal("nothing was measured")
	}

	if after := footprintDirectories(t); len(after) != len(before) {
		t.Fatalf("measurement left a report behind: %v", after)
	}
}
