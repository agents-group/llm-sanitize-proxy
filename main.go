package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"go-llm-proxy/internal/auth"
	"go-llm-proxy/internal/config"
	"go-llm-proxy/internal/handler"
	"go-llm-proxy/internal/httputil"
)

// Version is set at build time via -ldflags:
//
//	go build -ldflags "-X main.Version=v0.1.0" .
var Version = "dev"

func main() {
	configPath := flag.String("config", "config.yaml", "path to config file")
	logDebug := flag.Bool("log-debug", false, "enable debug-level logging")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("llm-sanitize-proxy", Version)
		return
	}

	logLevel := slog.LevelInfo
	if *logDebug {
		logLevel = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel})))

	cs, err := config.NewConfigStore(*configPath)
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	proxy := handler.NewProxyHandler(cs)
	models := handler.NewModelsHandler(cs)

	// Reload sanitize rules when the config changes without a restart.
	cs.SetOnReload(func(*config.Config) {
		proxy.ReloadRules()
	})

	if stopWatch, err := cs.Watch(); err == nil {
		defer stopWatch()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handler.Healthz)
	mux.Handle("GET /v1/models", auth.AuthMiddleware(cs, models))
	mux.Handle("/v1/", auth.AuthMiddleware(cs, proxy))

	cfg := cs.Get()
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           httputil.RecoveryMiddleware(mux),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 16,
	}

	go func() {
		quit := make(chan os.Signal, 1)
		signal.Notify(quit, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
		for {
			sig := <-quit
			if sig == syscall.SIGHUP {
				slog.Info("received SIGHUP, reloading config")
				if err := cs.Load(); err != nil {
					slog.Error("failed to reload config", "error", err)
				}
				continue
			}
			slog.Info("shutting down", "signal", sig.String())
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = srv.Shutdown(ctx)
			return
		}
	}()

	slog.Info("starting llm-sanitize-proxy", "listen", cfg.Listen, "version", Version)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		slog.Error("server failed", "error", err)
		os.Exit(1)
	}
	slog.Info("server stopped")
}
