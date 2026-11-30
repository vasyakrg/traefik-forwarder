// Команда tfwd — сервер туннелей через динамические роутеры Traefik.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/vasyakrg/traefik-forwarder/internal/auth"
	"github.com/vasyakrg/traefik-forwarder/internal/buildinfo"
	"github.com/vasyakrg/traefik-forwarder/internal/config"
	"github.com/vasyakrg/traefik-forwarder/internal/health"
	"github.com/vasyakrg/traefik-forwarder/internal/recorder"
	"github.com/vasyakrg/traefik-forwarder/internal/server"
	"github.com/vasyakrg/traefik-forwarder/internal/traefikcfg"
)

func main() { os.Exit(run()) }

func run() int {
	configPath := flag.String("config", os.Getenv("TFW_CONFIG"), "путь к YAML-конфигу (или TFW_CONFIG)")
	healthcheck := flag.Bool("healthcheck", false, "проверить /healthz локального экземпляра и выйти")
	showVersion := flag.Bool("version", false, "показать версию")
	flag.Parse()

	if *showVersion {
		fmt.Printf("tfwd %s (commit %s, %s)\\n", buildinfo.Version, buildinfo.Commit, buildinfo.Date)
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

	rec := recorder.New(cfg.Limits.RequestLogPerTunnel, cfg.Limits.RequestLogGlobal, cfg.Limits.EventsLog)
	srv := server.New(server.Deps{
		Config: cfg, Logger: logger, Tokens: tokens, Recorder: rec, Writer: writer, Version: buildinfo.Version,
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
				reloaded, err := auth.Load(cfg.Auth.TokensFile)
				if err != nil {
					logger.Error("перезагрузка токенов", "error", err)
					continue
				}
				if err := tokens.Replace(reloaded); err != nil {
					logger.Error("перезагрузка токенов", "error", err)
					continue
				}
				logger.Info("токены перезагружены", "owners", len(reloaded))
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
