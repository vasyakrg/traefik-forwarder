package auth

import (
	"strings"
	"testing"
)

func TestStoreLookup(t *testing.T) {
	token := strings.Repeat("a", 32)
	s, err := NewStore([]Entry{{Owner: "alice", Token: token, MaxTunnels: 3}})
	if err != nil {
		t.Fatal(err)
	}
	id, ok := s.Lookup(token)
	if !ok || id.Owner != "alice" || id.MaxTunnels != 3 {
		t.Fatalf("Lookup=%+v ok=%v", id, ok)
	}
	if _, ok := s.Lookup("wrong"); ok {
		t.Fatal("чужой токен прошёл")
	}
	if _, ok := s.Lookup(""); ok {
		t.Fatal("пустой токен прошёл")
	}
}

func TestValidate(t *testing.T) {
	short := strings.Repeat("a", 10)
	token := strings.Repeat("b", 32)
	cases := []struct {
		name    string
		entries []Entry
	}{
		{"пусто", nil},
		{"короткий токен", []Entry{{Owner: "a", Token: short}}},
		{"дубликат токена", []Entry{{Owner: "a", Token: token}, {Owner: "b", Token: token}}},
		{"дубликат owner", []Entry{{Owner: "a", Token: token}, {Owner: "a", Token: strings.Repeat("c", 32)}}},
		{"пустой owner", []Entry{{Owner: "", Token: token}}},
	}
	for _, tc := range cases {
		if err := Validate(tc.entries); err == nil {
			t.Fatalf("%s: ожидалась ошибка", tc.name)
		}
	}
	if err := Validate([]Entry{{Owner: "a", Token: token}}); err != nil {
		t.Fatalf("валидная запись: %v", err)
	}
}

func TestReplace(t *testing.T) {
	first := strings.Repeat("a", 32)
	second := strings.Repeat("b", 32)
	s, _ := NewStore([]Entry{{Owner: "a", Token: first}})
	if _, ok := s.Lookup(first); !ok {
		t.Fatal("первый токен")
	}
	if err := s.Replace([]Entry{{Owner: "b", Token: second}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Lookup(first); ok {
		t.Fatal("старый токен должен перестать работать")
	}
	if _, ok := s.Lookup(second); !ok {
		t.Fatal("новый токен")
	}
}
