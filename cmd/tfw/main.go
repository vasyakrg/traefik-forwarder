// Команда tfw — клиент туннелей: foreground/TUI, демон, управление.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/term"

	"github.com/vasyakrg/traefik-forwarder/internal/buildinfo"
	"github.com/vasyakrg/traefik-forwarder/internal/client"
	"github.com/vasyakrg/traefik-forwarder/internal/clientconfig"
	"github.com/vasyakrg/traefik-forwarder/internal/clientstate"
	"github.com/vasyakrg/traefik-forwarder/internal/clientui"
	"github.com/vasyakrg/traefik-forwarder/internal/daemon"
	"github.com/vasyakrg/traefik-forwarder/internal/tui"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "daemon":
			return runDaemon(args[1:])
		case "status":
			return runStatus(args[1:])
		case "stop":
			return runStop(args[1:])
		case "ui":
			return runUI(args[1:])
		case "help", "-h", "--help":
			usage()
			return 0
		}
	}
	return runForeground(args)
}

func usage() {
	fmt.Fprint(os.Stderr, `
tfw — туннели через Traefik.

  tfw 3000                                  один туннель, случайное имя
  tfw --local http://localhost:3000 --name demo
  tfw --tunnel app=http://localhost:3000 --tunnel api=http://localhost:8080
  tfw --config ~/.tfw/config.yaml          явный путь (иначе TFW_CONFIG, потом ~/.tfw/config.yaml)
  tfw daemon [--detach]                     headless + локальный UI
  tfw status | stop | ui

Флаги: --server --server-addr --token --name --local --host-header --insecure
       --auth user:pass --allow-ip CIDR --tunnel name=url --ui-listen --no-ui
       --no-tui --log-level --json --version
`)
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

type options struct {
	configPath string
	server     string
	serverAddr string
	token      string
	name       string
	local      string
	hostHeader string
	auth       string
	allow      multiFlag
	tunnels    multiFlag
	uiListen   string
	noUI       bool
	noTUI      bool
	logLevel   string
	jsonOut    bool
	detach     bool
	version    bool
	insecure   bool
	positional string
}

func parse(args []string, withDetach bool) (*options, error) {
	o := &options{hostHeader: "local", logLevel: "info"}
	fs := flag.NewFlagSet("tfw", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&o.configPath, "config", "", "конфиг клиента (или TFW_CONFIG; по умолчанию ~/.tfw/config.yaml)")
	fs.StringVar(&o.server, "server", "", "URL сервера (https://connect...)")
	fs.StringVar(&o.serverAddr, "server-addr", "", "host:port для dial (обход hairpin-NAT)")
	fs.StringVar(&o.token, "token", "", "токен (или TFW_TOKEN)")
	fs.StringVar(&o.name, "name", "", "имя туннеля")
	fs.StringVar(&o.local, "local", "", "локальный URL")
	fs.StringVar(&o.hostHeader, "host-header", "local", "local|tunnel|<host>")
	fs.StringVar(&o.auth, "auth", "", "Basic auth публичного URL: user:pass")
	fs.Var(&o.allow, "allow-ip", "CIDR allowlist (повторяемый)")
	fs.Var(&o.tunnels, "tunnel", "name=url (повторяемый)")
	fs.StringVar(&o.uiListen, "ui-listen", "", "адрес локального UI")
	fs.BoolVar(&o.noUI, "no-ui", false, "не поднимать локальный UI")
	fs.BoolVar(&o.noTUI, "no-tui", false, "без TUI")
	fs.StringVar(&o.logLevel, "log-level", "info", "debug|info|warn|error")
	fs.BoolVar(&o.jsonOut, "json", false, "JSON-строки в лог")
	fs.BoolVar(&o.insecure, "insecure", false, "не проверять сертификат локального https")
	fs.BoolVar(&o.version, "version", false, "показать версию")
	if withDetach {
		fs.BoolVar(&o.detach, "detach", false, "уйти в фон")
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	rest := fs.Args()
	if len(rest) > 1 {
		return nil, fmt.Errorf("лишние аргументы: %v", rest[1:])
	}
	if len(rest) == 1 {
		o.positional = rest[0]
	}
	return o, nil
}

func runForeground(args []string) int {
	o, err := parse(args, false)
	if err != nil {
		return 2
	}
	if o.version {
		fmt.Println(buildinfo.Version)
		return 0
	}
	return runService(o, false)
}

func runDaemon(args []string) int {
	o, err := parse(args, true)
	if err != nil {
		return 2
	}
	if o.version {
		fmt.Println(buildinfo.Version)
		return 0
	}
	pidPath, err := daemon.PidPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, "состояние:", err)
		return 2
	}
	if info, err := daemon.ReadInfo(pidPath); err == nil && daemon.Running(info.PID) {
		fmt.Fprintf(os.Stderr, "tfw уже запущен: pid %d, ui %s\n", info.PID, info.UI)
		return 1
	}

	if o.detach && os.Getenv("TFW_DETACHED") != "1" {
		logPath, err := daemon.LogPath()
		if err != nil {
			fmt.Fprintln(os.Stderr, "лог:", err)
			return 2
		}
		childArgs := []string{"daemon"}
		for _, a := range args {
			if a == "--detach" || a == "-detach" {
				continue
			}
			childArgs = append(childArgs, a)
		}
		pid, err := daemon.Detach(childArgs, logPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "detach:", err)
			return 1
		}
		info, err := waitForPidfile(pidPath, 5*time.Second)
		if err != nil {
			fmt.Fprintf(os.Stderr, "запущен pid %d, но UI не ответил: %v (лог: %s)\n", pid, err, logPath)
			return 1
		}
		fmt.Printf("tfw запущен в фоне: pid %d\n", info.PID)
		if info.UI != "" {
			fmt.Printf("локальный UI: http://%s\n", info.UI)
		}
		fmt.Printf("лог: %s\n", logPath)
		return 0
	}
	return runService(o, true)
}

