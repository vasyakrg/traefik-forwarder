// Package ui отдаёт админ-интерфейс и JSON-API tfwd.
//
// Вход — форма логина с паролем и одноразовым кодом TOTP; успешный вход
// выставляет HttpOnly-cookie с идентификатором сессии. Basic auth не
// принимается: иначе второй фактор обходится одним заголовком.
// Изменяющие запросы к /api/* требуют CSRF-токен из /api/session.
package ui

import (
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/vasyakrg/traefik-forwarder/internal/auth"
	"github.com/vasyakrg/traefik-forwarder/internal/config"
	"github.com/vasyakrg/traefik-forwarder/internal/recorder"
	"github.com/vasyakrg/traefik-forwarder/internal/registry"
	"github.com/vasyakrg/traefik-forwarder/internal/totp"
	"github.com/vasyakrg/traefik-forwarder/internal/traefikcfg"
	"github.com/vasyakrg/traefik-forwarder/internal/uiusers"
)

//go:embed assets/*
var assets embed.FS

const (
	sessionCookie = "tfw_session"
	maxLoginBody  = 8 << 10
	maxJSONBody   = 8 << 10
	maxSessions   = 1024
	// skew — сколько соседних 30-секундных шагов принимаем (расхождение часов).
	skew = 1
)

// Deps — зависимости UI.
type Deps struct {
	Config     config.Config
	Registry   *registry.Registry
	Log        *recorder.Log
	Writer     *traefikcfg.Writer
	Version    string
	Started    time.Time
	Dropped    func() uint64
	Tokens     *auth.Store
	TokensFile string
	Users      *uiusers.Store
	KickOwner  func(owner string) []string
}

// UI — админ-интерфейс.
type UI struct {
	deps      Deps
	mux       *http.ServeMux
	files     http.Handler
	login     *template.Template
	sessions  *sessionStore
	limiter   *loginLimiter
	tokens    *auth.Store
	tokenFile string
	users     *uiusers.Store
	credsMu   sync.Mutex // сериализует правки токенов и учёток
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
	if d.Users == nil {
		entries := make([]uiusers.Entry, 0, len(d.Config.Users()))
		for _, u := range d.Config.Users() {
			entries = append(entries, uiusers.Entry{Name: u.Name, Password: u.Password, TOTP: u.TOTP})
		}
		d.Users = uiusers.New(entries, d.Config.UI.UsersFile)
	}
	u := &UI{
		deps:      d,
		mux:       http.NewServeMux(),
		files:     http.FileServer(http.FS(sub)),
		login:     tpl,
		sessions:  newSessionStore(d.Config.UI.SessionTTL, maxSessions),
		limiter:   newLoginLimiter(d.Config.Auth.FailuresPerMinute),
		tokens:    d.Tokens,
		tokenFile: strings.TrimSpace(d.TokensFile),
		users:     d.Users,
	}
	u.mux.HandleFunc("/", u.index)
	u.mux.HandleFunc("/api/tunnels", u.tunnels)
	u.mux.HandleFunc("/api/requests", u.requests)
	u.mux.HandleFunc("/api/events", u.events)
	u.mux.HandleFunc("/api/stats", u.stats)
	u.mux.HandleFunc("/api/session", u.session)

	// Токены клиентов.
	u.mux.HandleFunc("GET /api/tokens", u.listTokens)
	u.mux.HandleFunc("POST /api/tokens", u.createToken)
	u.mux.HandleFunc("POST /api/tokens/{owner}", u.updateToken)
	u.mux.HandleFunc("POST /api/tokens/{owner}/rotate", u.rotateToken)
	u.mux.HandleFunc("DELETE /api/tokens/{owner}", u.deleteToken)

	// Учётки админки.
	u.mux.HandleFunc("GET /api/users", u.listUsers)
	u.mux.HandleFunc("POST /api/users", u.createUser)
	u.mux.HandleFunc("POST /api/users/{name}/password", u.setUserPassword)
	u.mux.HandleFunc("POST /api/users/{name}/totp", u.resetUserTOTP)
	u.mux.HandleFunc("DELETE /api/users/{name}", u.deleteUser)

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
	sess, ok := u.currentSession(r, time.Now())
	if !ok {
		if strings.HasPrefix(path, "/api/") {
			writeJSONStatus(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
			return
		}
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return
	}
	if !csrfOK(r, sess) {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"error": "неверный CSRF-токен — обновите страницу"})
		return
	}
	u.mux.ServeHTTP(w, r)
}

