package main

import (
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "io/fs"
    "log/slog"
    "net/http"
    "os"
    "os/signal"
    "sort"
    "strconv"
    "strings"
    "syscall"
    "time"

    "github.com/Meraj-Mahir-Haque/barta-relay/internal/api"
    "github.com/Meraj-Mahir-Haque/barta-relay/internal/config"
    "github.com/Meraj-Mahir-Haque/barta-relay/internal/db"
    "github.com/Meraj-Mahir-Haque/barta-relay/internal/notification"
    "github.com/Meraj-Mahir-Haque/barta-relay/internal/provider"
    "github.com/Meraj-Mahir-Haque/barta-relay/internal/ratelimit"
    "github.com/Meraj-Mahir-Haque/barta-relay/internal/templates"
    "github.com/Meraj-Mahir-Haque/barta-relay/web"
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

    serveIndex := func(w http.ResponseWriter, r *http.Request) {
        data, err := fs.ReadFile(web.Assets, "index.html")
        if err != nil {
            http.Error(w, "ops console unavailable", http.StatusInternalServerError)
            return
        }
        w.Header().Set("Content-Type", "text/html; charset=utf-8")
        w.Header().Set("Cache-Control", "no-store")
        w.Header().Set("X-Content-Type-Options", "nosniff")
        w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'")
        w.WriteHeader(http.StatusOK)
        _, _ = w.Write(data)
    }
    r.Get("/", serveIndex)
    r.Get("/console", serveIndex)
    r.Handle("/assets/*", http.StripPrefix("/assets/", http.FileServer(http.FS(web.Assets))))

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

    r.Get("/metrics", func(w http.ResponseWriter, r *http.Request) {
        ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
        defer cancel()

        var b strings.Builder

        pgUp := 1
        if err := pool.Ping(ctx); err != nil {
            pgUp = 0
        }
        redisUp := 1
        if err := rdb.Ping(ctx).Err(); err != nil {
            redisUp = 0
        }

        fmt.Fprintf(&b, "# HELP barta_postgres_up Whether PostgreSQL ping succeeded (1=up, 0=down).\n")
        fmt.Fprintf(&b, "# TYPE barta_postgres_up gauge\n")
        fmt.Fprintf(&b, "barta_postgres_up %d\n", pgUp)

        fmt.Fprintf(&b, "# HELP barta_redis_up Whether Redis ping succeeded (1=up, 0=down).\n")
        fmt.Fprintf(&b, "# TYPE barta_redis_up gauge\n")
        fmt.Fprintf(&b, "barta_redis_up %d\n", redisUp)

        if pgUp == 1 {
            statuses := map[string]int64{
                "QUEUED":      0,
                "PROCESSING":  0,
                "SENT":        0,
                "FAILED":      0,
                "DEAD_LETTER": 0,
            }
            rows, err := pool.Query(ctx, `SELECT status, COUNT(*) FROM notifications GROUP BY status`)
            if err == nil {
                for rows.Next() {
                    var s string
                    var c int64
                    if scanErr := rows.Scan(&s, &c); scanErr == nil {
                        statuses[s] = c
                    }
                }
                rows.Close()
            }
            fmt.Fprintf(&b, "# HELP barta_notifications_total Current notifications grouped by status.\n")
            fmt.Fprintf(&b, "# TYPE barta_notifications_total gauge\n")
            statusKeys := make([]string, 0, len(statuses))
            for k := range statuses {
                statusKeys = append(statusKeys, k)
            }
            sort.Strings(statusKeys)
            for _, k := range statusKeys {
                fmt.Fprintf(&b, "barta_notifications_total{status=\"%s\"} %d\n", escapePromLabel(k), statuses[k])
            }

            fmt.Fprintf(&b, "# HELP barta_delivery_attempts_total Total appended delivery attempts by provider and outcome.\n")
            fmt.Fprintf(&b, "# TYPE barta_delivery_attempts_total counter\n")
            attRows, err := pool.Query(ctx, `
                SELECT provider_name, outcome, COUNT(*)
                FROM delivery_attempts
                GROUP BY provider_name, outcome
                ORDER BY provider_name ASC, outcome ASC`)
            if err == nil {
                for attRows.Next() {
                    var prov, outcome string
                    var c int64
                    if scanErr := attRows.Scan(&prov, &outcome, &c); scanErr == nil {
                        fmt.Fprintf(&b, "barta_delivery_attempts_total{provider=\"%s\",outcome=\"%s\"} %d\n",
                            escapePromLabel(prov), escapePromLabel(outcome), c)
                    }
                }
                attRows.Close()
            }
        }

        if redisUp == 1 {
            raw, err := rdb.HGetAll(ctx, providerHealthKey).Result()
            if err == nil && len(raw) > 0 {
                keys := make([]string, 0, len(raw))
                for k := range raw {
                    keys = append(keys, k)
                }
                sort.Strings(keys)

                fmt.Fprintf(&b, "# HELP barta_provider_circuit_state Circuit breaker state (0=CLOSED, 1=HALF_OPEN, 2=OPEN).\n")
                fmt.Fprintf(&b, "# TYPE barta_provider_circuit_state gauge\n")
                fmt.Fprintf(&b, "# HELP barta_provider_breaker_requests Requests in the current breaker window.\n")
                fmt.Fprintf(&b, "# TYPE barta_provider_breaker_requests gauge\n")
                fmt.Fprintf(&b, "# HELP barta_provider_breaker_failures Failures in the current breaker window.\n")
                fmt.Fprintf(&b, "# TYPE barta_provider_breaker_failures gauge\n")

                for _, k := range keys {
                    var snap provider.HealthSnapshot
                    if unmarshalErr := json.Unmarshal([]byte(raw[k]), &snap); unmarshalErr != nil {
                        continue
                    }
                    stateNum := -1
                    switch snap.State {
                    case "CLOSED":
                        stateNum = 0
                    case "HALF_OPEN":
                        stateNum = 1
                    case "OPEN":
                        stateNum = 2
                    }
                    ch := escapePromLabel(snap.Channel)
                    prov := escapePromLabel(snap.Provider)
                    fmt.Fprintf(&b, "barta_provider_circuit_state{channel=\"%s\",provider=\"%s\"} %d\n", ch, prov, stateNum)
                    fmt.Fprintf(&b, "barta_provider_breaker_requests{channel=\"%s\",provider=\"%s\"} %d\n", ch, prov, snap.Requests)
                    fmt.Fprintf(&b, "barta_provider_breaker_failures{channel=\"%s\",provider=\"%s\"} %d\n", ch, prov, snap.TotalFailures)
                }
            }
        }

        w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
        w.WriteHeader(http.StatusOK)
        _, _ = w.Write([]byte(b.String()))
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
        r.Get("/templates", func(w http.ResponseWriter, r *http.Request) {
            t, ok := api.TenantFromContext(r.Context())
            if !ok {
                api.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
                return
            }
            ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
            defer cancel()

            rows, err := pool.Query(ctx, `
                SELECT t.slug, t.channel, tv.version, tv.required_vars
                FROM templates t
                JOIN template_versions tv ON tv.template_id = t.id AND tv.status = 'ACTIVE'
                WHERE t.tenant_id = $1
                ORDER BY t.channel ASC, t.slug ASC`,
                t.ID,
            )
            if err != nil {
                api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list templates"})
                return
            }
            defer rows.Close()

            type activeTemplate struct {
                Slug         string   `json:"slug"`
                Channel      string   `json:"channel"`
                Version      int      `json:"version"`
                RequiredVars []string `json:"required_vars"`
            }
            items := make([]activeTemplate, 0)
            for rows.Next() {
                var item activeTemplate
                var rawVars []byte
                if scanErr := rows.Scan(&item.Slug, &item.Channel, &item.Version, &rawVars); scanErr != nil {
                    api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to scan templates"})
                    return
                }
                if len(rawVars) > 0 {
                    _ = json.Unmarshal(rawVars, &item.RequiredVars)
                }
                if item.RequiredVars == nil {
                    item.RequiredVars = []string{}
                }
                items = append(items, item)
            }
            if err := rows.Err(); err != nil {
                api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed reading templates"})
                return
            }
            api.WriteJSON(w, http.StatusOK, map[string]any{"templates": items})
        })
        r.Post("/templates", tmplHandler.CreateTemplate)
        r.Get("/templates/{channel}/{slug}/versions", tmplHandler.ListVersions)
        r.Post("/templates/{channel}/{slug}/versions", tmplHandler.CreateVersion)
        r.Post("/templates/{channel}/{slug}/versions/{version}/activate", tmplHandler.ActivateVersion)

        r.Get("/notifications", func(w http.ResponseWriter, r *http.Request) {
            t, ok := api.TenantFromContext(r.Context())
            if !ok {
                api.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
                return
            }
            statusFilter := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status")))
            switch statusFilter {
            case "", "QUEUED", "PROCESSING", "SENT", "FAILED", "DEAD_LETTER":
            default:
                api.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid status filter"})
                return
            }

            limit := 25
            if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
                if n, err := strconv.Atoi(rawLimit); err == nil && n > 0 && n <= 100 {
                    limit = n
                }
            }

            ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
            defer cancel()

            rows, err := pool.Query(ctx, `
                SELECT id::text, idempotency_key, channel, recipient, priority, status,
                       attempt_count, provider_used, created_at, updated_at
                FROM notifications
                WHERE tenant_id = $1 AND ($2 = '' OR status = $2)
                ORDER BY created_at DESC
                LIMIT $3`,
                t.ID, statusFilter, limit,
            )
            if err != nil {
                api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list notifications"})
                return
            }
            defer rows.Close()

            items := make([]notification.NotificationResponse, 0)
            for rows.Next() {
                var n notification.NotificationResponse
                if scanErr := rows.Scan(
                    &n.ID, &n.IdempotencyKey, &n.Channel, &n.Recipient, &n.Priority,
                    &n.Status, &n.AttemptCount, &n.ProviderUsed, &n.CreatedAt, &n.UpdatedAt,
                ); scanErr != nil {
                    api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to scan notifications"})
                    return
                }
                items = append(items, n)
            }
            if err := rows.Err(); err != nil {
                api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed reading notifications"})
                return
            }
            api.WriteJSON(w, http.StatusOK, map[string]any{"notifications": items})
        })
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

func escapePromLabel(s string) string {
    s = strings.ReplaceAll(s, `\`, `\\`)
    s = strings.ReplaceAll(s, `"`, `\"`)
    s = strings.ReplaceAll(s, "\n", `\n`)
    return s
}