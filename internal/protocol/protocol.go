// Package protocol описывает сообщения control-стрима клиент↔сервер и их NDJSON-кодек.
package protocol

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Version — версия протокола.
const Version = 1

// Type — тип сообщения.
type Type string

const (
	TypeRegister   Type = "register"
	TypeRegistered Type = "registered"
	TypeError      Type = "error"
	TypeStats      Type = "stats"
	TypeRequest    Type = "request"
	TypeDeregister Type = "deregister"
)

// Auth — Basic auth, которым сервер закроет публичный URL туннеля.
type Auth struct {
	User string `json:"user"`
	Pass string `json:"pass"`
}

// Message — плоское сообщение: набор полей зависит от Type.
type Message struct {
	V    int  `json:"v"`
	Type Type `json:"type"`

	// register
	Name          string   `json:"name,omitempty"`
	Local         string   `json:"local,omitempty"`
	HostHeader    string   `json:"hostHeader,omitempty"`
	Auth          *Auth    `json:"auth,omitempty"`
	AllowIPs      []string `json:"allowIPs,omitempty"`
	ClientVersion string   `json:"clientVersion,omitempty"`

	// registered
	URL        string `json:"url,omitempty"`
	Owner      string `json:"owner,omitempty"`
	GraceUntil string `json:"graceUntil,omitempty"`

	// error
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`

	// stats
	Requests  uint64  `json:"requests,omitempty"`
	Status2xx uint64  `json:"status2xx,omitempty"`
	Status3xx uint64  `json:"status3xx,omitempty"`
	Status4xx uint64  `json:"status4xx,omitempty"`
	Status5xx uint64  `json:"status5xx,omitempty"`
	BytesIn   int64   `json:"bytesIn,omitempty"`
	BytesOut  int64   `json:"bytesOut,omitempty"`
	RPS       float64 `json:"rps,omitempty"`
	Dropped   uint64  `json:"dropped,omitempty"`

	// request event
	Seq       uint64  `json:"seq,omitempty"`
	TS        string  `json:"ts,omitempty"`
	Method    string  `json:"method,omitempty"`
	Path      string  `json:"path,omitempty"`
	Status    int     `json:"status,omitempty"`
	DurMs     float64 `json:"durMs,omitempty"`
	ReqBytes  int64   `json:"reqBytes,omitempty"`
	RespBytes int64   `json:"respBytes,omitempty"`
	IP        string  `json:"ip,omitempty"`
}

// ErrTooLarge — сообщение не влезло в лимит.
var ErrTooLarge = errors.New("protocol: сообщение превышает лимит")

// Decoder читает NDJSON-сообщения с ограничением на размер строки.
type Decoder struct {
	sc  *bufio.Scanner
	max int
}

// NewDecoder создаёт декодер; max — максимальная длина одного сообщения.
func NewDecoder(r io.Reader, max int) *Decoder {
	sc := bufio.NewScanner(r)
	if max <= 0 {
		max = 64 << 10
	}
	size := 4096
	if max < size {
		size = max
	}
	sc.Buffer(make([]byte, size), max)
	return &Decoder{sc: sc, max: max}
}

// Decode читает и разбирает одно сообщение.
func (d *Decoder) Decode() (Message, error) {
	if !d.sc.Scan() {
		if err := d.sc.Err(); err != nil {
			if errors.Is(err, bufio.ErrTooLong) {
				return Message{}, ErrTooLarge
			}
			return Message{}, err
		}
		return Message{}, io.EOF
	}
	if d.max > 0 && len(d.sc.Bytes()) > d.max {
		return Message{}, ErrTooLarge
	}
	var m Message
	if err := json.Unmarshal(d.sc.Bytes(), &m); err != nil {
		return Message{}, fmt.Errorf("protocol: разбор сообщения: %w", err)
	}
	return m, nil
}

// Encoder пишет NDJSON-сообщения.
type Encoder struct {
	w io.Writer
}

// NewEncoder создаёт энкодер.
func NewEncoder(w io.Writer) *Encoder { return &Encoder{w: w} }

// Encode сериализует и отправляет сообщение одной записью.
func (e *Encoder) Encode(m Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = e.w.Write(b)
	return err
}

// ErrorMessage собирает сообщение об ошибке регистрации.
func ErrorMessage(code, text string) Message {
	return Message{V: Version, Type: TypeError, Code: code, Message: text}
}

// Validate проверяет версию и известность типа.
func Validate(m Message) error {
	if m.V != Version {
		return fmt.Errorf("protocol: неподдерживаемая версия %d (нужна %d)", m.V, Version)
	}
	switch m.Type {
	case TypeRegister, TypeRegistered, TypeError, TypeStats, TypeRequest, TypeDeregister:
		return nil
	default:
		return fmt.Errorf("protocol: неизвестный тип %q", m.Type)
	}
}
