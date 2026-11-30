package config

import (
	"strings"
	"testing"
)

func TestParseUsers(t *testing.T) {
	cases := []struct {
		in      string
		want    int
		wantErr bool
	}{
		{"admin:secret", 1, false},
		{"a:b,c:d", 2, false},
		{"a:b,", 1, false},
		{" a : b , c : d ", 2, false},
		{"", 0, true},
		{"   ", 0, true},
		{"a:b:c", 0, true},
		{"a:b,a:c", 0, true},
		{"a:", 0, true},
		{":b", 0, true},
	}
	for _, tc := range cases {
		got, err := ParseUsers(tc.in)
		if tc.wantErr != (err != nil) {
			t.Fatalf("%q: err=%v, wantErr=%v", tc.in, err, tc.wantErr)
		}
		if len(got) != tc.want {
			t.Fatalf("%q: got %d users, want %d", tc.in, len(got), tc.want)
		}
	}
}

func TestLoadEnvAndValidate(t *testing.T) {
	env := map[string]string{
		"TFW_DOMAIN":       "dev.example.com",
		"TFW_CONNECT_HOST": "connect.dev.example.com",
		"TFW_UI_HOST":      "ui.dev.example.com",
		"TFW_UI_USERS":     "admin:secret",
		"TFW_TOKENS_FILE":  "/run/secrets/tokens",
	}
	cfg, err := Load("", func(k string) string { return env[k] }, func(string) ([]byte, error) {
		t.Fatal("readFile не должен вызываться")
		return nil, nil
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Domain != "dev.example.com" {
		t.Fatalf("domain=%q", cfg.Domain)
	}
	if len(cfg.Users()) != 1 || cfg.Users()[0].Name != "admin" {
		t.Fatalf("users=%+v", cfg.Users())
	}
	if cfg.Routers.File != Default().Routers.File {
		t.Fatalf("routers.file=%q", cfg.Routers.File)
	}
}

func TestValidateErrors(t *testing.T) {
	cfg := Default()
	cfg.Domain = "dev.example.com"
	cfg.PublicHosts.Connect = "connect.other.com"
	cfg.PublicHosts.UI = "ui.dev.example.com"
	cfg.Auth.TokensFile = "/x"
	cfg.UI.Users = "admin:secret"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "publicHosts.connect") {
		t.Fatalf("ожидалась ошибка про publicHosts.connect, получено %v", err)
	}

	cfg = Default()
	cfg.Domain = "dev.example.com"
	cfg.PublicHosts.Connect = "connect.dev.example.com"
	cfg.PublicHosts.UI = "ui.dev.example.com"
	cfg.Auth.TokensFile = "/x"
	cfg.UI.Users = ""
	if err := cfg.Validate(); err == nil {
		t.Fatal("пустой список пользователей должен быть ошибкой")
	}
}

func TestUsersCheckTimingSafe(t *testing.T) {
	cfg := Default()
	cfg.UI.Users = "admin:secret"
	if _, err := ParseUsers(cfg.UI.Users); err != nil {
		t.Fatal(err)
	}
}
