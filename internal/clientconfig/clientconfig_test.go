package clientconfig

import (
	"os"
	"path/filepath"
	"strings"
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
func TestDefaultAndResolvePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	def := filepath.Join(home, ".tfw", "config.yaml")

	if got := DefaultPath(); got != def {
		t.Fatalf("DefaultPath=%q, ожидался %q", got, def)
	}
	if got := ResolvePath("", func(string) string { return "" }); got != def {
		t.Fatalf("без флага и env: %q", got)
	}
	env := func(k string) string {
		if k == "TFW_CONFIG" {
			return " /etc/tfw/client.yaml "
		}
		return ""
	}
	if got := ResolvePath("", env); got != "/etc/tfw/client.yaml" {
		t.Fatalf("TFW_CONFIG: %q", got)
	}
	if got := ResolvePath("/tmp/flag.yaml", env); got != "/tmp/flag.yaml" {
		t.Fatalf("флаг должен победить env: %q", got)
	}
}

func TestLoadMissingDefaultIsOK(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	env := map[string]string{
		"TFW_SERVER": "https://connect.example.com",
		"TFW_TOKEN":  "0123456789abcdef0123456789abcdef",
	}
	cfg, err := Load(DefaultPath(), func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("отсутствие конфига по умолчанию не должно быть ошибкой: %v", err)
	}
	if cfg.UI.Listen != Default().UI.Listen {
		t.Fatalf("значения по умолчанию потерялись: %+v", cfg)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "nope.yaml"), func(string) string { return "" }); err == nil {
		t.Fatal("явно указанный несуществующий файл должен быть ошибкой")
	}
}
func TestInspectMissingWithTxtSibling(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path+".txt", []byte("server: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	info := Inspect(path)
	if info.Found {
		t.Fatal("файла нет, Found должен быть false")
	}
	if len(info.Looked) != 1 || !strings.HasSuffix(info.Looked[0], "config.yaml.txt") {
		t.Fatalf("Looked=%v", info.Looked)
	}
	desc := info.Describe()
	if !strings.Contains(desc, "не найден") || !strings.Contains(desc, ".txt") || !strings.Contains(desc, path) {
		t.Fatalf("описание не объясняет причину:\n%s", desc)
	}
}

func TestInspectMissingDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.yaml")
	desc := Inspect(path).Describe()
	if !strings.Contains(desc, "нет") {
		t.Fatalf("описание=%q", desc)
	}
}

func TestResolvePathPrefersYmlFallback(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".tfw")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	yml := filepath.Join(dir, "config.yml")
	if err := os.WriteFile(yml, []byte("server: https://connect.example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ResolvePath("", func(string) string { return "" }); got != yml {
		t.Fatalf("ResolvePath=%q, ожидался %q", got, yml)
	}
	cfg, err := Load(ResolvePath("", func(string) string { return "" }), func(string) string { return "" })
	if err == nil {
		t.Fatalf("без токена должна быть ошибка, получили %+v", cfg)
	}
	if cfg.Server != "https://connect.example.com" {
		t.Fatalf("server=%q", cfg.Server)
	}
}

func TestLoadUTF16Config(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	body := []byte{0xFF, 0xFE, 's', 0, 'e', 0}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path, func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "UTF-16") {
		t.Fatalf("ожидалась подсказка про UTF-16, получили %v", err)
	}
}

func TestServerAndTokenAreEnough(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := "server: https://connect.dev.example.com\ntoken: \"abc\"\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("server+token должны быть достаточны: %v", err)
	}
	if cfg.UI.Listen != Default().UI.Listen {
		t.Fatalf("ui.listen=%q, ожидался дефолт", cfg.UI.Listen)
	}
	if len(cfg.Tunnels) != 0 {
		t.Fatalf("tunnels=%v", cfg.Tunnels)
	}
}
func TestReadBeforeValidate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("ui: { listen: \"\" }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Read(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("Read не должен проверять обязательные поля: %v", err)
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("без server/token Validate должна ругаться")
	}
	// ровно то, что делает main: сначала флаги, потом проверка
	cfg.Server = "https://connect.example.com"
	cfg.Token = "t"
	cfg.UI.Listen = Default().UI.Listen
	if err := cfg.Validate(); err != nil {
		t.Fatalf("после подстановки флагов конфиг должен быть валиден: %v", err)
	}
}
