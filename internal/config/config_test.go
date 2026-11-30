package config

import (
	"strings"
	"testing"
	"time"
)

// testSecret — валидный base32-секрет TOTP (RFC 6238).
const testSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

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
		{"admin:secret:" + testSecret, 1, false},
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
	if got, _ := ParseUsers("admin:secret:" + strings.ToLower(testSecret)); len(got) != 1 || got[0].TOTP != testSecret {
		t.Fatalf("секрет не нормализован: %+v", got)
	}
}

func TestLoadEnvAndValidate(t *testing.T) {
	env := map[string]string{
		"TFW_DOMAIN":       "dev.example.com",
		"TFW_CONNECT_HOST": "connect.dev.example.com",
		"TFW_UI_HOST":      "ui.dev.example.com",
		"TFW_UI_USERS":     "admin:secret:" + testSecret,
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
	if len(cfg.Users()) != 1 || cfg.Users()[0].Name != "admin" || cfg.Users()[0].TOTP != testSecret {
		t.Fatalf("users=%+v", cfg.Users())
	}
	if !cfg.UI.RequireTwoFactor || cfg.UI.SessionTTL != Default().UI.SessionTTL {
		t.Fatalf("ui=%+v", cfg.UI)
	}
	if cfg.Routers.File != Default().Routers.File {
		t.Fatalf("routers.file=%q", cfg.Routers.File)
	}
}

func TestLoadTwoFactorEnv(t *testing.T) {
	base := map[string]string{
		"TFW_DOMAIN":       "dev.example.com",
		"TFW_CONNECT_HOST": "connect.dev.example.com",
		"TFW_UI_HOST":      "ui.dev.example.com",
		"TFW_TOKENS_FILE":  "/run/secrets/tokens",
		"TFW_UI_USERS":     "admin:secret",
	}
	env := make(map[string]string, len(base)+2)
	for k, v := range base {
		env[k] = v
	}
	if _, err := Load("", func(k string) string { return env[k] }, nil); err == nil || !strings.Contains(err.Error(), "без 2FA") {
		t.Fatalf("ожидалась ошибка про 2FA, получено %v", err)
	}

	env["TFW_UI_REQUIRE_2FA"] = "false"
	env["TFW_UI_SESSION_TTL"] = "90m"
	cfg, err := Load("", func(k string) string { return env[k] }, nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.UI.RequireTwoFactor {
		t.Fatal("requireTwoFactor должен был выключиться")
	}
	if cfg.UI.SessionTTL.String() != "1h30m0s" {
		t.Fatalf("sessionTtl=%s", cfg.UI.SessionTTL)
	}
}

func TestValidateErrors(t *testing.T) {
	cfg := Default()
	cfg.Domain = "dev.example.com"
	cfg.PublicHosts.Connect = "connect.other.com"
	cfg.PublicHosts.UI = "ui.dev.example.com"
	cfg.Auth.TokensFile = "/x"
	cfg.UI.Users = "admin:secret:" + testSecret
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

	cfg.UI.Users = "admin:secret:не-base32"
	if err := cfg.Validate(); err == nil {
		t.Fatal("некорректный секрет TOTP должен быть ошибкой")
	}

	cfg.UI.Users = "admin:secret:" + testSecret
	cfg.UI.SessionTTL = 10 * time.Second
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "sessionTtl") {
		t.Fatalf("ожидалась ошибка про sessionTtl, получено %v", err)
	}
}

func TestUsersCheckTimingSafe(t *testing.T) {
	cfg := Default()
	cfg.UI.Users = "admin:secret:" + testSecret
	if _, err := ParseUsers(cfg.UI.Users); err != nil {
		t.Fatal(err)
	}
}
func TestLoadYAMLSessionTTL(t *testing.T) {
	data := `domain: dev.example.com
publicHosts: { connect: connect.dev.example.com, ui: ui.dev.example.com }
auth: { tokensFile: /x }
ui:
  users: "admin:secret:GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
  sessionTtl: 45m
  requireTwoFactor: true
`
	cfg, err := Load("/etc/tfwd/config.yaml", func(string) string { return "" }, func(string) ([]byte, error) {
		return []byte(data), nil
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.UI.SessionTTL != 45*time.Minute {
		t.Fatalf("sessionTtl=%s", cfg.UI.SessionTTL)
	}
	if !cfg.UI.RequireTwoFactor {
		t.Fatal("requireTwoFactor потерялся")
	}
}
