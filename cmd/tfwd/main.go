// Команда tfwd — сервер туннелей через динамические роутеры Traefik.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	qrcode "github.com/skip2/go-qrcode"
	"golang.org/x/term"

	"github.com/vasyakrg/traefik-forwarder/internal/auth"
	"github.com/vasyakrg/traefik-forwarder/internal/buildinfo"
	"github.com/vasyakrg/traefik-forwarder/internal/config"
	"github.com/vasyakrg/traefik-forwarder/internal/health"
	"github.com/vasyakrg/traefik-forwarder/internal/recorder"
	"github.com/vasyakrg/traefik-forwarder/internal/server"
	"github.com/vasyakrg/traefik-forwarder/internal/totp"
	"github.com/vasyakrg/traefik-forwarder/internal/traefikcfg"
	"github.com/vasyakrg/traefik-forwarder/internal/uiusers"
)

func main() { os.Exit(run()) }

func run() int {
	if len(os.Args) > 1 && os.Args[1] == "totp" {
		return runTOTP(os.Args[2:])
	}

	configPath := flag.String("config", configPathFromEnv(), "путь к YAML-конфигу (или TFWD_CONFIG / TFW_CONFIG)")
	healthcheck := flag.Bool("healthcheck", false, "проверить /healthz локального экземпляра и выйти")
	showVersion := flag.Bool("version", false, "показать версию")
	flag.Parse()

	if *showVersion {
		fmt.Printf("tfwd %s (commit %s, %s)\n", buildinfo.Version, buildinfo.Commit, buildinfo.Date)
		return 0
	}

	cfg, cfgErr := config.Load(*configPath, os.Getenv, config.OSReadFile)
	// HEALTHCHECK в образе запускается отдельным процессом, без -config и секретов:
	// ему нужен только адрес /healthz, поэтому проверка идёт до разбора ошибки.
	if *healthcheck {
		if err := health.Probe(cfg.Listen, 3*time.Second); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	if *configPath == "" {
		fmt.Fprintln(os.Stderr, "tfwd: конфиг не задан — укажите -config ПУТЬ или TFWD_CONFIG")
		return 2
	}
	if cfgErr != nil {
		fmt.Fprintln(os.Stderr, "ошибка конфигурации:", cfgErr)
		return 2
	}

	logger := newLogger(cfg)
	logger.Info("запуск tfwd",
		"version", buildinfo.Version, "domain", cfg.Domain,
		"connect", cfg.PublicHosts.Connect, "ui", cfg.PublicHosts.UI,
		"listen", cfg.Listen, "routers", cfg.Routers.File,
		"grace", cfg.Registry.ReleaseGrace.String())

	entries, err := auth.Load(cfg.Auth.TokensFile)
	if err != nil {
		logger.Error("токены", "error", err)
		return 2
	}
	tokens, err := auth.NewStore(entries)
	if err != nil {
		logger.Error("токены", "error", err)
		return 2
	}

	writer, err := traefikcfg.NewWriter(cfg.Routers.File, cfg.Domain, buildinfo.Version)
	if err != nil {
		logger.Error("tunnels.yml", "error", err)
		return 2
	}

	userEntries := make([]uiusers.Entry, 0, len(cfg.Users()))
	for _, u := range cfg.Users() {
		userEntries = append(userEntries, uiusers.Entry{Name: u.Name, Password: u.Password, TOTP: u.TOTP})
	}
	users := uiusers.New(userEntries, cfg.UI.UsersFile)

	rec := recorder.New(cfg.Limits.RequestLogPerTunnel, cfg.Limits.RequestLogGlobal, cfg.Limits.EventsLog)
	srv := server.New(server.Deps{
		Config: cfg, Logger: logger, Tokens: tokens, Users: users,
		Recorder: rec, Writer: writer, Version: buildinfo.Version,
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-hup:
				reloadTokens(logger, cfg, tokens)
				reloadUsers(logger, cfg, users)
			}
		}
	}()

	if err := srv.Run(ctx); err != nil {
		logger.Error("сервер остановился", "error", err)
		return 1
	}
	logger.Info("остановлено")
	return 0
}

