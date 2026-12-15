//go:build darwin

package supervisor

import "testing"

// TestVolumeSpaceExcludesPurgeableSpace checks the volume attributes against
// the statfs derivation: the same capacity, and a used figure that leaves the
// purgeable space out, as df does.
func TestVolumeSpaceExcludesPurgeableSpace(t *testing.T) {
	dir := t.TempDir()
	used, total, ok := volumeSpace(dir)
	if !ok {
		t.Fatal("the volume's used space was not reported")
	}
	statUsed, statTotal := statfsSpace(dir)
	if total != statTotal {
		t.Errorf("volume capacity = %d, want the filesystem capacity %d", total, statTotal)
	}
	if used > statUsed {
		t.Errorf("volume used = %d, want no more than the statfs figure %d", used, statUsed)
	}
}
