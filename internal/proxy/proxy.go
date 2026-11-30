// Package proxy публикует один туннель в HTTP: auth, allowlist и обратный прокси в yamux-стрим.
package proxy

import (
	"bufio"
	"context"
	"crypto/subtle"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/vasyakrg/traefik-forwarder/internal/recorder"
	"github.com/vasyakrg/traefik-forwarder/internal/registry"
)

const (
	maxPathLen = 512
	maxUALen   = 256
)

type ctxKey struct{}

type emitFunc func(status int, size int64, errMsg string)

// NewHandler собирает обработчик публичного URL туннеля.
func NewHandler(t *registry.Tunnel, log *recorder.Log, onRecord func(recorder.Record)) http.Handler {
	rp := &httputil.ReverseProxy{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return t.Opener.OpenStream()
			},
			DisableKeepAlives:     true,
			DisableCompression:    true, // не трогаем Content-Encoding локального сервиса
			ForceAttemptHTTP2:     false,
			ExpectContinueTimeout: time.Second,
		},
		FlushInterval: -1, // SSE и WebSocket без задержек
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "tunnel"
			pr.Out.Host = upstreamHost(t, pr.In.Host)
			pr.Out.Header.Set("X-Tunnel-Name", t.Name)
			pr.Out.Header.Set("X-Real-IP", clientIP(pr.In))
			if pr.Out.Header.Get("X-Forwarded-Host") == "" {
				pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
			}
			if pr.Out.Header.Get("X-Forwarded-Proto") == "" {
				pr.Out.Header.Set("X-Forwarded-Proto", "https")
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if e, ok := r.Context().Value(ctxKey{}).(emitFunc); ok {
				e(http.StatusBadGateway, 0, err.Error())
			}
			http.Error(w, "tunnel unavailable", http.StatusBadGateway)
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !authorized(t, r) {
			w.Header().Set("WWW-Authenticate", "Basic realm=\"tunnel\"")
			rec := newRecord(t, r)
			rec.Status = http.StatusUnauthorized
			publish(log, onRecord, rec)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		if !allowedIP(t, r) {
			rec := newRecord(t, r)
			rec.Status = http.StatusForbidden
			publish(log, onRecord, rec)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}

		start := time.Now()
		rw := &responseWriter{ResponseWriter: w}
		var body *bytesCounter
		if r.Body != nil && r.Body != http.NoBody {
			body = &bytesCounter{rc: r.Body}
			r.Body = body
		}

		var recorded bool
		emit := func(status int, size int64, errMsg string) {
			if recorded {
				return
			}
			recorded = true
			rec := newRecord(t, r)
			rec.Status = status
			rec.DurMs = float64(time.Since(start).Microseconds()) / 1000
			if body != nil {
				rec.ReqBytes = body.n
			}
			rec.RespBytes = size
			rec.Err = errMsg
			publish(log, onRecord, rec)
		}
		rw.onHijack = func() { emit(http.StatusSwitchingProtocols, rw.bytes, "") }
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, emitFunc(emit)))
		defer func() {
			status := rw.status
			if status == 0 {
				status = http.StatusOK
			}
			emit(status, rw.bytes, "")
		}()
		rp.ServeHTTP(rw, r)
	})
}

func publish(log *recorder.Log, onRecord func(recorder.Record), rec recorder.Record) {
	rec = log.Add(rec)
	if onRecord != nil {
		onRecord(rec)
	}
}

func authorized(t *registry.Tunnel, r *http.Request) bool {
	if t.AuthUser == "" {
		return true
	}
	user, pass, ok := r.BasicAuth()
	if !ok {
		return false
	}
	uOK := subtle.ConstantTimeCompare([]byte(user), []byte(t.AuthUser)) == 1
	pOK := subtle.ConstantTimeCompare([]byte(pass), []byte(t.AuthPass)) == 1
	return uOK && pOK
}

func allowedIP(t *registry.Tunnel, r *http.Request) bool {
	if len(t.Allow) == 0 {
		return true
	}
	addr, err := netip.ParseAddr(clientIP(r))
	if err != nil {
		return false
	}
	for _, p := range t.Allow {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func upstreamHost(t *registry.Tunnel, incoming string) string {
	switch t.HostHeader {
	case "", "local":
		if u, err := url.Parse(t.Local); err == nil && u.Host != "" {
			return u.Host
		}
		return "localhost"
	case "tunnel":
		return incoming
	default:
		return t.HostHeader
	}
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			ip := strings.TrimSpace(parts[i])
			if _, err := netip.ParseAddr(ip); err == nil {
				return ip
			}
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func newRecord(t *registry.Tunnel, r *http.Request) recorder.Record {
	path := r.URL.RequestURI()
	if len(path) > maxPathLen {
		path = path[:maxPathLen]
	}
	ua := r.UserAgent()
	if len(ua) > maxUALen {
		ua = ua[:maxUALen]
	}
	return recorder.Record{
		Tunnel:    t.Name,
		Host:      r.Host,
		Method:    r.Method,
		Path:      path,
		ClientIP:  clientIP(r),
		UserAgent: ua,
	}
}

type bytesCounter struct {
	rc io.ReadCloser
	n  int64
}

func (b *bytesCounter) Read(p []byte) (int, error) {
	if b.rc == nil {
		return 0, io.EOF
	}
	n, err := b.rc.Read(p)
	b.n += int64(n)
	return n, err
}

func (b *bytesCounter) Close() error {
	if b.rc == nil {
		return nil
	}
	return b.rc.Close()
}

type responseWriter struct {
	http.ResponseWriter
	status   int
	bytes    int64
	onHijack func()
}

func (w *responseWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *responseWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

func (w *responseWriter) Flush() {
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *responseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, brw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		if w.status == 0 {
			w.status = http.StatusSwitchingProtocols
		}
		if w.onHijack != nil {
			w.onHijack()
		}
	}
	return conn, brw, err
}

// Unwrap нужен http.ResponseController (Flush/Hijack) и тестам.
func (w *responseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
