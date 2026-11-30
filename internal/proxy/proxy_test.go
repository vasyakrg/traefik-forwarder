package proxy

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"

	"github.com/vasyakrg/traefik-forwarder/internal/recorder"
	"github.com/vasyakrg/traefik-forwarder/internal/registry"
)

type pipeOpener struct {
	mu    sync.Mutex
	hosts []string
	body  string
	err   error
}

func (p *pipeOpener) OpenStream() (net.Conn, error) {
	if p.err != nil {
		return nil, p.err
	}
	server, client := net.Pipe()
	go func() {
		defer server.Close()
		req, err := http.ReadRequest(bufio.NewReader(server))
		if err != nil {
			return
		}
		p.mu.Lock()
		p.hosts = append(p.hosts, req.Host)
		p.mu.Unlock()
		body := p.body
		fmt.Fprintf(server, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
	}()
	return client, nil
}

func (p *pipeOpener) Close() error { return nil }

func (p *pipeOpener) lastHost() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.hosts) == 0 {
		return ""
	}
	return p.hosts[len(p.hosts)-1]
}

func newTunnel(op *pipeOpener) *registry.Tunnel {
	return &registry.Tunnel{Name: "demo", Local: "http://localhost:3000", HostHeader: "local", Opener: op}
}

func TestProxyPassthrough(t *testing.T) {
	op := &pipeOpener{body: "ok"}
	log := recorder.New(10, 10, 10)
	h := NewHandler(newTunnel(op), log, nil)

	req := httptest.NewRequest("GET", "http://demo.test.local/hello?x=1", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != 200 || rec.Body.String() != "ok" {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
	if op.lastHost() != "localhost:3000" {
		t.Fatalf("upstream host=%q", op.lastHost())
	}
	stats := log.TunnelStats("demo")
	if stats.Requests != 1 || stats.Status2xx != 1 {
		t.Fatalf("stats=%+v", stats)
	}
	recs := log.Records("demo", 0, 0)
	if len(recs) != 1 || recs[0].Path != "/hello?x=1" || recs[0].RespBytes != 2 {
		t.Fatalf("records=%+v", recs)
	}
}

func TestProxyAuth(t *testing.T) {
	op := &pipeOpener{body: "ok"}
	tun := newTunnel(op)
	tun.AuthUser, tun.AuthPass = "u", "p"
	log := recorder.New(10, 10, 10)
	h := NewHandler(tun, log, nil)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "http://demo.test.local/", nil))
	if rec.Code != 401 {
		t.Fatalf("без пароля code=%d", rec.Code)
	}
	if log.TunnelStats("demo").Status4xx != 1 {
		t.Fatal("401 не записан")
	}

	req := httptest.NewRequest("GET", "http://demo.test.local/", nil)
	req.SetBasicAuth("u", "p")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("с паролем code=%d", rec.Code)
	}
}

func TestProxyAllowIP(t *testing.T) {
	op := &pipeOpener{body: "ok"}
	tun := newTunnel(op)
	tun.Allow = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	log := recorder.New(10, 10, 10)
	h := NewHandler(tun, log, nil)

	req := httptest.NewRequest("GET", "http://demo.test.local/", nil)
	req.RemoteAddr = "203.0.113.5:1234"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("чужой IP code=%d", rec.Code)
	}

	req = httptest.NewRequest("GET", "http://demo.test.local/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("свой IP code=%d", rec.Code)
	}
}

func TestProxyOpenerError(t *testing.T) {
	op := &pipeOpener{err: fmt.Errorf("session closed")}
	log := recorder.New(10, 10, 10)
	h := NewHandler(newTunnel(op), log, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "http://demo.test.local/", nil))
	if rec.Code != 502 {
		t.Fatalf("code=%d", rec.Code)
	}
	if log.TunnelStats("demo").Status5xx != 1 {
		t.Fatal("502 не записан")
	}
}

func TestProxyHostHeader(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want string
	}{
		{"local", "localhost:3000"},
		{"tunnel", "demo.test.local"},
		{"explicit.example", "explicit.example"},
	} {
		op := &pipeOpener{body: "ok"}
		tun := newTunnel(op)
		tun.HostHeader = tc.mode
		h := NewHandler(tun, recorder.New(10, 10, 10), nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "http://demo.test.local/", nil))
		if op.lastHost() != tc.want {
			t.Fatalf("%s: host=%q, want %q", tc.mode, op.lastHost(), tc.want)
		}
	}
}
