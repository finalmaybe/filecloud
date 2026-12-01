package webconsole

import (
	"context"
	"unsafe"

	"golang.org/x/sys/windows"
)

var _globalMemoryStatusEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

type memoryStatusEx struct {
	length, memoryLoad           uint32
	totalPhys, availPhys         uint64
	totalPageFile, availPageFile uint64
	totalVirtual, availVirtual   uint64
	availExtendedVirtual         uint64
}

func readPhysicalMemory(_ context.Context) capacityReading {
	if err := _globalMemoryStatusEx.Find(); err != nil {
		return capacityReading{}
	}
	var status memoryStatusEx
	status.length = uint32(unsafe.Sizeof(status))
	if ok, _, _ := _globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&status))); ok == 0 {
		return capacityReading{}
	}
	return physicalMemoryFromAvailable(status.totalPhys, status.availPhys)
}
