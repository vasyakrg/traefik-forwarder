// Package config загружает конфигурацию сервера: YAML-файл + переопределения из env.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/vasyakrg/traefik-forwarder/internal/totp"
)

// Config — конфигурация tfwd.
type Config struct {
	Domain      string      `yaml:"domain"`
	PublicHosts PublicHosts `yaml:"publicHosts"`
	Listen      string      `yaml:"listen"`
	Routers     Routers     `yaml:"routers"`
	Registry    Registry    `yaml:"registry"`
	Auth        Auth        `yaml:"auth"`
	UI          UI          `yaml:"ui"`
	Limits      Limits      `yaml:"limits"`
	LogLevel    string      `yaml:"logLevel"`
	LogFormat   string      `yaml:"logFormat"`

	users []User
}

// PublicHosts — публичные хосты туннельного эндпоинта и админ-UI.
type PublicHosts struct {
	Connect string `yaml:"connect"`
	UI      string `yaml:"ui"`
}

// Routers — генерация динамических роутеров Traefik.
type Routers struct {
	File     string        `yaml:"file"`
	Debounce time.Duration `yaml:"debounce"`
}

// Registry — настройки реестра туннелей.
type Registry struct {
	ReleaseGrace time.Duration `yaml:"releaseGrace"`
	MaxTunnels   int           `yaml:"maxTunnels"`
	MaxPerOwner  int           `yaml:"maxPerOwner"`
	Reserved     []string      `yaml:"reservedNames"`
}

// Auth — токены клиентов.
type Auth struct {
	TokensFile        string `yaml:"tokensFile"`
	FailuresPerMinute int    `yaml:"failuresPerMinute"`
}

// UI — админ-интерфейс: форма входа, сессия в cookie и обязательный TOTP.
// Пользователи берутся из TFW_UI_USERS(_FILE) или ui.users.
type UI struct {
	Users            string        `yaml:"users"`
	UsersFile        string        `yaml:"usersFile"`
	Realm            string        `yaml:"realm"`
	RequireTwoFactor bool          `yaml:"requireTwoFactor"`
	SessionTTL       time.Duration `yaml:"sessionTtl"`
}

// Limits — лимиты памяти и HTTP.
type Limits struct {
	RequestLogPerTunnel int           `yaml:"requestLogPerTunnel"`
	RequestLogGlobal    int           `yaml:"requestLogGlobal"`
	EventsLog           int           `yaml:"eventsLog"`
	ControlQueue        int           `yaml:"controlQueue"`
	MaxHeaderBytes      int           `yaml:"maxHeaderBytes"`
	ReadHeaderTimeout   time.Duration `yaml:"readHeaderTimeout"`
	WSMessageMax        int           `yaml:"wsMessageMax"`
}

// User — учётка админ-UI: логин, пароль и секрет TOTP (base32).
type User struct {
	Name     string
	Password string
	TOTP     string
}

// Default возвращает конфигурацию по умолчанию.
func Default() Config {
	return Config{
		Listen: ":8080",
		Routers: Routers{
			File:     "/etc/traefik/dynamic/tunnels.yml",
			Debounce: 100 * time.Millisecond,
		},
		Registry: Registry{
			ReleaseGrace: 30 * time.Second,
			MaxTunnels:   100,
			MaxPerOwner:  5,
			Reserved:     []string{"connect", "tunnels", "ui", "admin", "api", "www", "traefik", "dev"},
		},
		Auth:     Auth{FailuresPerMinute: 10},
		UI:       UI{Realm: "tfw admin", RequireTwoFactor: true, SessionTTL: 12 * time.Hour},
		Limits:   Limits{RequestLogPerTunnel: 500, RequestLogGlobal: 5000, EventsLog: 200, ControlQueue: 256, MaxHeaderBytes: 1 << 20, ReadHeaderTimeout: 10 * time.Second, WSMessageMax: 64 << 10},
		LogLevel: "info", LogFormat: "json",
	}
}

// Load читает YAML (path может быть пустым), применяет env и валидирует.
func Load(path string, getenv func(string) string, readFile func(string) ([]byte, error)) (Config, error) {
	cfg := Default()
	if path != "" {
		data, err := readFile(path)
		if err != nil {
			return cfg, fmt.Errorf("config: чтение %s: %w", path, err)
		}
		dec := yaml.NewDecoder(bytes.NewReader(data))
		dec.KnownFields(true)
		if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
			return cfg, fmt.Errorf("config: разбор %s: %w", path, err)
		}
	}
	if err := applyEnv(&cfg, getenv, readFile); err != nil {
		return cfg, err
	}
	if err := cfg.Normalize(); err != nil {
		return cfg, err
	}
	return cfg, cfg.Validate()
}

