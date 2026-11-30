package uiusers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vasyakrg/traefik-forwarder/internal/totp"
)

func TestCRUDAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users")
	s := New([]Entry{{Name: "admin", Password: "initial1", TOTP: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"}}, path)

	created, err := s.Create("dev", "secret12")
	if err != nil {
		t.Fatal(err)
	}
	if created.TOTP == "" || totp.CheckSecret(created.TOTP) != nil {
		t.Fatalf("плохой секрет: %q", created.TOTP)
	}
	if _, err := s.Create("dev", "secret12"); err != ErrExists {
		t.Fatalf("повтор: %v", err)
	}
	if _, err := s.Create("BAD NAME", "secret12"); err == nil {
		t.Fatal("некорректный логин принят")
	}
	if err := s.SetPassword("dev", "short"); err == nil {
		t.Fatal("короткий пароль принят")
	}
	if err := s.SetPassword("dev", "newsecret1"); err != nil {
		t.Fatal(err)
	}
	if e, ok := s.Lookup("dev"); !ok || e.Password != "newsecret1" {
		t.Fatalf("пароль не изменился: %+v", e)
	}
	if _, err := s.ResetTOTP("dev"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("dev"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Lookup("dev"); ok {
		t.Fatal("пользователь не удалился")
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "admin:initial1:GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ") {
		t.Fatalf("файл: %s", data)
	}
	if strings.Contains(string(data), "dev:") {
		t.Fatalf("удалённый остался в файле: %s", data)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("права: %v", info.Mode().Perm())
	}
}

func TestLastUserAndReadOnly(t *testing.T) {
	s := New([]Entry{{Name: "admin", Password: "initial1", TOTP: ""}}, "")
	if !s.ReadOnly() {
		t.Fatal("ожидался read-only")
	}
	if _, err := s.Create("dev", "secret12"); err != ErrReadOnly {
		t.Fatalf("create: %v", err)
	}
	rw := New([]Entry{{Name: "admin", Password: "initial1", TOTP: ""}}, filepath.Join(t.TempDir(), "users"))
	if err := rw.Delete("admin"); err != ErrLastUser {
		t.Fatalf("delete последнего: %v", err)
	}
}
