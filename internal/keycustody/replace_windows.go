//go:build windows

package keycustody

import (
	"runtime"
	"syscall"
	"unsafe"
)

var (
	kernel32ReplaceFile = syscall.NewLazyDLL("kernel32.dll").NewProc("ReplaceFileW")
)

func replaceFile(source, destination string) error {
	destinationPath, err := syscall.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	sourcePath, err := syscall.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	result, _, callErr := kernel32ReplaceFile.Call(
		uintptr(unsafe.Pointer(destinationPath)),
		uintptr(unsafe.Pointer(sourcePath)),
		0,
		0,
		0,
		0,
	)
	runtime.KeepAlive(destinationPath)
	runtime.KeepAlive(sourcePath)
	if result == 0 {
		if callErr == nil {
			return syscall.EINVAL
		}
		return callErr
	}
	return nil
}
