// Package client поднимает WSS+yamux-сессии к серверу и проксирует трафик в локальные сервисы.
package client

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"github.com/vasyakrg/traefik-forwarder/internal/clientstate"
	"github.com/vasyakrg/traefik-forwarder/internal/protocol"
)

const (
	dialTimeout    = 10 * time.Second
	registerWait   = 15 * time.Second
	minBackoff     = time.Second
	maxBackoff     = 30 * time.Second
	wsMessageLimit = 64 << 10
)

// Spec — описание одного туннеля.
type Spec struct {
	Name       string
	Local      string
	HostHeader string
	AuthUser   string
	AuthPass   string
	AllowIPs   []string
}

// Options — общие настройки клиента.
type Options struct {
	Server     string
	ServerAddr string
	Token      string
	Version    string
	Insecure   bool // не проверять сертификат локального https-таргета
}

// Supervisor управляет набором туннелей.
type Supervisor struct {
	opts    Options
	state   *clientstate.State
	logger  *slog.Logger
	mu      sync.Mutex
	work    map[string]*worker
	ctx     context.Context
	started bool
	wg      sync.WaitGroup
}

type worker struct {
	spec    Spec
	opts    Options
	state   *clientstate.State
	logger  *slog.Logger
	enabled atomic.Bool
	wake    chan struct{}
	closed  chan struct{}
	once    sync.Once
	mu      sync.Mutex
	cancel  context.CancelFunc
	localMu sync.Mutex
	localOK string // последнее объяснение состояния локального сервиса
}

type fatalError struct{ err error }

func (e fatalError) Error() string { return e.err.Error() }
func (e fatalError) Unwrap() error { return e.err }

// New создаёт супервизор.
func New(opts Options, specs []Spec, state *clientstate.State, logger *slog.Logger) *Supervisor {
	s := &Supervisor{opts: opts, state: state, logger: logger, work: make(map[string]*worker, len(specs))}
	for _, spec := range specs {
		w := newWorker(spec, opts, state, logger)
		w.enabled.Store(true)
		s.work[spec.Name] = w
	}
	return s
}

func newWorker(spec Spec, opts Options, state *clientstate.State, logger *slog.Logger) *worker {
	w := &worker{spec: spec, opts: opts, state: state, logger: logger, wake: make(chan struct{}, 1), closed: make(chan struct{})}
	w.enabled.Store(true)
	return w
}

// Start запускает все туннели и ждёт отмены ctx. Туннели, добавленные
// через Add во время работы, стартуют сразу.
func (s *Supervisor) Start(ctx context.Context) {
	s.mu.Lock()
	s.ctx = ctx
	s.started = true
	workers := make([]*worker, 0, len(s.work))
	for _, w := range s.work {
		workers = append(workers, w)
	}
	s.mu.Unlock()

	for _, w := range workers {
		s.spawn(w)
	}
	s.wg.Wait()
}

func (s *Supervisor) spawn(w *worker) {
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		w.run(ctx)
	}()
}

// Add подключает новый туннель на лету (из локального UI) — перезапуск не нужен.
func (s *Supervisor) Add(spec Spec) error {
	if spec.Name == "" {
		spec.Name = RandomName()
	}
	s.mu.Lock()
	if _, ok := s.work[spec.Name]; ok {
		s.mu.Unlock()
		return fmt.Errorf("туннель %q уже есть", spec.Name)
	}
	w := newWorker(spec, s.opts, s.state, s.logger)
	s.work[spec.Name] = w
	started := s.started
	s.mu.Unlock()

	s.state.AddTunnel(spec.Name, spec.Local)
	s.state.AddEvent("added", spec.Name, spec.Local)
	s.logger.Info("туннель добавлен", "name", spec.Name, "local", spec.Local)
	if started {
		s.spawn(w)
	}
	return nil
}

// Remove останавливает туннель и убирает его из списка.
func (s *Supervisor) Remove(name string) error {
	s.mu.Lock()
	w, ok := s.work[name]
	if ok {
		delete(s.work, name)
	}
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("туннель %q не найден", name)
	}
	w.stop()
	s.state.RemoveTunnel(name)
	s.state.AddEvent("removed", name, "удалён пользователем")
	s.logger.Info("туннель удалён", "name", name)
	return nil
}

// Disable отключает туннель и запрещает авто-реконнект.
func (s *Supervisor) Disable(name string) {
	s.mu.Lock()
	w, ok := s.work[name]
	s.mu.Unlock()
	if !ok {
		return
	}
	w.enabled.Store(false)
	w.interrupt()
	w.forgetLocal()
	s.state.SetLocalError(name, "")
	s.state.AddEvent("disabled", name, "отключён пользователем")
}

// Enable снова включает туннель.
func (s *Supervisor) Enable(name string) {
	s.mu.Lock()
	w, ok := s.work[name]
	s.mu.Unlock()
	if !ok {
		return
	}
	w.enabled.Store(true)
	select {
	case w.wake <- struct{}{}:
	default:
	}
	s.state.AddEvent("enabled", name, "включён пользователем")
}

