// Package recorder хранит журнал запросов, события и агрегированную статистику.
package recorder

import (
	"math"
	"sort"
	"sync"
	"time"
)

// Record — одна запись о запросе.
type Record struct {
	Seq       uint64  `json:"seq"`
	TS        string  `json:"ts"`
	Tunnel    string  `json:"tunnel,omitempty"`
	Host      string  `json:"host"`
	Method    string  `json:"method"`
	Path      string  `json:"path"`
	Status    int     `json:"status"`
	DurMs     float64 `json:"durMs"`
	ReqBytes  int64   `json:"reqBytes"`
	RespBytes int64   `json:"respBytes"`
	ClientIP  string  `json:"ip,omitempty"`
	UserAgent string  `json:"ua,omitempty"`
	Err       string  `json:"err,omitempty"`
}

// Event — событие жизненного цикла.
type Event struct {
	Seq     uint64 `json:"seq"`
	TS      string `json:"ts"`
	Kind    string `json:"kind"`
	Tunnel  string `json:"tunnel,omitempty"`
	Owner   string `json:"owner,omitempty"`
	Message string `json:"message,omitempty"`
}

// Counters — счётчики без перцентилей.
type Counters struct {
	Requests  uint64
	Status2xx uint64
	Status3xx uint64
	Status4xx uint64
	Status5xx uint64
	BytesIn   int64
	BytesOut  int64
	DurSumMs  float64
	First     time.Time
	Last      time.Time
}

// Add учитывает запись.
func (c *Counters) Add(r Record, at time.Time) {
	c.Requests++
	switch {
	case r.Status >= 500:
		c.Status5xx++
	case r.Status >= 400:
		c.Status4xx++
	case r.Status >= 300:
		c.Status3xx++
	case r.Status >= 200:
		c.Status2xx++
	}
	c.BytesIn += r.ReqBytes
	c.BytesOut += r.RespBytes
	c.DurSumMs += r.DurMs
	if c.First.IsZero() {
		c.First = at
	}
	c.Last = at
}

// Stats — снимок статистики для API.
type Stats struct {
	Requests  uint64  `json:"requests"`
	Status2xx uint64  `json:"status2xx"`
	Status3xx uint64  `json:"status3xx"`
	Status4xx uint64  `json:"status4xx"`
	Status5xx uint64  `json:"status5xx"`
	BytesIn   int64   `json:"bytesIn"`
	BytesOut  int64   `json:"bytesOut"`
	AvgMs     float64 `json:"avgMs"`
	P95Ms     float64 `json:"p95Ms"`
	RPS       float64 `json:"rps"`
	FirstSeen string  `json:"firstSeen,omitempty"`
	LastSeen  string  `json:"lastSeen,omitempty"`
}

type ring[T any] struct {
	buf  []T
	next int
	n    int
}

func newRing[T any](capacity int) *ring[T] {
	if capacity < 1 {
		capacity = 1
	}
	return &ring[T]{buf: make([]T, capacity)}
}

func (r *ring[T]) push(v T) {
	r.buf[r.next] = v
	r.next = (r.next + 1) % len(r.buf)
	if r.n < len(r.buf) {
		r.n++
	}
}

// newest первым.
func (r *ring[T]) newest() []T {
	out := make([]T, 0, r.n)
	for i := 0; i < r.n; i++ {
		idx := (r.next - 1 - i + len(r.buf)) % len(r.buf)
		out = append(out, r.buf[idx])
	}
	return out
}

type tunnelLog struct {
	counters Counters
	durs     *ring[float64]
	records  *ring[Record]
}

// Log — общий журнал: глобальные записи, записи по туннелям и события.
type Log struct {
	mu       sync.Mutex
	seq      uint64
	eventSeq uint64
	global   *ring[Record]
	events   *ring[Event]
	tunnels  map[string]*tunnelLog
	perTun   int
}

// New создаёт журнал.
func New(perTunnel, global, events int) *Log {
	return &Log{
		global:  newRing[Record](global),
		events:  newRing[Event](events),
		tunnels: make(map[string]*tunnelLog),
		perTun:  perTunnel,
	}
}

// Add записывает запрос и возвращает его с проставленным seq/ts.
func (l *Log) Add(r Record) Record {
	at := time.Now()
	l.mu.Lock()
	l.seq++
	r.Seq = l.seq
	if r.TS == "" {
		r.TS = at.UTC().Format(time.RFC3339Nano)
	}
	l.global.push(r)
	tl := l.tunnelLocked(r.Tunnel)
	tl.counters.Add(r, at)
	tl.durs.push(r.DurMs)
	tl.records.push(r)
	l.mu.Unlock()
	return r
}

