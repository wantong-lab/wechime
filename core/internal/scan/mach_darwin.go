//go:build darwin

package scan

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	vmRegionBasicInfo64Flavor  = 9
	vmRegionExtendedInfoFlavor = 13
	vmProtRead                 = 0x1
	vmProtWrite                = 0x2
	kernSuccess                = 0

	smCOW            = 1
	smPrivate        = 2
	smEmpty          = 3
	smPrivateAliased = 6

	maxHeapRegionBytes = 512 * 1024 * 1024
)

// vmRegionBasicInfo64 mirrors mach/vm_region.h vm_region_basic_info_64.
type vmRegionBasicInfo64 struct {
	Protection     int32
	MaxProtection  int32
	Inheritance    uint32
	Shared         uint32
	Reserved       uint32
	Offset         uint64
	Behavior       int32
	UserWiredCount uint16
}

// vmRegionExtendedInfo mirrors mach/vm_region.h vm_region_extended_info (36 bytes).
type vmRegionExtendedInfo struct {
	Protection            int32
	UserTag               uint32
	PagesResident         uint32
	PagesSharedNowPrivate uint32
	PagesSwappedOut       uint32
	PagesDirtied          uint32
	RefCount              uint32
	ShadowDepth           uint16
	ExternalPager         uint8
	ShareMode             uint8
	PagesReusable         uint32
}

type machAPI struct {
	selfTask            uint32
	taskForPID          func(targetTask uint32, pid int32, outTask *uint32) int32
	machVMRegion        func(task uint32, address *uint64, size *uint64, flavor int32, info unsafe.Pointer, count *uint32, objectName *uint32) int32
	machVMReadOverwrite func(task uint32, address uint64, size uint64, data uintptr, outSize *uint64) int32
	portDeallocate      func(task uint32, name uint32) int32
}

var (
	machOnce sync.Once
	machInst *machAPI
	machErr  error
)

func loadMachAPI() (*machAPI, error) {
	machOnce.Do(func() {
		machInst, machErr = initMachAPI()
	})
	return machInst, machErr
}

func initMachAPI() (api *machAPI, err error) {
	defer func() {
		if r := recover(); r != nil {
			api = nil
			err = fmt.Errorf("scan: failed to resolve macOS Mach symbols: %v", r)
		}
	}()
	handle, derr := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if derr != nil {
		return nil, errors.New("scan: cannot open libSystem")
	}
	m := &machAPI{}
	var machTaskSelf func() uint32
	purego.RegisterLibFunc(&machTaskSelf, handle, "mach_task_self")
	m.selfTask = machTaskSelf()
	purego.RegisterLibFunc(&m.taskForPID, handle, "task_for_pid")
	purego.RegisterLibFunc(&m.machVMRegion, handle, "mach_vm_region")
	purego.RegisterLibFunc(&m.machVMReadOverwrite, handle, "mach_vm_read_overwrite")
	purego.RegisterLibFunc(&m.portDeallocate, handle, "mach_port_deallocate")
	if m.selfTask == 0 {
		return nil, errors.New("scan: invalid task self port")
	}
	return m, nil
}

type darwinProcessMemory struct {
	pid int
}

func (d *darwinProcessMemory) readRegions(ctx context.Context, maxBytes int64, onChunk func([]byte) bool) (int, int64, error) {
	if maxBytes <= 0 {
		maxBytes = int64(maxScanBytes)
	}
	stopped := false
	wrap := func(chunk []byte) bool {
		if !onChunk(chunk) {
			stopped = true
			return false
		}
		return true
	}
	// Pass 1: resident private/COW writable heap regions (skips empty/unmapped
	// Gigacage reservations and shared dyld/framework mappings so MALLOC_NANO
	// at 0x600000000000+ is scanned in ~1-3s).
	rwRegions, rwScanned, err := scanProcessMemoryExtended(ctx, d.pid, chunkSize, maxBytes, true, wrap)
	if err != nil || stopped || rwScanned >= maxBytes {
		return rwRegions, rwScanned, err
	}
	// Pass 2: remaining resident readable non-empty regions up to remaining cap.
	remBytes := maxBytes - rwScanned
	if remBytes > 1024*1024*1024 {
		remBytes = 1024 * 1024 * 1024
	}
	roRegions, roScanned, err := scanProcessMemoryExtended(ctx, d.pid, chunkSize, remBytes, false, wrap)
	return rwRegions + roRegions, rwScanned + roScanned, err
}