// csrfOK требует X-CSRF-Token для изменяющих запросов к /api/*.
func csrfOK(r *http.Request, s sessionEntry) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		return true
	}
	got := r.Header.Get("X-CSRF-Token")
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.csrf)) == 1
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

	id, entry, err := u.sessions.create(user.Name, now)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	u.limiter.reset(ip)
	u.setSessionCookie(w, r, id, entry.expires)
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
func (u *UI) checkPassword(name, pass string) (uiusers.Entry, bool) {
	var found uiusers.Entry
	matched := 0
	for _, cand := range u.users.List() {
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
	CSRF      string `json:"csrfToken"`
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
		CSRF:      s.csrf,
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
	UsersReadOnly   bool           `json:"usersReadOnly"`
}

func (u *UI) stats(w http.ResponseWriter, _ *http.Request) {
	lastWrite, lastErr := u.deps.Writer.State()
	resp := statsResponse{
		Stats:         u.deps.Log.GlobalStats(),
		UptimeSec:     int(time.Since(u.deps.Started).Seconds()),
		Tunnels:       u.deps.Registry.Count(),
		Users:         len(u.users.List()),
		Version:       u.deps.Version,
		Dropped:       u.deps.Dropped(),
		ConfigError:   lastErr,
		Domain:        u.deps.Config.Domain,
		TwoFactor:     u.deps.Config.UI.RequireTwoFactor,
		UsersReadOnly: u.users.ReadOnly(),
	}
	if !lastWrite.IsZero() {
		resp.LastConfigWrite = lastWrite.UTC().Format(time.RFC3339)
	}
	writeJSON(w, resp)
}

// --- Токены клиентов --------------------------------------------------------

type tokenView struct {
	Owner      string   `json:"owner"`
	MaxTunnels int      `json:"maxTunnels"`
	Tunnels    []string `json:"tunnels"`
}

func (u *UI) tokenViews() []tokenView {
	byOwner := make(map[string][]string)
	for _, s := range u.deps.Registry.List() {
		byOwner[s.Owner] = append(byOwner[s.Owner], s.Name)
	}
	entries := u.tokens.Entries()
	out := make([]tokenView, 0, len(entries))
	for _, e := range entries {
		names := byOwner[e.Owner]
		if names == nil {
			names = []string{}
		}
		out = append(out, tokenView{Owner: e.Owner, MaxTunnels: e.MaxTunnels, Tunnels: names})
	}
	return out
}

func (u *UI) listTokens(w http.ResponseWriter, _ *http.Request) {
	if u.tokens == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "управление токенами не настроено"})
		return
	}
	writeJSON(w, map[string]any{"tokens": u.tokenViews()})
}

type tokenInput struct {
	Owner      string `json:"owner"`
	MaxTunnels int    `json:"maxTunnels"`
}

func (u *UI) createToken(w http.ResponseWriter, r *http.Request) {
	if u.tokens == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "управление токенами не настроено"})
		return
	}
	var in tokenInput
	if !readJSONBody(w, r, &in) {
		return
	}
	owner := strings.TrimSpace(in.Owner)
	if err := auth.ValidateOwner(owner); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if in.MaxTunnels < 0 || in.MaxTunnels > u.deps.Config.Registry.MaxTunnels {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{
			"error": "лимит туннелей должен быть от 0 до " + strconv.Itoa(u.deps.Config.Registry.MaxTunnels),
		})
		return
	}
	token, err := auth.GenerateToken()
	if err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	u.credsMu.Lock()
	defer u.credsMu.Unlock()
	entries := u.tokens.Entries()
	for _, e := range entries {
		if e.Owner == owner {
			writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "владелец " + owner + " уже есть"})
			return
		}
	}
	next := append(entries, auth.Entry{Owner: owner, Token: token, MaxTunnels: in.MaxTunnels})
	if !u.persistTokens(w, next) {
		return
	}
	u.deps.Log.AddEvent(recorder.Event{Kind: "token_created", Owner: owner})
	writeJSONStatus(w, http.StatusCreated, map[string]any{
		"owner": owner, "maxTunnels": in.MaxTunnels, "token": token,
	})
}

