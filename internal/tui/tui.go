// Package tui рисует интерактивную таблицу туннелей в терминале.
package tui

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/vasyakrg/traefik-forwarder/internal/clientstate"
)

// Controller — управление туннелями из TUI.
type Controller interface {
	Disable(name string)
	Enable(name string)
}

// Options — параметры модели.
type Options struct {
	State      *clientstate.State
	Control    Controller
	Server     string
	UIAddr     string
	ConfigPath string
	Version    string
}

type refreshMsg struct{}

// Model — модель bubbletea.
type Model struct {
	opts     Options
	tunnels  []clientstate.Tunnel
	selected int
	help     bool
	width    int
	height   int
	status   string
}

var (
	styleHeader   = lipgloss.NewStyle().Bold(true)
	styleMuted    = lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
	styleSelected = lipgloss.NewStyle().Background(lipgloss.Color("236")).Bold(true)
	styleOK       = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	styleWarn     = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	styleErr      = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
)

// New создаёт модель.
func New(opts Options) Model {
	return Model{opts: opts, width: 100, height: 30}
}

// Init запускает тикер обновления.
func (m Model) Init() tea.Cmd { return tick() }

func tick() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg { return refreshMsg{} })
}

// Update обрабатывает события.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.KeyMsg:
		switch msg.String() {
		case "q", "ctrl+c":
			return m, tea.Quit
		case "up", "k":
			if m.selected > 0 {
				m.selected--
			}
		case "down", "j":
			if m.selected < len(m.tunnels)-1 {
				m.selected++
			}
		case "d":
			if t := m.current(); t != nil {
				m.opts.Control.Disable(t.Name)
				m.status = "отключён " + t.Name
			}
		case "e":
			if t := m.current(); t != nil {
				m.opts.Control.Enable(t.Name)
				m.status = "включён " + t.Name
			}
		case "o":
			if t := m.current(); t != nil && t.URL != "" {
				openBrowser(t.URL)
				m.status = "открыт " + t.URL
			}
		case "?":
			m.help = !m.help
		}
	case refreshMsg:
		m.tunnels = m.opts.State.Snapshot()
		if m.selected >= len(m.tunnels) {
			m.selected = len(m.tunnels) - 1
		}
		if m.selected < 0 {
			m.selected = 0
		}
		return m, tick()
	}
	return m, nil
}

func (m Model) current() *clientstate.Tunnel {
	if m.selected < 0 || m.selected >= len(m.tunnels) {
		return nil
	}
	return &m.tunnels[m.selected]
}

