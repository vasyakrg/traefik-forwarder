// Package registry хранит активные туннели, имена и grace-период после обрыва.
package registry

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	// ErrInvalidName — имя не проходит валидацию.
	ErrInvalidName = errors.New("invalid_name")
	// ErrReserved — имя зарезервировано.
	ErrReserved = errors.New("name_reserved")
	// ErrTaken — имя занято другим владельцем (или активной сессией).
	ErrTaken = errors.New("name_taken")
	// ErrLimit — превышен лимит туннелей.
	ErrLimit = errors.New("limit")
	// ErrInvalidTarget — некорректный local/hostHeader/allowIPs.
	ErrInvalidTarget = errors.New("invalid_target")
)

var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)

// Opener открывает новый data-стрим к клиенту туннеля.
type Opener interface {
	OpenStream() (net.Conn, error)
	Close() error
}

// Options — параметры регистрации.
type Options struct {
	Owner         string
	Name          string
	Local         string
	HostHeader    string
	AuthUser      string
	AuthPass      string
	AllowIPs      []string
	ClientVersion string
	SessionID     string
	Opener        Opener
	MaxTunnels    int
}

// Tunnel — зарегистрированный туннель.
type Tunnel struct {
	Name          string
	Owner         string
	Local         string
	HostHeader    string
	AuthUser      string
	AuthPass      string
	Allow         []netip.Prefix
	ClientVersion string
	SessionID     string
	ConnectedAt   time.Time
	Opener        Opener
}

// Snapshot — снимок для API/UI.
type Snapshot struct {
	Name          string    `json:"name"`
	Owner         string    `json:"owner"`
	Local         string    `json:"local"`
	HostHeader    string    `json:"hostHeader"`
	ClientVersion string    `json:"clientVersion"`
	ConnectedAt   time.Time `json:"connectedAt"`
	InGrace       bool      `json:"inGrace"`
	Auth          bool      `json:"auth"`
	AllowIPs      []string  `json:"allowIPs,omitempty"`
}

// Config — настройки реестра.
type Config struct {
	Domain       string
	ReleaseGrace time.Duration
	MaxTunnels   int
	MaxPerOwner  int
	Reserved     []string
	Now          func() time.Time
	OnChange     func()
}

type entry struct {
	t    *Tunnel
	dead time.Time // ненулевое — grace после обрыва
}

// Registry — реестр туннелей.
type Registry struct {
	mu       sync.Mutex
	cfg      Config
	byName   map[string]*entry
	reserved map[string]struct{}
}

// New создаёт реестр.
func New(cfg Config) *Registry {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.MaxTunnels <= 0 {
		cfg.MaxTunnels = 100
	}
	if cfg.MaxPerOwner <= 0 {
		cfg.MaxPerOwner = 5
	}
	r := &Registry{
		cfg:      cfg,
		byName:   make(map[string]*entry),
		reserved: make(map[string]struct{}, len(cfg.Reserved)),
	}
	for _, n := range cfg.Reserved {
		r.reserved[n] = struct{}{}
	}
	return r
}

// ValidateName проверяет имя туннеля и полную длину хоста.
func (r *Registry) ValidateName(name string) error {
	if !nameRE.MatchString(name) {
		return ErrInvalidName
	}
	if _, ok := r.reserved[name]; ok {
		return ErrReserved
	}
	host := name + "." + r.cfg.Domain
	if len(host) > 253 {
		return ErrInvalidName
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 {
			return ErrInvalidName
		}
	}
	return nil
}

