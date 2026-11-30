package ui

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vasyakrg/traefik-forwarder/internal/config"
	"github.com/vasyakrg/traefik-forwarder/internal/recorder"
	"github.com/vasyakrg/traefik-forwarder/internal/registry"
	"github.com/vasyakrg/traefik-forwarder/internal/totp"
	"github.com/vasyakrg/traefik-forwarder/internal/traefikcfg"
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
	w, err := traefikcfg.NewWriter(filepath.Join(t.TempDir(), "tunnels.yml"), cfg.Domain, "test")
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(registry.Config{Domain: cfg.Domain})
	return New(Deps{
		Config: cfg, Registry: reg, Log: recorder.New(10, 10, 10), Writer: w,
		Version: "test", Started: time.Now(), Dropped: func() uint64 { return 0 },
	})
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

func code(t *testing.T, secret string) string {
	t.Helper()
	c, err := totp.Code(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return c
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

	// Неверный пароль.
	status, _, body := request(t, c, "POST", ts.URL+"/login", url.Values{"user": {userA}, "pass": {"nope"}, "code": {code(t, secA)}})
	if status != http.StatusUnauthorized || !strings.Contains(body, "неверный логин или пароль") {
		t.Fatalf("неверный пароль: %d %s", status, body)
	}
	// Верный пароль, неверный код.
	status, _, body = request(t, c, "POST", ts.URL+"/login", url.Values{"user": {userA}, "pass": {passA}, "code": {"000000"}})
	if status != http.StatusUnauthorized || !strings.Contains(body, "код 2FA") {
		t.Fatalf("неверный код: %d %s", status, body)
	}
	// Полный вход.
	status, hdr, _ := request(t, c, "POST", ts.URL+"/login", url.Values{"user": {userA}, "pass": {passA}, "code": {code(t, secA)}, "next": {"/api/stats"}})
	if status != http.StatusSeeOther || hdr.Get("Location") != "/api/stats" {
		t.Fatalf("вход: %d %s", status, hdr.Get("Location"))
	}
	status, _, body = request(t, c, "GET", ts.URL+"/api/stats", nil)
	if status != http.StatusOK || !strings.Contains(body, "\"version\"") {
		t.Fatalf("stats после входа: %d %s", status, body)
	}
	// Пользователь виден в /api/session.
	status, _, body = request(t, c, "GET", ts.URL+"/api/session", nil)
	if status != http.StatusOK || !strings.Contains(body, "\"user\":\""+userA+"\"") {
		t.Fatalf("session: %d %s", status, body)
	}
	// Второй пользователь тоже проходит со своим секретом.
	c2 := newClient(t)
	if status, _, body := request(t, c2, "POST", ts.URL+"/login", url.Values{"user": {userB}, "pass": {passB}, "code": {code(t, secB)}}); status != http.StatusSeeOther {
		t.Fatalf("вход b: %d %s", status, body)
	}
	// Выход закрывает сессию.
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
	if status, _, _ := request(t, c, "POST", ts.URL+"/login", url.Values{"user": {userA}, "pass": {passA}, "code": {code(t, secA)}}); status != http.StatusSeeOther {
		t.Fatalf("вход: %d", status)
	}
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
	id1, exp1, err := s.create(userA, now)
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := s.lookup(id1, now); !ok || e.user != userA {
		t.Fatalf("сессия не найдена: %+v", e)
	}
	if !exp1.After(now) {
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
	s.drop(id3)
	if _, ok := s.lookup(id3, now); ok {
		t.Fatal("сессия не удалилась")
	}
}

func TestIndexAndStatic(t *testing.T) {
	ts := httptest.NewServer(newUI(t, nil))
	defer ts.Close()
	c := newClient(t)
	if status, _, _ := request(t, c, "POST", ts.URL+"/login", url.Values{"user": {userA}, "pass": {passA}, "code": {code(t, secA)}}); status != http.StatusSeeOther {
		t.Fatalf("вход: %d", status)
	}
	if status, _, body := request(t, c, "GET", ts.URL+"/", nil); status != http.StatusOK || !strings.Contains(body, "tfwd") {
		t.Fatalf("index: %d", status)
	}
	if status, _, _ := request(t, c, "GET", ts.URL+"/static/app.js", nil); status != http.StatusOK {
		t.Fatalf("static: %d", status)
	}
	// Статика доступна и без сессии — иначе не отрисуется форма входа.
	if status, _, _ := request(t, newClient(t), "GET", ts.URL+"/static/style.css", nil); status != http.StatusOK {
		t.Fatalf("static без сессии: %d", status)
	}
}
