package clientstate

import (
	"strings"
	"testing"

	"github.com/vasyakrg/traefik-forwarder/internal/protocol"
)

func TestState(t *testing.T) {
	s := New(2, 3)
	s.AddTunnel("demo", "http://localhost:3000")
	s.AddTunnel("demo", "http://localhost:3000") // дубликат игнорируется
	s.SetStatus("demo", StatusConnecting, "")
	s.SetRegistered("demo", "https://demo.example.com")
	s.SetStats("demo", protocol.Message{Requests: 5, Status2xx: 4, BytesOut: 100})

	got, ok := s.Get("demo")
	if !ok || got.URL != "https://demo.example.com" || got.Status != StatusConnected || got.Stats.Requests != 5 {
		t.Fatalf("tunnel=%+v", got)
	}

	for i := 1; i <= 4; i++ {
		s.AddRequest("demo", protocol.Message{Seq: uint64(i), Status: 200})
	}
	recs := s.Requests("demo", 0, 0)
	if len(recs) != 2 || recs[0].Seq != 4 {
		t.Fatalf("ring: %+v", recs)
	}
	if recs := s.Requests("demo", 3, 1); len(recs) != 1 || recs[0].Seq != 4 {
		t.Fatalf("since/limit: %+v", recs)
	}

	s.SetLocalError("demo", "порт 3000 никто не слушает")
	if got, _ := s.Get("demo"); !strings.Contains(got.LocalError, "никто не слушает") {
		t.Fatalf("localError=%q", got.LocalError)
	}
	s.SetLocalError("demo", "")
	if got, _ := s.Get("demo"); got.LocalError != "" {
		t.Fatalf("localError не сброшен: %q", got.LocalError)
	}

	s.AddEvent("connected", "demo", "")
	s.AddEvent("disconnected", "demo", "")
	ev := s.Events(0, 0)
	if len(ev) != 2 || ev[0].Seq != 2 {
		t.Fatalf("events=%+v", ev)
	}

	if snap := s.Snapshot(); len(snap) != 1 {
		t.Fatalf("snapshot=%+v", snap)
	}
}