// AddEvent записывает событие.
func (l *Log) AddEvent(e Event) {
	at := time.Now()
	l.mu.Lock()
	l.eventSeq++
	e.Seq = l.eventSeq
	if e.TS == "" {
		e.TS = at.UTC().Format(time.RFC3339Nano)
	}
	l.events.push(e)
	l.mu.Unlock()
}

func (l *Log) tunnelLocked(name string) *tunnelLog {
	tl, ok := l.tunnels[name]
	if !ok {
		tl = &tunnelLog{
			durs:    newRing[float64](l.perTun),
			records: newRing[Record](l.perTun),
		}
		l.tunnels[name] = tl
	}
	return tl
}

// DropTunnel забывает статистику удалённого туннеля.
func (l *Log) DropTunnel(name string) {
	l.mu.Lock()
	delete(l.tunnels, name)
	l.mu.Unlock()
}

// TunnelStats возвращает статистику туннеля.
func (l *Log) TunnelStats(name string) Stats {
	l.mu.Lock()
	tl, ok := l.tunnels[name]
	if !ok {
		l.mu.Unlock()
		return Stats{}
	}
	st := buildStats(tl.counters, tl.durs.newest())
	l.mu.Unlock()
	return st
}

// GlobalStats — агрегат по всем запросам.
func (l *Log) GlobalStats() Stats {
	l.mu.Lock()
	var c Counters
	var durs []float64
	for _, tl := range l.tunnels {
		c.Requests += tl.counters.Requests
		c.Status2xx += tl.counters.Status2xx
		c.Status3xx += tl.counters.Status3xx
		c.Status4xx += tl.counters.Status4xx
		c.Status5xx += tl.counters.Status5xx
		c.BytesIn += tl.counters.BytesIn
		c.BytesOut += tl.counters.BytesOut
		c.DurSumMs += tl.counters.DurSumMs
		if c.First.IsZero() || (!tl.counters.First.IsZero() && tl.counters.First.Before(c.First)) {
			c.First = tl.counters.First
		}
		if tl.counters.Last.After(c.Last) {
			c.Last = tl.counters.Last
		}
		durs = append(durs, tl.durs.newest()...)
	}
	st := buildStats(c, durs)
	l.mu.Unlock()
	return st
}

func buildStats(c Counters, durs []float64) Stats {
	st := Stats{
		Requests: c.Requests, Status2xx: c.Status2xx, Status3xx: c.Status3xx,
		Status4xx: c.Status4xx, Status5xx: c.Status5xx,
		BytesIn: c.BytesIn, BytesOut: c.BytesOut,
	}
	if c.Requests > 0 {
		st.AvgMs = c.DurSumMs / float64(c.Requests)
	}
	if d, ok := percentile(durs, 95); ok {
		st.P95Ms = d
	}
	if !c.First.IsZero() {
		st.FirstSeen = c.First.UTC().Format(time.RFC3339)
		secs := c.Last.Sub(c.First).Seconds()
		if secs < 1 {
			secs = 1
		}
		st.RPS = float64(c.Requests) / secs
	}
	if !c.Last.IsZero() {
		st.LastSeen = c.Last.UTC().Format(time.RFC3339)
	}
	return st
}

func percentile(values []float64, p float64) (float64, bool) {
	if len(values) == 0 {
		return 0, false
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	idx := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx], true
}

// Records возвращает записи новее since (по seq), новые первыми.
func (l *Log) Records(tunnel string, since uint64, limit int) []Record {
	l.mu.Lock()
	var src []Record
	if tunnel != "" {
		if tl, ok := l.tunnels[tunnel]; ok {
			src = tl.records.newest()
		}
	} else {
		src = l.global.newest()
	}
	out := make([]Record, 0, len(src))
	for _, r := range src {
		if r.Seq <= since {
			continue
		}
		out = append(out, r)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	l.mu.Unlock()
	return out
}

// Events возвращает события новее since, новые первыми.
func (l *Log) Events(since uint64, limit int) []Event {
	l.mu.Lock()
	src := l.events.newest()
	out := make([]Event, 0, len(src))
	for _, e := range src {
		if e.Seq <= since {
			continue
		}
		out = append(out, e)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	l.mu.Unlock()
	return out
}