// Names — имена туннелей в порядке создания.
func (s *Supervisor) Names() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.work))
	for name := range s.work {
		out = append(out, name)
	}
	return out
}

func (w *worker) stopped() bool {
	select {
	case <-w.closed:
		return true
	default:
		return false
	}
}

// stop гасит сессию и цикл переподключений: туннель удалён из UI.
func (w *worker) stop() {
	w.enabled.Store(false)
	w.once.Do(func() { close(w.closed) })
	w.interrupt()
}

func (w *worker) interrupt() {
	w.mu.Lock()
	if w.cancel != nil {
		w.cancel()
	}
	w.mu.Unlock()
}

func (w *worker) setCancel(c context.CancelFunc) {
	w.mu.Lock()
	w.cancel = c
	w.mu.Unlock()
}

func (w *worker) run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go w.monitorLocal(ctx)
	backoff := minBackoff
	for {
		if ctx.Err() != nil || w.stopped() {
			return
		}
		if !w.enabled.Load() {
			w.state.SetStatus(w.spec.Name, clientstate.StatusDisabled, "")
			select {
			case <-ctx.Done():
				return
			case <-w.closed:
				return
			case <-w.wake:
			}
			backoff = minBackoff
			continue
		}

		sctx, cancel := context.WithCancel(ctx)
		w.setCancel(cancel)
		registered, err := w.session(sctx)
		cancel()
		w.setCancel(nil)

		if ctx.Err() != nil || w.stopped() {
			return
		}
		if err != nil {
			var fatal fatalError
			if errors.As(err, &fatal) {
				w.enabled.Store(false)
				w.state.SetStatus(w.spec.Name, clientstate.StatusError, fatal.Error())
				w.state.AddEvent("fatal", w.spec.Name, fatal.Error())
				w.logger.Error("туннель остановлен", "name", w.spec.Name, "error", fatal.Error())
				continue
			}
			w.state.SetStatus(w.spec.Name, clientstate.StatusReconnecting, err.Error())
			w.state.AddEvent("reconnect", w.spec.Name, err.Error())
			w.logger.Warn("соединение потеряно, переподключаемся", "name", w.spec.Name, "error", err, "backoff", backoff.String())
		}
		if registered {
			backoff = minBackoff
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func (w *worker) session(ctx context.Context) (bool, error) {
	target, err := wsURL(w.opts.Server)
	if err != nil {
		return false, fatalError{err}
	}
	hc := httpClient(w.opts)
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+w.opts.Token)

	ws, resp, err := websocket.Dial(ctx, target, &websocket.DialOptions{HTTPClient: hc, HTTPHeader: hdr})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			return false, fatalError{errors.New("сервер отклонил токен (401)")}
		}
		if resp != nil && resp.StatusCode == http.StatusTooManyRequests {
			return false, errors.New("слишком много неудачных попыток, подождите минуту")
		}
		return false, fmt.Errorf("подключение к %s: %w", target, err)
	}
	defer ws.CloseNow()

	nc := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	ys, err := yamux.Client(nc, yamuxConfig())
	if err != nil {
		return false, fmt.Errorf("yamux: %w", err)
	}
	defer ys.Close()

	go func() {
		<-ctx.Done()
		_ = ys.Close()
	}()

	ctrl, err := ys.OpenStream()
	if err != nil {
		return false, fmt.Errorf("control stream: %w", err)
	}
	enc := protocol.NewEncoder(ctrl)
	msg := protocol.Message{
		V: protocol.Version, Type: protocol.TypeRegister,
		Name: w.spec.Name, Local: w.spec.Local, HostHeader: w.spec.HostHeader,
		AllowIPs: w.spec.AllowIPs, ClientVersion: w.opts.Version,
	}
	if w.spec.AuthUser != "" {
		msg.Auth = &protocol.Auth{User: w.spec.AuthUser, Pass: w.spec.AuthPass}
	}
	if err := enc.Encode(msg); err != nil {
		return false, fmt.Errorf("register: %w", err)
	}

	_ = ctrl.SetReadDeadline(time.Now().Add(registerWait))
	dec := protocol.NewDecoder(ctrl, wsMessageLimit)
	reply, err := dec.Decode()
	_ = ctrl.SetReadDeadline(time.Time{})
	if err != nil {
		return false, fmt.Errorf("ответ на register: %w", err)
	}
	switch reply.Type {
	case protocol.TypeError:
		return false, fatalError{fmt.Errorf("сервер: %s (%s)", reply.Message, reply.Code)}
	case protocol.TypeRegistered:
		w.state.SetRegistered(w.spec.Name, reply.URL)
		w.state.AddEvent("connected", w.spec.Name, reply.Owner)
		w.logger.Info("туннель поднят", "name", w.spec.Name, "url", reply.URL, "local", w.spec.Local)
	default:
		return false, fmt.Errorf("неожиданный ответ сервера: %q", reply.Type)
	}

	go w.readControl(dec, ys)

	for {
		stream, err := ys.AcceptStream()
		if err != nil {
			return true, nil
		}
		go w.forward(stream)
	}
}

