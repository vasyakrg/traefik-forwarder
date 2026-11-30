//go:build !windows

package daemon

import "syscall"

// alive сообщает, существует ли процесс с таким pid.
func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

// detachAttr отвязывает фоновый процесс от терминала (новая сессия).
func detachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// terminate просит процесс завершиться по-хорошему.
func terminate(pid int) error {
	return syscall.Kill(pid, syscall.SIGTERM)
}
