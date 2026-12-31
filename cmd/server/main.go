package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"mini-workflow/internal/httpapi"
	"mini-workflow/internal/service"
	"mini-workflow/internal/store"
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envDurationSeconds(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def
	}
	return time.Duration(n) * time.Second
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	dbPath := envOr("WB_DB", "data/mini-workflow.db")
	addr := envOr("WB_ADDR", ":8080")
	distDir := envOr("WB_DIST", "web/dist")
	if abs, err := filepath.Abs(distDir); err == nil {
		distDir = abs
	}

	st, err := store.Open(dbPath)
	if err != nil {
		slog.Error("open store", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	cfg := service.DefaultConfig()
	cfg.DSHBin = os.Getenv("WB_DSH_BIN")
	cfg.DSHTimeout = envDurationSeconds("WB_DSH_TIMEOUT_SEC", cfg.DSHTimeout)
	svc := service.New(st, cfg)
	svc.Start()
	srv := httpapi.New(svc, distDir)
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		slog.Info("mini-workflow server listening", "addr", addr, "db", dbPath, "dist", distDir)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server error", "err", err)
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
}
