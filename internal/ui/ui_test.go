package ui

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vasyakrg/traefik-forwarder/internal/auth"
	"github.com/vasyakrg/traefik-forwarder/internal/config"
	"github.com/vasyakrg/traefik-forwarder/internal/recorder"
	"github.com/vasyakrg/traefik-forwarder/internal/registry"
	"github.com/vasyakrg/traefik-forwarder/internal/totp"
	"github.com/vasyakrg/traefik-forwarder/internal/traefikcfg"
	"github.com/vasyakrg/traefik-forwarder/internal/uiusers"
)

const (
	userA = "a"
	passA = "1"
	secA  = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	userB = "b"
	passB = "2"
	secB  = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
)

func newUI(t *testing.T, mutate func(*config.Config)) *UI {
	t.Helper()
	u, _ := newHarness(t, mutate)
	return u
}

func newHarness(t *testing.T, mutate func(*config.Config)) (*UI, *registry.Registry) {
	t.Helper()
	cfg := config.Default()
	cfg.Domain = "test.local"
	cfg.PublicHosts.Connect = "connect.test.local"
	cfg.PublicHosts.UI = "ui.test.local"
	cfg.Auth.TokensFile = "/x"
	cfg.UI.Users = userA + ":" + passA + ":" + secA + "," + userB + ":" + passB + ":" + secB
	if mutate != nil {
		mutate(&cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	tokensPath := filepath.Join(dir, "tokens.yaml")
	seed := []auth.Entry{{Owner: "dev", Token: "0123456789abcdef0123456789abcdef", MaxTunnels: 2}}
	if err := auth.Save(tokensPath, seed); err != nil {
		t.Fatal(err)
	}
	loaded, err := auth.Load(tokensPath)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := auth.NewStore(loaded)
	if err != nil {
		t.Fatal(err)
	}
	users := uiusers.New([]uiusers.Entry{
		{Name: userA, Password: passA, TOTP: secA},
		{Name: userB, Password: passB, TOTP: secB},
	}, filepath.Join(dir, "ui_users"))
	w, err := traefikcfg.NewWriter(filepath.Join(dir, "tunnels.yml"), cfg.Domain, "test")
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(registry.Config{Domain: cfg.Domain, MaxPerOwner: 5})
	ui := New(Deps{
		Config: cfg, Registry: reg, Log: recorder.New(10, 10, 10), Writer: w,
		Version: "test", Started: time.Now(), Dropped: func() uint64 { return 0 },
		Tokens: tokens, TokensFile: tokensPath, Users: users,
		KickOwner: func(string) []string { return nil },
	})
	return ui, reg
}

func newClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       5 * time.Second,
	}
}

func request(t *testing.T, c *http.Client, method, rawURL string, form url.Values) (int, http.Header, string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, rawURL, body)
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(data)
}

// callJSON шлёт JSON-запрос с CSRF-заголовком.
func callJSON(t *testing.T, c *http.Client, method, rawURL, csrf string, body any) (int, string) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, rawURL, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

