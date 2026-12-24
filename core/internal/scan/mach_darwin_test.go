//go:build darwin

package scan

import (
	"context"
	"testing"
)

func TestLoadMachAPI(t *testing.T) {
	api, err := loadMachAPI()
	if err != nil {
		t.Fatalf("loadMachAPI: %v", err)
	}
	if api.selfTask == 0 {
		t.Fatal("mach_task_self returned 0")
	}
	if api.taskForPID == nil || api.machVMRegion == nil || api.machVMReadOverwrite == nil || api.portDeallocate == nil {
		t.Fatalf("missing Mach function bindings: %+v", api)
	}
}

func TestScanProcessMemoryInvalidPID(t *testing.T) {
	if _, _, err := scanProcessMemory(context.Background(), 0, 4096, 1<<20, func([]byte) bool { return true }); err == nil {
		t.Fatal("expected error for invalid pid")
	}
}
