package clientconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadEnvOverrides(t *testing.T) {
	env := map[string]string{
		"TFW_SERVER":    "https://connect.example.com/",
		"TFW_TOKEN":     "0123456789abcdef0123456789abcdef",
		"TFW_UI_LISTEN": "127.0.0.1:5555",
	}
	cfg, err := Load("", func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "https://connect.example.com" {
		t.Fatalf("server=%q", cfg.Server)
	}
	if cfg.UI.Listen != "127.0.0.1:5555" {
		t.Fatalf("ui=%q", cfg.UI.Listen)
	}
}

func TestLoadFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `server: https://connect.example.com
token: "0123456789abcdef0123456789abcdef"
tunnels:
  - { name: app, local: "http://localhost:3000" }
  - { name: api, local: "http://localhost:8080", auth: "u:p" }
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Tunnels) != 2 {
		t.Fatalf("tunnels=%d", len(cfg.Tunnels))
	}
	if _, _, ok := ParseAuth(cfg.Tunnels[1].Auth); !ok {
		t.Fatal("auth не разобрался")
	}
}

func TestValidateErrors(t *testing.T) {
	cfg := Default()
	if err := cfg.Validate(); err == nil {
		t.Fatal("ожидалась ошибка без токена")
	}
	cfg.Token = "0123456789abcdef0123456789abcdef"
	cfg.Tunnels = []Tunnel{{Name: "BAD", Local: "ftp://x"}}
	if err := cfg.Validate(); err == nil {
		t.Fatal("ожидалась ошибка для некорректного туннеля")
	}
}