func newLogger(cfg config.Config) *slog.Logger {
	var lvl slog.Level
	switch cfg.LogLevel {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: lvl}
	if cfg.LogFormat == "text" {
		return slog.New(slog.NewTextHandler(os.Stderr, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stderr, opts))
}

// configPathFromEnv — путь к конфигу из env: TFWD_CONFIG (сервер), затем
// TFW_CONFIG (историческое имя, общее с клиентом).
func configPathFromEnv() string {
	if v := strings.TrimSpace(os.Getenv("TFWD_CONFIG")); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv("TFW_CONFIG"))
}

// runTOTP печатает новый секрет TOTP, otpauth-ссылку и QR для терминала.
// Секрет попадает в TFW_UI_USERS(_FILE) третьим полем: user:password:secret.
func runTOTP(args []string) int {
	fs := flag.NewFlagSet("tfwd totp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	account := fs.String("account", "admin", "логин, для которого выпускается секрет")
	issuer := fs.String("issuer", "tfw admin", "имя в authenticator-приложении")
	existing := fs.String("secret", "", "напечатать QR/ссылку для готового секрета")
	noQR := fs.Bool("no-qr", false, "не печатать QR в терминал")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	secret := totp.Normalize(*existing)
	if secret == "" {
		generated, err := totp.GenerateSecret()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		secret = generated
	} else if err := totp.CheckSecret(secret); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	now := time.Now()
	uri := totp.URI(*issuer, *account, secret)
	code, err := totp.Code(secret, now)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	fmt.Printf("секрет:        %s\n", secret)
	fmt.Printf("otpauth:       %s\n", uri)
	fmt.Printf("код сейчас:    %s (осталось %s)\n", code, totp.Remaining(now).Round(time.Second))
	fmt.Printf("строка для TFW_UI_USERS: %s:<пароль>:%s\n", *account, secret)

	if !*noQR {
		if err := printQR(uri); err != nil {
			fmt.Fprintln(os.Stderr, "QR:", err)
			return 1
		}
	}
	fmt.Println()
	fmt.Println("Отсканируйте QR или вставьте otpauth-ссылку в 1Password/authenticator.")
	return 0
}

// printQR рисует QR в терминале явными цветами фона: иначе на тёмной теме
// получается инвертированный код, который читается не всеми сканерами.
// В файл/пайп печатаем блоками без ANSI.
func printQR(uri string) error {
	qr, err := qrcode.New(uri, qrcode.Medium)
	if err != nil {
		return err
	}
	fmt.Println()
	if !term.IsTerminal(int(os.Stdout.Fd())) {
		fmt.Print(qr.ToString(true))
		return nil
	}
	const dark, light = "\x1b[40m  \x1b[0m", "\x1b[47m  \x1b[0m"
	var buf bytes.Buffer
	for _, row := range qr.Bitmap() {
		for _, on := range row {
			if on {
				buf.WriteString(dark)
			} else {
				buf.WriteString(light)
			}
		}
		buf.WriteByte('\n')
	}
	fmt.Print(buf.String())
	return nil
}
func reloadTokens(logger *slog.Logger, cfg config.Config, tokens *auth.Store) {
	reloaded, err := auth.Load(cfg.Auth.TokensFile)
	if err != nil {
		logger.Error("перезагрузка токенов", "error", err)
		return
	}
	if err := tokens.Replace(reloaded); err != nil {
		logger.Error("перезагрузка токенов", "error", err)
		return
	}
	logger.Info("токены перезагружены", "owners", len(reloaded))
}

func reloadUsers(logger *slog.Logger, cfg config.Config, users *uiusers.Store) {
	if cfg.UI.UsersFile == "" {
		return
	}
	raw, err := os.ReadFile(cfg.UI.UsersFile)
	if err != nil {
		logger.Error("перезагрузка учёток", "error", err)
		return
	}
	parsed, err := config.ParseUsers(string(raw))
	if err != nil {
		logger.Error("перезагрузка учёток", "error", err)
		return
	}
	entries := make([]uiusers.Entry, 0, len(parsed))
	for _, u := range parsed {
		entries = append(entries, uiusers.Entry{Name: u.Name, Password: u.Password, TOTP: u.TOTP})
	}
	if err := users.Replace(entries); err != nil {
		logger.Error("перезагрузка учёток", "error", err)
		return
	}
	logger.Info("учётки перезагружены", "users", len(entries))
}
