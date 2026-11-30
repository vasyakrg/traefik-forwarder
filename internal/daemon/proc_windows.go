//go:build windows

package daemon

import (
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

// stillActive — STILL_ACTIVE из winnt.h: GetExitCodeProcess возвращает его,
// пока процесс не завершился.
const stillActive = 259

// alive сообщает, существует ли процесс с таким pid: OpenProcess падает для
// мёртвого pid, а код выхода STILL_ACTIVE означает, что процесс ещё жив.
func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}

// detachAttr отвязывает фоновый процесс от консоли Windows.
func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
		HideWindow:    true,
	}
}

// terminate завершает процесс. SIGTERM в Windows нет, а DETACHED_PROCESS
// лишает консоли, поэтому CTRL_BREAK доставить некуда — TerminateProcess.
func terminate(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}
