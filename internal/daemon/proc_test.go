package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestAlive(t *testing.T) {
	if !alive(os.Getpid()) {
		t.Fatal("текущий процесс должен быть жив")
	}
	if alive(0) || alive(-1) {
		t.Fatal("некорректный pid не может быть живым")
	}
	if alive(1 << 30) {
		t.Fatal("заведомо несуществующий pid не должен быть живым")
	}
}

// TestStopTerminatesChild проверяет полный путь: pidfile -> terminate -> ожидание.
func TestStopTerminatesChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("на Windows у Stop другая реализация — проверяется вручную")
	}
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatalf("не удалось запустить sleep: %v", err)
	}
	pid := cmd.Process.Pid
	// Переиспользуем процесс сразу: иначе он останется зомби, и alive(pid)
	// продолжит возвращать true (в реальности stop и daemon — разные процессы).
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	path := filepath.Join(t.TempDir(), "tfw.pid")
	if err := WriteInfo(path, Info{PID: pid}); err != nil {
		t.Fatal(err)
	}
	if !Running(pid) {
		t.Fatal("запущенный процесс должен считаться живым")
	}
	if err := Stop(path, 5*time.Second); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("pidfile должен быть удалён после остановки")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("процесс не был переиспользован после остановки")
	}
}
