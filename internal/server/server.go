// Package server реализует HTTP-поверхность tfwd: туннели, WS-эндпоинт и админ-UI.
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/vasyakrg/traefik-forwarder/internal/auth"
	"github.com/vasyakrg/traefik-forwarder/internal/config"
	"github.com/vasyakrg/traefik-forwarder/internal/recorder"
	"github.com/vasyakrg/traefik-forwarder/internal/registry"
	"github.com/vasyakrg/traefik-forwarder/internal/traefikcfg"
	"github.com/vasyakrg/traefik-forwarder/internal/ui"
	"github.com/vasyakrg/traefik-forwarder/internal/uiusers"
)

// Server — HTTP-сервер tfwd.
type Server struct {
	cfg     config.Config
	logger  *slog.Logger
	tokens  *auth.Store
	users   *uiusers.Store
	reg     *registry.Registry
	log     *recorder.Log
	writer  *traefikcfg.Writer
	ui      *ui.UI
	limiter *limiter

	version string
	started time.Time

	writeCh  chan struct{}
	proxies  sync.Map // name -> http.Handler
	sessions sync.Map // sessionID -> interface{ Close() error }

	loops sync.WaitGroup // служебные циклы: нужны Wait(), чтобы дождаться записи
}

// Deps — зависимости сервера.
type Deps struct {
	Config   config.Config
	Logger   *slog.Logger
	Tokens   *auth.Store
	Users    *uiusers.Store
	Recorder *recorder.Log
	Writer   *traefikcfg.Writer
	Version  string
}

// New создаёт сервер.
func New(d Deps) *Server {
	if d.Users == nil {
		entries := make([]uiusers.Entry, 0, len(d.Config.Users()))
		for _, u := range d.Config.Users() {
			entries = append(entries, uiusers.Entry{Name: u.Name, Password: u.Password, TOTP: u.TOTP})
		}
		d.Users = uiusers.New(entries, d.Config.UI.UsersFile)
	}
	s := &Server{
		cfg:     d.Config,
		logger:  d.Logger,
		tokens:  d.Tokens,
		users:   d.Users,
		log:     d.Recorder,
		writer:  d.Writer,
		version: d.Version,
		started: time.Now(),
		writeCh: make(chan struct{}, 1),
		limiter: newLimiter(d.Config.Auth.FailuresPerMinute),
	}
	s.reg = registry.New(registry.Config{
		Domain:       d.Config.Domain,
		ReleaseGrace: d.Config.Registry.ReleaseGrace,
		MaxTunnels:   d.Config.Registry.MaxTunnels,
		MaxPerOwner:  d.Config.Registry.MaxPerOwner,
		Reserved:     d.Config.Registry.Reserved,
		OnChange:     s.triggerWrite,
	})
	s.ui = ui.New(ui.Deps{
		Config:     d.Config,
		Registry:   s.reg,
		Log:        s.log,
		Writer:     d.Writer,
		Version:    d.Version,
		Tokens:     d.Tokens,
		TokensFile: d.Config.Auth.TokensFile,
		Users:      d.Users,
		KickOwner:  s.KickOwner,
		Started:    s.started,
		Dropped:    s.dropped,
	})
	return s
}

// KickOwner отзывает доступ владельца: его туннели закрываются и исчезают
// из tunnels.yml немедленно (удаление или ротация токена).
func (s *Server) KickOwner(owner string) []string {
	names := s.reg.KickOwner(owner)
	for _, name := range names {
		s.proxies.Delete(name)
		s.log.DropTunnel(name)
		s.log.AddEvent(recorder.Event{Kind: "access_revoked", Tunnel: name, Owner: owner, Message: "токен отозван"})
	}
	return names
}

// Registry — реестр (для тестов).
func (s *Server) Registry() *registry.Registry { return s.reg }

// Start запускает служебные циклы без HTTP-сервера (используется Run и тестами).
func (s *Server) Start(ctx context.Context) {
	s.loops.Add(2)
	go func() {
		defer s.loops.Done()
		s.writerLoop(ctx)
	}()
	go func() {
		defer s.loops.Done()
		s.expireLoop(ctx)
	}()
}

// Wait ждёт завершения служебных циклов после отмены ctx. Нужен, чтобы
// отложенная запись tunnels.yml не пересекалась с удалением каталога в тестах.
func (s *Server) Wait() { s.loops.Wait() }