func applyEnv(c *Config, getenv func(string) string, readFile func(string) ([]byte, error)) error {
	var errs []error
	str := func(key string, dst *string) {
		if v := getenv(key); v != "" {
			*dst = v
		}
	}
	dur := func(key string, dst *time.Duration) {
		if v := getenv(key); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil {
				errs = append(errs, fmt.Errorf("config: %s: %w", key, err))
				return
			}
			*dst = d
		}
	}
	str("TFW_DOMAIN", &c.Domain)
	str("TFW_CONNECT_HOST", &c.PublicHosts.Connect)
	str("TFW_UI_HOST", &c.PublicHosts.UI)
	str("TFW_LISTEN", &c.Listen)
	str("TFW_ROUTERS_FILE", &c.Routers.File)
	dur("TFW_DEBOUNCE", &c.Routers.Debounce)
	dur("TFW_RELEASE_GRACE", &c.Registry.ReleaseGrace)
	if v := getenv("TFW_MAX_TUNNELS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("config: TFW_MAX_TUNNELS: %w", err))
		} else {
			c.Registry.MaxTunnels = n
		}
	}
	if v := getenv("TFW_MAX_PER_OWNER"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("config: TFW_MAX_PER_OWNER: %w", err))
		} else {
			c.Registry.MaxPerOwner = n
		}
	}
	str("TFW_TOKENS_FILE", &c.Auth.TokensFile)
	str("TFW_UI_REALM", &c.UI.Realm)
	dur("TFW_UI_SESSION_TTL", &c.UI.SessionTTL)
	if v := getenv("TFW_UI_REQUIRE_2FA"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("config: TFW_UI_REQUIRE_2FA: %w", err))
		} else {
			c.UI.RequireTwoFactor = b
		}
	}
	if err := mergeSecret("TFW_UI_USERS", &c.UI.Users, getenv, readFile); err != nil {
		errs = append(errs, err)
	}
	if v := getenv("TFW_UI_USERS_FILE"); v != "" {
		// Путь нужен админ-UI, чтобы сохранять правки учёток.
		c.UI.UsersFile = strings.TrimSpace(v)
	}
	str("TFW_LOG_LEVEL", &c.LogLevel)
	str("TFW_LOG_FORMAT", &c.LogFormat)
	return errors.Join(errs...)
}

// mergeSecret читает NAME или NAME_FILE; одновременное задание — ошибка.
func mergeSecret(name string, dst *string, getenv func(string) string, readFile func(string) ([]byte, error)) error {
	direct, file := getenv(name), getenv(name+"_FILE")
	if direct != "" && file != "" {
		return fmt.Errorf("config: заданы и %s, и %s_FILE — оставьте что-то одно", name, name)
	}
	if file != "" {
		b, err := readFile(file)
		if err != nil {
			return fmt.Errorf("config: чтение %s_FILE: %w", name, err)
		}
		*dst = strings.TrimSpace(string(b))
		return nil
	}
	if direct != "" {
		*dst = direct
	}
	return nil
}

// Normalize приводит значения к каноническому виду.
func (c *Config) Normalize() error {
	c.Domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(c.Domain)), ".")
	c.PublicHosts.Connect = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(c.PublicHosts.Connect)), ".")
	c.PublicHosts.UI = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(c.PublicHosts.UI)), ".")
	c.Listen = strings.TrimSpace(c.Listen)
	c.Routers.File = strings.TrimSpace(c.Routers.File)
	c.Auth.TokensFile = strings.TrimSpace(c.Auth.TokensFile)
	c.UI.UsersFile = strings.TrimSpace(c.UI.UsersFile)
	c.LogLevel = strings.ToLower(strings.TrimSpace(c.LogLevel))
	c.LogFormat = strings.ToLower(strings.TrimSpace(c.LogFormat))
	if c.UI.Realm == "" {
		c.UI.Realm = "tfw admin"
	}
	seen := map[string]struct{}{}
	var reserved []string
	for _, n := range c.Registry.Reserved {
		n = strings.ToLower(strings.TrimSpace(n))
		if n == "" {
			continue
		}
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		reserved = append(reserved, n)
	}
	c.Registry.Reserved = reserved
	return nil
}

// ParseUsers разбирает "u1:p1,u2:p2".
func ParseUsers(s string) ([]User, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("ui: список пользователей пуст (TFW_UI_USERS)")
	}
	var out []User
	seen := map[string]struct{}{}
	for _, pair := range strings.Split(s, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		parts := strings.Split(pair, ":")
		if len(parts) != 2 && len(parts) != 3 {
			return nil, fmt.Errorf("ui: %q не в формате user:password[:totpSecret] (двоеточия в пароле запрещены)", pair)
		}
		name, pass := strings.TrimSpace(parts[0]), parts[1]
		var secret string
		if len(parts) == 3 {
			secret = totp.Normalize(parts[2])
			if secret != "" {
				if err := totp.CheckSecret(secret); err != nil {
					return nil, fmt.Errorf("ui: %q: %w", pair, err)
				}
			}
		}
		if name == "" || pass == "" {
			return nil, fmt.Errorf("ui: пустой логин или пароль в %q", pair)
		}
		if _, ok := seen[name]; ok {
			return nil, fmt.Errorf("ui: пользователь %q указан дважды", name)
		}
		seen[name] = struct{}{}
		out = append(out, User{Name: name, Password: pass, TOTP: secret})
	}
	if len(out) == 0 {
		return nil, errors.New("ui: нет ни одного пользователя")
	}
	return out, nil
}

