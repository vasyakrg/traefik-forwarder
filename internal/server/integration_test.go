package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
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

	"github.com/coder/websocket"

	"github.com/vasyakrg/traefik-forwarder/internal/auth"
	"github.com/vasyakrg/traefik-forwarder/internal/client"
	"github.com/vasyakrg/traefik-forwarder/internal/clientstate"
	"github.com/vasyakrg/traefik-forwarder/internal/config"
	"github.com/vasyakrg/traefik-forwarder/internal/recorder"
	"github.com/vasyakrg/traefik-forwarder/internal/server"
	"github.com/vasyakrg/traefik-forwarder/internal/totp"
	"github.com/vasyakrg/traefik-forwarder/internal/traefikcfg"
)

const (
	testToken     = "0123456789abcdef0123456789abcdef"
	e2eTOTPSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
)

type harness struct {
	srv      *server.Server
	ts       *httptest.Server
	hc       *http.Client
	state    *clientstate.State
	sup      *client.Supervisor
	log      *recorder.Log
	cfg      config.Config
	dir      string
	cancel   context.CancelFunc
	upstream *httptest.Server
}

func newHarness(t *testing.T, grace time.Duration) *harness {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ws":
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.CloseNow()
			for {
				typ, data, err := c.Read(context.Background())
				if err != nil {
					return
				}
				if err := c.Write(context.Background(), typ, data); err != nil {
					return
				}
			}
		case "/echo":
			body, _ := io.ReadAll(r.Body)
			fmt.Fprintf(w, "echo:%d:%s", len(body), body)
		default:
			fmt.Fprintf(w, "upstream:%s:%s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(upstream.Close)

	dir := t.TempDir()
	cfg := config.Default()
	cfg.Domain = "test.local"
	cfg.PublicHosts.Connect = "connect.test.local"
	cfg.PublicHosts.UI = "ui.test.local"
	cfg.Listen = "127.0.0.1:0"
	cfg.Routers.File = filepath.Join(dir, "tunnels.yml")
	cfg.Routers.Debounce = 10 * time.Millisecond
	cfg.Registry.ReleaseGrace = grace
	cfg.Auth.TokensFile = filepath.Join(dir, "tokens.yaml")
	cfg.UI.Users = "e2e:secret:GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config: %v", err)
	}

	log := recorder.New(100, 100, 100)
	tokens, err := auth.NewStore([]auth.Entry{{Owner: "e2e", Token: testToken, MaxTunnels: 2}})
	if err != nil {
		t.Fatal(err)
	}
	writer, err := traefikcfg.NewWriter(cfg.Routers.File, cfg.Domain, "test")
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.New(server.Deps{Config: cfg, Logger: logger, Tokens: tokens, Recorder: log, Writer: writer, Version: "test"})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	srv.Start(ctx)
	// Ждём служебные циклы до удаления t.TempDir(): иначе отложенная запись
	// tunnels.yml успевает создать файл посреди RemoveAll.
	t.Cleanup(func() {
		cancel()
		srv.Wait()
	})
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	state := clientstate.New(100, 100)
	state.AddTunnel("demo", upstream.URL)
	sup := client.New(client.Options{
		Server: "http://connect.test.local", ServerAddr: ts.Listener.Addr().String(),
		Token: testToken, Version: "test",
	}, []client.Spec{{Name: "demo", Local: upstream.URL}}, state, logger)
	go sup.Start(ctx)
	t.Cleanup(cancel)

	return &harness{
		srv: srv, ts: ts, state: state, sup: sup, log: log, cfg: cfg, dir: dir, cancel: cancel, upstream: upstream,
		hc: &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, ts.Listener.Addr().String())
			},
		}},
	}
}

func (h *harness) waitTunnel(t *testing.T, want bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got := h.srv.Registry().Get("demo") != nil
		if got == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("туннель: ожидалось присутствие=%v", want)
}

