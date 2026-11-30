// Package ui отдаёт админ-интерфейс и JSON-API tfwd.
//
// Вход — форма логина с паролем и одноразовым кодом TOTP; успешный вход
// выставляет HttpOnly-cookie с идентификатором сессии. Basic auth больше не
// принимается: иначе второй фактор обходится одним заголовком.
package ui

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vasyakrg/traefik-forwarder/internal/config"
	"github.com/vasyakrg/traefik-forwarder/internal/recorder"
	"github.com/vasyakrg/traefik-forwarder/internal/registry"
	"github.com/vasyakrg/traefik-forwarder/internal/totp"
	"github.com/vasyakrg/traefik-forwarder/internal/traefikcfg"
)

//go:embed assets/*
var assets embed.FS

const (
	sessionCookie = "tfw_session"
	maxLoginBody  = 8 << 10
	maxSessions   = 1024
	// skew — сколько соседних 30-секундных шагов принимаем (расхождение часов).
	skew = 1
)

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
	deps     Deps
	mux      *http.ServeMux
	files    http.Handler
	login    *template.Template
	sessions *sessionStore
	limiter  *loginLimiter
}

// New создаёт UI.
func New(d Deps) *UI {
	sub, err := fs.Sub(assets, "assets")
	if err != nil {
		panic(err)
	}
	tpl, err := template.ParseFS(assets, "assets/login.html")
	if err != nil {
		panic(err)
	}
	u := &UI{
		deps:     d,
		mux:      http.NewServeMux(),
		files:    http.FileServer(http.FS(sub)),
		login:    tpl,
		sessions: newSessionStore(d.Config.UI.SessionTTL, maxSessions),
		limiter:  newLoginLimiter(d.Config.Auth.FailuresPerMinute),
	}
	u.mux.HandleFunc("/", u.index)
	u.mux.HandleFunc("/api/tunnels", u.tunnels)
	u.mux.HandleFunc("/api/requests", u.requests)
	u.mux.HandleFunc("/api/events", u.events)
	u.mux.HandleFunc("/api/stats", u.stats)
	u.mux.HandleFunc("/api/session", u.session)
	u.mux.Handle("/static/", http.StripPrefix("/static/", u.files))
	return u
}

func (u *UI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w)
	path := r.URL.Path
	switch {
	case path == "/login":
		u.handleLogin(w, r)
		return
	case path == "/logout":
		u.handleLogout(w, r)
		return
	case strings.HasPrefix(path, "/static/"):
		u.mux.ServeHTTP(w, r)
		return
	}
	if _, ok := u.currentSession(r, time.Now()); !ok {
		if strings.HasPrefix(path, "/api/") {
			writeJSONStatus(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
			return
		}
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return
	}
	u.mux.ServeHTTP(w, r)
}

// currentSession достаёт сессию из cookie.
func (u *UI) currentSession(r *http.Request, now time.Time) (sessionEntry, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return sessionEntry{}, false
	}
	return u.sessions.lookup(c.Value, now)
}

type loginPage struct {
	Realm    string
	Error    string
	Next     string
	User     string
	Version  string
	IssuerOf string
}

