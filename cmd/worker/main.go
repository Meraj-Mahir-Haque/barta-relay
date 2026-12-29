package main

import (
"context"
"encoding/json"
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
"github.com/redis/go-redis/v9"
)

const providerHealthKey = "barta:providers:health"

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

rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
defer func() { _ = rdb.Close() }()

pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
if err := rdb.Ping(pingCtx).Err(); err != nil {
logger.Warn("redis ping failed at startup", "error", err)
}
cancel()

smtpHost := envOr("SMTP_HOST", "127.0.0.1")
smtpPort := envOr("SMTP_PORT", "1025")
smtpFrom := envOr("SMTP_FROM", "noreply@barta.local")
concurrency := envIntOr("WORKER_CONCURRENCY", 2)

senders := map[string]*provider.FailoverSender{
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

dispatchers := make(map[string]worker.Dispatcher, len(senders))
for ch, s := range senders {
dispatchers[ch] = s
}

healthDone := make(chan struct{})
go publishProviderHealth(ctx, rdb, senders, logger, healthDone)

w := worker.New(pool, dispatchers, logger, concurrency)
logger.Info("worker loop starting",
"env", cfg.AppEnv,
"smtp_host", smtpHost,
"smtp_port", smtpPort,
"concurrency", concurrency,
)
w.Run(ctx)
<-healthDone
logger.Info("worker stopped cleanly")
}

func publishProviderHealth(ctx context.Context, rdb *redis.Client, senders map[string]*provider.FailoverSender, logger *slog.Logger, done chan<- struct{}) {
defer close(done)
publish := func() {
fields := make(map[string]any, len(senders))
for ch, sender := range senders {
b, err := json.Marshal(sender.Snapshot(ch))
if err != nil {
logger.Error("marshal provider health failed", "channel", ch, "error", err)
continue
}
fields[ch] = string(b)
}
if len(fields) == 0 {
return
}
pubCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
defer cancel()
pipe := rdb.Pipeline()
pipe.HSet(pubCtx, providerHealthKey, fields)
pipe.Expire(pubCtx, providerHealthKey, 15*time.Second)
if _, err := pipe.Exec(pubCtx); err != nil && ctx.Err() == nil {
logger.Warn("publish provider health failed", "error", err)
}
}

publish()
ticker := time.NewTicker(1 * time.Second)
defer ticker.Stop()
for {
select {
case <-ctx.Done():
return
case <-ticker.C:
publish()
}
}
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