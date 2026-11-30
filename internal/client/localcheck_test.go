package client

import (
	"bufio"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"syscall"
	"testing"

	"github.com/vasyakrg/traefik-forwarder/internal/clientstate"
)

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func TestLocalTarget(t *testing.T) {
	cases := []struct {
		local, addr, port string
		bad               bool
	}{
		{local: "http://localhost:3000", addr: "localhost:3000", port: "3000"},
		{local: "https://example.test", addr: "example.test:443", port: "443"},
		{local: "http://127.0.0.1", addr: "127.0.0.1:80", port: "80"},
		{local: "http://[::1]:8080", addr: "[::1]:8080", port: "8080"},
		{local: "localhost:3000", bad: true},
	}
	for _, c := range cases {
		addr, port, err := localTarget(c.local)
		if c.bad {
			if err == nil {
				t.Errorf("%s: ожидали ошибку, получили %s", c.local, addr)
			}
			continue
		}
		if err != nil || addr != c.addr || port != c.port {
			t.Errorf("%s: addr=%q port=%q err=%v", c.local, addr, port, err)
		}
	}
}

func TestProbeLocalOpenAndClosed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	local := "http://" + ln.Addr().String()
	if err := probeLocal(local); err != nil {
		t.Fatalf("слушающий порт: %v", err)
	}
	if msg := localProblem(local, nil); msg != "" {
		t.Fatalf("живой сервис не должен давать проблему: %q", msg)
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	err = probeLocal(local)
	if err == nil {
		t.Fatal("закрытый порт должен давать ошибку")
	}
	msg := localProblem(local, err)
	if !strings.Contains(msg, "никто не слушает") || !strings.Contains(msg, "проверьте") {
		t.Fatalf("сообщение не объясняет причину: %q", msg)
	}
}

func TestLocalProblemExplains(t *testing.T) {
	const local = "http://localhost:3000"

	if msg := localProblem(local, syscall.ECONNREFUSED); !strings.Contains(msg, "порт 3000 на localhost никто не слушает") {
		t.Fatalf("refused: %q", msg)
	}
	if msg := localProblem(local, timeoutErr{}); !strings.Contains(msg, "не ответил за") {
		t.Fatalf("timeout: %q", msg)
	}
	tlsErr := tlsHandshakeError{errors.New("x509: certificate signed by unknown authority")}
	if msg := localProblem(local, tlsErr); !strings.Contains(msg, "--insecure") {
		t.Fatalf("tls: %q", msg)
	}
	if msg := localProblem("localhost:3000", syscall.ECONNREFUSED); !strings.Contains(msg, "некорректный локальный адрес") {
		t.Fatalf("bad local: %q", msg)
	}
	if msg := localProblem(local, errors.New("dial tcp: что-то пошло не так")); !strings.Contains(msg, "localhost:3000") {
		t.Fatalf("generic: %q", msg)
	}
}

func testWorker(local string) (*worker, *clientstate.State) {
	state := clientstate.New(10, 10)
	state.AddTunnel("demo", local)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return &worker{spec: Spec{Name: "demo", Local: local}, state: state, logger: logger, wake: make(chan struct{}, 1)}, state
}

func TestObserveLocalReportsTransitionsOnly(t *testing.T) {
	w, state := testWorker("http://127.0.0.1:1")

	w.observeLocal(syscall.ECONNREFUSED)
	got, _ := state.Get("demo")
	if !strings.Contains(got.LocalError, "никто не слушает") {
		t.Fatalf("localError=%q", got.LocalError)
	}
	if ev := state.Events(0, 0); len(ev) != 1 || ev[0].Kind != "local-down" {
		t.Fatalf("events=%+v", ev)
	}

	w.observeLocal(syscall.ECONNREFUSED) // тот же переход — без нового события
	if ev := state.Events(0, 0); len(ev) != 1 {
		t.Fatalf("повторное событие: %+v", ev)
	}

	w.observeLocal(nil)
	if got, _ := state.Get("demo"); got.LocalError != "" {
		t.Fatalf("после восстановления localError=%q", got.LocalError)
	}
	if ev := state.Events(0, 0); len(ev) != 2 || ev[0].Kind != "local-up" {
		t.Fatalf("events=%+v", ev)
	}
}

func TestForwardExplainsDeadPort(t *testing.T) {
	w, state := testWorker("http://127.0.0.1:1")
	client, server := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.forward(client)
	}()

	raw, err := io.ReadAll(bufio.NewReader(server))
	if err != nil {
		t.Fatalf("чтение ответа: %v", err)
	}
	<-done
	resp := string(raw)
	if !strings.Contains(resp, "502 Bad Gateway") {
		t.Fatalf("ответ=%q", resp)
	}
	if !strings.Contains(resp, "никто не слушает") || !strings.Contains(resp, "проверьте") {
		t.Fatalf("в ответе нет подсказки: %q", resp)
	}
	if got, _ := state.Get("demo"); got.LocalError == "" {
		t.Fatal("состояние туннеля не обновилось")
	}
}
