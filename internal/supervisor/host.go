package supervisor

import (
	"runtime"
	"sync"
)

// HostInfo describes static, machine-level resources. They give context to the
// per-process metrics: CPUCount is the baseline for the single-core ps %CPU
// value (a process can use up to CPUCount*100%), and TotalMemory lets the UI
// show a memory占用 ratio against the machine total.
type HostInfo struct {
	TotalMemory int64 `json:"memory_total"` // physical memory in bytes
	CPUCount    int   `json:"cpu_count"`    // logical CPU cores
	// GPUSupported is false on a host that cannot measure GPU memory per
	// process, where the UI leaves the metric out.
	GPUSupported bool `json:"gpu_supported"`
	// GPUTotalMemory is the GPU memory capacity in bytes, 0 when the GPU has
	// no share of memory of its own.
	GPUTotalMemory int64 `json:"gpu_memory_total"`
}

var (
	hostInfoOnce sync.Once
	hostInfo     *HostInfo
)

// CachedHostInfo returns machine-level resource info. The values are static for
// the lifetime of the process, so they are collected once and cached.
func CachedHostInfo() *HostInfo {
	hostInfoOnce.Do(func() {
		hostInfo = &HostInfo{
			TotalMemory:    collectTotalMemory(),
			CPUCount:       runtime.NumCPU(),
			GPUSupported:   GPUSupported(),
			GPUTotalMemory: gpuTotalMemory(),
		}
	})
	return hostInfo
}