func waitForPidfile(path string, timeout time.Duration) (daemon.Info, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if info, err := daemon.ReadInfo(path); err == nil && daemon.Running(info.PID) {
			return info, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return daemon.Info{}, errors.New("pidfile не появился")
}

func runService(o *options, daemonMode bool) int {
	cfg, err := clientconfig.Load(clientconfig.ResolvePath(o.configPath, os.Getenv), os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "конфигурация:", err)
		return 2
	}
	if o.server != "" {
		cfg.Server = strings.TrimRight(o.server, "/")
	}
	if o.token != "" {
		cfg.Token = o.token
	}
	if o.uiListen != "" {
		cfg.UI.Listen = o.uiListen
	}
	if o.noUI {
		cfg.UI.Listen = ""
	}

	specs, err := buildSpecs(cfg, o)
	if err != nil {
		fmt.Fprintln(os.Stderr, "туннели:", err)
		return 2
	}

	logger := newLogger(o.logLevel)
	state := clientstate.New(500, 200)
	for _, s := range specs {
		state.AddTunnel(s.Name, s.Local)
	}
	sup := client.New(client.Options{
		Server: cfg.Server, ServerAddr: o.serverAddr, Token: cfg.Token,
		Version: buildinfo.Version, Insecure: o.insecure,
	}, specs, state, logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	ctl := &controller{sup: sup, stop: stop}
	var uiServer *clientui.Server
	uiAddr := ""
	if cfg.UI.Listen != "" {
		uiServer = clientui.New(state, ctl, logger)
		addr, err := uiServer.Start(cfg.UI.Listen)
		if err != nil {
			fmt.Fprintln(os.Stderr, "локальный UI:", err)
		} else {
			uiAddr = addr
		}
	}

	if daemonMode {
		pidPath, err := daemon.PidPath()
		if err != nil {
			fmt.Fprintln(os.Stderr, "состояние:", err)
			return 2
		}
		if err := daemon.WriteInfo(pidPath, daemon.Info{PID: os.Getpid(), UI: uiAddr, StartedAt: time.Now().Format(time.RFC3339)}); err != nil {
			fmt.Fprintln(os.Stderr, "pidfile:", err)
			return 1
		}
		defer daemon.Remove(pidPath)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		sup.Start(ctx)
	}()

	if !daemonMode && !o.noTUI && term.IsTerminal(int(os.Stdout.Fd())) {
		model := tui.New(tui.Options{State: state, Control: ctl, Server: cfg.Server, UIAddr: uiAddr, Version: buildinfo.Version})
		if _, err := tea.NewProgram(model, tea.WithAltScreen()).Run(); err != nil {
			fmt.Fprintln(os.Stderr, "TUI:", err)
		}
		stop()
	} else {
		if uiAddr != "" {
			fmt.Printf("локальный UI: http://%s\n", uiAddr)
		}
		watchState(ctx, state, o.jsonOut)
		stop()
	}
	<-done
	if uiServer != nil {
		_ = uiServer.Close()
	}
	return 0
}

func buildSpecs(cfg clientconfig.Config, o *options) ([]client.Spec, error) {
	var specs []client.Spec
	switch {
	case len(o.tunnels) > 0:
		for _, v := range o.tunnels {
			name, local, ok := strings.Cut(v, "=")
			if !ok {
				return nil, fmt.Errorf("--tunnel: ожидается name=url, получено %q", v)
			}
			if name == "" {
				name = client.RandomName()
			}
			specs = append(specs, client.Spec{Name: name, Local: local, HostHeader: o.hostHeader})
		}
	case o.local != "" || o.positional != "":
		local := o.local
		if local == "" {
			if strings.Contains(o.positional, ":") {
				local = "http://" + o.positional
			} else {
				local = "http://localhost:" + o.positional
			}
		}
		name := o.name
		if name == "" {
			name = client.RandomName()
		}
		spec := client.Spec{Name: name, Local: local, HostHeader: o.hostHeader, AllowIPs: o.allow}
		if o.auth != "" {
			user, pass, ok := clientconfig.ParseAuth(o.auth)
			if !ok {
				return nil, errors.New("--auth: ожидается user:pass")
			}
			spec.AuthUser, spec.AuthPass = user, pass
		}
		specs = append(specs, spec)
	default:
		for _, t := range cfg.Tunnels {
			name := t.Name
			if name == "" {
				name = client.RandomName()
			}
			spec := client.Spec{Name: name, Local: t.Local, HostHeader: t.HostHeader, AllowIPs: t.AllowIPs}
			if t.Auth != "" {
				user, pass, _ := clientconfig.ParseAuth(t.Auth)
				spec.AuthUser, spec.AuthPass = user, pass
			}
			specs = append(specs, spec)
		}
	}
	if len(specs) == 0 {
		return nil, errors.New("нет ни одного туннеля: укажите порт, --local/--tunnel или tunnels в конфиге")
	}
	seen := map[string]struct{}{}
	for _, s := range specs {
		if err := clientconfig.ValidateTunnel(clientconfig.Tunnel{Name: s.Name, Local: s.Local, Auth: authString(s)}); err != nil {
			return nil, fmt.Errorf("%s: %w", s.Name, err)
		}
		if _, ok := seen[s.Name]; ok {
			return nil, fmt.Errorf("имя %q указано дважды", s.Name)
		}
		seen[s.Name] = struct{}{}
	}
	return specs, nil
}

func authString(s client.Spec) string {
	if s.AuthUser == "" {
		return ""
	}
	return s.AuthUser + ":" + s.AuthPass
}

func watchState(ctx context.Context, state *clientstate.State, jsonOut bool) {
	seen := map[string]string{}
	local := map[string]string{}
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			for _, tun := range state.Snapshot() {
				switch {
				case tun.LocalError != "" && local[tun.Name] != tun.LocalError:
					local[tun.Name] = tun.LocalError
					fmt.Fprintf(os.Stderr, "⚠ %s: %s\n", tun.Name, tun.LocalError)
				case tun.LocalError == "" && local[tun.Name] != "":
					local[tun.Name] = ""
					fmt.Fprintf(os.Stderr, "✔ %s: локальный сервис снова отвечает\n", tun.Name)
				}
				if tun.URL != "" && seen[tun.Name] != tun.URL {
					seen[tun.Name] = tun.URL
					if jsonOut {
						b, _ := json.Marshal(map[string]string{"name": tun.Name, "url": tun.URL, "local": tun.Local})
						fmt.Println(string(b))
					} else {
						fmt.Printf("✔ %s → %s\n", tun.URL, tun.Local)
					}
				}
			}
		}
	}
}

