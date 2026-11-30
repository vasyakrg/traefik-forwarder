package ui

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

// sessionEntry — одна авторизованная сессия админ-UI.
type sessionEntry struct {
	user    string
	csrf    string
	expires time.Time
}

// sessionStore хранит сессии в памяти процесса: перезапуск tfwd разлогинивает всех.
type sessionStore struct {
	mu  sync.Mutex
	m   map[string]sessionEntry
	ttl time.Duration
	max int
}

func newSessionStore(ttl time.Duration, max int) *sessionStore {
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	if max <= 0 {
		max = 1024
	}
	return &sessionStore{m: make(map[string]sessionEntry, 16), ttl: ttl, max: max}
}

// create выдаёт идентификатор сессии и CSRF-токен (по 32 случайных байта).
func (s *sessionStore) create(user string, now time.Time) (string, sessionEntry, error) {
	id, err := randomToken()
	if err != nil {
		return "", sessionEntry{}, err
	}
	csrf, err := randomToken()
	if err != nil {
		return "", sessionEntry{}, err
	}
	entry := sessionEntry{user: user, csrf: csrf, expires: now.Add(s.ttl)}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeLocked(now)
	if len(s.m) >= s.max {
		// Эвиктим сессию, которая истечёт раньше всех: так лимит памяти
		// не превращается в отказ в обслуживании для живых сессий.
		oldest, oldestExp := "", time.Time{}
		for k, v := range s.m {
			if oldest == "" || v.expires.Before(oldestExp) {
				oldest, oldestExp = k, v.expires
			}
		}
		delete(s.m, oldest)
	}
	s.m[id] = entry
	return id, entry, nil
}

func (s *sessionStore) lookup(id string, now time.Time) (sessionEntry, bool) {
	if id == "" {
		return sessionEntry{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[id]
	if !ok {
		return sessionEntry{}, false
	}
	if !now.Before(e.expires) {
		delete(s.m, id)
		return sessionEntry{}, false
	}
	return e, true
}

func (s *sessionStore) drop(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	delete(s.m, id)
	s.mu.Unlock()
}

// dropUser закрывает все сессии пользователя (удаление учётки).
func (s *sessionStore) dropUser(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for id, e := range s.m {
		if e.user == name {
			delete(s.m, id)
			n++
		}
	}
	return n
}

func (s *sessionStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.m)
}

func (s *sessionStore) purgeLocked(now time.Time) {
	for k, v := range s.m {
		if !now.Before(v.expires) {
			delete(s.m, k)
		}
	}
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// loginLimiter — per-IP лимит неудачных попыток входа, чтобы нельзя было
// перебирать пароль и коды 2FA. max <= 0 отключает лимит.
type loginLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	fails  map[string][]time.Time
}

func newLoginLimiter(perMinute int) *loginLimiter {
	return &loginLimiter{max: perMinute, window: time.Minute, fails: make(map[string][]time.Time)}
}

func (l *loginLimiter) allow(ip string, now time.Time) bool {
	if l.max <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-l.window)
	kept := l.fails[ip][:0]
	for _, t := range l.fails[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	l.fails[ip] = kept
	return len(kept) < l.max
}

func (l *loginLimiter) fail(ip string, now time.Time) {
	if l.max <= 0 {
		return
	}
	l.mu.Lock()
	l.fails[ip] = append(l.fails[ip], now)
	l.mu.Unlock()
}

func (l *loginLimiter) reset(ip string) {
	if l.max <= 0 {
		return
	}
	l.mu.Lock()
	delete(l.fails, ip)
	l.mu.Unlock()
}