func code(t *testing.T, secret string) string {
	t.Helper()
	c, err := totp.Code(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func login(t *testing.T, c *http.Client, base, user, pass, secret string) string {
	t.Helper()
	status, hdr, body := request(t, c, "POST", base+"/login", url.Values{
		"user": {user}, "pass": {pass}, "code": {code(t, secret)},
	})
	if status != http.StatusSeeOther {
		t.Fatalf("вход %s: %d %s", user, status, body)
	}
	if len(hdr.Values("Set-Cookie")) == 0 {
		t.Fatalf("вход %s: нет cookie", user)
	}
	var session struct {
		CSRF string `json:"csrfToken"`
	}
	status, _, body = request(t, c, "GET", base+"/api/session", nil)
	if status != http.StatusOK {
		t.Fatalf("session: %d %s", status, body)
	}
	if err := json.Unmarshal([]byte(body), &session); err != nil {
		t.Fatal(err)
	}
	if session.CSRF == "" {
		t.Fatal("пустой CSRF-токен")
	}
	return session.CSRF
}

func TestRequiresLogin(t *testing.T) {
	ts := httptest.NewServer(newUI(t, nil))
	defer ts.Close()
	c := newClient(t)

	if status, _, body := request(t, c, "GET", ts.URL+"/api/stats", nil); status != http.StatusUnauthorized || !strings.Contains(body, "authentication required") {
		t.Fatalf("/api/stats без входа: %d %s", status, body)
	}
	status, hdr, _ := request(t, c, "GET", ts.URL+"/", nil)
	if status != http.StatusSeeOther || hdr.Get("Location") != "/login?next=%2F" {
		t.Fatalf("/ без входа: %d %s", status, hdr.Get("Location"))
	}
	status, hdr, body := request(t, c, "GET", ts.URL+"/login", nil)
	if status != http.StatusOK || !strings.Contains(body, "Код 2FA") {
		t.Fatalf("/login: %d %s", status, body)
	}
	if hdr.Get("Content-Security-Policy") == "" || hdr.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("нет защитных заголовков: %v", hdr)
	}
}

func TestLoginFlow(t *testing.T) {
	ts := httptest.NewServer(newUI(t, nil))
	defer ts.Close()
	c := newClient(t)

	status, _, body := request(t, c, "POST", ts.URL+"/login", url.Values{"user": {userA}, "pass": {"nope"}, "code": {code(t, secA)}})
	if status != http.StatusUnauthorized || !strings.Contains(body, "неверный логин или пароль") {
		t.Fatalf("неверный пароль: %d %s", status, body)
	}
	status, _, body = request(t, c, "POST", ts.URL+"/login", url.Values{"user": {userA}, "pass": {passA}, "code": {"000000"}})
	if status != http.StatusUnauthorized || !strings.Contains(body, "код 2FA") {
		t.Fatalf("неверный код: %d %s", status, body)
	}
	status, hdr, _ := request(t, c, "POST", ts.URL+"/login", url.Values{"user": {userA}, "pass": {passA}, "code": {code(t, secA)}, "next": {"/api/stats"}})
	if status != http.StatusSeeOther || hdr.Get("Location") != "/api/stats" {
		t.Fatalf("вход: %d %s", status, hdr.Get("Location"))
	}
	status, _, body = request(t, c, "GET", ts.URL+"/api/stats", nil)
	if status != http.StatusOK || !strings.Contains(body, "\"version\"") {
		t.Fatalf("stats после входа: %d %s", status, body)
	}
	status, _, body = request(t, c, "GET", ts.URL+"/api/session", nil)
	if status != http.StatusOK || !strings.Contains(body, "\"user\":\""+userA+"\"") {
		t.Fatalf("session: %d %s", status, body)
	}
	c2 := newClient(t)
	if status, _, body := request(t, c2, "POST", ts.URL+"/login", url.Values{"user": {userB}, "pass": {passB}, "code": {code(t, secB)}}); status != http.StatusSeeOther {
		t.Fatalf("вход b: %d %s", status, body)
	}
	if status, _, _ := request(t, c, "POST", ts.URL+"/logout", url.Values{}); status != http.StatusSeeOther {
		t.Fatalf("logout: %d", status)
	}
	if status, _, _ := request(t, c, "GET", ts.URL+"/api/stats", nil); status != http.StatusUnauthorized {
		t.Fatalf("stats после выхода: %d", status)
	}
}

func TestLoginRateLimit(t *testing.T) {
	ts := httptest.NewServer(newUI(t, func(c *config.Config) { c.Auth.FailuresPerMinute = 2 }))
	defer ts.Close()
	c := newClient(t)
	for i := 0; i < 2; i++ {
		if status, _, _ := request(t, c, "POST", ts.URL+"/login", url.Values{"user": {userA}, "pass": {"bad"}, "code": {"123456"}}); status != http.StatusUnauthorized {
			t.Fatalf("попытка %d: %d", i+1, status)
		}
	}
	status, hdr, _ := request(t, c, "POST", ts.URL+"/login", url.Values{"user": {userA}, "pass": {passA}, "code": {code(t, secA)}})
	if status != http.StatusTooManyRequests || hdr.Get("Retry-After") == "" {
		t.Fatalf("после лимита: %d", status)
	}
}

func TestLoginGetRedirectsWhenAuthenticated(t *testing.T) {
	ts := httptest.NewServer(newUI(t, nil))
	defer ts.Close()
	c := newClient(t)
	login(t, c, ts.URL, userA, passA, secA)
	status, hdr, _ := request(t, c, "GET", ts.URL+"/login", nil)
	if status != http.StatusSeeOther || hdr.Get("Location") != "/" {
		t.Fatalf("/login с сессией: %d %s", status, hdr.Get("Location"))
	}
}

func TestLogoutRequiresPost(t *testing.T) {
	ts := httptest.NewServer(newUI(t, nil))
	defer ts.Close()
	if status, _, _ := request(t, newClient(t), "GET", ts.URL+"/logout", nil); status != http.StatusMethodNotAllowed {
		t.Fatalf("GET /logout: %d", status)
	}
}

func TestCSRFRequired(t *testing.T) {
	ts := httptest.NewServer(newUI(t, nil))
	defer ts.Close()
	c := newClient(t)
	login(t, c, ts.URL, userA, passA, secA)
	if status, body := callJSON(t, c, "POST", ts.URL+"/api/tokens", "", map[string]any{"owner": "x", "maxTunnels": 1}); status != http.StatusForbidden {
		t.Fatalf("без CSRF: %d %s", status, body)
	}
	if status, body := callJSON(t, c, "DELETE", ts.URL+"/api/tokens/dev", "wrong", nil); status != http.StatusForbidden {
		t.Fatalf("неверный CSRF: %d %s", status, body)
	}
}

func TestTokenCRUD(t *testing.T) {
	u, _ := newHarness(t, nil)
	ts := httptest.NewServer(u)
	defer ts.Close()
	c := newClient(t)
	csrf := login(t, c, ts.URL, userA, passA, secA)

	status, body := callJSON(t, c, "POST", ts.URL+"/api/tokens", csrf, map[string]any{"owner": "newbie", "maxTunnels": 3})
	if status != http.StatusCreated || !strings.Contains(body, "\"token\"") {
		t.Fatalf("создание: %d %s", status, body)
	}
	var created struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	if _, ok := u.tokens.Lookup(created.Token); !ok {
		t.Fatal("новый токен не принимается")
	}
	raw, err := os.ReadFile(u.tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "newbie") {
		t.Fatalf("файл токенов: %s", raw)
	}

	if status, body := callJSON(t, c, "POST", ts.URL+"/api/tokens", csrf, map[string]any{"owner": "newbie"}); status != http.StatusConflict {
		t.Fatalf("дубликат: %d %s", status, body)
	}
	if status, body := callJSON(t, c, "POST", ts.URL+"/api/tokens", csrf, map[string]any{"owner": "BAD", "maxTunnels": 1}); status != http.StatusBadRequest {
		t.Fatalf("плохой owner: %d %s", status, body)
	}

	status, body = callJSON(t, c, "GET", ts.URL+"/api/tokens", "", nil)
	if status != http.StatusOK || !strings.Contains(body, "\"newbie\"") {
		t.Fatalf("список: %d %s", status, body)
	}

	if status, body := callJSON(t, c, "POST", ts.URL+"/api/tokens/newbie", csrf, map[string]any{"maxTunnels": 1}); status != http.StatusOK {
		t.Fatalf("лимит: %d %s", status, body)
	}

	status, body = callJSON(t, c, "POST", ts.URL+"/api/tokens/newbie/rotate", csrf, nil)
	if status != http.StatusOK {
		t.Fatalf("ротация: %d %s", status, body)
	}
	var rotated struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(body), &rotated); err != nil {
		t.Fatal(err)
	}
	if rotated.Token == created.Token {
		t.Fatal("токен не сменился")
	}
	if _, ok := u.tokens.Lookup(created.Token); ok {
		t.Fatal("старый токен всё ещё работает")
	}
	if _, ok := u.tokens.Lookup(rotated.Token); !ok {
		t.Fatal("новый токен не работает")
	}

	if status, body := callJSON(t, c, "DELETE", ts.URL+"/api/tokens/newbie", csrf, nil); status != http.StatusOK {
		t.Fatalf("удаление: %d %s", status, body)
	}
	if status, body := callJSON(t, c, "DELETE", ts.URL+"/api/tokens/dev", csrf, nil); status != http.StatusConflict {
		t.Fatalf("удаление последнего: %d %s", status, body)
	}
}