type controller struct {
	sup  *client.Supervisor
	stop context.CancelFunc
}

func (c *controller) Disable(name string) { c.sup.Disable(name) }
func (c *controller) Enable(name string)  { c.sup.Enable(name) }
func (c *controller) Shutdown()           { c.stop() }

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
}

type tunnelRow struct {
	Name   string `json:"name"`
	Local  string `json:"local"`
	URL    string `json:"url"`
	Status string `json:"status"`
	Error  string `json:"error"`
	Stats  struct {
		Requests  uint64 `json:"requests"`
		Status4xx uint64 `json:"status4xx"`
		Status5xx uint64 `json:"status5xx"`
		BytesOut  int64  `json:"bytesOut"`
	} `json:"stats"`
}

func runStatus(args []string) int {
	fs := flag.NewFlagSet("tfw status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	ui := fs.String("ui", "", "адрес локального UI (по умолчанию из pidfile)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	addr := *ui
	if addr == "" {
		info, err := readPidInfo()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		addr = info.UI
	}
	if addr == "" {
		fmt.Fprintln(os.Stderr, "локальный UI выключен; укажите --ui host:port")
		return 1
	}
	resp, err := http.Get("http://" + addr + "/api/tunnels")
	if err != nil {
		fmt.Fprintln(os.Stderr, "запрос UI:", err)
		return 1
	}
	defer resp.Body.Close()
	var payload struct {
		Tunnels []tunnelRow `json:"tunnels"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		fmt.Fprintln(os.Stderr, "ответ UI:", err)
		return 1
	}
	if len(payload.Tunnels) == 0 {
		fmt.Println("туннелей нет")
		return 0
	}
	fmt.Printf("%-16s %-12s %-42s %-28s %8s %6s\n", "ИМЯ", "СОСТОЯНИЕ", "URL", "LOCAL", "ЗАПРОСЫ", "ОШИБКИ")
	for _, t := range payload.Tunnels {
		fmt.Printf("%-16s %-12s %-42s %-28s %8d %6d\n", t.Name, t.Status, t.URL, t.Local, t.Stats.Requests, t.Stats.Status4xx+t.Stats.Status5xx)
	}
	return 0
}

func runStop(args []string) int {
	fs := flag.NewFlagSet("tfw stop", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	timeout := fs.Duration("timeout", 10*time.Second, "ожидание завершения")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	path, err := daemon.PidPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := daemon.Stop(path, *timeout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println("остановлено")
	return 0
}

func runUI(args []string) int {
	fs := flag.NewFlagSet("tfw ui", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	info, err := readPidInfo()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if info.UI == "" {
		fmt.Fprintln(os.Stderr, "локальный UI выключен")
		return 1
	}
	openBrowser("http://" + info.UI)
	return 0
}

func readPidInfo() (daemon.Info, error) {
	path, err := daemon.PidPath()
	if err != nil {
		return daemon.Info{}, err
	}
	info, err := daemon.ReadInfo(path)
	if err != nil {
		return daemon.Info{}, fmt.Errorf("tfw не запущен (%s): %w", path, err)
	}
	if !daemon.Running(info.PID) {
		return daemon.Info{}, fmt.Errorf("процесс %d не работает; запустите tfw daemon", info.PID)
	}
	return info, nil
}

func openBrowser(url string) {
	var cmd string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		cmd, args = "open", []string{url}
	case "windows":
		cmd, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
	default:
		cmd, args = "xdg-open", []string{url}
	}
	_ = exec.Command(cmd, args...).Start()
}