// openProcessMemory validates root privileges and a target PID and returns a
// read-only Mach memory region reader. It never opens write access.
func openProcessMemory(ctx context.Context, pid int) (memoryRegionReader, error) {
	if os.Geteuid() != 0 {
		return nil, ErrNotRoot
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if pid <= 0 {
		return nil, errors.New("scan: invalid WeChat pid")
	}
	return &darwinProcessMemory{pid: pid}, nil
}

func isPrivateHeapRegion(info vmRegionExtendedInfo, size uint64) bool {
	if info.Protection&(vmProtRead|vmProtWrite) != (vmProtRead | vmProtWrite) {
		return false
	}
	if info.ShareMode == smEmpty {
		return false
	}
	if info.PagesResident == 0 && info.PagesSwappedOut == 0 && info.PagesDirtied == 0 {
		return false
	}
	if info.ShareMode != smPrivate && info.ShareMode != smPrivateAliased && info.ShareMode != smCOW {
		return false
	}
	return size <= maxHeapRegionBytes
}

func isFallbackReadableRegion(info vmRegionExtendedInfo, size uint64) bool {
	if isPrivateHeapRegion(info, size) {
		return false
	}
	if info.Protection&vmProtRead == 0 || info.ShareMode == smEmpty {
		return false
	}
	if info.PagesResident == 0 && info.PagesDirtied == 0 {
		return false
	}
	return size <= 128*1024*1024
}

func scanProcessMemoryExtended(ctx context.Context, pid int, chunkSize int, maxBytes int64, privateHeapOnly bool, onChunk func([]byte) bool) (int, int64, error) {
	api, err := loadMachAPI()
	if err != nil {
		return 0, 0, err
	}
	if pid <= 0 {
		return 0, 0, errors.New("scan: invalid WeChat pid")
	}
	var task uint32
	kr := api.taskForPID(api.selfTask, int32(pid), &task)
	if kr != kernSuccess || task == 0 {
		return 0, 0, fmt.Errorf("scan: task_for_pid failed (kern_return=%d); requires root, SIP disabled (csrutil status), and a running WeChat process; otherwise import keys manually", kr)
	}
	defer func() {
		if api.portDeallocate != nil {
			api.portDeallocate(api.selfTask, task)
		}
	}()

	regions := 0
	var scanned int64
	var addr uint64
	for {
		if err := ctx.Err(); err != nil {
			return regions, scanned, err
		}
		var size uint64
		info := vmRegionExtendedInfo{}
		count := uint32(unsafe.Sizeof(info) / unsafe.Sizeof(uint32(0)))
		var objectName uint32
		kr := api.machVMRegion(task, &addr, &size, vmRegionExtendedInfoFlavor, unsafe.Pointer(&info), &count, &objectName)
		if kr != kernSuccess || size == 0 {
			break
		}
		match := isPrivateHeapRegion(info, size)
		if !privateHeapOnly {
			match = isFallbackReadableRegion(info, size)
		}
		if match {
			regions++
			var off uint64
			for off < size {
				if err := ctx.Err(); err != nil {
					return regions, scanned, err
				}
				if scanned >= maxBytes {
					return regions, scanned, nil
				}
				n := uint64(chunkSize)
				if rem := size - off; rem < n {
					n = rem
				}
				if maxLeft := maxBytes - scanned; int64(n) > maxLeft {
					n = uint64(maxLeft)
				}
				if n == 0 {
					break
				}
				buf := make([]byte, int(n))
				var got uint64
				krRead := api.machVMReadOverwrite(task, addr+off, n, uintptr(unsafe.Pointer(&buf[0])), &got)
				if krRead == kernSuccess && got > 0 {
					if got > uint64(len(buf)) {
						got = uint64(len(buf))
					}
					data := buf[:got]
					scanned += int64(got)
					if !onChunk(data) {
						return regions, scanned, nil
					}
				}
				off += n
			}
		}
		next := addr + size
		if next <= addr {
			break
		}
		addr = next
	}
	return regions, scanned, nil
}

func scanProcessMemory(ctx context.Context, pid int, chunkSize int, maxBytes int64, onChunk func([]byte) bool) (int, int64, error) {
	return scanProcessMemoryFiltered(ctx, pid, chunkSize, maxBytes, vmProtRead, vmProtRead, onChunk)
}

func scanProcessMemoryFiltered(ctx context.Context, pid int, chunkSize int, maxBytes int64, protMask int32, protValue int32, onChunk func([]byte) bool) (int, int64, error) {
	api, err := loadMachAPI()
	if err != nil {
		return 0, 0, err
	}
	if pid <= 0 {
		return 0, 0, errors.New("scan: invalid WeChat pid")
	}
	var task uint32
	kr := api.taskForPID(api.selfTask, int32(pid), &task)
	if kr != kernSuccess || task == 0 {
		return 0, 0, fmt.Errorf("scan: task_for_pid failed (kern_return=%d); requires root, SIP disabled (csrutil status), and a running WeChat process; otherwise import keys manually", kr)
	}
	defer func() {
		if api.portDeallocate != nil {
			api.portDeallocate(api.selfTask, task)
		}
	}()

	regions := 0
	var scanned int64
	var attempted int64
	maxAttempt := maxBytes * 2
	if maxAttempt <= 0 {
		maxAttempt = 24 * 1024 * 1024 * 1024
	}

	var addr uint64
	for {
		if err := ctx.Err(); err != nil {
			return regions, scanned, err
		}
		var size uint64
		info := vmRegionBasicInfo64{}
		count := uint32(unsafe.Sizeof(info) / unsafe.Sizeof(int32(0)))
		var objectName uint32
		kr := api.machVMRegion(task, &addr, &size, vmRegionBasicInfo64Flavor, unsafe.Pointer(&info), &count, &objectName)
		if kr != kernSuccess {
			break
		}
		if size == 0 {
			break
		}
		if info.Protection&protMask == protValue {
			regions++
			var off uint64
			for off < size {
				if err := ctx.Err(); err != nil {
					return regions, scanned, err
				}
				if scanned >= maxBytes || attempted >= maxAttempt {
					return regions, scanned, nil
				}
				n := uint64(chunkSize)
				if rem := size - off; rem < n {
					n = rem
				}
				if maxLeft := maxBytes - scanned; int64(n) > maxLeft {
					n = uint64(maxLeft)
				}
				if maxAtt := maxAttempt - attempted; int64(n) > maxAtt {
					n = uint64(maxAtt)
				}
				if n == 0 {
					break
				}
				buf := make([]byte, int(n))
				var got uint64
				krRead := api.machVMReadOverwrite(task, addr+off, n, uintptr(unsafe.Pointer(&buf[0])), &got)
				attempted += int64(n)
				if krRead == kernSuccess && got > 0 {
					if got > uint64(len(buf)) {
						got = uint64(len(buf))
					}
					data := buf[:got]
					scanned += int64(got)
					if !onChunk(data) {
						return regions, scanned, nil
					}
				}
				off += n
			}
		}
		next := addr + size
		if next <= addr {
			break
		}
		addr = next
	}
	return regions, scanned, nil
}
