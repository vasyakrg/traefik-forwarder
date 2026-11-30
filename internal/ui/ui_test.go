package ui

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/vasyakrg/traefik-forwarder/internal/config"
	"github.com/vasyakrg/traefik-forwarder/internal/recorder"
	"github.com/vasyakrg/traefik-forwarder/internal/registry"
	"github.com/vasyakrg/traefik-forwarder/internal/traefikcfg"
)

func newUI(t *testing.T) *UI {
	t.Helper()
	cfg := config.Default()
	cfg.Domain = "test.local"
	cfg.PublicHosts.Connect = "connect.test.local"
	cfg.PublicHosts.UI = "ui.test.local"
	cfg.Auth.TokensFile = "/x"
	cfg.UI.Users = "a:1,b:2"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	w, err := traefikcfg.NewWriter(filepath.Join(t.TempDir(), "tunnels.yml"), cfg.Domain, "test")
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(registry.Config{Domain: cfg.Domain})
	return New(Deps{
		Config: cfg, Registry: reg, Log: recorder.New(10, 10, 10), Writer: w,
		Version: "test", Started: time.Now(), Dropped: func() uint64 { return 0 },
	})
}

func TestMultiUserAuth(t *testing.T) {
	ts := httptest.NewServer(newUI(t))
	defer ts.Close()

	check := func(user, pass string, want int) {
		req, _ := http.NewRequest("GET", ts.URL+"/api/stats", nil)
		if user != "" {
			req.SetBasicAuth(user, pass)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s/%s: code=%d, want %d", user, pass, resp.StatusCode, want)
		}
		if want == 401 && resp.Header.Get("WWW-Authenticate") == "" {
			t.Fatal("нет WWW-Authenticate")
		}
	}
	check("a", "1", 200)
	check("b", "2", 200)
	check("a", "2", 401)
	check("nobody", "x", 401)
	check("", "", 401)
}

func TestIndexAndStatic(t *testing.T) {
	ts := httptest.NewServer(newUI(t))
	defer ts.Close()

	req, _ := http.NewRequest("GET", ts.URL+"/", nil)
	req.SetBasicAuth("a", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("index code=%d", resp.StatusCode)
	}
	req, _ = http.NewRequest("GET", ts.URL+"/static/app.js", nil)
	req.SetBasicAuth("a", "1")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != 200 {
		t.Fatalf("static code=%d", resp2.StatusCode)
	}
}
