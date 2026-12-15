//go:build darwin

package supervisor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

// footprintPath is the memory inspection tool macOS ships; its per-category
// breakdown reports the regions that back GPU allocations.
const footprintPath = "/usr/bin/footprint"

// gpuMemoryAvailable reports whether footprint is installed.
func gpuMemoryAvailable() bool {
	_, err := os.Stat(footprintPath)
	return err == nil
}

// gpuMemoryByPID has footprint report its memory by category for each process
// and returns the GPU memory of the ones it measured. A process it could not
// read (it exited, or belongs to another user) is left out.
func gpuMemoryByPID(pids []int) map[int]int64 {
	// footprint writes its report to a path that does not exist yet, so the
	// report gets a private directory of its own.
	directory, err := os.MkdirTemp("", "pm-footprint-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(directory)
	report := filepath.Join(directory, "report.json")
	args := make([]string, 0, 2*len(pids)+2)
	// Positional targets fall back to matching process names, so every target
	// is passed as an explicit --pid.
	args = append(args, "--json", report)
	for _, pid := range pids {
		args = append(args, "--pid", strconv.Itoa(pid))
	}
	ctx, cancel := context.WithTimeout(context.Background(), gpuTimeout)
	defer cancel()
	// A process footprint could not read is reported on stderr and skipped
	// rather than failing the run, so the report is what counts.
	_ = exec.CommandContext(ctx, footprintPath, args...).Run()
	data, err := os.ReadFile(report)
	if err != nil {
		return nil
	}
	return parseFootprintGPU(data)
}

// gpuTotalMemory is 0: Apple silicon has unified memory, with no share of it
// reserved for the GPU.
func gpuTotalMemory() int64 {
	return 0
}
