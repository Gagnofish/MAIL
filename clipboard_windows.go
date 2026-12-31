package main

import (
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Called only during initial setup. Do not inspect, log, or save the
// previous clipboard, which may contain a password. Keep ownership of the
// window and clipboard on one OS thread throughout the operation.
func copyDirectory(path string) bool {
	text, err := windows.UTF16FromString(path)
	if err != nil || path == "" {
		return false
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	user := windows.NewLazySystemDLL("user32.dll")
	kernel := windows.NewLazySystemDLL("kernel32.dll")
	// EmptyClipboard requires a real owner for SetClipboardData. Use an
	// invisible message-only window with Windows' built-in STATIC class.
	const hwndMessage = ^uintptr(2)
	window, _, _ := user.NewProc("CreateWindowExW").Call(0,
		uintptr(unsafe.Pointer(wide("STATIC"))), 0, 0, 0, 0, 0, 0, hwndMessage, 0, 0, 0)
	if window == 0 {
		return false
	}
	defer user.NewProc("DestroyWindow").Call(window)

	const gmemMoveable = 2
	size := uintptr(len(text)) * unsafe.Sizeof(text[0])
	mem, _, _ := kernel.NewProc("GlobalAlloc").Call(gmemMoveable, size)
	if mem == 0 {
		return false
	}
	defer func() {
		if mem != 0 {
			kernel.NewProc("GlobalFree").Call(mem)
		}
	}()
	dst, _, _ := kernel.NewProc("GlobalLock").Call(mem)
	if dst == 0 {
		return false
	}
	kernel.NewProc("RtlMoveMemory").Call(dst, uintptr(unsafe.Pointer(&text[0])), size)
	kernel.NewProc("GlobalUnlock").Call(mem)

	open := user.NewProc("OpenClipboard")
	for attempt := 0; attempt < 10; attempt++ {
		if ok, _, _ := open.Call(window); ok != 0 {
			defer user.NewProc("CloseClipboard").Call()
			if ok, _, _ := user.NewProc("EmptyClipboard").Call(); ok == 0 {
				return false
			}
			const cfUnicodeText = 13
			if ok, _, _ := user.NewProc("SetClipboardData").Call(cfUnicodeText, mem); ok == 0 {
				return false
			}
			mem = 0 // ownership has transferred to Windows
			return true
		}
		time.Sleep(30 * time.Millisecond)
	}
	return false
}
