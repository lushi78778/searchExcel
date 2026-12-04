//go:build windows

package app

import (
	"syscall"
	"unsafe"
)

var (
	kernel32DLL        = syscall.NewLazyDLL("kernel32.dll")
	procSetConsoleMode = kernel32DLL.NewProc("SetConsoleMode")
)

// disableConsoleQuickEdit 关闭 Windows 控制台鼠标框选挂起（QuickEdit），
// 防止用户误点黑框窗口后标准输出缓冲区阻塞导致网页服务假死。
func disableConsoleQuickEdit() {
	handle, err := syscall.GetStdHandle(syscall.STD_INPUT_HANDLE)
	if err != nil || handle == 0 || handle == syscall.InvalidHandle {
		return
	}
	var mode uint32
	if err := syscall.GetConsoleMode(handle, &mode); err != nil {
		return
	}
	const (
		enableQuickEditMode = 0x0040
		enableExtendedFlags = 0x0080
	)
	if mode&enableQuickEditMode == 0 {
		return
	}
	newMode := (mode &^ enableQuickEditMode) | enableExtendedFlags
	_, _, _ = procSetConsoleMode.Call(uintptr(handle), uintptr(newMode))
	_ = unsafe.Sizeof(mode)
}
