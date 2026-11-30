package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"github.com/vasyakrg/traefik-forwarder/internal/protocol"
	"github.com/vasyakrg/traefik-forwarder/internal/proxy"
	"github.com/vasyakrg/traefik-forwarder/internal/recorder"
	"github.com/vasyakrg/traefik-forwarder/internal/registry"
)

const (
	registerTimeout = 10 * time.Second
	errorGrace      = 2 * time.Second
	statsInterval   = 5 * time.Second
	nameAlphabet    = "abcdefghijklmnopqrstuvwxyz234567"
)

func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ip := remoteIP(r)
	if !s.limiter.allow(ip) {
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}
	token := bearerToken(r)
	identity, ok := s.tokens.Lookup(token)
	if !ok {
		s.limiter.fail(ip)
		s.log.AddEvent(recorder.Event{Kind: "auth_failed", Message: "неверный токен, ip " + ip})
		s.logger.Warn("отказ в подключении: неверный токен", "ip", ip)
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // авторизация — Bearer-токен, не cookie
		CompressionMode:    websocket.CompressionDisabled,
	})
	if err != nil {
		s.logger.Warn("websocket accept", "error", err, "ip", ip)
		return
	}
	defer ws.CloseNow()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	nc := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	ys, err := yamux.Server(nc, yamuxConfig())
	if err != nil {
		s.logger.Warn("yamux server", "error", err)
		return
	}
	defer ys.Close()

	ctrl, err := acceptControl(ys)
	if err != nil {
		s.logger.Warn("control stream", "error", err, "ip", ip)
		return
	}
	enc := protocol.NewEncoder(ctrl)

	ctrl.SetReadDeadline(time.Now().Add(registerTimeout))
	dec := protocol.NewDecoder(ctrl, s.cfg.Limits.WSMessageMax)
	msg, err := dec.Decode()
	ctrl.SetReadDeadline(time.Time{})
	if err != nil {
		_ = enc.Encode(protocol.ErrorMessage("invalid_request", "не удалось прочитать register: "+err.Error()))
		s.waitClose(ys)
		return
	}
	if err := protocol.Validate(msg); err != nil {
		_ = enc.Encode(protocol.ErrorMessage("invalid_request", err.Error()))
		s.waitClose(ys)
		return
	}
	if msg.Type != protocol.TypeRegister {
		_ = enc.Encode(protocol.ErrorMessage("invalid_request", "первым сообщением должен быть register"))
		s.waitClose(ys)
		return
	}

	name := strings.ToLower(strings.TrimSpace(msg.Name))
	if name == "" {
		name = randomName()
	}
	var authUser, authPass string
	if msg.Auth != nil {
		authUser, authPass = msg.Auth.User, msg.Auth.Pass
		if authUser == "" || authPass == "" {
			_ = enc.Encode(protocol.ErrorMessage("invalid_request", "auth: нужны и логин, и пароль"))
			s.waitClose(ys)
			return
		}
	}

	sessionID := randomID()
	opener := &sessionOpener{y: ys}
	tun, err := s.reg.Reserve(registry.Options{
		Owner:         identity.Owner,
		Name:          name,
		Local:         msg.Local,
		HostHeader:    msg.HostHeader,
		AuthUser:      authUser,
		AuthPass:      authPass,
		AllowIPs:      msg.AllowIPs,
		ClientVersion: msg.ClientVersion,
		SessionID:     sessionID,
		Opener:        opener,
		MaxTunnels:    identity.MaxTunnels,
	})
	if err != nil {
		_ = enc.Encode(protocol.ErrorMessage(errorCode(err), err.Error()))
		s.logger.Info("туннель не зарегистрирован", "name", name, "owner", identity.Owner, "error", err)
		s.waitClose(ys)
		return
	}

	cw := newControlWriter(enc, s.cfg.Limits.ControlQueue)
	handle := &sessionHandle{id: sessionID, session: ys, cw: cw}
	s.sessions.Store(sessionID, handle)
	defer func() {
		s.sessions.Delete(sessionID)
		cw.close()
		s.reg.Release(tun.Name, sessionID)
		s.log.AddEvent(recorder.Event{Kind: "disconnected", Tunnel: tun.Name, Owner: tun.Owner})
		s.logger.Info("туннель отключён", "name", tun.Name, "owner", tun.Owner)
	}()

	if err := enc.Encode(protocol.Message{
		V: protocol.Version, Type: protocol.TypeRegistered,
		Name: tun.Name, URL: "https://" + tun.Name + "." + s.cfg.Domain, Owner: tun.Owner,
	}); err != nil {
		return
	}

	s.proxies.Store(tun.Name, proxy.NewHandler(tun, s.log, cw.pushRequest))
	s.log.AddEvent(recorder.Event{Kind: "connected", Tunnel: tun.Name, Owner: tun.Owner, Message: msg.ClientVersion})
	s.logger.Info("туннель подключён", "name", tun.Name, "owner", tun.Owner, "local", tun.Local, "version", msg.ClientVersion, "ip", ip)

	go cw.run()
	go s.statsLoop(ctx, cw, tun.Name)
	go s.controlReadLoop(dec, ys)

	<-ys.CloseChan()
}

