// Package clientui отдаёт локальный UI клиента (только loopback) и управляющий API.
package clientui

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vasyakrg/traefik-forwarder/internal/clientstate"
)

//go:embed assets/*
var assets embed.FS

// TunnelSpec — описание туннеля, который UI просит поднять.
type TunnelSpec struct {
	Name       string
	Local      string
	HostHeader string
	Auth       string
	AllowIPs   []string
}

// Controller — управление туннелями из UI.
type Controller interface {
	Disable(name string)
	Enable(name string)
	Add(spec TunnelSpec) (string, error)
	Remove(name string) error
	Shutdown()
}

// Server — локальный HTTP-сервер.
type Server struct {
	state  *clientstate.State
	ctl    Controller
	logger *slog.Logger
	mux    *http.ServeMux
	files  http.Handler
	srv    *http.Server
	ln     net.Listener
	addr   string
}

// New создаёт локальный UI.
func New(state *clientstate.State, ctl Controller, logger *slog.Logger) *Server {
	sub, err := fs.Sub(assets, "assets")
	if err != nil {
		panic(err)
	}
	s := &Server{state: state, ctl: ctl, logger: logger, mux: http.NewServeMux(), files: http.FileServer(http.FS(sub))}
	s.mux.HandleFunc("/", s.index)
	s.mux.HandleFunc("/api/tunnels", s.tunnels)
	s.mux.HandleFunc("/api/requests", s.requests)
	s.mux.HandleFunc("/api/events", s.events)
	s.mux.HandleFunc("/api/health", s.health)
	s.mux.HandleFunc("/api/tunnels/", s.control)
	s.mux.HandleFunc("/api/shutdown", s.shutdown)
	s.mux.Handle("/static/", http.StripPrefix("/static/", s.files))
	return s
}

// Start слушает listen (при занятом порте — следующие, если это loopback).
func (s *Server) Start(listen string) (string, error) {
	ln, addr, err := listenWithFallback(listen)
	if err != nil {
		return "", err
	}
	s.ln = ln
	s.addr = addr
	host, _, _ := net.SplitHostPort(addr)
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		s.logger.Warn("локальный UI слушает не loopback — авторизации нет", "addr", addr)
	}
	s.srv = &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := s.srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			s.logger.Warn("локальный UI остановился", "error", err)
		}
	}()
	return addr, nil
}

// Addr — фактический адрес.
func (s *Server) Addr() string { return s.addr }

// Close останавливает сервер.
func (s *Server) Close() error {
	if s.srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return s.srv.Shutdown(ctx)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !guard(w, r) {
		return
	}
	s.mux.ServeHTTP(w, r)
}

func guard(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		return true
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host != r.Host {
			http.Error(w, "cross-origin request rejected", http.StatusForbidden)
			return false
		}
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		http.Error(w, "cross-site request rejected", http.StatusForbidden)
		return false
	}
	return true
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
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

func (s *Server) tunnels(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, map[string]any{"tunnels": s.state.Snapshot(), "now": time.Now().UTC().Format(time.RFC3339)})
	case http.MethodPost:
		s.addTunnel(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

type addRequest struct {
	Name       string   `json:"name"`
	Local      string   `json:"local"`
	HostHeader string   `json:"hostHeader"`
	Auth       string   `json:"auth"`
	AllowIPs   []string `json:"allowIPs"`
}

// addTunnel поднимает туннель на лету: конфиг и перезапуск не нужны.
func (s *Server) addTunnel(w http.ResponseWriter, r *http.Request) {
	var req addRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "ожидается JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	local, err := normalizeLocal(req.Local)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name, err := s.ctl.Add(TunnelSpec{
		Name: strings.ToLower(strings.TrimSpace(req.Name)), Local: local,
		HostHeader: req.HostHeader, Auth: req.Auth, AllowIPs: req.AllowIPs,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "name": name})
}

// normalizeLocal принимает и «3000», и «localhost:3000», и полный URL.
func normalizeLocal(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", errors.New("local: укажите порт или URL локального сервиса")
	}
	if strings.Contains(v, "://") {
		return v, nil
	}
	v = strings.TrimPrefix(v, ":")
	if _, err := strconv.Atoi(v); err == nil {
		return "http://localhost:" + v, nil
	}
	return "http://" + v, nil
}

func (s *Server) requests(w http.ResponseWriter, r *http.Request) {
	since, _ := strconv.ParseUint(r.URL.Query().Get("since"), 10, 64)
	limit := parseLimit(r.URL.Query().Get("limit"), 200)
	records := s.state.Requests(r.URL.Query().Get("tunnel"), since, limit)
	var next uint64
	if len(records) > 0 {
		next = records[0].Seq
	} else {
		next = since
	}
	writeJSON(w, map[string]any{"requests": records, "next": next})
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	since, _ := strconv.ParseUint(r.URL.Query().Get("since"), 10, 64)
	events := s.state.Events(since, parseLimit(r.URL.Query().Get("limit"), 100))
	var next uint64
	if len(events) > 0 {
		next = events[0].Seq
	} else {
		next = since
	}
	writeJSON(w, map[string]any{"events": events, "next": next})
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"status": "ok", "tunnels": s.state.Snapshot()})
}

func (s *Server) control(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/tunnels/")
	name, action, ok := strings.Cut(rest, "/")
	if !ok || name == "" {
		http.NotFound(w, r)
		return
	}
	switch action {
	case "disable":
		s.ctl.Disable(name)
	case "enable":
		s.ctl.Enable(name)
	case "remove":
		if err := s.ctl.Remove(name); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (s *Server) shutdown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
	go s.ctl.Shutdown()
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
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

func listenWithFallback(listen string) (net.Listener, string, error) {
	ln, err := net.Listen("tcp", listen)
	if err == nil {
		return ln, ln.Addr().String(), nil
	}
	host, portStr, splitErr := net.SplitHostPort(listen)
	if splitErr != nil {
		return nil, "", err
	}
	port, convErr := strconv.Atoi(portStr)
	if convErr != nil || (host != "127.0.0.1" && host != "localhost") {
		return nil, "", err
	}
	for i := 1; i <= 10; i++ {
		candidate := net.JoinHostPort(host, strconv.Itoa(port+i))
		if ln, err := net.Listen("tcp", candidate); err == nil {
			return ln, ln.Addr().String(), nil
		}
	}
	return nil, "", err
}
