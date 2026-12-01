// Package clientstate агрегирует состояние туннелей клиента для TUI и локального UI.
package clientstate

import (
	"sync"
	"time"

	"github.com/vasyakrg/traefik-forwarder/internal/protocol"
)

// Status — состояние туннеля.
type Status string

const (
	StatusConnecting   Status = "connecting"
	StatusConnected    Status = "connected"
	StatusReconnecting Status = "reconnecting"
	StatusDisabled     Status = "disabled"
	StatusError        Status = "error"
)

// Tunnel — снимок состояния одного туннеля.
type Tunnel struct {
	Name        string    `json:"name"`
	Local       string    `json:"local"`
	URL         string    `json:"url,omitempty"`
	Status      Status    `json:"status"`
	Error       string    `json:"error,omitempty"`
	LocalError  string    `json:"localError,omitempty"`
	ConnectedAt time.Time `json:"connectedAt,omitempty"`
	Stats       Stats     `json:"stats"`
}

// Stats — счётчики от сервера.
type Stats struct {
	Requests  uint64  `json:"requests"`
	Status2xx uint64  `json:"status2xx"`
	Status3xx uint64  `json:"status3xx"`
	Status4xx uint64  `json:"status4xx"`
	Status5xx uint64  `json:"status5xx"`
	BytesIn   int64   `json:"bytesIn"`
	BytesOut  int64   `json:"bytesOut"`
	RPS       float64 `json:"rps"`
	Dropped   uint64  `json:"dropped"`
	LastSeen  string  `json:"lastSeen,omitempty"`
}

// Event — событие клиента.
type Event struct {
	Seq     uint64 `json:"seq"`
	TS      string `json:"ts"`
	Kind    string `json:"kind"`
	Tunnel  string `json:"tunnel,omitempty"`
	Message string `json:"message,omitempty"`
}

type tunnelState struct {
	Tunnel
	requests []protocol.Message
}

// State — потокобезопасное состояние всех туннелей.
type State struct {
	mu       sync.Mutex
	order    []string
	tunnels  map[string]*tunnelState
	events   []Event
	nextEv   uint64
	perTun   int
	maxEvent int
}

// New создаёт состояние; perTunnel — сколько запросов хранить на туннель.
func New(perTunnel, maxEvents int) *State {
	if perTunnel < 1 {
		perTunnel = 200
	}
	if maxEvents < 1 {
		maxEvents = 200
	}
	return &State{tunnels: make(map[string]*tunnelState), perTun: perTunnel, maxEvent: maxEvents}
}

// AddTunnel регистрирует туннель до первого подключения.
func (s *State) AddTunnel(name, local string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tunnels[name]; ok {
		return
	}
	s.tunnels[name] = &tunnelState{Tunnel: Tunnel{Name: name, Local: local, Status: StatusConnecting}}
	s.order = append(s.order, name)
}

// RemoveTunnel убирает туннель из снимка.
func (s *State) RemoveTunnel(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tunnels[name]; !ok {
		return
	}
	delete(s.tunnels, name)
	for i, n := range s.order {
		if n == name {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
}

// SetStatus меняет состояние туннеля.
func (s *State) SetStatus(name string, status Status, errMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.tunnels[name]; ok {
		t.Status = status
		t.Error = errMsg
		if status == StatusConnected {
			t.ConnectedAt = time.Now()
		}
	}
}

// SetLocalError фиксирует, почему локальный сервис не отвечает.
// Пустая строка означает, что сервис снова доступен.
func (s *State) SetLocalError(name, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.tunnels[name]; ok {
		t.LocalError = msg
	}
}

// SetRegistered фиксирует выданный сервером URL.
func (s *State) SetRegistered(name, url string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.tunnels[name]; ok {
		t.URL = url
		t.Status = StatusConnected
		t.Error = ""
		t.ConnectedAt = time.Now()
	}
}

// SetStats применяет stats-сообщение.
func (s *State) SetStats(name string, m protocol.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.tunnels[name]; ok {
		t.Stats = Stats{
			Requests: m.Requests, Status2xx: m.Status2xx, Status3xx: m.Status3xx,
			Status4xx: m.Status4xx, Status5xx: m.Status5xx,
			BytesIn: m.BytesIn, BytesOut: m.BytesOut, RPS: m.RPS, Dropped: m.Dropped,
		}
	}
}

// AddRequest добавляет запись в кольцо туннеля.
func (s *State) AddRequest(name string, m protocol.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tunnels[name]
	if !ok {
		return
	}
	t.requests = append(t.requests, m)
	if len(t.requests) > s.perTun {
		t.requests = t.requests[len(t.requests)-s.perTun:]
	}
	t.Stats.LastSeen = m.TS
}

// AddEvent добавляет событие.
func (s *State) AddEvent(kind, tunnel, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextEv++
	s.events = append(s.events, Event{
		Seq: s.nextEv, TS: time.Now().UTC().Format(time.RFC3339), Kind: kind, Tunnel: tunnel, Message: msg,
	})
	if len(s.events) > s.maxEvent {
		s.events = s.events[len(s.events)-s.maxEvent:]
	}
}

// Snapshot возвращает туннели в порядке добавления.
func (s *State) Snapshot() []Tunnel {
	s.mu.Lock()
	out := make([]Tunnel, 0, len(s.order))
	for _, name := range s.order {
		if t, ok := s.tunnels[name]; ok {
			out = append(out, t.Tunnel)
		}
	}
	s.mu.Unlock()
	return out
}

// Get возвращает один туннель.
func (s *State) Get(name string) (Tunnel, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tunnels[name]
	if !ok {
		return Tunnel{}, false
	}
	return t.Tunnel, true
}

// Requests возвращает записи туннеля новее since (новые первыми).
func (s *State) Requests(name string, since uint64, limit int) []protocol.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tunnels[name]
	if !ok {
		return nil
	}
	out := make([]protocol.Message, 0, len(t.requests))
	for i := len(t.requests) - 1; i >= 0; i-- {
		m := t.requests[i]
		if m.Seq <= since {
			continue
		}
		out = append(out, m)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// Events возвращает события новее since (новые первыми).
func (s *State) Events(since uint64, limit int) []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Event, 0, len(s.events))
	for i := len(s.events) - 1; i >= 0; i-- {
		e := s.events[i]
		if e.Seq <= since {
			continue
		}
		out = append(out, e)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}
