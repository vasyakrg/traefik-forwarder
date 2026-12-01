package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vasyakrg/traefik-forwarder/internal/clientstate"
)

type fakeCtl struct {
	disabled []string
	enabled  []string
}

func (f *fakeCtl) Disable(name string) { f.disabled = append(f.disabled, name) }
func (f *fakeCtl) Enable(name string)  { f.enabled = append(f.enabled, name) }

func TestViewShowsLocalError(t *testing.T) {
	state := clientstate.New(10, 10)
	state.AddTunnel("demo", "http://localhost:3000")
	state.SetRegistered("demo", "https://demo.example.com")
	state.SetLocalError("demo", "порт 3000 на localhost никто не слушает — проверьте, что сервис запущен")

	m := New(Options{State: state, Control: &fakeCtl{}, Server: "https://connect.example.com", Version: "test"})
	updated, _ := m.Update(refreshMsg{})
	view := updated.(Model).View()
	t.Logf("View:\n%s", view)
	if !strings.Contains(view, "никто не слушает") || !strings.Contains(view, "⚠ demo") {
		t.Fatalf("в TUI нет предупреждения:\n%s", view)
	}
}

func TestModelKeys(t *testing.T) {
	state := clientstate.New(10, 10)
	state.AddTunnel("alpha", "http://localhost:3001")
	state.AddTunnel("beta", "http://localhost:3002")
	ctl := &fakeCtl{}
	m := New(Options{State: state, Control: ctl, Server: "https://connect.example.com", UIAddr: "127.0.0.1:4040", Version: "test"})

	updated, _ := m.Update(refreshMsg{})
	m = updated.(Model)
	if len(m.tunnels) != 2 {
		t.Fatalf("tunnels=%d", len(m.tunnels))
	}
	if view := m.View(); view == "" {
		t.Fatal("пустой View")
	}

	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if m.selected != 1 {
		t.Fatalf("selected=%d", m.selected)
	}

	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d")})
	m = updated.(Model)
	if len(ctl.disabled) != 1 || ctl.disabled[0] != "beta" {
		t.Fatalf("disabled=%v", ctl.disabled)
	}

	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("e")})
	if len(ctl.enabled) != 1 || ctl.enabled[0] != "beta" {
		t.Fatalf("enabled=%v", ctl.enabled)
	}

	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m = updated.(Model)
	if m.selected != 0 {
		t.Fatalf("selected=%d", m.selected)
	}

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")})
	if cmd == nil {
		t.Fatal("q должен вернуть команду выхода")
	}
}
func TestViewShowsConnectErrorAndConfigPath(t *testing.T) {
	state := clientstate.New(10, 10)
	state.AddTunnel("app", "http://localhost:3000")
	state.SetStatus("app", clientstate.StatusError, "сервер отклонил токен (401)")

	m := New(Options{State: state, Control: &fakeCtl{}, Server: "https://connect.example.com", ConfigPath: "/home/u/.tfw/config.yaml", Version: "test"})
	updated, _ := m.Update(refreshMsg{})
	view := updated.(Model).View()
	t.Logf("View:\n%s", view)
	if !strings.Contains(view, "✖ app") || !strings.Contains(view, "401") {
		t.Fatalf("в TUI нет причины сбоя:\n%s", view)
	}
	if !strings.Contains(view, "/home/u/.tfw/config.yaml") {
		t.Fatalf("в TUI нет пути к конфигу:\n%s", view)
	}
}

func TestViewEmptyStatePointsToUI(t *testing.T) {
	state := clientstate.New(10, 10)
	m := New(Options{State: state, Control: &fakeCtl{}, Server: "https://connect.example.com", UIAddr: "127.0.0.1:4040", Version: "test"})
	updated, _ := m.Update(refreshMsg{})
	view := updated.(Model).View()
	if !strings.Contains(view, "туннелей нет") || !strings.Contains(view, "127.0.0.1:4040") {
		t.Fatalf("пустой экран не подсказывает, где добавить туннель:\n%s", view)
	}
}
