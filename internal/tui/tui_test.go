package tui

import (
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