// View рисует экран.
func (m Model) View() string {
	var b strings.Builder
	title := "tfw " + m.opts.Version
	if m.opts.UIAddr != "" {
		title += "   ui: http://" + m.opts.UIAddr
	}
	b.WriteString(styleHeader.Render(title))
	b.WriteString(styleMuted.Render("   сервер: " + m.opts.Server))
	b.WriteString("\n")
	if m.opts.ConfigPath != "" {
		b.WriteString(styleMuted.Render("конфиг: " + m.opts.ConfigPath))
		b.WriteString("\n")
	}
	b.WriteString("\n")

	if len(m.tunnels) == 0 {
		b.WriteString(styleMuted.Render("туннелей нет"))
		b.WriteString("\n")
		if m.opts.UIAddr != "" {
			b.WriteString(styleMuted.Render("поднять на лету: http://" + m.opts.UIAddr + "   (или запустите tfw 3000)"))
		} else {
			b.WriteString(styleMuted.Render("запустите tfw 3000 или добавьте tunnels: в конфиг"))
		}
		b.WriteString("\n")
	} else {
		fmt.Fprintf(&b, "%-16s %-12s %10s %8s %8s  %s\n", "ИМЯ", "СОСТОЯНИЕ", "ЗАПРОСЫ", "ОШИБКИ", "БАЙТЫ", "URL")
		for i, t := range m.tunnels {
			line := fmt.Sprintf("%-16s %-12s %10d %8d %8s  %s",
				truncate(t.Name, 16), string(t.Status), t.Stats.Requests,
				t.Stats.Status4xx+t.Stats.Status5xx, humanBytes(t.Stats.BytesOut), t.URL)
			if i == m.selected {
				b.WriteString(styleSelected.Render(pad(line, m.width-2)))
			} else if t.LocalError != "" {
				b.WriteString(styleWarn.Render(line))
			} else {
				b.WriteString(colorStatus(t.Status, line))
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
		warned := false
		for _, t := range m.tunnels {
			if t.LocalError == "" {
				continue
			}
			warned = true
			b.WriteString(styleErr.Render("⚠ " + t.Name + ": " + t.LocalError))
			b.WriteString("\n")
		}
		if warned {
			b.WriteString("\n")
		}
		failed := false
		for _, t := range m.tunnels {
			if t.Error == "" || (t.Status != clientstate.StatusError && t.Status != clientstate.StatusReconnecting) {
				continue
			}
			failed = true
			b.WriteString(styleErr.Render("✖ " + t.Name + ": " + t.Error))
			b.WriteString("\n")
		}
		if failed {
			b.WriteString("\n")
		}
		b.WriteString(m.detailView())
	}

	b.WriteString("\n")
	if m.help {
		b.WriteString(styleMuted.Render("↑/↓ выбор · d отключить · e включить · o открыть URL · ? помощь · q выход"))
	} else {
		hint := "↑/↓ · d/e · o · ? · q"
		if m.status != "" {
			hint = m.status + "   " + hint
		}
		b.WriteString(styleMuted.Render(hint))
	}
	return b.String()
}

func (m Model) detailView() string {
	t := m.current()
	if t == nil {
		return ""
	}
	records := m.opts.State.Requests(t.Name, 0, 8)
	var b strings.Builder
	b.WriteString(styleMuted.Render(fmt.Sprintf("последние запросы %s → %s", t.Name, t.Local)))
	b.WriteString("\n")
	if len(records) == 0 {
		b.WriteString(styleMuted.Render("  пока нет"))
		b.WriteString("\n")
		return b.String()
	}
	for _, r := range records {
		status := fmt.Sprintf("%3d", r.Status)
		line := fmt.Sprintf("  %s %s %-6s %-40s %s %6.1f мс",
			shortTime(r.TS), status, r.Method, truncate(r.Path, 40), humanBytes(r.RespBytes), r.DurMs)
		b.WriteString(colorStatus(r.Status, line))
		b.WriteString("\n")
	}
	return b.String()
}

func colorStatus(status any, s string) string {
	var code int
	switch v := status.(type) {
	case clientstate.Status:
		switch v {
		case clientstate.StatusConnected:
			return styleOK.Render(s)
		case clientstate.StatusReconnecting, clientstate.StatusConnecting:
			return styleWarn.Render(s)
		default:
			return styleErr.Render(s)
		}
	case int:
		code = v
	default:
		code = 200
	}
	switch {
	case code >= 500:
		return styleErr.Render(s)
	case code >= 400:
		return styleWarn.Render(s)
	default:
		return s
	}
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 1 {
		return string(r[:n])
	}
	return string(r[:n-1]) + "…"
}

func pad(s string, width int) string {
	l := len([]rune(s))
	if l >= width {
		return s
	}
	return s + strings.Repeat(" ", width-l)
}

func shortTime(ts string) string {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return "--:--:--"
	}
	return t.Local().Format("15:04:05")
}

func humanBytes(n int64) string {
	f := float64(n)
	units := []string{"Б", "КБ", "МБ", "ГБ"}
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f %s", f, units[i])
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

func openBrowser(url string) {
	var cmd string
	switch runtime.GOOS {
	case "darwin":
		cmd = "open"
	case "windows":
		cmd = "rundll32"
	default:
		cmd = "xdg-open"
	}
	var args []string
	if runtime.GOOS == "windows" {
		args = []string{"url.dll,FileProtocolHandler", url}
	} else {
		args = []string{url}
	}
	_ = exec.Command(cmd, args...).Start()
}
