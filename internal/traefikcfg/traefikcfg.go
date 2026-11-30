// Package traefikcfg рендерит динамические роутеры Traefik в tunnels.yml.
package traefikcfg

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// FileName — единственное допустимое имя файла: остальные защищены от перезаписи.
const FileName = "tunnels.yml"

const routerPrefix = "tfw-tunnel-"

type router struct {
	Rule        string         `yaml:"rule"`
	EntryPoints []string       `yaml:"entryPoints"`
	Priority    int            `yaml:"priority"`
	Service     string         `yaml:"service"`
	TLS         map[string]any `yaml:"tls"`
}

type httpConfig struct {
	Routers map[string]router `yaml:"routers"`
}

type document struct {
	HTTP httpConfig `yaml:"http"`
}

// Render собирает tunnels.yml. now нужен только для шапки (детерминизм в тестах).
func Render(domain string, names []string, version string, now time.Time) ([]byte, error) {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)

	doc := document{HTTP: httpConfig{Routers: make(map[string]router, len(sorted))}}
	quotedDomain := regexp.QuoteMeta(domain)
	for _, name := range sorted {
		doc.HTTP.Routers[routerPrefix+name] = router{
			Rule:        fmt.Sprintf("HostRegexp(`^%s\\.%s$`)", regexp.QuoteMeta(name), quotedDomain),
			EntryPoints: []string{"websecure"},
			Priority:    100,
			Service:     "tfw-server@file",
			TLS:         map[string]any{},
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# СГЕНЕРИРОВАНО tfwd %s в %s. Не редактировать: файл перезаписывается.\n", version, now.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "# Туннелей: %d. Управление — через tfw/tfwd, не вручную.\n", len(sorted))

	// Пустую конфигурацию Traefik не принимает: "http cannot be a standalone
	// element", "routers cannot be a standalone element" (file provider, v3.x).
	// Поэтому при отсутствии туннелей файл остаётся только с шапкой.
	if len(sorted) == 0 {
		return []byte(b.String()), nil
	}

	body, err := yaml.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("traefikcfg: маршалинг: %w", err)
	}
	b.Write(body)
	return []byte(b.String()), nil
}

// Writer атомарно пишет tunnels.yml и помнит последнее состояние.
type Writer struct {
	path    string
	domain  string
	version string
	now     func() time.Time

	mu        sync.Mutex
	lastWrite time.Time
	lastErr   string
}

// NewWriter создаёт писатель. path обязан заканчиваться на tunnels.yml.
func NewWriter(path, domain, version string) (*Writer, error) {
	if filepath.Base(path) != FileName {
		return nil, fmt.Errorf("traefikcfg: ожидается %s, получено %q", FileName, filepath.Base(path))
	}
	return &Writer{path: path, domain: domain, version: version, now: time.Now}, nil
}

// Write рендерит и атомарно заменяет файл.
func (w *Writer) Write(names []string) error {
	data, err := Render(w.domain, names, w.version, w.now())
	if err != nil {
		w.record(err)
		return err
	}
	if err := writeAtomic(w.path, data); err != nil {
		w.record(err)
		return err
	}
	w.record(nil)
	return nil
}

func (w *Writer) record(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err == nil {
		w.lastWrite = w.now()
		w.lastErr = ""
		return
	}
	w.lastErr = err.Error()
}

// State возвращает время последней успешной записи и последнюю ошибку.
func (w *Writer) State() (time.Time, string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastWrite, w.lastErr
}

// Path — путь файла.
func (w *Writer) Path() string { return w.path }

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	// Временный файл намеренно без .yml: file provider Traefik не должен его читать.
	tmp := filepath.Join(dir, "."+strings.TrimSuffix(FileName, ".yml")+".tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("traefikcfg: запись %s: %w", tmp, err)
	}
	f, err := os.Open(tmp)
	if err != nil {
		return fmt.Errorf("traefikcfg: открытие %s: %w", tmp, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("traefikcfg: fsync %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("traefikcfg: закрытие %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("traefikcfg: rename %s: %w", path, err)
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// ErrNoDir — каталог для tunnels.yml не существует.
var ErrNoDir = errors.New("traefikcfg: каталог не существует")