func (s *Server) statsLoop(ctx context.Context, cw *controlWriter, name string) {
	t := time.NewTicker(statsInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			st := s.log.TunnelStats(name)
			cw.push(protocol.Message{
				V: protocol.Version, Type: protocol.TypeStats,
				Requests: st.Requests, Status2xx: st.Status2xx, Status3xx: st.Status3xx,
				Status4xx: st.Status4xx, Status5xx: st.Status5xx,
				BytesIn: st.BytesIn, BytesOut: st.BytesOut, RPS: st.RPS,
				Dropped: cw.dropped.Load(),
			})
		}
	}
}

func (s *Server) controlReadLoop(dec *protocol.Decoder, ys *yamux.Session) {
	for {
		msg, err := dec.Decode()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				s.logger.Debug("control stream завершён", "error", err)
			}
			_ = ys.Close()
			return
		}
		if msg.Type == protocol.TypeDeregister {
			_ = ys.Close()
			return
		}
	}
}

func (s *Server) waitClose(ys *yamux.Session) {
	select {
	case <-ys.CloseChan():
	case <-time.After(errorGrace):
		_ = ys.Close()
	}
}

func acceptControl(ys *yamux.Session) (net.Conn, error) {
	type result struct {
		conn net.Conn
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		conn, err := ys.AcceptStream()
		ch <- result{conn: conn, err: err}
	}()
	select {
	case res := <-ch:
		return res.conn, res.err
	case <-time.After(registerTimeout):
		return nil, errors.New("клиент не открыл control-стрим")
	}
}

type sessionOpener struct {
	y *yamux.Session
}

func (o *sessionOpener) OpenStream() (net.Conn, error) { return o.y.OpenStream() }
func (o *sessionOpener) Close() error                  { return o.y.Close() }

type sessionHandle struct {
	id      string
	session *yamux.Session
	cw      *controlWriter
}

func (h *sessionHandle) Close() error    { return h.session.Close() }
func (h *sessionHandle) Dropped() uint64 { return h.cw.dropped.Load() }

type controlWriter struct {
	enc     *protocol.Encoder
	ch      chan protocol.Message
	dropped atomic.Uint64
	done    chan struct{}
	once    sync.Once
}

func newControlWriter(enc *protocol.Encoder, queue int) *controlWriter {
	if queue < 1 {
		queue = 64
	}
	return &controlWriter{enc: enc, ch: make(chan protocol.Message, queue), done: make(chan struct{})}
}

func (cw *controlWriter) run() {
	for {
		select {
		case <-cw.done:
			return
		case msg := <-cw.ch:
			if err := cw.enc.Encode(msg); err != nil {
				cw.close()
				return
			}
		}
	}
}

func (cw *controlWriter) push(msg protocol.Message) {
	select {
	case cw.ch <- msg:
	default:
		cw.dropped.Add(1)
	}
}

func (cw *controlWriter) pushRequest(rec recorder.Record) {
	cw.push(protocol.Message{
		V: protocol.Version, Type: protocol.TypeRequest,
		Seq: rec.Seq, TS: rec.TS, Method: rec.Method, Path: rec.Path,
		Status: rec.Status, DurMs: rec.DurMs, ReqBytes: rec.ReqBytes,
		RespBytes: rec.RespBytes, IP: rec.ClientIP,
	})
}

func (cw *controlWriter) close() {
	cw.once.Do(func() { close(cw.done) })
}

type limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	fails  map[string][]time.Time
	now    func() time.Time
}

func newLimiter(perMinute int) *limiter {
	return &limiter{max: perMinute, window: time.Minute, fails: make(map[string][]time.Time), now: time.Now}
}

func (l *limiter) allow(ip string) bool {
	if l.max <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := l.now().Add(-l.window)
	kept := l.fails[ip][:0]
	for _, t := range l.fails[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	l.fails[ip] = kept
	return len(kept) < l.max
}

func (l *limiter) fail(ip string) {
	if l.max <= 0 {
		return
	}
	l.mu.Lock()
	l.fails[ip] = append(l.fails[ip], l.now())
	l.mu.Unlock()
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "bearer "
	if len(h) < len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(h[len(prefix):])
}

func remoteIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func yamuxConfig() *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = true
	cfg.KeepAliveInterval = 15 * time.Second
	cfg.ConnectionWriteTimeout = 30 * time.Second
	cfg.StreamOpenTimeout = 10 * time.Second
	cfg.StreamCloseTimeout = 30 * time.Second
	cfg.LogOutput = io.Discard
	return cfg
}

func randomName() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "tunnel"
	}
	for i := range b {
		b[i] = nameAlphabet[int(b[i])%len(nameAlphabet)]
	}
	return string(b)
}

func randomID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "session"
	}
	return hex.EncodeToString(b)
}

func errorCode(err error) string {
	switch {
	case errors.Is(err, registry.ErrTaken):
		return "name_taken"
	case errors.Is(err, registry.ErrLimit):
		return "limit"
	case errors.Is(err, registry.ErrReserved), errors.Is(err, registry.ErrInvalidName):
		return "invalid_name"
	case errors.Is(err, registry.ErrInvalidTarget):
		return "invalid_target"
	default:
		return "internal"
	}
}