func (h *harness) waitRouter(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(filepath.Join(h.dir, "tunnels.yml"))
		if err == nil && strings.Contains(string(data), "tfw-tunnel-demo") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	data, _ := os.ReadFile(filepath.Join(h.dir, "tunnels.yml"))
	t.Fatalf("роутер не появился в tunnels.yml: %s", data)
}

func TestEndToEnd(t *testing.T) {
	h := newHarness(t, 200*time.Millisecond)
	h.waitTunnel(t, true)
	h.waitRouter(t)

	resp, err := h.hc.Get("http://demo.test.local/hello?x=1")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "upstream:GET:/hello" {
		t.Fatalf("GET: code=%d body=%q", resp.StatusCode, body)
	}

	resp, err = h.hc.Post("http://demo.test.local/echo", "text/plain", strings.NewReader("hello body"))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "echo:10:hello body" {
		t.Fatalf("POST: %q", body)
	}

	if got := h.log.TunnelStats("demo"); got.Requests < 2 || got.Status2xx < 2 {
		t.Fatalf("stats=%+v", got)
	}

	// неизвестный хост
	resp, err = h.hc.Get("http://nope.test.local/")
	if err != nil {
		t.Fatalf("unknown host: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("unknown host: %d", resp.StatusCode)
	}

	// админ-UI: форма входа с TOTP и cookie-сессия.
	uiClient := &http.Client{
		Transport:     h.hc.Transport,
		Jar:           newJar(t),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	req, _ := http.NewRequest("GET", "http://ui.test.local/api/tunnels", nil)
	resp, err = uiClient.Do(req)
	if err != nil {
		t.Fatalf("ui: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("ui без сессии: %d", resp.StatusCode)
	}

	code, err := totp.Code(e2eTOTPSecret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"user": {"e2e"}, "pass": {"secret"}, "code": {code}}
	req, _ = http.NewRequest("POST", "http://ui.test.local/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err = uiClient.Do(req)
	if err != nil {
		t.Fatalf("ui login: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("ui login: %d", resp.StatusCode)
	}

	req, _ = http.NewRequest("GET", "http://ui.test.local/api/tunnels", nil)
	resp, err = uiClient.Do(req)
	if err != nil {
		t.Fatalf("ui auth: %v", err)
	}
	var payload struct {
		Tunnels []struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		} `json:"tunnels"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("ui json: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(payload.Tunnels) != 1 || payload.Tunnels[0].URL != "https://demo.test.local" {
		t.Fatalf("ui: code=%d payload=%+v", resp.StatusCode, payload)
	}
}

func newJar(t *testing.T) http.CookieJar {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return jar
}

func TestWebSocketThroughTunnel(t *testing.T) {
	h := newHarness(t, 200*time.Millisecond)
	h.waitTunnel(t, true)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws://demo.test.local/ws", &websocket.DialOptions{HTTPClient: h.hc})
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer ws.CloseNow()
	if err := ws.Write(ctx, websocket.MessageText, []byte("ping")); err != nil {
		t.Fatalf("ws write: %v", err)
	}
	_, data, err := ws.Read(ctx)
	if err != nil {
		t.Fatalf("ws read: %v", err)
	}
	if string(data) != "ping" {
		t.Fatalf("ws echo=%q", data)
	}
}

func TestDisableAndEnable(t *testing.T) {
	h := newHarness(t, 100*time.Millisecond)
	h.waitTunnel(t, true)

	h.sup.Disable("demo")
	h.waitTunnel(t, false)

	resp, err := h.hc.Get("http://demo.test.local/")
	if err != nil {
		t.Fatalf("after disable: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("after disable: %d", resp.StatusCode)
	}

	h.sup.Enable("demo")
	h.waitTunnel(t, true)
	resp, err = h.hc.Get("http://demo.test.local/again")
	if err != nil {
		t.Fatalf("after enable: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("after enable: %d", resp.StatusCode)
	}
}
