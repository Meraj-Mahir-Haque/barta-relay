package api

import (
"context"
"crypto/sha256"
"encoding/hex"
"encoding/json"
"errors"
"net/http"
"strings"

"github.com/jackc/pgx/v5"
"github.com/jackc/pgx/v5/pgxpool"
)

type Tenant struct {
ID              string
Name            string
RateLimitPerMin int
DailySMSQuota   int
}

type contextKey string

const tenantContextKey contextKey = "tenant"

func HashAPIKey(raw string) string {
sum := sha256.Sum256([]byte(raw))
return hex.EncodeToString(sum[:])
}

func RequireAPIKey(pool *pgxpool.Pool) func(http.Handler) http.Handler {
return func(next http.Handler) http.Handler {
return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
rawKey := strings.TrimSpace(r.Header.Get("X-API-Key"))
if rawKey == "" {
WriteJSON(w, http.StatusUnauthorized, map[string]string{
"error": "missing X-API-Key header",
})
return
}

var t Tenant
err := pool.QueryRow(
r.Context(),
`SELECT id::text, name, rate_limit_per_min, daily_sms_quota
 FROM tenants
 WHERE api_key_hash = $1`,
HashAPIKey(rawKey),
).Scan(&t.ID, &t.Name, &t.RateLimitPerMin, &t.DailySMSQuota)
if err != nil {
if errors.Is(err, pgx.ErrNoRows) {
WriteJSON(w, http.StatusUnauthorized, map[string]string{
"error": "invalid API key",
})
return
}
WriteJSON(w, http.StatusInternalServerError, map[string]string{
"error": "failed to authenticate tenant",
})
return
}

ctx := context.WithValue(r.Context(), tenantContextKey, t)
next.ServeHTTP(w, r.WithContext(ctx))
})
}
}

func TenantFromContext(ctx context.Context) (Tenant, bool) {
t, ok := ctx.Value(tenantContextKey).(Tenant)
return t, ok
}

func WriteJSON(w http.ResponseWriter, status int, payload any) {
w.Header().Set("Content-Type", "application/json")
w.WriteHeader(status)
_ = json.NewEncoder(w).Encode(payload)
}

func WithTenant(ctx context.Context, t Tenant) context.Context {
    return context.WithValue(ctx, tenantContextKey, t)
}
