// Package daemon: pidfile, отсоединение от терминала и остановка по pid.
package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

// Info — содержимое pidfile.
type Info struct {
	PID       int    `json:"pid"`
	UI        string `json:"ui"`
	StartedAt string `json:"startedAt"`
}

// StateDir возвращает каталог состояния: §TFW_STATE_DIR, затем
// XDG_STATE_HOME/tfw, %LOCALAPPDATA%\tfw (Windows) или ~/.local/state/tfw.
func StateDir() (string, error) {
	if dir := os.Getenv("TFW_STATE_DIR"); dir != "" {
		return dir, os.MkdirAll(dir, 0o700)
	}
	if runtime.GOOS == "windows" {
		if base := os.Getenv("LOCALAPPDATA"); base != "" {
			dir := filepath.Join(base, "tfw")
			return dir, os.MkdirAll(dir, 0o700)
		}
	}
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	dir := filepath.Join(base, "tfw")
	return dir, os.MkdirAll(dir, 0o700)
}

// PidPath — путь к pidfile.
func PidPath() (string, error) {
	dir, err := StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "tfw.pid"), nil
}

// LogPath — путь к логу фонового процесса.
func LogPath() (string, error) {
	dir, err := StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "tfw.log"), nil
}

// WriteInfo атомарно пишет pidfile.
func WriteInfo(path string, info Info) error {
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadInfo читает pidfile.
func ReadInfo(path string) (Info, error) {
	var info Info
	data, err := os.ReadFile(path)
	if err != nil {
		return info, err
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return info, fmt.Errorf("pidfile: %w", err)
	}
	return info, nil
}

// Remove удаляет pidfile.
func Remove(path string) { _ = os.Remove(path) }

// Running проверяет, жив ли процесс.
func Running(pid int) bool {
	return alive(pid)
}

// Detach перезапускает текущий бинарь в фоне (setsid), лог — в logPath.
func Detach(args []string, logPath string) (int, error) {
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	cmd := exec.Command(exe, args...)
	cmd.Stdout = f
	cmd.Stderr = f
	cmd.Stdin = nil
	cmd.Env = append(os.Environ(), "TFW_DETACHED=1")
	cmd.SysProcAttr = detachAttr()
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	return cmd.Process.Pid, nil
}

// Stop просит процесс завершиться (SIGTERM на Unix, TerminateProcess на Windows) и ждёт.
func Stop(path string, timeout time.Duration) error {
	info, err := ReadInfo(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("tfw не запущен: pidfile не найден")
		}
		return err
	}
	if !Running(info.PID) {
		Remove(path)
		return fmt.Errorf("процесс %d уже не работает (pidfile удалён)", info.PID)
	}
	if err := terminate(info.PID); err != nil {
		return fmt.Errorf("остановка процесса %d: %w", info.PID, err)
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !Running(info.PID) {
			Remove(path)
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("процесс %d не завершился за %s", info.PID, timeout)
}

// FormatPID — утилита для сообщений.
func FormatPID(pid int) string { return strconv.Itoa(pid) }