func (u *UI) updateToken(w http.ResponseWriter, r *http.Request) {
	if u.tokens == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "управление токенами не настроено"})
		return
	}
	owner := strings.TrimSpace(r.PathValue("owner"))
	var in tokenInput
	if !readJSONBody(w, r, &in) {
		return
	}
	if in.MaxTunnels < 0 || in.MaxTunnels > u.deps.Config.Registry.MaxTunnels {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{
			"error": "лимит туннелей должен быть от 0 до " + strconv.Itoa(u.deps.Config.Registry.MaxTunnels),
		})
		return
	}

	u.credsMu.Lock()
	defer u.credsMu.Unlock()
	entries := u.tokens.Entries()
	found := false
	next := make([]auth.Entry, len(entries))
	copy(next, entries)
	for i := range next {
		if next[i].Owner == owner {
			next[i].MaxTunnels = in.MaxTunnels
			found = true
		}
	}
	if !found {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"error": "владелец " + owner + " не найден"})
		return
	}
	if !u.persistTokens(w, next) {
		return
	}
	u.deps.Log.AddEvent(recorder.Event{Kind: "token_updated", Owner: owner, Message: "maxTunnels=" + strconv.Itoa(in.MaxTunnels)})
	writeJSON(w, map[string]any{"owner": owner, "maxTunnels": in.MaxTunnels})
}

func (u *UI) rotateToken(w http.ResponseWriter, r *http.Request) {
	if u.tokens == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "управление токенами не настроено"})
		return
	}
	owner := strings.TrimSpace(r.PathValue("owner"))
	token, err := auth.GenerateToken()
	if err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	u.credsMu.Lock()
	entries := u.tokens.Entries()
	found := false
	next := make([]auth.Entry, len(entries))
	copy(next, entries)
	for i := range next {
		if next[i].Owner == owner {
			next[i].Token = token
			found = true
		}
	}
	if !found {
		u.credsMu.Unlock()
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"error": "владелец " + owner + " не найден"})
		return
	}
	if !u.persistTokens(w, next) {
		u.credsMu.Unlock()
		return
	}
	u.credsMu.Unlock()

	kicked := u.kick(owner)
	u.deps.Log.AddEvent(recorder.Event{Kind: "token_rotated", Owner: owner})
	writeJSON(w, map[string]any{"owner": owner, "token": token, "kicked": kicked})
}

func (u *UI) deleteToken(w http.ResponseWriter, r *http.Request) {
	if u.tokens == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "управление токенами не настроено"})
		return
	}
	owner := strings.TrimSpace(r.PathValue("owner"))

	u.credsMu.Lock()
	entries := u.tokens.Entries()
	if len(entries) <= 1 {
		u.credsMu.Unlock()
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "нельзя удалить последний токен"})
		return
	}
	next := make([]auth.Entry, 0, len(entries)-1)
	found := false
	for _, e := range entries {
		if e.Owner == owner {
			found = true
			continue
		}
		next = append(next, e)
	}
	if !found {
		u.credsMu.Unlock()
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"error": "владелец " + owner + " не найден"})
		return
	}
	if !u.persistTokens(w, next) {
		u.credsMu.Unlock()
		return
	}
	u.credsMu.Unlock()

	kicked := u.kick(owner)
	u.deps.Log.AddEvent(recorder.Event{Kind: "token_deleted", Owner: owner})
	writeJSON(w, map[string]any{"owner": owner, "kicked": kicked})
}

