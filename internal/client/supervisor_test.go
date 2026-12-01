package client

import (
	"log/slog"
	"testing"

	"github.com/vasyakrg/traefik-forwarder/internal/clientstate"
)

func newTestSupervisor(t *testing.T) (*Supervisor, *clientstate.State) {
	t.Helper()
	state := clientstate.New(10, 10)
	sup := New(Options{Server: "https://connect.example.com", Token: "token"}, nil, state, slog.New(slog.DiscardHandler))
	return sup, state
}

func TestSupervisorAddAndRemove(t *testing.T) {
	sup, state := newTestSupervisor(t)
	if names := sup.Names(); len(names) != 0 {
		t.Fatalf("старт без туннелей: %v", names)
	}
	if err := sup.Add(Spec{Name: "app", Local: "http://localhost:3000"}); err != nil {
		t.Fatal(err)
	}
	if names := sup.Names(); len(names) != 1 || names[0] != "app" {
		t.Fatalf("Names=%v", names)
	}
	if snap := state.Snapshot(); len(snap) != 1 || snap[0].Name != "app" {
		t.Fatalf("Snapshot=%v", snap)
	}
	if err := sup.Add(Spec{Name: "app", Local: "http://localhost:3001"}); err == nil {
		t.Fatal("дубль имени должен быть ошибкой")
	}
	if err := sup.Remove("app"); err != nil {
		t.Fatal(err)
	}
	if len(sup.Names()) != 0 {
		t.Fatalf("после удаления остались: %v", sup.Names())
	}
	if len(state.Snapshot()) != 0 {
		t.Fatalf("состояние не очищено: %v", state.Snapshot())
	}
	if err := sup.Remove("app"); err == nil {
		t.Fatal("повторное удаление должно давать ошибку")
	}
}

func TestSupervisorAddRandomName(t *testing.T) {
	sup, _ := newTestSupervisor(t)
	if err := sup.Add(Spec{Local: "http://localhost:3000"}); err != nil {
		t.Fatal(err)
	}
	names := sup.Names()
	if len(names) != 1 || len(names[0]) != 8 {
		t.Fatalf("случайное имя: %v", names)
	}
}