func (u *UI) handleLogin(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	next := safeNext(r.URL.Query().Get("next"))
	if _, ok := u.currentSession(r, now); ok && r.Method == http.MethodGet {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	if r.Method != http.MethodPost {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		u.renderLogin(w, http.StatusOK, loginPage{Error: "", Next: next})
		return
	}

	ip := remoteIP(r)
	if !u.limiter.allow(ip, now) {
		u.deps.Log.AddEvent(recorder.Event{Kind: "ui_login_blocked", Message: "ip " + ip})
		w.Header().Set("Retry-After", "60")
		u.renderLogin(w, http.StatusTooManyRequests, loginPage{Error: "слишком много попыток — подождите минуту", Next: next})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBody)
	if err := r.ParseForm(); err != nil {
		u.limiter.fail(ip, now)
		u.renderLogin(w, http.StatusBadRequest, loginPage{Error: "не удалось прочитать форму", Next: next})
		return
	}
	name := strings.TrimSpace(r.PostFormValue("user"))
	pass := r.PostFormValue("pass")
	code := r.PostFormValue("code")
	next = safeNext(r.PostFormValue("next"))

	user, ok := u.checkPassword(name, pass)
	if !ok {
		u.limiter.fail(ip, now)
		u.deps.Log.AddEvent(recorder.Event{Kind: "ui_auth_failed", Message: "ip " + ip})
		u.renderLogin(w, http.StatusUnauthorized, loginPage{Error: "неверный логин или пароль", Next: next, User: name})
		return
	}
	// Пустой секрет допустим только при ui.requireTwoFactor: false — тогда
	// проверка конфигурации уже разрешила вход одним паролем.
	if user.TOTP != "" && !totp.Validate(user.TOTP, code, now, skew) {
		u.limiter.fail(ip, now)
		u.deps.Log.AddEvent(recorder.Event{Kind: "ui_2fa_failed", Message: "user " + user.Name + ", ip " + ip})
		u.renderLogin(w, http.StatusUnauthorized, loginPage{Error: "неверный или истёкший код 2FA", Next: next, User: name})
		return
	}

	id, exp, err := u.sessions.create(user.Name, now)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	u.limiter.reset(ip)
	u.setSessionCookie(w, r, id, exp)
	u.deps.Log.AddEvent(recorder.Event{Kind: "ui_login", Message: "user " + user.Name + ", ip " + ip})
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (u *UI) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		u.sessions.drop(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: requestSecure(r), SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// checkPassword перебирает всех пользователей без раннего выхода: и логин,
// и пароль сравниваются constant-time.
func (u *UI) checkPassword(name, pass string) (config.User, bool) {
	var found config.User
	matched := 0
	for _, cand := range u.deps.Config.Users() {
		nameOK := subtle.ConstantTimeCompare([]byte(cand.Name), []byte(name)) == 1
		passOK := subtle.ConstantTimeCompare([]byte(cand.Password), []byte(pass)) == 1
		if nameOK && passOK {
			found = cand
			matched = 1
		}
	}
	return found, matched == 1
}

func (u *UI) renderLogin(w http.ResponseWriter, status int, page loginPage) {
	page.Realm = u.deps.Config.UI.Realm
	page.Version = u.deps.Version
	page.IssuerOf = u.deps.Config.PublicHosts.UI
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := u.login.ExecuteTemplate(w, "login.html", page); err != nil {
		// Заголовок уже отправлен: остаётся только отметить событие.
		u.deps.Log.AddEvent(recorder.Event{Kind: "ui_render_failed", Message: err.Error()})
	}
}

func (u *UI) setSessionCookie(w http.ResponseWriter, r *http.Request, id string, exp time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: id, Path: "/", HttpOnly: true,
		Secure: requestSecure(r), SameSite: http.SameSiteLaxMode,
		Expires: exp, MaxAge: int(time.Until(exp).Seconds()),
	})
}

// requestSecure — cookie с Secure только по https; tfwd обычно стоит за
// Traefik, поэтому учитываем X-Forwarded-Proto.
func requestSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto := r.Header.Get("X-Forwarded-Proto")
	if i := strings.IndexByte(proto, ','); i >= 0 {
		proto = proto[:i]
	}
	if strings.EqualFold(strings.TrimSpace(proto), "https") {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Ssl")), "on")
}

func setSecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy",
		"default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; "+
			"connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
}

// safeNext пускает только локальные пути: открытый редирект недопустим.
func safeNext(s string) string {
	if s == "" || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.HasPrefix(s, "/\\") {
		return "/"
	}
	return s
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

type sessionResponse struct {
	User      string `json:"user"`
	ExpiresAt string `json:"expiresAt"`
	TTLSec    int    `json:"ttlSec"`
}

func (u *UI) session(w http.ResponseWriter, r *http.Request) {
	s, ok := u.currentSession(r, time.Now())
	if !ok {
		writeJSONStatus(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
		return
	}
	writeJSON(w, sessionResponse{
		User:      s.user,
		ExpiresAt: s.expires.UTC().Format(time.RFC3339),
		TTLSec:    int(time.Until(s.expires).Seconds()),
	})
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
	TwoFactor       bool           `json:"twoFactor"`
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
		TwoFactor:   u.deps.Config.UI.RequireTwoFactor,
	}
	if !lastWrite.IsZero() {
		resp.LastConfigWrite = lastWrite.UTC().Format(time.RFC3339)
	}
	writeJSON(w, resp)
}

func writeJSON(w http.ResponseWriter, v any) {
	writeJSONStatus(w, http.StatusOK, v)
}

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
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
