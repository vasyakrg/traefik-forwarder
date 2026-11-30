// Package ui отдаёт админ-интерфейс и JSON-API tfwd.
package ui

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/vasyakrg/traefik-forwarder/internal/config"
	"github.com/vasyakrg/traefik-forwarder/internal/recorder"
	"github.com/vasyakrg/traefik-forwarder/internal/registry"
	"github.com/vasyakrg/traefik-forwarder/internal/traefikcfg"
)

//go:embed assets/*
var assets embed.FS

// Deps — зависимости UI.
type Deps struct {
	Config   config.Config
	Registry *registry.Registry
	Log      *recorder.Log
	Writer   *traefikcfg.Writer
	Version  string
	Started  time.Time
	Dropped  func() uint64
}

// UI — админ-интерфейс.
type UI struct {
	deps  Deps
	mux   *http.ServeMux
	files http.Handler
}

// New создаёт UI.
func New(d Deps) *UI {
	sub, err := fs.Sub(assets, "assets")
	if err != nil {
		panic(err)
	}
	u := &UI{deps: d, mux: http.NewServeMux(), files: http.FileServer(http.FS(sub))}
	u.mux.HandleFunc("/", u.index)
	u.mux.HandleFunc("/api/tunnels", u.tunnels)
	u.mux.HandleFunc("/api/requests", u.requests)
	u.mux.HandleFunc("/api/events", u.events)
	u.mux.HandleFunc("/api/stats", u.stats)
	u.mux.Handle("/static/", http.StripPrefix("/static/", u.files))
	return u
}

func (u *UI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !u.authorized(w, r) {
		return
	}
	u.mux.ServeHTTP(w, r)
}

func (u *UI) authorized(w http.ResponseWriter, r *http.Request) bool {
	user, pass, ok := r.BasicAuth()
	if ok {
		for _, candidate := range u.deps.Config.Users() {
			uOK := subtle.ConstantTimeCompare([]byte(user), []byte(candidate.Name)) == 1
			pOK := subtle.ConstantTimeCompare([]byte(pass), []byte(candidate.Password)) == 1
			if uOK && pOK {
				return true
			}
		}
	}
	u.deps.Log.AddEvent(recorder.Event{Kind: "ui_auth_failed", Message: "ip " + remoteIP(r)})
	w.Header().Set("WWW-Authenticate", "Basic realm=\""+u.deps.Config.UI.Realm+"\"")
	http.Error(w, "authentication required", http.StatusUnauthorized)
	return false
}

func (u *UI) index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data, err := assets.ReadFile("assets/index.html")
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}

type tunnelView struct {
	registry.Snapshot
	URL   string         `json:"url"`
	Stats recorder.Stats `json:"stats"`
}

type tunnelsResponse struct {
	Now     string       `json:"now"`
	Tunnels []tunnelView `json:"tunnels"`
}

func (u *UI) tunnels(w http.ResponseWriter, r *http.Request) {
	snaps := u.deps.Registry.List()
	out := make([]tunnelView, 0, len(snaps))
	for _, s := range snaps {
		out = append(out, tunnelView{
			Snapshot: s,
			URL:      "https://" + s.Name + "." + u.deps.Config.Domain,
			Stats:    u.deps.Log.TunnelStats(s.Name),
		})
	}
	writeJSON(w, tunnelsResponse{Now: time.Now().UTC().Format(time.RFC3339), Tunnels: out})
}

type requestsResponse struct {
	Requests []recorder.Record `json:"requests"`
	Next     uint64            `json:"next"`
}

func (u *UI) requests(w http.ResponseWriter, r *http.Request) {
	since := parseUint(r.URL.Query().Get("since"))
	limit := parseLimit(r.URL.Query().Get("limit"), 200)
	records := u.deps.Log.Records(r.URL.Query().Get("tunnel"), since, limit)
	var next uint64
	if len(records) > 0 {
		next = records[0].Seq
	} else {
		next = since
	}
	writeJSON(w, requestsResponse{Requests: records, Next: next})
}

type eventsResponse struct {
	Events []recorder.Event `json:"events"`
	Next   uint64           `json:"next"`
}

func (u *UI) events(w http.ResponseWriter, r *http.Request) {
	since := parseUint(r.URL.Query().Get("since"))
	events := u.deps.Log.Events(since, parseLimit(r.URL.Query().Get("limit"), 100))
	var next uint64
	if len(events) > 0 {
		next = events[0].Seq
	} else {
		next = since
	}
	writeJSON(w, eventsResponse{Events: events, Next: next})
}

type statsResponse struct {
	Stats           recorder.Stats `json:"stats"`
	UptimeSec       int            `json:"uptimeSec"`
	Tunnels         int            `json:"tunnels"`
	Users           int            `json:"users"`
	Version         string         `json:"version"`
	Dropped         uint64         `json:"dropped"`
	ConfigError     string         `json:"configError,omitempty"`
	LastConfigWrite string         `json:"lastConfigWrite,omitempty"`
	Domain          string         `json:"domain"`
}

func (u *UI) stats(w http.ResponseWriter, _ *http.Request) {
	lastWrite, lastErr := u.deps.Writer.State()
	resp := statsResponse{
		Stats:       u.deps.Log.GlobalStats(),
		UptimeSec:   int(time.Since(u.deps.Started).Seconds()),
		Tunnels:     u.deps.Registry.Count(),
		Users:       len(u.deps.Config.Users()),
		Version:     u.deps.Version,
		Dropped:     u.deps.Dropped(),
		ConfigError: lastErr,
		Domain:      u.deps.Config.Domain,
	}
	if !lastWrite.IsZero() {
		resp.LastConfigWrite = lastWrite.UTC().Format(time.RFC3339)
	}
	writeJSON(w, resp)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	_ = enc.Encode(v)
}

func parseUint(s string) uint64 {
	n, _ := strconv.ParseUint(s, 10, 64)
	return n
}

func parseLimit(s string, def int) int {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return def
	}
	if n > 500 {
		return 500
	}
	return n
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
