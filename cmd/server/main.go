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
	"strings"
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

// loadDotEnv loads simple KEY=VALUE pairs from a local .env file without
// overriding variables already present in the process environment.
func loadDotEnv(path string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		if k != "" && v != "" && os.Getenv(k) == "" {
			_ = os.Setenv(k, v)
		}
	}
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
	loadDotEnv(".env")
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
	cfg.WorkerID = envOr("WB_WORKER_ID", cfg.WorkerID)
	cfg.DSHTimeout = envDurationSeconds("WB_DSH_TIMEOUT_SEC", cfg.DSHTimeout)
	cfg.DSHDecomposeMode = envOr("WB_DSH_DECOMPOSE", cfg.DSHDecomposeMode)
	cfg.DSHDevBin = envOr("WB_DSH_DEV_BIN", cfg.DSHDevBin)
	cfg.DSHNetwork = envOr("WB_DSH_NETWORK", cfg.DSHNetwork)
	cfg.DSHHostGateway = envOr("WB_DSH_HOST_GATEWAY", cfg.DSHHostGateway)
	if v, nerr := strconv.Atoi(strings.TrimSpace(os.Getenv("WB_DSH_DEV_TMPFS_MB"))); nerr == nil && v > 0 {
		cfg.DSHDevTmpfsMB = v
	}
	cfg.DSHEgressMode = envOr("WB_DSH_EGRESS_MODE", cfg.DSHEgressMode)
	cfg.DSHEgressNetwork = envOr("WB_DSH_EGRESS_NETWORK", cfg.DSHEgressNetwork)
	cfg.DSHEgressAllowPrivate = strings.TrimSpace(os.Getenv("WB_DSH_EGRESS_ALLOW_PRIVATE")) == "1"
	if rawAllow := strings.TrimSpace(os.Getenv("WB_DSH_EGRESS_ALLOW")); rawAllow != "" {
		for _, part := range strings.Split(rawAllow, ",") {
			if part = strings.TrimSpace(part); part != "" {
				cfg.DSHEgressAllow = append(cfg.DSHEgressAllow, part)
			}
		}
	}
	cfg.DevAgentMode = envOr("WB_DEV_AGENT", cfg.DevAgentMode)
	cfg.SandboxMode = envOr("WB_SANDBOX_MODE", cfg.SandboxMode)
	cfg.SandboxNetwork = envOr("WB_SANDBOX_NETWORK", cfg.SandboxNetwork)
	cfg.SandboxWorkspaceRoot = envOr("WB_SANDBOX_WORKSPACE_ROOT", cfg.SandboxWorkspaceRoot)
	cfg.SandboxImage = envOr("WB_SANDBOX_IMAGE", cfg.SandboxImage)
	cfg.SandboxSocket = os.Getenv("WB_SANDBOX_SOCKET")
	cfg.SandboxTestCmd = os.Getenv("WB_SANDBOX_TEST_CMD")
	cfg.SandboxExecTimeout = envDurationSeconds("WB_SANDBOX_EXEC_TIMEOUT_SEC", cfg.SandboxExecTimeout)
	cfg.SandboxTestTimeout = envDurationSeconds("WB_SANDBOX_TEST_TIMEOUT_SEC", cfg.SandboxTestTimeout)
	cfg.SandboxTestTimeoutMin = envDurationSeconds("WB_SANDBOX_TEST_TIMEOUT_MIN_SEC", cfg.SandboxTestTimeoutMin)
	cfg.SandboxTestTimeoutMax = envDurationSeconds("WB_SANDBOX_TEST_TIMEOUT_MAX_SEC", cfg.SandboxTestTimeoutMax)
	if v := strings.TrimSpace(os.Getenv("WB_SANDBOX_MAX_REPAIR")); v != "" {
		if n, nerr := strconv.Atoi(v); nerr == nil && n >= 0 {
			cfg.SandboxMaxRepair = n
		}
	}
	if v, nerr := strconv.Atoi(strings.TrimSpace(os.Getenv("WB_SANDBOX_UID"))); nerr == nil && v > 0 {
		cfg.SandboxUID = v
	}
	if v, nerr := strconv.Atoi(strings.TrimSpace(os.Getenv("WB_SANDBOX_GID"))); nerr == nil && v > 0 {
		cfg.SandboxGID = v
	}
	cfg.SandboxGitInsecureTLS = strings.TrimSpace(os.Getenv("WB_SANDBOX_GIT_INSECURE_TLS")) == "1"
	cfg.RunHeartbeatInterval = envDurationSeconds("WB_RUN_HEARTBEAT_SEC", cfg.RunHeartbeatInterval)
	cfg.RunStaleAfter = envDurationSeconds("WB_RUN_STALE_SEC", cfg.RunStaleAfter)
	cfg.RepoCacheTTL = envDurationSeconds("WB_REPO_CACHE_TTL_SEC", cfg.RepoCacheTTL)
	cfg.RepoCacheMaterialize = envOr("WB_REPO_CACHE_MATERIALIZE", cfg.RepoCacheMaterialize)
	if v := strings.TrimSpace(os.Getenv("WB_REPO_CACHE_MAX_MB")); v != "" {
		if n, nerr := strconv.Atoi(v); nerr == nil && n > 0 {
			cfg.RepoCacheMaxBytes = int64(n) << 20
		}
	}
	if v := strings.TrimSpace(os.Getenv("WB_REPO_FETCH_CONCURRENCY")); v != "" {
		if n, nerr := strconv.Atoi(v); nerr == nil && n > 0 {
			cfg.RepoFetchConcurrency = n
		}
	}
	if v, nerr := strconv.Atoi(strings.TrimSpace(os.Getenv("WB_RUN_LOG_RETENTION_DAYS"))); nerr == nil && v > 0 {
		cfg.RunLogRetentionDays = v
	}
	if v, nerr := strconv.Atoi(strings.TrimSpace(os.Getenv("WB_RUN_LOG_FAILED_RETENTION_DAYS"))); nerr == nil && v > 0 {
		cfg.RunLogFailedRetentionDays = v
	}
	if v, nerr := strconv.Atoi(strings.TrimSpace(os.Getenv("WB_RUN_LOG_MAX_PER_RUN_KB"))); nerr == nil && v > 0 {
		cfg.RunLogMaxPerRunKB = v
	}
	if v, nerr := strconv.Atoi(strings.TrimSpace(os.Getenv("WB_RUN_LOG_GLOBAL_MAX_MB"))); nerr == nil && v > 0 {
		cfg.RunLogGlobalMaxMB = v
	}
	if v, nerr := strconv.Atoi(strings.TrimSpace(os.Getenv("WB_RUN_LOG_GC_INTERVAL_HOURS"))); nerr == nil && v > 0 {
		cfg.RunLogGCInterval = time.Duration(v) * time.Hour
	}
	cfg.GiteaURL = strings.TrimRight(strings.TrimSpace(os.Getenv("WB_GITEA_URL")), "/")
	cfg.GiteaInternalURL = strings.TrimRight(strings.TrimSpace(os.Getenv("WB_GITEA_INTERNAL_URL")), "/")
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
