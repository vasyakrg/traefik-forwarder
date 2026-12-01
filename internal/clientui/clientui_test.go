package clientui

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vasyakrg/traefik-forwarder/internal/clientstate"
)

type fakeCtl struct {
	added    []TunnelSpec
	removed  []string
	disabled []string
	enabled  []string
	shutdown bool
}

func (f *fakeCtl) Disable(name string) { f.disabled = append(f.disabled, name) }
func (f *fakeCtl) Enable(name string)  { f.enabled = append(f.enabled, name) }
func (f *fakeCtl) Shutdown()           { f.shutdown = true }

func (f *fakeCtl) Add(spec TunnelSpec) (string, error) {
	if spec.Name == "" {
		spec.Name = "random"
	}
	f.added = append(f.added, spec)
	return spec.Name, nil
}

func (f *fakeCtl) Remove(name string) error {
	f.removed = append(f.removed, name)
	return nil
}

func newTestServer(t *testing.T) (*Server, *fakeCtl) {
	t.Helper()
	state := clientstate.New(10, 10)
	state.AddTunnel("app", "http://localhost:3000")
	ctl := &fakeCtl{}
	return New(state, ctl, slog.New(slog.DiscardHandler)), ctl
}

func do(t *testing.T, s *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestAddTunnelFromUI(t *testing.T) {
	s, ctl := newTestServer(t)
	rec := do(t, s, http.MethodPost, "/api/tunnels", `{"name":"Demo","local":"3000"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("код=%d тело=%s", rec.Code, rec.Body.String())
	}
	if len(ctl.added) != 1 {
		t.Fatalf("added=%v", ctl.added)
	}
	got := ctl.added[0]
	if got.Name != "demo" {
		t.Fatalf("имя=%q, ожидалось в нижнем регистре", got.Name)
	}
	if got.Local != "http://localhost:3000" {
		t.Fatalf("local=%q", got.Local)
	}
}

func TestAddTunnelRejectsEmptyLocal(t *testing.T) {
	s, ctl := newTestServer(t)
	rec := do(t, s, http.MethodPost, "/api/tunnels", `{"local":"  "}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("код=%d", rec.Code)
	}
	if len(ctl.added) != 0 {
		t.Fatalf("не должно было добавиться: %v", ctl.added)
	}
}

func TestRemoveTunnelFromUI(t *testing.T) {
	s, ctl := newTestServer(t)
	rec := do(t, s, http.MethodPost, "/api/tunnels/app/remove", "{}")
	if rec.Code != http.StatusOK {
		t.Fatalf("код=%d тело=%s", rec.Code, rec.Body.String())
	}
	if len(ctl.removed) != 1 || ctl.removed[0] != "app" {
		t.Fatalf("removed=%v", ctl.removed)
	}
}

func TestTunnelsListAndPostDispatch(t *testing.T) {
	s, _ := newTestServer(t)
	rec := do(t, s, http.MethodGet, "/api/tunnels", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"app"`) {
		t.Fatalf("код=%d тело=%s", rec.Code, rec.Body.String())
	}
	if rec := do(t, s, http.MethodPut, "/api/tunnels", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT должен быть отклонён, код=%d", rec.Code)
	}
}

func TestPostWithoutJSONRejected(t *testing.T) {
	s, _ := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/tunnels", strings.NewReader("local=3000"))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("код=%d", rec.Code)
	}
}
