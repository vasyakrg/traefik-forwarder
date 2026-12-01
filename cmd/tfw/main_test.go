package main

import (
	"strings"
	"testing"
)

// Регрессия: "tfw 9428 --token X" раньше молча завершался (flag обрывает
// разбор на первом не-флаге, а ошибка «лишние аргументы» не печаталась).
func TestParseFlagsAfterPositional(t *testing.T) {
	o, err := parse([]string{"9428", "--token", "tok", "--server-addr", "connect.example.com:443", "--no-tui"}, false)
	if err != nil {
		t.Fatalf("разбор: %v", err)
	}
	if o.positional != "9428" {
		t.Fatalf("positional=%q", o.positional)
	}
	if o.token != "tok" {
		t.Fatalf("token=%q", o.token)
	}
	if o.serverAddr != "connect.example.com:443" {
		t.Fatalf("server-addr=%q", o.serverAddr)
	}
	if !o.noTUI {
		t.Fatal("--no-tui после порта не применился")
	}
}

func TestParseRepeatedTunnelAfterPositional(t *testing.T) {
	o, err := parse([]string{"3000", "--tunnel", "app=http://localhost:3000", "--tunnel", "api=http://localhost:8080"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.tunnels) != 2 {
		t.Fatalf("tunnels=%v", o.tunnels)
	}
}

func TestParseEqualsFormAndBool(t *testing.T) {
	o, err := parse([]string{"3000", "--token=tok", "--no-ui"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if o.token != "tok" || !o.noUI {
		t.Fatalf("token=%q noUI=%v", o.token, o.noUI)
	}
}

func TestParseExtraPositional(t *testing.T) {
	_, err := parse([]string{"3000", "4000"}, false)
	if err == nil || !strings.Contains(err.Error(), "лишние аргументы") {
		t.Fatalf("ожидалась ошибка про лишние аргументы, получили %v", err)
	}
}

func TestCheckServerAddr(t *testing.T) {
	if err := checkServerAddr("connect.example.com:443"); err != nil {
		t.Fatalf("host:port должен приниматься: %v", err)
	}
	for _, bad := range []string{"https://connect.example.com", "connect.example.com", "127.0.0.1"} {
		if err := checkServerAddr(bad); err == nil {
			t.Fatalf("%q должен быть отклонён", bad)
		}
	}
	if err := checkServerAddr("https://connect.example.com"); !strings.Contains(err.Error(), "--server") {
		t.Fatalf("ошибка должна подсказывать --server: %v", err)
	}
}
