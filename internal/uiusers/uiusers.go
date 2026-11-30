// Package uiusers хранит учётки админ-UI: логин, пароль и секрет TOTP.
//
// Формат файла совпадает с TFW_UI_USERS: одна строка
// "user:password:totp,user2:password2:totp2". Пустой путь означает, что
// список задан только через env, и изменения запрещены (ErrReadOnly).
package uiusers

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/vasyakrg/traefik-forwarder/internal/totp"
)

var (
	// ErrReadOnly — список пользователей нельзя сохранить.
	ErrReadOnly = errors.New("uiusers: список пользователей задан без файла — изменения недоступны")
	// ErrNotFound — пользователь не найден.
	ErrNotFound = errors.New("uiusers: пользователь не найден")
	// ErrExists — пользователь уже есть.
	ErrExists = errors.New("uiusers: пользователь уже существует")
	// ErrLastUser — нельзя удалить последнего пользователя.
	ErrLastUser = errors.New("uiusers: нельзя удалить последнего пользователя админки")
)

var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,30}[a-z0-9])?$`)

// Entry — учётка админ-UI.
type Entry struct {
	Name     string
	Password string
	TOTP     string
}

// Store — потокобезопасный набор учёток с записью на диск.
type Store struct {
	mu      sync.RWMutex
	path    string
	entries []Entry
}

// New создаёт хранилище. path == "" делает его read-only.
func New(entries []Entry, path string) *Store {
	s := &Store{path: strings.TrimSpace(path)}
	for _, e := range entries {
		s.entries = append(s.entries, Entry{Name: e.Name, Password: e.Password, TOTP: e.TOTP})
	}
	sort.Slice(s.entries, func(i, j int) bool { return s.entries[i].Name < s.entries[j].Name })
	return s
}

// Path — файл, в который сохраняется список ("" если read-only).
func (s *Store) Path() string { return s.path }

// ReadOnly — можно ли менять список.
func (s *Store) ReadOnly() bool { return s.path == "" }

// List возвращает копию учёток.
func (s *Store) List() []Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Entry, len(s.entries))
	copy(out, s.entries)
	return out
}

// Lookup ищет учётку по логину.
func (s *Store) Lookup(name string) (Entry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.entries {
		if e.Name == name {
			return e, true
		}
	}
	return Entry{}, false
}

// Create добавляет пользователя и генерирует ему секрет TOTP.
func (s *Store) Create(name, password string) (Entry, error) {
	if err := ValidateName(name); err != nil {
		return Entry{}, err
	}
	if err := ValidatePassword(password); err != nil {
		return Entry{}, err
	}
	if s.ReadOnly() {
		return Entry{}, ErrReadOnly
	}
	secret, err := totp.GenerateSecret()
	if err != nil {
		return Entry{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.findLocked(name); ok {
		return Entry{}, ErrExists
	}
	entry := Entry{Name: name, Password: password, TOTP: secret}
	s.entries = append(s.entries, entry)
	sort.Slice(s.entries, func(i, j int) bool { return s.entries[i].Name < s.entries[j].Name })
	if err := s.persistLocked(); err != nil {
		s.entries = removeEntry(s.entries, name)
		return Entry{}, err
	}
	return entry, nil
}

// SetPassword меняет пароль пользователя.
func (s *Store) SetPassword(name, password string) error {
	if err := ValidatePassword(password); err != nil {
		return err
	}
	if s.ReadOnly() {
		return ErrReadOnly
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i, ok := s.findLocked(name)
	if !ok {
		return ErrNotFound
	}
	prev := s.entries[i].Password
	s.entries[i].Password = password
	if err := s.persistLocked(); err != nil {
		s.entries[i].Password = prev
		return err
	}
	return nil
}

// ResetTOTP выпускает новый секрет и возвращает его.
func (s *Store) ResetTOTP(name string) (Entry, error) {
	if s.ReadOnly() {
		return Entry{}, ErrReadOnly
	}
	secret, err := totp.GenerateSecret()
	if err != nil {
		return Entry{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i, ok := s.findLocked(name)
	if !ok {
		return Entry{}, ErrNotFound
	}
	prev := s.entries[i].TOTP
	s.entries[i].TOTP = secret
	if err := s.persistLocked(); err != nil {
		s.entries[i].TOTP = prev
		return Entry{}, err
	}
	return s.entries[i], nil
}

// Delete удаляет пользователя; последнего удалить нельзя.
func (s *Store) Delete(name string) error {
	if s.ReadOnly() {
		return ErrReadOnly
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i, ok := s.findLocked(name)
	if !ok {
		return ErrNotFound
	}
	if len(s.entries) == 1 {
		return ErrLastUser
	}
	prev := s.entries
	next := make([]Entry, 0, len(s.entries)-1)
	next = append(next, s.entries[:i]...)
	next = append(next, s.entries[i+1:]...)
	s.entries = next
	if err := s.persistLocked(); err != nil {
		s.entries = prev
		return err
	}
	return nil
}

// ValidateName проверяет логин, вводимый в админ-UI.
func ValidateName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("uiusers: логин %q: строчные латинские буквы, цифры, '.', '_', '-' (2..32)", name)
	}
	return nil
}

// ValidatePassword проверяет пароль: формат файла не терпит ':' и ','.
func ValidatePassword(password string) error {
	switch {
	case password == "":
		return errors.New("uiusers: пустой пароль")
	case len(password) < 8:
		return errors.New("uiusers: пароль короче 8 символов")
	case len(password) > 128:
		return errors.New("uiusers: пароль длиннее 128 символов")
	case strings.ContainsAny(password, ":,\r\n"):
		return errors.New("uiusers: в пароле нельзя использовать ':', ',' и перевод строки")
	}
	return nil
}

func (s *Store) findLocked(name string) (int, bool) {
	for i, e := range s.entries {
		if e.Name == name {
			return i, true
		}
	}
	return 0, false
}

// persistLocked пишет файл атомарно; при bind-mount одиночного файла —
// на месте. Вызывается под s.mu.
func (s *Store) persistLocked() error {
	if s.path == "" {
		return ErrReadOnly
	}
	parts := make([]string, 0, len(s.entries))
	for _, e := range s.entries {
		parts = append(parts, e.Name+":"+e.Password+":"+e.TOTP)
	}
	out := []byte(strings.Join(parts, ",") + "\n")

	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".tfwd-users-*")
	if err != nil {
		// Каталог не доступен на запись — пишем поверх существующего файла.
		if werr := os.WriteFile(s.path, out, 0o600); werr != nil {
			return fmt.Errorf("uiusers: запись %s: %w", s.path, werr)
		}
		return nil
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("uiusers: права временного файла: %w", err)
	}
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		return fmt.Errorf("uiusers: запись %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("uiusers: fsync %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("uiusers: закрытие %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		if werr := os.WriteFile(s.path, out, 0o600); werr != nil {
			return fmt.Errorf("uiusers: запись %s: %w", s.path, werr)
		}
	}
	return nil
}

func removeEntry(entries []Entry, name string) []Entry {
	out := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if e.Name != name {
			out = append(out, e)
		}
	}
	return out
}

// Replace заменяет список в памяти (перечитывание файла по SIGHUP).
// На диск ничего не пишет: источник — тот же файл.
func (s *Store) Replace(entries []Entry) error {
	seen := map[string]struct{}{}
	next := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if err := ValidateName(e.Name); err != nil {
			return err
		}
		if err := ValidatePassword(e.Password); err != nil {
			return err
		}
		if e.TOTP != "" {
			if err := totp.CheckSecret(e.TOTP); err != nil {
				return err
			}
		}
		if _, ok := seen[e.Name]; ok {
			return fmt.Errorf("uiusers: пользователь %q указан дважды", e.Name)
		}
		seen[e.Name] = struct{}{}
		next = append(next, e)
	}
	if len(next) == 0 {
		return errors.New("uiusers: пустой список пользователей")
	}
	sort.Slice(next, func(i, j int) bool { return next[i].Name < next[j].Name })
	s.mu.Lock()
	s.entries = next
	s.mu.Unlock()
	return nil
}
