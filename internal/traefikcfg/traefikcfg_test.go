package traefikcfg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestRender(t *testing.T) {
	data, err := Render("dev.example.com", []string{"demo", "api"}, "1.2.3", time.Unix(0, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.HasPrefix(text, "# СГЕНЕРИРОВАНО tfwd 1.2.3 в 1970-01-01T00:00:00Z") {
		t.Fatalf("шапка: %q", text[:80])
	}
	var doc struct {
		HTTP struct {
			Routers map[string]struct {
				Rule        string         `yaml:"rule"`
				EntryPoints []string       `yaml:"entryPoints"`
				Priority    int            `yaml:"priority"`
				Service     string         `yaml:"service"`
				TLS         map[string]any `yaml:"tls"`
			} `yaml:"routers"`
		} `yaml:"http"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse: %v\n%s", err, text)
	}
	if len(doc.HTTP.Routers) != 2 {
		t.Fatalf("routers=%d", len(doc.HTTP.Routers))
	}
	r, ok := doc.HTTP.Routers["tfw-tunnel-demo"]
	if !ok {
		t.Fatalf("нет роутера demo: %v", doc.HTTP.Routers)
	}
	wantRule := "HostRegexp(" + "\x60" + "^demo\\.dev\\.example\\.com$" + "\x60" + ")"
	if r.Rule != wantRule {
		t.Fatalf("rule=%q, want %q", r.Rule, wantRule)
	}
	if r.Service != "tfw-server@file" || r.Priority != 100 || len(r.EntryPoints) != 1 || r.EntryPoints[0] != "websecure" {
		t.Fatalf("router=%+v", r)
	}
	if r.TLS == nil {
		t.Fatal("tls должен быть {}")
	}
}

func TestRenderEmpty(t *testing.T) {
	data, err := Render("dev.example.com", nil, "dev", time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "routers") {
		t.Fatalf("пустой файл не должен содержать routers (Traefik его отвергает): %s", data)
	}
	if !strings.Contains(string(data), "Туннелей: 0") {
		t.Fatalf("ожидалась шапка с нулём туннелей: %s", data)
	}
}

func TestWriterAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tunnels.yml")
	w, err := NewWriter(path, "dev.example.com", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write([]string{"demo"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "tunnels.yml" {
			t.Fatalf("лишний файл: %s", e.Name())
		}
	}
	if err := w.Write(nil); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "routers") {
		t.Fatalf("после очистки не должно остаться routers: %s", data)
	}
	if _, lastErr := w.State(); lastErr != "" {
		t.Fatalf("lastErr=%q", lastErr)
	}
}

func TestWriterBasenameGuard(t *testing.T) {
	if _, err := NewWriter("/tmp/hosts.yml", "dev.example.com", "dev"); err == nil {
		t.Fatal("ожидалась ошибка для чужого имени файла")
	}
}
