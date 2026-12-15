//go:build linux

package supervisor

import (
	"context"
	"os/exec"
)

// nvidiaSMI lists the processes with a GPU context and the memory of each.
// It is the only per-process GPU memory source that needs no kernel support.
const nvidiaSMI = "nvidia-smi"

// gpuMemoryAvailable reports whether nvidia-smi is installed.
func gpuMemoryAvailable() bool {
	_, err := exec.LookPath(nvidiaSMI)
	return err == nil
}

// nvidiaSMIQuery runs a query of nvidia-smi as bare values, one record a line.
func nvidiaSMIQuery(ctx context.Context, query string) ([]byte, error) {
	path, err := exec.LookPath(nvidiaSMI)
	if err != nil {
		return nil, err
	}
	return exec.CommandContext(ctx, path, "--query-"+query, "--format=csv,noheader,nounits").Output()
}

// gpuMemoryByPID reports the GPU memory of every PID. The process list only
// names processes with a GPU context, so a PID it leaves out holds none. A
// failed query yields nil, leaving every PID unmeasured.
//
// The list holds the PID as the kernel knows it, which differs from the
// managed one inside a container that has a PID namespace of its own.
func gpuMemoryByPID(pids []int) map[int]int64 {
	ctx, cancel := context.WithTimeout(context.Background(), gpuTimeout)
	defer cancel()
	output, err := nvidiaSMIQuery(ctx, "compute-apps=pid,used_memory")
	if err != nil {
		return nil
	}
	usage := make(map[int]int64, len(pids))
	for _, pid := range pids {
		usage[pid] = 0
	}
	for pid, bytes := range parseNvidiaSMIProcesses(output) {
		usage[pid] = bytes
	}
	return usage
}

// gpuTotalMemory sums the memory of every NVIDIA GPU, or 0 without a driver.
func gpuTotalMemory() int64 {
	ctx, cancel := context.WithTimeout(context.Background(), gpuTimeout)
	defer cancel()
	output, err := nvidiaSMIQuery(ctx, "gpu=memory.total")
	if err != nil {
		return 0
	}
	return parseNvidiaSMITotal(output)
}
