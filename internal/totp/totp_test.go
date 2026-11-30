package totp

import (
	"strings"
	"testing"
	"time"
)

// Секрет из RFC 6238: ASCII "12345678901234567890".
const rfcSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

func TestCodeRFC6238(t *testing.T) {
	cases := []struct {
		unix int64
		want string
	}{
		{59, "287082"},
		{1111111109, "081804"},
		{1111111111, "050471"},
		{1234567890, "005924"},
		{2000000000, "279037"},
		{20000000000, "353130"},
	}
	for _, tc := range cases {
		got, err := Code(rfcSecret, time.Unix(tc.unix, 0).UTC())
		if err != nil {
			t.Fatalf("%d: %v", tc.unix, err)
		}
		if got != tc.want {
			t.Fatalf("%d: код=%s, ожидался %s", tc.unix, got, tc.want)
		}
	}
}

func TestValidateWindow(t *testing.T) {
	t0 := time.Unix(1700000000, 0).UTC()
	code, err := Code(rfcSecret, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !Validate(rfcSecret, code, t0, 0) {
		t.Fatal("текущий код должен проходить")
	}
	if Validate(rfcSecret, code, t0.Add(Period*2), 0) {
		t.Fatal("код не должен проходить вне окна")
	}
	if !Validate(rfcSecret, code, t0.Add(Period), 1) {
		t.Fatal("соседний шаг должен проходить с skew=1")
	}
}

func TestValidateRejectsGarbage(t *testing.T) {
	for _, code := range []string{"", "12345", "1234567", "abcdef", "12 34 56"} {
		if Validate(rfcSecret, code, time.Now(), 1) {
			t.Fatalf("код %q принят", code)
		}
	}
	if Validate("не-base32", "123456", time.Now(), 1) {
		t.Fatal("плохой секрет принят")
	}
}

func TestGenerateSecret(t *testing.T) {
	a, err := GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	b, err := GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("секреты совпали")
	}
	if err := CheckSecret(a); err != nil {
		t.Fatalf("сгенерированный секрет не прошёл проверку: %v", err)
	}
	if strings.ContainsAny(a, "= ") {
		t.Fatalf("в секрете padding/пробелы: %q", a)
	}
	if err := CheckSecret("GEZDGNBV"); err == nil {
		t.Fatal("короткий секрет принят")
	}
}

func TestNormalizeAndURI(t *testing.T) {
	got := Normalize(" gezd gnbv-gy3t qojq=")
	if got != "GEZDGNBVGY3TQOJQ" {
		t.Fatalf("normalize=%q", got)
	}
	uri := URI("tfw admin", "admin", rfcSecret)
	for _, want := range []string{"otpauth://totp/", "tfw%20admin:admin", "secret=" + rfcSecret, "issuer=tfw+admin", "digits=6", "period=30"} {
		if !strings.Contains(uri, want) {
			t.Fatalf("URI %q не содержит %q", uri, want)
		}
	}
}

func TestRemaining(t *testing.T) {
	t0 := time.Unix(59, 0).UTC()
	if d := Remaining(t0); d != 1*time.Second {
		t.Fatalf("remaining=%s", d)
	}
}
