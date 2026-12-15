package supervisor

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"
)

// gpuTimeout bounds one measurement: it inspects the address space of every
// process it is given, and a status poll must not wait on a huge one.
const gpuTimeout = 5 * time.Second

var (
	gpuOnce      sync.Once
	gpuSupported bool
)

// GPUSupported reports whether this host can measure GPU memory per process.
func GPUSupported() bool {
	gpuOnce.Do(func() { gpuSupported = gpuMemoryAvailable() })
	return gpuSupported
}

// collectGPUMetrics fills each status's GPUMemory with the GPU memory held by
// its whole process tree, the way TCP ports are. A tree is only reported when
// every one of its processes was measured: the one that could not be read may
// be the one holding the memory, and a partial total would pass for the real
// one. A tree that stays unmeasured keeps GPUMemory nil.
func collectGPUMetrics(statuses []Status, children map[int][]int) {
	pids := make([]int, 0)
	seen := make(map[int]bool)
	processTrees := make([][]int, len(statuses))
	for i := range statuses {
		processTrees[i] = processTreePIDs(statuses[i].PID, children)
		for _, pid := range processTrees[i] {
			if !seen[pid] {
				seen[pid] = true
				pids = append(pids, pid)
			}
		}
	}
	var usage map[int]int64
	if GPUSupported() && len(pids) > 0 {
		usage = gpuMemoryByPID(pids)
	}
	applyGPUMetrics(statuses, processTrees, usage)
}

// applyGPUMetrics totals the GPU memory of each process tree. usage holds the
// bytes measured for a PID; one that is missing was not measured.
func applyGPUMetrics(statuses []Status, processTrees [][]int, usage map[int]int64) {
	for i := range statuses {
		total, complete := int64(0), len(processTrees[i]) > 0
		for _, pid := range processTrees[i] {
			bytes, measured := usage[pid]
			if !measured {
				complete = false
				break
			}
			total += bytes
		}
		if complete {
			statuses[i].GPUMemory = &total
		}
	}
}

// parseFootprintGPU reads the JSON report of macOS footprint and returns the
// GPU memory of each process it measured.
func parseFootprintGPU(report []byte) map[int]int64 {
	var document struct {
		Processes []struct {
			PID        int `json:"pid"`
			Categories map[string]struct {
				Dirty   int64 `json:"dirty"`
				Swapped int64 `json:"swapped"`
			} `json:"categories"`
		} `json:"processes"`
	}
	if err := json.Unmarshal(report, &document); err != nil {
		return nil
	}
	usage := make(map[int]int64, len(document.Processes))
	for _, process := range document.Processes {
		var total int64
		for name, category := range process.Categories {
			if gpuCategory(name) {
				total += category.Dirty + category.Swapped
			}
		}
		usage[process.PID] = total
	}
	return usage
}

// gpuCategory reports whether a footprint category holds GPU memory: the
// IOAccelerator regions behind Metal buffers and textures, IOSurfaces, and
// whatever else footprint marks as (graphics).
func gpuCategory(name string) bool {
	return strings.Contains(name, "IOAccelerator") || strings.Contains(name, "IOSurface") || strings.Contains(name, "(graphics)")
}

// parseNvidiaSMIProcesses reads the "pid, used MiB" lines of nvidia-smi's
// process list and returns bytes per PID. A line it cannot read is skipped, so
// its PID stays unmeasured.
func parseNvidiaSMIProcesses(output []byte) map[int]int64 {
	usage := make(map[int]int64)
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Split(line, ",")
		if len(fields) != 2 {
			continue
		}
		pid, pidErr := strconv.Atoi(strings.TrimSpace(fields[0]))
		mib, mibErr := strconv.ParseFloat(strings.TrimSpace(fields[1]), 64)
		if pidErr != nil || mibErr != nil || mib < 0 {
			continue
		}
		usage[pid] = int64(mib) * 1024 * 1024
	}
	return usage
}

// parseNvidiaSMITotal sums the "MiB" lines of nvidia-smi's memory.total query,
// one per GPU. An unreadable line makes the total 0 rather than a capacity
// that leaves a GPU out.
func parseNvidiaSMITotal(output []byte) int64 {
	var total int64
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		mib, err := strconv.ParseFloat(line, 64)
		if err != nil || mib < 0 {
			return 0
		}
		total += int64(mib) * 1024 * 1024
	}
	return total
}