// Run запускает сервер и служебные циклы; завершается по ctx.
func (s *Server) Run(ctx context.Context) error {
	s.Start(ctx)

	srv := &http.Server{
		Addr:              s.cfg.Listen,
		Handler:           s,
		ReadHeaderTimeout: s.cfg.Limits.ReadHeaderTimeout,
		MaxHeaderBytes:    s.cfg.Limits.MaxHeaderBytes,
		IdleTimeout:       120 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}

	s.sessions.Range(func(_, v any) bool {
		_ = v.(interface{ Close() error }).Close()
		return true
	})
	if err := s.writer.Write(nil); err != nil {
		s.logger.Warn("не удалось очистить tunnels.yml при остановке", "error", err)
	}
	shctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shctx)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := normalizeHost(r.Host)

	if r.URL.Path == "/healthz" && isLoopback(r.RemoteAddr) {
		s.health(w, r)
		return
	}
	switch {
	case host == s.cfg.PublicHosts.Connect:
		if r.URL.Path == "/_tunnel" {
			s.handleConnect(w, r)
			return
		}
		http.NotFound(w, r)
	case host == s.cfg.PublicHosts.UI:
		s.ui.ServeHTTP(w, r)
	case strings.HasSuffix(host, "."+s.cfg.Domain):
		s.handleTunnel(w, r, host)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) handleTunnel(w http.ResponseWriter, r *http.Request, host string) {
	name := strings.TrimSuffix(host, "."+s.cfg.Domain)
	if name == "" || strings.Contains(name, ".") {
		s.notFound(w)
		return
	}
	if h, ok := s.proxies.Load(name); ok {
		h.(http.Handler).ServeHTTP(w, r)
		return
	}
	s.notFound(w)
}

func (s *Server) notFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	fmt.Fprintf(w, notFoundPage, s.cfg.PublicHosts.UI, s.cfg.PublicHosts.UI)
}

const notFoundPage = `<!doctype html>
<html lang="ru"><head><meta charset="utf-8"><title>Туннель не найден</title>
<style>body{font-family:system-ui,sans-serif;background:#0f1115;color:#e6e6e6;display:grid;place-items:center;height:100vh;margin:0}
main{text-align:center;max-width:32rem;padding:2rem}h1{font-size:1.4rem;margin:0 0 .6rem}
p{color:#9aa0a6;margin:.4rem 0}code{background:#1b1f27;padding:.1rem .35rem;border-radius:4px}
a{color:#7cc4ff}</style></head>
<body><main><h1>Туннель не найден</h1>
<p>По этому адресу нет активного туннеля. Он мог быть отключён или ещё не создан.</p>
<p>Панель: <a href="https://%s/">https://%s/</a></p></main></body></html>
`

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	lastWrite, lastErr := s.writer.State()
	view := healthView{
		Status:    "ok",
		Version:   s.version,
		UptimeSec: int(time.Since(s.started).Seconds()),
		Tunnels:   s.reg.Count(),
		Dropped:   s.dropped(),
		ConfigErr: lastErr,
	}
	if lastErr != "" {
		view.Status = "degraded"
	}
	if !lastWrite.IsZero() {
		view.LastConfigWrite = lastWrite.UTC().Format(time.RFC3339)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(view)
}

type healthView struct {
	Status          string `json:"status"`
	Version         string `json:"version"`
	UptimeSec       int    `json:"uptimeSec"`
	Tunnels         int    `json:"tunnels"`
	Dropped         uint64 `json:"dropped"`
	ConfigErr       string `json:"configError,omitempty"`
	LastConfigWrite string `json:"lastConfigWrite,omitempty"`
}

func (s *Server) triggerWrite() {
	select {
	case s.writeCh <- struct{}{}:
	default:
	}
}

func (s *Server) writerLoop(ctx context.Context) {
	debounce := s.cfg.Routers.Debounce
	var timer *time.Timer
	var timerC <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.writeCh:
			if timer == nil {
				timer = time.NewTimer(debounce)
				timerC = timer.C
			} else {
				timer.Reset(debounce)
			}
		case <-timerC:
			timer = nil
			timerC = nil
			if err := s.writer.Write(s.reg.Names()); err != nil {
				s.logger.Error("запись tunnels.yml", "error", err)
				s.log.AddEvent(recorder.Event{Kind: "config_error", Message: err.Error()})
			}
		}
	}
}

func (s *Server) expireLoop(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			for _, name := range s.reg.Expire() {
				s.proxies.Delete(name)
				s.log.DropTunnel(name)
				s.log.AddEvent(recorder.Event{Kind: "expired", Tunnel: name})
			}
		}
	}
}

func (s *Server) dropped() uint64 {
	var total uint64
	s.sessions.Range(func(_, v any) bool {
		if p, ok := v.(interface{ Dropped() uint64 }); ok {
			total += p.Dropped()
		}
		return true
	})
	return total
}

func normalizeHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.TrimSuffix(h, ".")
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return h
}

func isLoopback(remote string) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
