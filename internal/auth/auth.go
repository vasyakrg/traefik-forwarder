// Package auth хранит токены клиентов и их владельцев.
package auth

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"

	"gopkg.in/yaml.v3"
)

// MinTokenLen — минимальная длина токена.
const MinTokenLen = 24

// Entry — запись файла токенов.
type Entry struct {
	Owner      string `yaml:"owner"`
	Token      string `yaml:"token"`
	MaxTunnels int    `yaml:"maxTunnels"`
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
	mu     sync.RWMutex
	byHash map[[32]byte]Identity
}

// NewStore проверяет записи и строит индекс по SHA-256.
func NewStore(entries []Entry) (*Store, error) {
	s := &Store{byHash: make(map[[32]byte]Identity, len(entries))}
	if err := s.Replace(entries); err != nil {
		return nil, err
	}
	return s, nil
}

// Replace атомарно заменяет набор токенов (SIGHUP).
func (s *Store) Replace(entries []Entry) error {
	if err := Validate(entries); err != nil {
		return err
	}
	next := make(map[[32]byte]Identity, len(entries))
	for _, e := range entries {
		next[sha256.Sum256([]byte(e.Token))] = Identity{Owner: e.Owner, MaxTunnels: e.MaxTunnels}
	}
	s.mu.Lock()
	s.byHash = next
	s.mu.Unlock()
	return nil
}

// Lookup ищет токен по хэшу; сам токен нигде не хранится.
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
