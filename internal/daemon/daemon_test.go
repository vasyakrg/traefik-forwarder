package daemon

import (
	"path/filepath"
	"testing"
	"time"
)

func TestPidfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tfw.pid")
	if err := WriteInfo(path, Info{PID: 12345, UI: "127.0.0.1:4040", StartedAt: time.Now().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	info, err := ReadInfo(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.PID != 12345 || info.UI != "127.0.0.1:4040" {
		t.Fatalf("info=%+v", info)
	}
	if Running(12345) {
		t.Log("процесс 12345 существует — пропускаем проверку Running")
	}
	Remove(path)
	if _, err := ReadInfo(path); err == nil {
		t.Fatal("pidfile не удалён")
	}
}

func TestStopMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tfw.pid")
	if err := Stop(path, time.Second); err == nil {
		t.Fatal("ожидалась ошибка для отсутствующего pidfile")
	}
}
