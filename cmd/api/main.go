package main

import (
"context"
"encoding/json"
"errors"
"log/slog"
"net/http"
"os"
"os/signal"
"sort"
"syscall"
"time"

"github.com/Meraj-Mahir-Haque/barta-relay/internal/api"
"github.com/Meraj-Mahir-Haque/barta-relay/internal/config"
"github.com/Meraj-Mahir-Haque/barta-relay/internal/db"
"github.com/Meraj-Mahir-Haque/barta-relay/internal/notification"
"github.com/Meraj-Mahir-Haque/barta-relay/internal/provider"
"github.com/Meraj-Mahir-Haque/barta-relay/internal/ratelimit"
"github.com/Meraj-Mahir-Haque/barta-relay/internal/templates"
"github.com/go-chi/chi/v5"
"github.com/go-chi/chi/v5/middleware"
"github.com/redis/go-redis/v9"
)

const providerHealthKey = "barta:providers:health"

func main() {
logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
cfg := config.Load()

rootCtx := context.Background()
pool, err := db.NewPostgresPool(rootCtx, cfg.DatabaseURL)
if err != nil {
logger.Error("postgres connection failed", "error", err)
os.Exit(1)
}
defer pool.Close()

rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr})
defer func() { _ = rdb.Close() }()

pingCtx, cancel := context.WithTimeout(rootCtx, 3*time.Second)
if err := rdb.Ping(pingCtx).Err(); err != nil {
logger.Warn("redis ping failed at startup", "error", err)
}
cancel()

r := chi.NewRouter()
r.Use(middleware.RequestID)
r.Use(middleware.RealIP)
r.Use(middleware.Recoverer)

r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
defer cancel()

pgErr := pool.Ping(ctx)
redisErr := rdb.Ping(ctx).Err()

status := http.StatusOK
pgState, redisState := "ok", "ok"
if pgErr != nil {
pgState = "down"
status = http.StatusServiceUnavailable
}
if redisErr != nil {
redisState = "down"
status = http.StatusServiceUnavailable
}

overall := "ok"
if status != http.StatusOK {
overall = "degraded"
}
api.WriteJSON(w, status, map[string]string{
"status":   overall,
"postgres": pgState,
"redis":    redisState,
})
})

tmplHandler := templates.NewHandler(pool)
limiter := ratelimit.New(rdb)
notifHandler := notification.NewHandler(pool, limiter, func(ctx context.Context) (string, bool) {
t, ok := api.TenantFromContext(ctx)
if !ok {
return "", false
}
return t.ID, true
})

r.Route("/v1", func(r chi.Router) {
r.Use(api.RequireAPIKey(pool))
r.Post("/templates", tmplHandler.CreateTemplate)
r.Get("/templates/{channel}/{slug}/versions", tmplHandler.ListVersions)
r.Post("/templates/{channel}/{slug}/versions", tmplHandler.CreateVersion)
r.Post("/templates/{channel}/{slug}/versions/{version}/activate", tmplHandler.ActivateVersion)
notifHandler.RegisterRoutes(r)
r.Get("/providers/health", func(w http.ResponseWriter, r *http.Request) {
ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
defer cancel()

raw, err := rdb.HGetAll(ctx, providerHealthKey).Result()
if err != nil {
api.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "redis unavailable"})
return
}

keys := make([]string, 0, len(raw))
for k := range raw {
keys = append(keys, k)
}
sort.Strings(keys)

providers := make([]provider.HealthSnapshot, 0, len(keys))
for _, k := range keys {
var snap provider.HealthSnapshot
if err := json.Unmarshal([]byte(raw[k]), &snap); err != nil {
continue
}
providers = append(providers, snap)
}
api.WriteJSON(w, http.StatusOK, map[string]any{"providers": providers})
})
})

srv := &http.Server{
Addr:              ":" + cfg.APIPort,
Handler:           r,
ReadHeaderTimeout: 5 * time.Second,
ReadTimeout:       10 * time.Second,
WriteTimeout:      15 * time.Second,
IdleTimeout:       60 * time.Second,
}

stop := make(chan os.Signal, 1)
signal.Notify(stop, os.Interrupt, syscall.SIGTERM)

go func() {
logger.Info("api listening", "port", cfg.APIPort, "env", cfg.AppEnv)
if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
logger.Error("server error", "error", err)
os.Exit(1)
}
}()

<-stop
logger.Info("shutting down api")
shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
defer shutdownCancel()
if err := srv.Shutdown(shutdownCtx); err != nil {
logger.Error("graceful shutdown failed", "error", err)
}
}