// Package clientconfig загружает конфигурацию клиента tfw.
package clientconfig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)

// Config — конфигурация клиента.
type Config struct {
	Server  string   `yaml:"server"`
	Token   string   `yaml:"token"`
	UI      UI       `yaml:"ui"`
	Tunnels []Tunnel `yaml:"tunnels"`
}

// UI — локальный HTTP-интерфейс.
type UI struct {
	Listen string `yaml:"listen"`
	Open   bool   `yaml:"open"`
}

// Tunnel — один публикуемый порт.
type Tunnel struct {
	Name       string   `yaml:"name"`
	Local      string   `yaml:"local"`
	HostHeader string   `yaml:"hostHeader"`
	Auth       string   `yaml:"auth"`
	AllowIPs   []string `yaml:"allowIPs"`
}

// Default — значения по умолчанию.
func Default() Config {
	return Config{
		Server: "",
		UI:     UI{Listen: "127.0.0.1:4040"},
	}
}

// DefaultPath — конфиг клиента по умолчанию: ~/.tfw/config.yaml.
func DefaultPath() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".tfw", "config.yaml")
	}
	return filepath.Join(".tfw", "config.yaml")
}

// ResolvePath выбирает путь к конфигу: --config, затем TFW_CONFIG,
// затем DefaultPath. Пустая строка не возвращается никогда.
func ResolvePath(explicit string, getenv func(string) string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	if v := strings.TrimSpace(getenv("TFW_CONFIG")); v != "" {
		return v
	}
	return DefaultPath()
}

// Load читает файл (если задан) и применяет env. Отсутствие файла по
// умолчанию — не ошибка: клиент работает на значениях Default().
func Load(path string, getenv func(string) string) (Config, error) {
	cfg := Default()
	if path != "" {
		data, err := os.ReadFile(path)
		switch {
		case err == nil:
			dec := yaml.NewDecoder(bytes.NewReader(data))
			dec.KnownFields(true)
			if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
				return cfg, fmt.Errorf("config: разбор %s: %w", path, err)
			}
		case errors.Is(err, fs.ErrNotExist) && path == DefaultPath():
			// Файла ещё нет — это нормальный первый запуск.
		default:
			return cfg, fmt.Errorf("config: чтение %s: %w", path, err)
		}
	}
	if v := getenv("TFW_SERVER"); v != "" {
		cfg.Server = v
	}
	if v := getenv("TFW_TOKEN"); v != "" {
		cfg.Token = v
	}
	if v := getenv("TFW_UI_LISTEN"); v != "" {
		cfg.UI.Listen = v
	}
	cfg.Server = strings.TrimRight(strings.TrimSpace(cfg.Server), "/")
	cfg.Token = strings.TrimSpace(cfg.Token)
	cfg.UI.Listen = strings.TrimSpace(cfg.UI.Listen)
	return cfg, cfg.Validate()
}

// Validate проверяет конфиг.
func (c *Config) Validate() error {
	var errs []error
	if c.Server == "" {
		errs = append(errs, errors.New("server: не задан (TFW_SERVER, --server-addr или server: в конфиге)"))
	} else if u, err := url.Parse(c.Server); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, fmt.Errorf("server: %q должен быть http(s)-URL", c.Server))
	}
	if c.Token == "" {
		errs = append(errs, errors.New("token: не задан (TFW_TOKEN или --token)"))
	}
	if c.UI.Listen != "" && !strings.Contains(c.UI.Listen, ":") {
		errs = append(errs, fmt.Errorf("ui.listen: %q должен быть host:port", c.UI.Listen))
	}
	for i, t := range c.Tunnels {
		if err := ValidateTunnel(t); err != nil {
			errs = append(errs, fmt.Errorf("tunnels[%d]: %w", i, err))
		}
	}
	return errors.Join(errs...)
}

// ValidateTunnel проверяет имя, local и auth одного туннеля.
func ValidateTunnel(t Tunnel) error {
	var errs []error
	if t.Name != "" && !nameRE.MatchString(t.Name) {
		errs = append(errs, fmt.Errorf("name: %q некорректно", t.Name))
	}
	if u, err := url.Parse(t.Local); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		errs = append(errs, fmt.Errorf("local: %q должен быть http(s)-URL", t.Local))
	}
	if t.Auth != "" {
		if _, _, ok := ParseAuth(t.Auth); !ok {
			errs = append(errs, errors.New("auth: ожидается user:pass"))
		}
	}
	return errors.Join(errs...)
}

// ParseAuth разбирает "user:pass".
func ParseAuth(s string) (user, pass string, ok bool) {
	user, pass, ok = strings.Cut(s, ":")
	if !ok || user == "" || pass == "" {
		return "", "", false
	}
	return user, pass, true
}
