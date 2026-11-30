// Package auth хранит токены клиентов и их владельцев.
package auth

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// MinTokenLen — минимальная длина токена.
const MinTokenLen = 24

// ErrNoPath — у сохранения нет пути (токены пришли только из env).
var ErrNoPath = errors.New("auth: путь к файлу токенов не задан")

// ownerRE — допустимые имена владельцев при управлении из UI.
var ownerRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,30}[a-z0-9])?$`)

// Entry — запись файла токенов.
type Entry struct {
	Owner      string `yaml:"owner"`
	Token      string `yaml:"token"`
	MaxTunnels int    `yaml:"maxTunnels,omitempty"`
}

type file struct {
	Tokens []Entry `yaml:"tokens"`
}

// Identity — кто и с каким лимитом подключается.
type Identity struct {
	Owner      string
	MaxTunnels int
}

// Store — потокобезопасный набор токенов.
type Store struct {
	mu      sync.RWMutex
	byHash  map[[32]byte]Identity
	entries []Entry
}

// NewStore проверяет записи и строит индекс по SHA-256.
func NewStore(entries []Entry) (*Store, error) {
	s := &Store{byHash: make(map[[32]byte]Identity, len(entries))}
	if err := s.Replace(entries); err != nil {
		return nil, err
	}
	return s, nil
}

// Replace атомарно заменяет набор токенов (SIGHUP или правка из UI).
func (s *Store) Replace(entries []Entry) error {
	if err := Validate(entries); err != nil {
		return err
	}
	next := make(map[[32]byte]Identity, len(entries))
	sorted := make([]Entry, len(entries))
	copy(sorted, entries)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Owner < sorted[j].Owner })
	for _, e := range sorted {
		next[sha256.Sum256([]byte(e.Token))] = Identity{Owner: e.Owner, MaxTunnels: e.MaxTunnels}
	}
	s.mu.Lock()
	s.byHash = next
	s.entries = sorted
	s.mu.Unlock()
	return nil
}

// Entries возвращает копию записей (вместе с токенами — это внутренний API).
func (s *Store) Entries() []Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Entry, len(s.entries))
	copy(out, s.entries)
	return out
}

// Lookup ищет токен по хэшу; сам токен в индексе не хранится.
func (s *Store) Lookup(token string) (Identity, bool) {
	if token == "" {
		return Identity{}, false
	}
	h := sha256.Sum256([]byte(token))
	s.mu.RLock()
	id, ok := s.byHash[h]
	s.mu.RUnlock()
	return id, ok
}

// GenerateToken возвращает новый случайный токен (32 байта, hex).
func GenerateToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("auth: генерация токена: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// ValidateOwner проверяет имя владельца, вводимое в админ-UI.
func ValidateOwner(owner string) error {
	if !ownerRE.MatchString(owner) {
		return fmt.Errorf("auth: владелец %q: строчные латинские буквы, цифры, '.', '_', '-' (2..32)", owner)
	}
	return nil
}

// Validate проверяет записи: владелец, длина токена, дубликаты.
func Validate(entries []Entry) error {
	if len(entries) == 0 {
		return errors.New("auth: нет ни одного токена")
	}
	seenHash := map[[32]byte]string{}
	seenOwner := map[string]struct{}{}
	var errs []error
	for i, e := range entries {
		if e.Owner == "" {
			errs = append(errs, fmt.Errorf("auth: запись %d: пустой owner", i+1))
		}
		if len(e.Token) < MinTokenLen {
			errs = append(errs, fmt.Errorf("auth: owner %q: токен короче %d символов", e.Owner, MinTokenLen))
		}
		if e.MaxTunnels < 0 {
			errs = append(errs, fmt.Errorf("auth: owner %q: maxTunnels < 0", e.Owner))
		}
		h := sha256.Sum256([]byte(e.Token))
		if prev, ok := seenHash[h]; ok {
			errs = append(errs, fmt.Errorf("auth: токен повторяется у %q и %q", prev, e.Owner))
		}
		seenHash[h] = e.Owner
		if _, ok := seenOwner[e.Owner]; ok {
			errs = append(errs, fmt.Errorf("auth: owner %q указан дважды", e.Owner))
		}
		seenOwner[e.Owner] = struct{}{}
	}
	return errors.Join(errs...)
}

// Save атомарно пишет файл токенов (0600). Если переименование невозможно
// (bind-mount одиночного файла), пишет на месте.
func Save(path string, entries []Entry) error {
	if strings.TrimSpace(path) == "" {
		return ErrNoPath
	}
	if err := Validate(entries); err != nil {
		return err
	}
	sorted := make([]Entry, len(entries))
	copy(sorted, entries)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Owner < sorted[j].Owner })
	body, err := yaml.Marshal(file{Tokens: sorted})
	if err != nil {
		return fmt.Errorf("auth: сериализация: %w", err)
	}
	out := append([]byte("# Сгенерировано tfwd (админ-UI). Ручные правки тоже читаются по SIGHUP.\n"), body...)

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tfwd-tokens-*")
	if err != nil {
		// Каталог не доступен на запись — пишем поверх существующего файла.
		if werr := os.WriteFile(path, out, 0o600); werr != nil {
			return fmt.Errorf("auth: запись %s: %w", path, werr)
		}
		return nil
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("auth: права временного файла: %w", err)
	}
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		return fmt.Errorf("auth: запись %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("auth: fsync %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("auth: закрытие %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		// Bind-mount одиночного файла: переименовать поверх нельзя.
		if werr := os.WriteFile(path, out, 0o600); werr != nil {
			return fmt.Errorf("auth: запись %s: %w", path, werr)
		}
	}
	return nil
}

// Load читает YAML-файл токенов.
func Load(path string) ([]Entry, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("auth: чтение %s: %w", path, err)
	}
	var f file
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("auth: разбор %s: %w", path, err)
	}
	if err := Validate(f.Tokens); err != nil {
		return nil, err
	}
	sort.Slice(f.Tokens, func(i, j int) bool { return f.Tokens[i].Owner < f.Tokens[j].Owner })
	return f.Tokens, nil
}