func (w *worker) readControl(dec *protocol.Decoder, ys *yamux.Session) {
	for {
		msg, err := dec.Decode()
		if err != nil {
			_ = ys.Close()
			return
		}
		switch msg.Type {
		case protocol.TypeStats:
			w.state.SetStats(w.spec.Name, msg)
		case protocol.TypeRequest:
			w.state.AddRequest(w.spec.Name, msg)
		}
	}
}

func (w *worker) forward(stream net.Conn) {
	defer stream.Close()
	conn, err := dialLocal(w.spec.Local, w.opts.Insecure)
	if err != nil {
		w.observeLocal(err)
		writeHTTPError(stream, localProblem(w.spec.Local, err))
		return
	}
	w.observeLocal(nil)
	defer conn.Close()

	errc := make(chan error, 2)
	go func() {
		_, err := io.Copy(conn, stream)
		errc <- err
	}()
	go func() {
		_, err := io.Copy(stream, conn)
		errc <- err
	}()
	<-errc
	_ = conn.Close()
	_ = stream.Close()
	<-errc
}

func dialLocal(local string, insecure bool) (net.Conn, error) {
	u, err := url.Parse(local)
	if err != nil {
		return nil, err
	}
	addr, _, err := localTarget(local)
	if err != nil {
		return nil, err
	}
	d := &net.Dialer{Timeout: dialTimeout}
	conn, err := d.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" {
		return conn, nil
	}
	tc := tls.Client(conn, &tls.Config{ServerName: u.Hostname(), InsecureSkipVerify: insecure})
	_ = tc.SetDeadline(time.Now().Add(dialTimeout))
	if err := tc.Handshake(); err != nil {
		_ = conn.Close()
		return nil, tlsHandshakeError{err}
	}
	_ = tc.SetDeadline(time.Time{})
	return tc, nil
}

func writeHTTPError(w io.Writer, hint string) {
	body := "tunnel: локальный сервис недоступен — " + hint + "\n"
	fmt.Fprintf(w, "HTTP/1.1 502 Bad Gateway\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
}

// monitorLocal следит за локальным портом: разработчик должен узнать о проблеме
// сразу, а не по пустому 502 в браузере.
func (w *worker) monitorLocal(ctx context.Context) {
	w.checkLocal()
	t := time.NewTicker(localProbeInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.checkLocal()
		}
	}
}

func (w *worker) checkLocal() {
	if !w.enabled.Load() {
		return
	}
	w.observeLocal(probeLocal(w.spec.Local))
}

// observeLocal запоминает состояние локального сервиса и сообщает только о переходах,
// чтобы не засорять лог одинаковым сообщением на каждый запрос.
func (w *worker) observeLocal(err error) {
	msg := localProblem(w.spec.Local, err)
	w.localMu.Lock()
	prev := w.localOK
	w.localOK = msg
	w.localMu.Unlock()
	if prev == msg {
		return
	}
	w.state.SetLocalError(w.spec.Name, msg)
	if msg == "" {
		if prev != "" {
			w.state.AddEvent("local-up", w.spec.Name, "локальный сервис снова отвечает")
			w.logger.Info("локальный сервис снова отвечает", "name", w.spec.Name, "local", w.spec.Local)
		}
		return
	}
	w.state.AddEvent("local-down", w.spec.Name, msg)
	w.logger.Warn(msg, "name", w.spec.Name, "local", w.spec.Local)
}

// forgetLocal сбрасывает запомненное состояние, чтобы после включения проверить заново.
func (w *worker) forgetLocal() {
	w.localMu.Lock()
	w.localOK = ""
	w.localMu.Unlock()
}

func wsURL(server string) (string, error) {
	u, err := url.Parse(server)
	if err != nil {
		return "", fmt.Errorf("server: %w", err)
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return "", fmt.Errorf("server: неподдерживаемая схема %q", u.Scheme)
	}
	u.Path = path.Join(u.Path, "/_tunnel")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func httpClient(opts Options) *http.Client {
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         dialer.DialContext,
		TLSHandshakeTimeout: dialTimeout,
		ForceAttemptHTTP2:   false,
		TLSClientConfig:     &tls.Config{NextProtos: []string{"http/1.1"}},
	}
	if opts.ServerAddr != "" {
		addr := opts.ServerAddr
		tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, addr)
		}
	}
	return &http.Client{Transport: tr}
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

// RandomName — имя туннеля, если пользователь не задал своё.
func RandomName() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz234567"
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "tunnel"
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

// RedactToken скрывает токен в логах.
func RedactToken(t string) string {
	if len(t) <= 8 {
		return "***"
	}
	return t[:4] + "…" + t[len(t)-4:]
}
