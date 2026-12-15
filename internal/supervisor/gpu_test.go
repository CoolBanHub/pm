package supervisor

import (
	"os"
	"reflect"
	"testing"
)

func TestApplyGPUMetricsSumsTheProcessTree(t *testing.T) {
	usage := map[int]int64{10: 1 << 20, 11: 2 << 20, 12: 0, 20: 0}
	statuses := []Status{{PID: 10}, {PID: 20}, {PID: 30}}

	applyGPUMetrics(statuses, [][]int{{10, 11, 12}, {20}, nil}, usage)

	if got := statuses[0].GPUMemory; got == nil || *got != 3<<20 {
		t.Fatalf("first GPU memory = %v, want %d", got, 3<<20)
	}
	if got := statuses[1].GPUMemory; got == nil || *got != 0 {
		t.Fatalf("second GPU memory = %v, want a measured 0", got)
	}
	if statuses[2].GPUMemory != nil {
		t.Fatalf("stopped process GPU memory = %d, want unmeasured", *statuses[2].GPUMemory)
	}
}

// TestApplyGPUMetricsLeavesPartialTreeUnmeasured verifies that a tree with a
// process that was not measured reports nothing, not a partial total that
// would pass for the whole tree.
func TestApplyGPUMetricsLeavesPartialTreeUnmeasured(t *testing.T) {
	statuses := []Status{{PID: 10}, {PID: 20}}

	applyGPUMetrics(statuses, [][]int{{10, 11}, {20}}, map[int]int64{10: 0, 20: 4 << 20})

	if statuses[0].GPUMemory != nil {
		t.Fatalf("partial tree GPU memory = %d, want unmeasured", *statuses[0].GPUMemory)
	}
	if got := statuses[1].GPUMemory; got == nil || *got != 4<<20 {
		t.Fatalf("complete tree GPU memory = %v, want %d", got, 4<<20)
	}
}

func TestParseFootprintGPU(t *testing.T) {
	report := []byte(`{
	  "processes": [
	    {"pid": 12700, "categories": {
	      "IOAccelerator (graphics)": {"dirty": 27811692544, "swapped": 0, "wired": 27805433856, "regions": 201},
	      "IOAccelerator": {"dirty": 65536, "swapped": 0, "wired": 65536, "regions": 2},
	      "IOSurface": {"dirty": 0, "swapped": 4096, "wired": 16384, "regions": 1},
	      "Owned physical footprint (unmapped) (graphics)": {"dirty": 7602176, "swapped": 0, "wired": 7602176, "regions": 4},
	      "GPU Carveout (reserved)": {"dirty": 1048576, "swapped": 0, "wired": 0, "regions": 1},
	      "Malloc Large": {"dirty": 379879424, "swapped": 0, "regions": 12}
	    }},
	    {"pid": 12567, "categories": {"Malloc Large": {"dirty": 379879424}, "GPU Carveout (reserved)": {"dirty": 1048576}}}
	  ],
	  "errors": [], "warnings": []
	}`)
	want := map[int]int64{12700: 27811692544 + 65536 + 4096 + 7602176, 12567: 0}

	if got := parseFootprintGPU(report); !reflect.DeepEqual(got, want) {
		t.Fatalf("GPU memory = %v, want %v", got, want)
	}
	if got := parseFootprintGPU([]byte("not a report")); got != nil {
		t.Fatalf("GPU memory of an unreadable report = %v, want nil", got)
	}
}

func TestParseNvidiaSMIProcesses(t *testing.T) {
	output := []byte("12567, 2048\n12700, 26000\nNo running processes found\n9999, [N/A]\n")
	want := map[int]int64{12567: 2048 << 20, 12700: 26000 << 20}

	if got := parseNvidiaSMIProcesses(output); !reflect.DeepEqual(got, want) {
		t.Fatalf("GPU memory = %v, want %v", got, want)
	}
}

func TestParseNvidiaSMITotal(t *testing.T) {
	want := int64(2*24576) << 20
	if got := parseNvidiaSMITotal([]byte("24576\n24576\n")); got != want {
		t.Fatalf("GPU total = %d, want %d", got, want)
	}
	if got := parseNvidiaSMITotal([]byte("24576\n[N/A]\n")); got != 0 {
		t.Fatalf("GPU total with an unreadable GPU = %d, want 0", got)
	}
}

func TestCollectGPUMetricsRunsForRealProcesses(t *testing.T) {
	if !gpuMemoryAvailable() {
		t.Skip("this host cannot measure GPU memory")
	}
	statuses := []Status{{PID: os.Getpid()}}

	collectGPUMetrics(statuses, nil)

	if got := statuses[0].GPUMemory; got == nil {
		t.Fatal("GPU memory of this process was not measured")
	}
}
