// Package totp реализует TOTP (RFC 6238) — второй фактор админ-UI tfwd.
//
// Секрет хранится в base32 (RFC 4648, без padding) рядом с паролем в
// TFW_UI_USERS(_FILE); код проверяется с окном ±skew шагов, чтобы компенсировать
// расхождение часов. Криптография — только стандартная библиотека.
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// Digits — длина кода.
	Digits = 6
	// Period — шаг времени.
	Period = 30 * time.Second
	// SecretBytes — длина генерируемого секрета.
	SecretBytes = 20
	// MinSecretBytes — минимальная длина принимаемого секрета.
	MinSecretBytes = 10
)

var (
	// ErrBadSecret — секрет не является base32 нужной длины.
	ErrBadSecret = errors.New("totp: секрет должен быть base32 не короче 16 символов")
	// ErrBadCode — код не из шести цифр.
	ErrBadCode = errors.New("totp: код должен состоять из 6 цифр")
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// GenerateSecret возвращает случайный секрет в base32 без padding.
func GenerateSecret() (string, error) {
	buf := make([]byte, SecretBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("totp: генерация секрета: %w", err)
	}
	return b32.EncodeToString(buf), nil
}

// Normalize приводит секрет к виду, в котором его принимает decode:
// убирает пробелы, дефисы и padding, переводит в верхний регистр.
func Normalize(secret string) string {
	replacer := strings.NewReplacer(" ", "", "\t", "", "-", "", "=", "")
	return strings.ToUpper(replacer.Replace(strings.TrimSpace(secret)))
}

// CheckSecret проверяет, что секрет разбирается и достаточно длинный.
func CheckSecret(secret string) error {
	_, err := decode(secret)
	return err
}

func decode(secret string) ([]byte, error) {
	norm := Normalize(secret)
	if norm == "" {
		return nil, ErrBadSecret
	}
	key, err := b32.DecodeString(norm)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadSecret, err)
	}
	if len(key) < MinSecretBytes {
		return nil, ErrBadSecret
	}
	return key, nil
}

// Counter — номер шага для момента t.
func Counter(t time.Time) uint64 {
	return uint64(t.Unix() / int64(Period/time.Second))
}

// Remaining — сколько осталось до смены кода.
func Remaining(t time.Time) time.Duration {
	sec := t.Unix() % int64(Period/time.Second)
	return time.Duration(int64(Period/time.Second)-sec) * time.Second
}

// Code считает код для момента t.
func Code(secret string, t time.Time) (string, error) {
	key, err := decode(secret)
	if err != nil {
		return "", err
	}
	return hotp(key, Counter(t)), nil
}

// Validate проверяет код с окном ±skew шагов (0 — только текущий).
func Validate(secret, code string, t time.Time, skew int) bool {
	key, err := decode(secret)
	if err != nil {
		return false
	}
	code = strings.Join(strings.Fields(code), "")
	if len(code) != Digits {
		return false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return false
		}
	}
	if skew < 0 {
		skew = 0
	}
	if skew > 10 {
		skew = 10
	}
	counter := int64(Counter(t))
	for i := -skew; i <= skew; i++ {
		c := counter + int64(i)
		if c < 0 {
			continue
		}
		got := hotp(key, uint64(c))
		if subtle.ConstantTimeCompare([]byte(got), []byte(code)) == 1 {
			return true
		}
	}
	return false
}

// URI собирает otpauth://-ссылку для authenticator-приложения.
func URI(issuer, account, secret string) string {
	label := url.PathEscape(issuer + ":" + account)
	q := url.Values{}
	q.Set("secret", Normalize(secret))
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", strconv.Itoa(Digits))
	q.Set("period", strconv.Itoa(int(Period/time.Second)))
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// hotp — RFC 4226 с динамическим усечением.
func hotp(key []byte, counter uint64) string {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(buf[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", Digits, bin%1_000_000)
}
