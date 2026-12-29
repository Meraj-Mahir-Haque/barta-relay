package main

import (
"context"
"log/slog"
"os"
"os/signal"
"strconv"
"syscall"
"time"

"github.com/Meraj-Mahir-Haque/barta-relay/internal/config"
"github.com/Meraj-Mahir-Haque/barta-relay/internal/db"
"github.com/Meraj-Mahir-Haque/barta-relay/internal/provider"
"github.com/Meraj-Mahir-Haque/barta-relay/internal/worker"
)

func main() {
logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
cfg := config.Load()

ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
defer stop()

pool, err := db.NewPostgresPool(ctx, cfg.DatabaseURL)
if err != nil {
logger.Error("postgres connection failed", "error", err)
os.Exit(1)
}
defer pool.Close()

smtpHost := envOr("SMTP_HOST", "127.0.0.1")
smtpPort := envOr("SMTP_PORT", "1025")
smtpFrom := envOr("SMTP_FROM", "noreply@barta.local")
concurrency := envIntOr("WORKER_CONCURRENCY", 2)

dispatchers := map[string]worker.Dispatcher{
"EMAIL": provider.NewFailoverSender(
provider.NewSMTPSender("mailpit-smtp", smtpHost, smtpPort, smtpFrom, 3*time.Second),
provider.NewMockSender("fallback-email", logger),
logger,
),
"SMS": provider.NewFailoverSender(
provider.NewMockSender("primary-sms", logger),
provider.NewMockSender("fallback-sms", logger),
logger,
),
"WEBHOOK": provider.NewFailoverSender(
provider.NewMockSender("primary-webhook", logger),
provider.NewMockSender("fallback-webhook", logger),
logger,
),
}

w := worker.New(pool, dispatchers, logger, concurrency)
logger.Info("worker loop starting",
"env", cfg.AppEnv,
"smtp_host", smtpHost,
"smtp_port", smtpPort,
"concurrency", concurrency,
)
w.Run(ctx)
logger.Info("worker stopped cleanly")
}

func envOr(key, fallback string) string {
if v := os.Getenv(key); v != "" {
return v
}
return fallback
}

func envIntOr(key string, fallback int) int {
v := os.Getenv(key)
if v == "" {
return fallback
}
n, err := strconv.Atoi(v)
if err != nil || n <= 0 {
return fallback
}
return n
}