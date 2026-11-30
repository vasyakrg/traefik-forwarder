package registry

import (
	"errors"
	"net"
	"testing"
	"time"
)

type fakeOpener struct{ closed int }

func (f *fakeOpener) OpenStream() (net.Conn, error) { return nil, errors.New("no stream") }
func (f *fakeOpener) Close() error                  { f.closed++; return nil }

func newRegistry(now *time.Time) (*Registry, *int) {
	changes := 0
	r := New(Config{
		Domain:       "dev.example.com",
		ReleaseGrace: 30 * time.Second,
		MaxTunnels:   2,
		MaxPerOwner:  1,
		Reserved:     []string{"connect"},
		Now:          func() time.Time { return *now },
		OnChange:     func() { changes++ },
	})
	return r, &changes
}

func opts(name, owner, sid string) Options {
	return Options{Owner: owner, Name: name, Local: "http://localhost:3000", SessionID: sid, Opener: &fakeOpener{}}
}

func TestReserveAndConflict(t *testing.T) {
	now := time.Unix(1000, 0)
	r, changes := newRegistry(&now)

	if _, err := r.Reserve(opts("demo", "alice", "s1")); err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if *changes == 0 {
		t.Fatal("OnChange не вызван")
	}
	if got := r.Get("demo"); got == nil || got.Owner != "alice" {
		t.Fatalf("Get=%+v", got)
	}
	if _, err := r.Reserve(opts("demo", "bob", "s2")); !errors.Is(err, ErrTaken) {
		t.Fatalf("ожидался ErrTaken, получено %v", err)
	}
	// тот же владелец переподключается — разрешено, старое соединение закрывается
	if _, err := r.Reserve(opts("demo", "alice", "s3")); err != nil {
		t.Fatalf("reclaim: %v", err)
	}
}

func TestNamesAndReserved(t *testing.T) {
	now := time.Unix(1000, 0)
	r, _ := newRegistry(&now)
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"connect", ErrReserved},
		{"-bad", ErrInvalidName},
		{"UPPER", ErrInvalidName},
		{"ok-name1", nil},
	} {
		_, err := r.Reserve(opts(tc.name, "alice", "s"))
		if !errors.Is(err, tc.err) {
			t.Fatalf("%q: err=%v, want %v", tc.name, err, tc.err)
		}
	}
}

func TestLimits(t *testing.T) {
	now := time.Unix(1000, 0)
	r, _ := newRegistry(&now)
	if _, err := r.Reserve(opts("a", "alice", "s1")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reserve(opts("b", "alice", "s2")); !errors.Is(err, ErrLimit) {
		t.Fatalf("per-owner: %v", err)
	}
	if _, err := r.Reserve(opts("c", "bob", "s3")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reserve(opts("d", "carol", "s4")); !errors.Is(err, ErrLimit) {
		t.Fatalf("max tunnels: %v", err)
	}
}

func TestGrace(t *testing.T) {
	now := time.Unix(1000, 0)
	r, _ := newRegistry(&now)
	tun, err := r.Reserve(opts("demo", "alice", "s1"))
	if err != nil {
		t.Fatal(err)
	}
	r.Release("demo", "wrong-session")
	if r.Get("demo") == nil {
		t.Fatal("Release с чужим sessionID не должен работать")
	}
	r.Release(tun.Name, "s1")
	if r.Get("demo") == nil {
		t.Fatal("в grace туннель должен оставаться")
	}
	if names := r.Names(); len(names) != 1 || names[0] != "demo" {
		t.Fatalf("Names=%v", names)
	}
	now = now.Add(31 * time.Second)
	gone := r.Expire()
	if len(gone) != 1 || gone[0] != "demo" {
		t.Fatalf("Expire=%v", gone)
	}
	if r.Get("demo") != nil {
		t.Fatal("после grace туннель должен исчезнуть")
	}
}

func TestReclaimWithinGrace(t *testing.T) {
	now := time.Unix(1000, 0)
	r, _ := newRegistry(&now)
	tun, _ := r.Reserve(opts("demo", "alice", "s1"))
	r.Release(tun.Name, "s1")
	now = now.Add(5 * time.Second)
	if _, err := r.Reserve(opts("demo", "bob", "s2")); !errors.Is(err, ErrTaken) {
		t.Fatalf("чужой не должен занять имя в grace: %v", err)
	}
	if _, err := r.Reserve(opts("demo", "alice", "s3")); err != nil {
		t.Fatalf("владелец должен переиспользовать имя: %v", err)
	}
}