func validateTarget(local, hostHeader string, allow []string) ([]netip.Prefix, error) {
	u, err := url.Parse(local)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%w: local", ErrInvalidTarget)
	}
	switch hostHeader {
	case "", "local", "tunnel":
	default:
		if strings.ContainsAny(hostHeader, " \t\r\n/") || len(hostHeader) > 253 {
			return nil, fmt.Errorf("%w: hostHeader", ErrInvalidTarget)
		}
	}
	out := make([]netip.Prefix, 0, len(allow))
	for _, s := range allow {
		p, err := netip.ParsePrefix(strings.TrimSpace(s))
		if err != nil {
			return nil, fmt.Errorf("%w: allowIPs %q", ErrInvalidTarget, s)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// Reserve атомарно занимает имя и регистрирует туннель.
func (r *Registry) Reserve(o Options) (*Tunnel, error) {
	if err := r.ValidateName(o.Name); err != nil {
		return nil, err
	}
	allow, err := validateTarget(o.Local, o.HostHeader, o.AllowIPs)
	if err != nil {
		return nil, err
	}
	now := r.cfg.Now()

	r.mu.Lock()
	if e, ok := r.byName[o.Name]; ok {
		if e.t.Owner != o.Owner {
			r.mu.Unlock()
			return nil, ErrTaken
		}
		if e.dead.IsZero() && e.t.SessionID != o.SessionID {
			// Тот же владелец переподключается, старое соединение ещё не закрылось.
			e.t.Opener.Close()
		}
	} else {
		limit := o.MaxTunnels
		if limit <= 0 {
			limit = r.cfg.MaxPerOwner
		}
		active := 0
		ownerCount := 0
		for _, e := range r.byName {
			if !e.dead.IsZero() && !e.dead.After(now) {
				continue
			}
			active++
			if e.t.Owner == o.Owner {
				ownerCount++
			}
		}
		if active >= r.cfg.MaxTunnels || ownerCount >= limit {
			r.mu.Unlock()
			return nil, ErrLimit
		}
	}
	t := &Tunnel{
		Name: o.Name, Owner: o.Owner, Local: o.Local, HostHeader: o.HostHeader,
		AuthUser: o.AuthUser, AuthPass: o.AuthPass, Allow: allow,
		ClientVersion: o.ClientVersion, SessionID: o.SessionID,
		ConnectedAt: now, Opener: o.Opener,
	}
	r.byName[o.Name] = &entry{t: t}
	r.mu.Unlock()

	r.changed()
	return t, nil
}

// Release переводит туннель в grace (или удаляет, если grace == 0).
func (r *Registry) Release(name, sessionID string) {
	r.mu.Lock()
	e, ok := r.byName[name]
	if !ok || e.t.SessionID != sessionID {
		r.mu.Unlock()
		return
	}
	if r.cfg.ReleaseGrace <= 0 {
		delete(r.byName, name)
	} else {
		e.dead = r.cfg.Now().Add(r.cfg.ReleaseGrace)
	}
	r.mu.Unlock()
	r.changed()
}

// KickOwner отзывает все туннели владельца (удалённый/ротированный токен):
// записи удаляются без grace, соединения закрываются.
func (r *Registry) KickOwner(owner string) []string {
	var names []string
	var openers []Opener
	r.mu.Lock()
	for name, e := range r.byName {
		if e.t.Owner != owner {
			continue
		}
		names = append(names, name)
		if e.t.Opener != nil {
			openers = append(openers, e.t.Opener)
		}
		delete(r.byName, name)
	}
	r.mu.Unlock()
	for _, o := range openers {
		_ = o.Close()
	}
	sort.Strings(names)
	if len(names) > 0 {
		r.changed()
	}
	return names
}

// Expire удаляет имена с истёкшим grace и возвращает их.
func (r *Registry) Expire() []string {
	now := r.cfg.Now()
	var gone []string
	r.mu.Lock()
	for name, e := range r.byName {
		if !e.dead.IsZero() && !e.dead.After(now) {
			delete(r.byName, name)
			gone = append(gone, name)
		}
	}
	r.mu.Unlock()
	if len(gone) > 0 {
		r.changed()
	}
	sort.Strings(gone)
	return gone
}

// Get возвращает туннель по имени (включая grace).
func (r *Registry) Get(name string) *Tunnel {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.byName[name]; ok {
		return e.t
	}
	return nil
}

// Names возвращает имена, которые должны присутствовать в tunnels.yml.
func (r *Registry) Names() []string {
	r.mu.Lock()
	names := make([]string, 0, len(r.byName))
	now := r.cfg.Now()
	for name, e := range r.byName {
		if !e.dead.IsZero() && !e.dead.After(now) {
			continue
		}
		names = append(names, name)
	}
	r.mu.Unlock()
	sort.Strings(names)
	return names
}

// List возвращает снимки для API.
func (r *Registry) List() []Snapshot {
	r.mu.Lock()
	out := make([]Snapshot, 0, len(r.byName))
	now := r.cfg.Now()
	for _, e := range r.byName {
		if !e.dead.IsZero() && !e.dead.After(now) {
			continue
		}
		s := Snapshot{
			Name: e.t.Name, Owner: e.t.Owner, Local: e.t.Local, HostHeader: e.t.HostHeader,
			ClientVersion: e.t.ClientVersion, ConnectedAt: e.t.ConnectedAt,
			InGrace: !e.dead.IsZero(), Auth: e.t.AuthUser != "",
		}
		for _, p := range e.t.Allow {
			s.AllowIPs = append(s.AllowIPs, p.String())
		}
		out = append(out, s)
	}
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Count возвращает число записей (включая grace).
func (r *Registry) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.byName)
}

func (r *Registry) changed() {
	if r.cfg.OnChange != nil {
		r.cfg.OnChange()
	}
}