func TestUserCRUD(t *testing.T) {
	ts := httptest.NewServer(newUI(t, nil))
	defer ts.Close()
	admin := newClient(t)
	csrf := login(t, admin, ts.URL, userA, passA, secA)

	status, body := callJSON(t, admin, "POST", ts.URL+"/api/users", csrf, map[string]any{"name": "carol", "password": "secret123"})
	if status != http.StatusCreated {
		t.Fatalf("создание пользователя: %d %s", status, body)
	}
	var created struct {
		TOTPSecret string `json:"totpSecret"`
		OTPAuth    string `json:"otpauth"`
		QR         string `json:"qr"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	if created.TOTPSecret == "" || !strings.HasPrefix(created.OTPAuth, "otpauth://totp/") || !strings.HasPrefix(created.QR, "data:image/png;base64,") {
		t.Fatalf("секрет/QR: %s", body)
	}

	carol := newClient(t)
	login(t, carol, ts.URL, "carol", "secret123", created.TOTPSecret)

	if status, body := callJSON(t, admin, "POST", ts.URL+"/api/users/carol/password", csrf, map[string]any{"password": "newsecret1"}); status != http.StatusOK {
		t.Fatalf("смена пароля: %d %s", status, body)
	}
	carol2 := newClient(t)
	login(t, carol2, ts.URL, "carol", "newsecret1", created.TOTPSecret)

	status, body = callJSON(t, admin, "POST", ts.URL+"/api/users/carol/totp", csrf, nil)
	if status != http.StatusOK {
		t.Fatalf("сброс TOTP: %d %s", status, body)
	}
	var rotated struct {
		TOTPSecret string `json:"totpSecret"`
	}
	if err := json.Unmarshal([]byte(body), &rotated); err != nil {
		t.Fatal(err)
	}
	carol3 := newClient(t)
	if status, _, _ := request(t, carol3, "POST", ts.URL+"/login", url.Values{"user": {"carol"}, "pass": {"newsecret1"}, "code": {code(t, created.TOTPSecret)}}); status != http.StatusUnauthorized {
		t.Fatalf("старый TOTP принят: %d", status)
	}
	login(t, carol3, ts.URL, "carol", "newsecret1", rotated.TOTPSecret)

	if status, body := callJSON(t, admin, "DELETE", ts.URL+"/api/users/carol", csrf, nil); status != http.StatusOK {
		t.Fatalf("удаление: %d %s", status, body)
	}
	if status, _, _ := request(t, carol3, "GET", ts.URL+"/api/stats", nil); status != http.StatusUnauthorized {
		t.Fatalf("сессия удалённого жива: %d", status)
	}
	if status, body := callJSON(t, admin, "DELETE", ts.URL+"/api/users/"+userB, csrf, nil); status != http.StatusOK {
		t.Fatalf("удаление b: %d %s", status, body)
	}
	if status, body := callJSON(t, admin, "DELETE", ts.URL+"/api/users/"+userA, csrf, nil); status != http.StatusConflict {
		t.Fatalf("удаление последнего: %d %s", status, body)
	}
}

func TestTunnelOwnerVisible(t *testing.T) {
	u, reg := newHarness(t, nil)
	if _, err := reg.Reserve(registry.Options{
		Owner: "dev", Name: "demo", Local: "http://localhost:3000", HostHeader: "local",
		SessionID: "s1", Opener: fakeOpener{},
	}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(u)
	defer ts.Close()
	c := newClient(t)
	login(t, c, ts.URL, userA, passA, secA)

	status, _, body := request(t, c, "GET", ts.URL+"/api/tunnels", nil)
	if status != http.StatusOK || !strings.Contains(body, "\"owner\":\"dev\"") {
		t.Fatalf("владелец в туннелях: %d %s", status, body)
	}
	status, _, body = request(t, c, "GET", ts.URL+"/api/tokens", nil)
	if status != http.StatusOK || !strings.Contains(body, "\"tunnels\":[\"demo\"]") {
		t.Fatalf("туннели в токенах: %d %s", status, body)
	}
}

type fakeOpener struct{}

func (fakeOpener) OpenStream() (net.Conn, error) { return nil, errors.New("noop") }
func (fakeOpener) Close() error                  { return nil }

func TestSafeNext(t *testing.T) {
	cases := map[string]string{
		"":                     "/",
		"/":                    "/",
		"/api/stats?x=1":       "/api/stats?x=1",
		"//evil.example":       "/",
		"https://evil.example": "/",
		"evil":                 "/",
	}
	for in, want := range cases {
		if got := safeNext(in); got != want {
			t.Fatalf("safeNext(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestSessionStore(t *testing.T) {
	s := newSessionStore(time.Minute, 2)
	now := time.Now()
	id1, entry1, err := s.create(userA, now)
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := s.lookup(id1, now); !ok || e.user != userA || e.csrf != entry1.csrf {
		t.Fatalf("сессия не найдена: %+v", e)
	}
	if !entry1.expires.After(now) {
		t.Fatal("время истечения в прошлом")
	}
	if _, ok := s.lookup(id1, now.Add(2*time.Minute)); ok {
		t.Fatal("просроченная сессия принята")
	}
	if _, _, err := s.create(userB, now); err != nil {
		t.Fatal(err)
	}
	id3, _, err := s.create(userB, now)
	if err != nil {
		t.Fatal(err)
	}
	if s.count() > 2 {
		t.Fatalf("сессий больше лимита: %d", s.count())
	}
	if _, ok := s.lookup(id3, now); !ok {
		t.Fatal("новая сессия потерялась при эвикции")
	}
	if n := s.dropUser(userB); n == 0 {
		t.Fatal("dropUser не нашёл сессии")
	}
	if _, ok := s.lookup(id3, now); ok {
		t.Fatal("сессия не удалилась")
	}
}

func TestIndexAndStatic(t *testing.T) {
	ts := httptest.NewServer(newUI(t, nil))
	defer ts.Close()
	c := newClient(t)
	login(t, c, ts.URL, userA, passA, secA)
	if status, _, body := request(t, c, "GET", ts.URL+"/", nil); status != http.StatusOK || !strings.Contains(body, "tfwd") {
		t.Fatalf("index: %d", status)
	}
	if status, _, _ := request(t, c, "GET", ts.URL+"/static/app.js", nil); status != http.StatusOK {
		t.Fatalf("static: %d", status)
	}
	if status, _, _ := request(t, newClient(t), "GET", ts.URL+"/static/style.css", nil); status != http.StatusOK {
		t.Fatalf("static без сессии: %d", status)
	}
}