// Users возвращает разобранных пользователей админ-UI.
func (c *Config) Users() []User { return c.users }

// Validate проверяет конфигурацию.
func (c *Config) Validate() error {
	var errs []error
	if !validHostname(c.Domain) {
		errs = append(errs, fmt.Errorf("domain: %q не является корректным доменом", c.Domain))
	}
	for _, h := range []struct{ name, val string }{
		{"publicHosts.connect", c.PublicHosts.Connect},
		{"publicHosts.ui", c.PublicHosts.UI},
	} {
		if !validHostname(h.val) {
			errs = append(errs, fmt.Errorf("%s: %q не является корректным хостом", h.name, h.val))
		} else if c.Domain != "" && !strings.HasSuffix(h.val, "."+c.Domain) {
			errs = append(errs, fmt.Errorf("%s: %q должен быть поддоменом %s", h.name, h.val, c.Domain))
		}
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		errs = append(errs, fmt.Errorf("listen: %q: %w", c.Listen, err))
	}
	if c.Routers.File == "" {
		errs = append(errs, errors.New("routers.file: не задан"))
	} else if filepath.Base(c.Routers.File) != "tunnels.yml" {
		errs = append(errs, fmt.Errorf("routers.file: ожидается имя tunnels.yml, получено %q", filepath.Base(c.Routers.File)))
	}
	if c.Routers.Debounce < 10*time.Millisecond {
		errs = append(errs, fmt.Errorf("routers.debounce: %s слишком мал (минимум 10ms)", c.Routers.Debounce))
	}
	if c.Registry.ReleaseGrace < 0 {
		errs = append(errs, errors.New("registry.releaseGrace: отрицательный"))
	}
	if c.Registry.MaxTunnels < 1 || c.Registry.MaxTunnels > 1000 {
		errs = append(errs, fmt.Errorf("registry.maxTunnels: %d вне диапазона 1..1000", c.Registry.MaxTunnels))
	}
	if c.Registry.MaxPerOwner < 1 || c.Registry.MaxPerOwner > c.Registry.MaxTunnels {
		errs = append(errs, fmt.Errorf("registry.maxPerOwner: %d вне диапазона 1..%d", c.Registry.MaxPerOwner, c.Registry.MaxTunnels))
	}
	for _, n := range c.Registry.Reserved {
		if !validLabel(n) {
			errs = append(errs, fmt.Errorf("registry.reservedNames: %q не является корректным именем", n))
		}
	}
	if c.Auth.TokensFile == "" {
		errs = append(errs, errors.New("auth.tokensFile: не задан"))
	}
	if c.Auth.FailuresPerMinute < 0 {
		errs = append(errs, errors.New("auth.failuresPerMinute: отрицательный"))
	}
	users, err := ParseUsers(c.UI.Users)
	if err != nil {
		errs = append(errs, err)
	} else {
		c.users = users
		if c.UI.RequireTwoFactor {
			for _, u := range users {
				if u.TOTP == "" {
					errs = append(errs, fmt.Errorf("ui: пользователь %q без 2FA — нужен %s:password:secret (секрет печатает 'tfwd totp')", u.Name, u.Name))
					continue
				}
				if err := totp.CheckSecret(u.TOTP); err != nil {
					errs = append(errs, fmt.Errorf("ui: пользователь %q: %w", u.Name, err))
				}
			}
		}
	}
	if c.UI.SessionTTL < time.Minute || c.UI.SessionTTL > 30*24*time.Hour {
		errs = append(errs, fmt.Errorf("ui.sessionTtl: %s вне диапазона 1m..720h", c.UI.SessionTTL))
	}
	if c.Limits.RequestLogPerTunnel < 1 || c.Limits.RequestLogGlobal < 1 || c.Limits.EventsLog < 1 {
		errs = append(errs, errors.New("limits: размеры журналов должны быть положительными"))
	}
	if c.Limits.ControlQueue < 1 {
		errs = append(errs, errors.New("limits.controlQueue: должен быть положительным"))
	}
	if c.Limits.MaxHeaderBytes < 1024 {
		errs = append(errs, errors.New("limits.maxHeaderBytes: слишком мал"))
	}
	if c.Limits.ReadHeaderTimeout <= 0 {
		errs = append(errs, errors.New("limits.readHeaderTimeout: должен быть положительным"))
	}
	if c.Limits.WSMessageMax < 1024 {
		errs = append(errs, errors.New("limits.wsMessageMax: слишком мал"))
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("logLevel: %q (debug|info|warn|error)", c.LogLevel))
	}
	switch c.LogFormat {
	case "json", "text":
	default:
		errs = append(errs, fmt.Errorf("logFormat: %q (json|text)", c.LogFormat))
	}
	return errors.Join(errs...)
}

func validHostname(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if !validLabel(label) {
			return false
		}
	}
	return true
}

func validLabel(l string) bool {
	if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}
	for _, r := range l {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
		default:
			return false
		}
	}
	return true
}

// ParseIPs — утилита для тестов и allowlist.
func ParseIPs(list []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, err
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// OSReadFile — os.ReadFile (для main).
var OSReadFile = os.ReadFile