// persistTokens пишет файл и обновляет индекс в памяти.
func (u *UI) persistTokens(w http.ResponseWriter, entries []auth.Entry) bool {
	if u.tokenFile == "" {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": auth.ErrNoPath.Error()})
		return false
	}
	if err := auth.Save(u.tokenFile, entries); err != nil {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return false
	}
	if err := u.tokens.Replace(entries); err != nil {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return false
	}
	return true
}

func (u *UI) kick(owner string) []string {
	if u.deps.KickOwner == nil {
		return nil
	}
	return u.deps.KickOwner(owner)
}

// --- Учётки админки ---------------------------------------------------------

type userView struct {
	Name      string `json:"name"`
	TwoFactor bool   `json:"twoFactor"`
}

func (u *UI) listUsers(w http.ResponseWriter, _ *http.Request) {
	entries := u.users.List()
	out := make([]userView, 0, len(entries))
	for _, e := range entries {
		out = append(out, userView{Name: e.Name, TwoFactor: e.TOTP != ""})
	}
	writeJSON(w, map[string]any{"users": out, "readonly": u.users.ReadOnly()})
}

type userInput struct {
	Name     string `json:"name"`
	Password string `json:"password"`
}

func (u *UI) createUser(w http.ResponseWriter, r *http.Request) {
	var in userInput
	if !readJSONBody(w, r, &in) {
		return
	}
	name := strings.ToLower(strings.TrimSpace(in.Name))
	u.credsMu.Lock()
	entry, err := u.users.Create(name, in.Password)
	u.credsMu.Unlock()
	if err != nil {
		writeAccessError(w, err)
		return
	}
	u.deps.Log.AddEvent(recorder.Event{Kind: "user_created", Message: name})
	writeJSONStatus(w, http.StatusCreated, secretResponse(entry))
}

func (u *UI) setUserPassword(w http.ResponseWriter, r *http.Request) {
	var in userInput
	if !readJSONBody(w, r, &in) {
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	u.credsMu.Lock()
	err := u.users.SetPassword(name, in.Password)
	u.credsMu.Unlock()
	if err != nil {
		writeAccessError(w, err)
		return
	}
	u.deps.Log.AddEvent(recorder.Event{Kind: "user_password", Message: name})
	writeJSON(w, map[string]any{"name": name})
}

func (u *UI) resetUserTOTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	u.credsMu.Lock()
	entry, err := u.users.ResetTOTP(name)
	u.credsMu.Unlock()
	if err != nil {
		writeAccessError(w, err)
		return
	}
	u.deps.Log.AddEvent(recorder.Event{Kind: "user_totp_reset", Message: name})
	writeJSON(w, secretResponse(entry))
}

func (u *UI) deleteUser(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	u.credsMu.Lock()
	err := u.users.Delete(name)
	u.credsMu.Unlock()
	if err != nil {
		writeAccessError(w, err)
		return
	}
	dropped := u.sessions.dropUser(name)
	u.deps.Log.AddEvent(recorder.Event{Kind: "user_deleted", Message: name})
	writeJSON(w, map[string]any{"name": name, "sessions": dropped})
}

// secretResponse отдаёт одноразовые секреты (TOTP) и QR для приложения.
func secretResponse(e uiusers.Entry) map[string]any {
	uri := totp.URI("tfw admin", e.Name, e.TOTP)
	return map[string]any{
		"name":       e.Name,
		"totpSecret": e.TOTP,
		"otpauth":    uri,
		"qr":         qrDataURL(uri),
	}
}

func qrDataURL(uri string) string {
	qr, err := qrcode.New(uri, qrcode.Medium)
	if err != nil {
		return ""
	}
	png, err := qr.PNG(240)
	if err != nil {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
}

func readJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "некорректный JSON: " + err.Error()})
		return false
	}
	return true
}

func writeAccessError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, uiusers.ErrReadOnly), errors.Is(err, uiusers.ErrLastUser), errors.Is(err, uiusers.ErrExists):
		status = http.StatusConflict
	case errors.Is(err, uiusers.ErrNotFound):
		status = http.StatusNotFound
	}
	writeJSONStatus(w, status, map[string]string{"error": err.Error()})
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
