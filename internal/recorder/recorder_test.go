package recorder

import (
	"testing"
)

func TestRecordsAndSeq(t *testing.T) {
	l := New(2, 10, 10)
	for i := 0; i < 3; i++ {
		l.Add(Record{Tunnel: "demo", Method: "GET", Path: "/", Status: 200})
	}
	if got := l.Records("", 0, 0); len(got) != 3 || got[0].Seq != 3 || got[2].Seq != 1 {
		t.Fatalf("Records=%+v", got)
	}
	if got := l.Records("", 1, 0); len(got) != 2 || got[0].Seq != 3 {
		t.Fatalf("since=1: %+v", got)
	}
	if got := l.Records("", 0, 1); len(got) != 1 || got[0].Seq != 3 {
		t.Fatalf("limit=1: %+v", got)
	}
	if got := l.Records("nope", 0, 0); len(got) != 0 {
		t.Fatalf("чужой туннель: %+v", got)
	}
	// кольцо на туннель = 2
	if got := l.Records("demo", 0, 0); len(got) != 2 {
		t.Fatalf("per-tunnel ring: %d", len(got))
	}
}

func TestStats(t *testing.T) {
	l := New(100, 100, 10)
	l.Add(Record{Tunnel: "demo", Status: 200, DurMs: 10, RespBytes: 100})
	l.Add(Record{Tunnel: "demo", Status: 404, DurMs: 20, RespBytes: 50})
	l.Add(Record{Tunnel: "demo", Status: 500, DurMs: 30, RespBytes: 10})
	st := l.TunnelStats("demo")
	if st.Requests != 3 || st.Status2xx != 1 || st.Status4xx != 1 || st.Status5xx != 1 {
		t.Fatalf("stats=%+v", st)
	}
	if st.BytesOut != 160 {
		t.Fatalf("bytes=%d", st.BytesOut)
	}
	if st.AvgMs < 19.9 || st.AvgMs > 20.1 {
		t.Fatalf("avg=%f", st.AvgMs)
	}
	if st.P95Ms < 29 {
		t.Fatalf("p95=%f", st.P95Ms)
	}
	g := l.GlobalStats()
	if g.Requests != 3 {
		t.Fatalf("global=%+v", g)
	}
}

func TestEvents(t *testing.T) {
	l := New(10, 10, 2)
	l.AddEvent(Event{Kind: "connected", Tunnel: "a"})
	l.AddEvent(Event{Kind: "disconnected", Tunnel: "a"})
	l.AddEvent(Event{Kind: "expired", Tunnel: "a"})
	ev := l.Events(0, 0)
	if len(ev) != 2 || ev[0].Seq != 3 {
		t.Fatalf("events=%+v", ev)
	}
	if got := l.Events(2, 0); len(got) != 1 || got[0].Seq != 3 {
		t.Fatalf("since=2: %+v", got)
	}
}

func TestPercentile(t *testing.T) {
	values := []float64{5, 1, 3, 2, 4}
	got, ok := percentile(values, 95)
	if !ok || got != 5 {
		t.Fatalf("p95=%v ok=%v", got, ok)
	}
	if _, ok := percentile(nil, 95); ok {
		t.Fatal("пустой набор")
	}
}
