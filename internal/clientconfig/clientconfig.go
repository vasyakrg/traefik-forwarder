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
	"sort"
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
// затем DefaultPath. Если конфига по умолчанию нет, но рядом лежит
// config.yml, берётся он: люди сохраняют расширение по привычке.
// Пустая строка не возвращается никогда.
func ResolvePath(explicit string, getenv func(string) string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	if v := strings.TrimSpace(getenv("TFW_CONFIG")); v != "" {
		return v
	}
	def := DefaultPath()
	if _, err := os.Stat(def); err != nil {
		alt := strings.TrimSuffix(def, filepath.Ext(def)) + ".yml"
		if _, err := os.Stat(alt); err == nil {
			return alt
		}
	}
	return def
}

// Info — что реально лежит по пути конфига. Нужно, чтобы клиент мог
// объяснить человеку, где он искал файл и почему его не нашёл: на Windows
// блокнот любит сохранить config.yaml как config.yaml.txt.
type Info struct {
	Path   string
	Found  bool
	DirOK  bool
	Looked []string // посторонние файлы рядом, похожие на конфиг
	Cwd    []string // похожие файлы в текущем каталоге (редактор сохранил «сюда»)
}

// Inspect проверяет путь, не создавая и не меняя ничего.
func Inspect(path string) (info Info) {
	info = Info{Path: path}
	defer func() {
		if !info.Found {
			info.Cwd = siblingsInCwd()
		}
	}()
	if st, err := os.Stat(path); err == nil && !st.IsDir() {
		info.Found = true
		info.DirOK = true
		return info
	}
	dir := filepath.Dir(path)
	if st, err := os.Stat(dir); err == nil && st.IsDir() {
		info.DirOK = true
	} else {
		return info
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return info
	}
	base := filepath.Base(path)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if name == base {
			continue
		}
		if strings.HasPrefix(name, base) || strings.HasPrefix(name, "config.") {
			info.Looked = append(info.Looked, filepath.Join(dir, name))
		}
	}
	sort.Strings(info.Looked)
	return info
}

// siblingsInCwd — config.yaml/tfw.yaml рядом: частая история «сохранил не туда».
func siblingsInCwd() []string {
	wd, err := os.Getwd()
	if err != nil {
		return nil
	}
	var out []string
	for _, name := range []string{"config.yaml", "config.yml", "tfw.yaml", "tfw.yml"} {
		p := filepath.Join(wd, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			out = append(out, p)
		}
	}
	return out
}

// Describe — человеческое объяснение, что делать с конфигом.
func (i Info) Describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "конфиг: %s (%s)\n", i.Path, map[bool]string{true: "найден", false: "не найден"}[i.Found])
	if i.Found {
		return b.String()
	}
	if !i.DirOK {
		fmt.Fprintf(&b, "  каталога %s нет — клиент работает на значениях по умолчанию;\n", filepath.Dir(i.Path))
		b.WriteString("  создайте каталог и положите туда config.yaml либо задайте --config/TFW_CONFIG.\n")
		return b.String()
	}
	if len(i.Looked) == 0 {
		b.WriteString("  файла нет и рядом ничего похожего — задайте server/token флагами или создайте файл.\n")
		if len(i.Cwd) > 0 {
			fmt.Fprintf(&b, "  в текущем каталоге лежит %s — если это ваш конфиг, запустите: tfw --config %s\n", strings.Join(i.Cwd, ", "), i.Cwd[0])
		}
		return b.String()
	}
	fmt.Fprintf(&b, "  рядом лежат: %s\n", strings.Join(i.Looked, ", "))
	for _, p := range i.Looked {
		if strings.HasSuffix(strings.ToLower(p), ".txt") {
			fmt.Fprintf(&b, "  похоже, редактор дописал .txt: переименуйте %s в %s\n", p, i.Path)
			b.WriteString("  (в проводнике Windows включите «Расширения имён файлов», чтобы это увидеть).\n")
			return b.String()
		}
	}
	fmt.Fprintf(&b, "  перенесите нужный файл в %s\n", i.Path)
	return b.String()
}

// Load читает файл, применяет env и проверяет конфиг целиком.
// Отсутствие файла по умолчанию — не ошибка: клиент работает на Default().
func Load(path string, getenv func(string) string) (Config, error) {
	cfg, err := Read(path, getenv)
	if err != nil {
		return cfg, err
	}
	return cfg, cfg.Validate()
}

// Read — то же без проверки: сначала флаги командной строки (--token,
// --server), потом Validate. Иначе "tfw 3000 --token X" падал бы на
// валидации раньше, чем флаг успевал примениться.
func Read(path string, getenv func(string) string) (Config, error) {
	cfg := Default()
	if path != "" {
		data, err := os.ReadFile(path)
		switch {
		case err == nil:
			if enc := encodingProblem(data); enc != "" {
				return cfg, fmt.Errorf("config: %s сохранён в %s — пересохраните его в UTF-8", path, enc)
			}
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
	return cfg, nil
}

// encodingProblem распознаёт UTF-16: Windows-блокнот сохраняет так «Unicode»,
// и YAML-парсер отвечает невнятной ошибкой.
func encodingProblem(data []byte) string {
	if len(data) < 2 {
		return ""
	}
	switch {
	case data[0] == 0xFF && data[1] == 0xFE:
		return "UTF-16LE"
	case data[0] == 0xFE && data[1] == 0xFF:
		return "UTF-16BE"
	}
	if len(data) >= 4 && data[0] == 0 && data[1] == 0 && data[2] == 0xFE && data[3] == 0xFF {
		return "UTF-32BE"
	}
	return ""
}

// Validate проверяет конфиг.
func (c *Config) Validate() error {
	var errs []error
	if c.Server == "" {
		errs = append(errs, errors.New("server: не задан (TFW_SERVER, --server или server: в конфиге)"))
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
