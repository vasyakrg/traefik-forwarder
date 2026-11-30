package client

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"syscall"
	"time"
)

// localProbeTimeout — сколько ждём локальный порт при проверке.
const localProbeTimeout = time.Second

// localProbeInterval — как часто перепроверяем локальный сервис.
const localProbeInterval = 15 * time.Second

// tlsHandshakeError отличает сбой TLS от «порт никто не слушает».
type tlsHandshakeError struct{ err error }

func (e tlsHandshakeError) Error() string { return e.err.Error() }
func (e tlsHandshakeError) Unwrap() error { return e.err }

// localTarget разбирает локальный URL в host:port и отдельно порт.
func localTarget(local string) (addr, port string, err error) {
	u, err := url.Parse(local)
	if err != nil {
		return "", "", err
	}
	if u.Hostname() == "" {
		return "", "", fmt.Errorf("в %q нет хоста", local)
	}
	port = u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return net.JoinHostPort(u.Hostname(), port), port, nil
}

// probeLocal проверяет, что локальный порт принимает TCP-соединения.
func probeLocal(local string) error {
	addr, _, err := localTarget(local)
	if err != nil {
		return err
	}
	conn, err := net.DialTimeout("tcp", addr, localProbeTimeout)
	if err != nil {
		return err
	}
	return conn.Close()
}

// localProblem объясняет по-человечески, почему локальный сервис не отвечает.
// Пустая строка означает, что всё в порядке.
func localProblem(local string, err error) string {
	if err == nil {
		return ""
	}
	addr, port, perr := localTarget(local)
	if perr != nil {
		return fmt.Sprintf("некорректный локальный адрес %q: %v — проверьте --local", local, perr)
	}
	host, _, _ := net.SplitHostPort(addr)

	var tlsErr tlsHandshakeError
	if errors.As(err, &tlsErr) {
		return fmt.Sprintf("порт %s на %s слушается, но TLS-рукопожатие не прошло: %v — для самоподписанного сертификата запустите с --insecure",
			port, host, tlsErr.err)
	}
	var ne net.Error
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Sprintf("порт %s на %s никто не слушает — проверьте, что сервис запущен, или укажите другой --local",
			port, host)
	case errors.Is(err, syscall.EADDRNOTAVAIL), errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return fmt.Sprintf("адрес %s недоступен с этой машины — проверьте --local", addr)
	case errors.Is(err, syscall.EACCES):
		return fmt.Sprintf("нет прав на подключение к %s — проверьте права и firewall", addr)
	case errors.As(err, &ne) && ne.Timeout():
		return fmt.Sprintf("порт %s на %s не ответил за %s — сервис завис или слушает другой адрес",
			port, host, localProbeTimeout)
	}
	return fmt.Sprintf("не удалось подключиться к %s: %v", addr, err)
}
