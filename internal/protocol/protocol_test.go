package protocol

import (
	"bytes"
	"errors"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	msgs := []Message{
		{V: Version, Type: TypeRegister, Name: "demo", Local: "http://localhost:3000", ClientVersion: "1"},
		{V: Version, Type: TypeStats, Requests: 3, BytesOut: 100, RPS: 1.5},
		{V: Version, Type: TypeError, Code: "name_taken", Message: "занято"},
	}
	for _, m := range msgs {
		if err := enc.Encode(m); err != nil {
			t.Fatal(err)
		}
	}
	dec := NewDecoder(&buf, 64<<10)
	for i, want := range msgs {
		got, err := dec.Decode()
		if err != nil {
			t.Fatalf("decode %d: %v", i, err)
		}
		if got.Type != want.Type || got.Name != want.Name || got.Requests != want.Requests || got.Code != want.Code {
			t.Fatalf("decode %d: %+v, want %+v", i, got, want)
		}
	}
	if _, err := dec.Decode(); err == nil {
		t.Fatal("ожидался EOF")
	}
}

func TestTooLarge(t *testing.T) {
	long := bytes.Repeat([]byte("a"), 100)
	var buf bytes.Buffer
	buf.WriteString(`{"v":1,"type":"register","name":"`)
	buf.Write(long)
	buf.WriteString("\"}\n")
	dec := NewDecoder(&buf, 32)
	_, err := dec.Decode()
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("ожидался ErrTooLarge, получено %v", err)
	}
}

func TestValidate(t *testing.T) {
	if err := Validate(Message{V: 99, Type: TypeRegister}); err == nil {
		t.Fatal("должна быть ошибка версии")
	}
	if err := Validate(Message{V: Version, Type: "wat"}); err == nil {
		t.Fatal("должна быть ошибка типа")
	}
	if err := Validate(Message{V: Version, Type: TypeStats}); err != nil {
		t.Fatal(err)
	}
}
