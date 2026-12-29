package notification

import (
"context"
"encoding/json"
"errors"
"io"
"net/http"
"strconv"
"strings"
"time"

"github.com/Meraj-Mahir-Haque/barta-relay/internal/ratelimit"
"github.com/Meraj-Mahir-Haque/barta-relay/internal/render"
"github.com/go-chi/chi/v5"
"github.com/jackc/pgx/v5"
"github.com/jackc/pgx/v5/pgconn"
"github.com/jackc/pgx/v5/pgxpool"
)

type TenantIDFunc func(context.Context) (string, bool)

type Handler struct {
pool     *pgxpool.Pool
limiter  *ratelimit.Limiter
tenantID TenantIDFunc
}

func NewHandler(pool *pgxpool.Pool, limiter *ratelimit.Limiter, tenantID TenantIDFunc) *Handler {
return &Handler{
pool:     pool,
limiter:  limiter,
tenantID: tenantID,
}
}

func (h *Handler) RegisterRoutes(r chi.Router) {
r.Post("/notifications", h.Create)
r.Get("/notifications/{id}", h.Get)
r.Get("/notifications/{id}/attempts", h.ListAttempts)
r.Post("/notifications/{id}/replay", h.Replay)
}

type CreateRequest struct {
Channel        string         `json:"channel"`
Recipient      string         `json:"recipient"`
TemplateSlug   string         `json:"template_slug"`
Payload        map[string]any `json:"payload"`
Priority       string         `json:"priority"`
IdempotencyKey string         `json:"idempotency_key,omitempty"`
}

type ReplayRequest struct {
Payload map[string]any `json:"payload"`
}

type NotificationResponse struct {
ID              string         `json:"id"`
IdempotencyKey  string         `json:"idempotency_key,omitempty"`
Channel         string         `json:"channel"`
Recipient       string         `json:"recipient,omitempty"`
Priority        string         `json:"priority"`
Status          string         `json:"status"`
AttemptCount    int            `json:"attempt_count"`
ProviderUsed    *string        `json:"provider_used,omitempty"`
RedactedPayload map[string]any `json:"redacted_payload,omitempty"`
CreatedAt       time.Time      `json:"created_at"`
UpdatedAt       time.Time      `json:"updated_at"`
}

type AttemptResponse struct {
AttemptNo      int       `json:"attempt_no"`
ProviderName   string    `json:"provider_name"`
Outcome        string    `json:"outcome"`
ResponseStatus *int      `json:"response_status,omitempty"`
LatencyMs      *int      `json:"latency_ms,omitempty"`
ErrorSummary   *string   `json:"error_summary,omitempty"`
CreatedAt      time.Time `json:"created_at"`
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
tenantID, ok := h.tenantID(r.Context())
if !ok {
writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
return
}

r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
var req CreateRequest
if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
return
}

idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
if idemKey == "" {
idemKey = strings.TrimSpace(req.IdempotencyKey)
}
if idemKey == "" {
writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Idempotency-Key header is required"})
return
}

channel := strings.ToUpper(strings.TrimSpace(req.Channel))
if channel != "EMAIL" && channel != "SMS" && channel != "WEBHOOK" {
writeJSON(w, http.StatusBadRequest, map[string]string{"error": "channel must be EMAIL, SMS, or WEBHOOK"})
return
}

priority := strings.ToUpper(strings.TrimSpace(req.Priority))
if priority == "" {
priority = "NORMAL"
}
if priority != "OTP_HIGH" && priority != "NORMAL" {
writeJSON(w, http.StatusBadRequest, map[string]string{"error": "priority must be OTP_HIGH or NORMAL"})
return
}

recipient := strings.TrimSpace(req.Recipient)
slug := strings.TrimSpace(req.TemplateSlug)
if recipient == "" || slug == "" {
writeJSON(w, http.StatusBadRequest, map[string]string{"error": "recipient and template_slug are required"})
return
}

// Idempotent lookup first so retries never burn rate limit or SMS quota.
if existing, found, err := h.findByIdempotencyKey(r.Context(), tenantID, idemKey); err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "database error"})
return
} else if found {
writeJSON(w, http.StatusOK, existing)
return
}

var rateLimitPerMin, dailySMSQuota int
err := h.pool.QueryRow(r.Context(),
`SELECT rate_limit_per_min, daily_sms_quota FROM tenants WHERE id = $1`,
tenantID,
).Scan(&rateLimitPerMin, &dailySMSQuota)
if err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load tenant limits"})
return
}

rlRes, err := h.limiter.AllowPerMinute(r.Context(), tenantID, rateLimitPerMin)
if err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "rate limiter unavailable"})
return
}
if !rlRes.Allowed {
retrySec := int64(rlRes.RetryAfter.Seconds())
if retrySec < 1 {
retrySec = 1
}
w.Header().Set("Retry-After", strconv.FormatInt(retrySec, 10))
writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded"})
return
}

var templateVersionID string
var subjectTmpl *string
var bodyTmpl string
var reqVarsRaw []byte
err = h.pool.QueryRow(r.Context(), `
SELECT tv.id::text, tv.subject, tv.body, tv.required_vars
FROM templates t
JOIN template_versions tv ON tv.template_id = t.id
WHERE t.tenant_id = $1
  AND t.slug = $2
  AND t.channel = $3
  AND tv.status = 'ACTIVE'`,
tenantID, slug, channel,
).Scan(&templateVersionID, &subjectTmpl, &bodyTmpl, &reqVarsRaw)
if errors.Is(err, pgx.ErrNoRows) {
writeJSON(w, http.StatusNotFound, map[string]string{"error": "no ACTIVE template version found"})
return
}
if err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load template"})
return
}

var requiredVars []string
if len(reqVarsRaw) > 0 {
_ = json.Unmarshal(reqVarsRaw, &requiredVars)
}

renderedSubject, renderedBody, err := render.RenderTemplate(subjectTmpl, bodyTmpl, requiredVars, req.Payload)
if err != nil {
writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
return
}

redactedJSON, err := render.RedactPayload(req.Payload)
if err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to redact payload"})
return
}

smsConsumed := false
if channel == "SMS" {
qRes, err := h.limiter.ConsumeDailySMSQuota(r.Context(), tenantID, dailySMSQuota)
if err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "quota check unavailable"})
return
}
if !qRes.Allowed {
retrySec := int64(qRes.RetryAfter.Seconds())
if retrySec < 1 {
retrySec = 1
}
w.Header().Set("Retry-After", strconv.FormatInt(retrySec, 10))
writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "daily sms quota exceeded"})
return
}
smsConsumed = true
}

var out NotificationResponse
var subjectArg any
if renderedSubject != "" {
subjectArg = renderedSubject
}

err = h.pool.QueryRow(r.Context(), `
INSERT INTO notifications (
tenant_id, idempotency_key, channel, recipient,
template_version_id, redacted_payload, priority,
rendered_subject, rendered_body
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (tenant_id, idempotency_key) DO NOTHING
RETURNING id::text, idempotency_key, channel, priority, status, attempt_count, provider_used, created_at, updated_at`,
tenantID, idemKey, channel, recipient,
templateVersionID, redactedJSON, priority,
subjectArg, renderedBody,
).Scan(
&out.ID, &out.IdempotencyKey, &out.Channel, &out.Priority,
&out.Status, &out.AttemptCount, &out.ProviderUsed, &out.CreatedAt, &out.UpdatedAt,
)

if errors.Is(err, pgx.ErrNoRows) {
if smsConsumed {
_ = h.limiter.RefundDailySMSQuota(r.Context(), tenantID)
}
existing, found, findErr := h.findByIdempotencyKey(r.Context(), tenantID, idemKey)
if findErr != nil || !found {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "idempotency conflict lookup failed"})
return
}
writeJSON(w, http.StatusOK, existing)
return
}
if err != nil {
if smsConsumed {
_ = h.limiter.RefundDailySMSQuota(r.Context(), tenantID)
}
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to enqueue notification"})
return
}

writeJSON(w, http.StatusAccepted, out)
}

func (h *Handler) Replay(w http.ResponseWriter, r *http.Request) {
tenantID, ok := h.tenantID(r.Context())
if !ok {
writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
return
}
id := chi.URLParam(r, "id")

var req ReplayRequest
if r.Body != nil {
r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
return
}
}

var channel, status, templateVersionID string
var redactedRaw, reqVarsRaw []byte
var subjectTmpl *string
var bodyTmpl string

err := h.pool.QueryRow(r.Context(), `
SELECT n.channel, n.status, n.template_version_id::text, n.redacted_payload,
       tv.subject, tv.body, tv.required_vars
FROM notifications n
JOIN template_versions tv ON tv.id = n.template_version_id
WHERE n.id = $1 AND n.tenant_id = $2`,
id, tenantID,
).Scan(&channel, &status, &templateVersionID, &redactedRaw, &subjectTmpl, &bodyTmpl, &reqVarsRaw)
if isInvalidUUID(err) {
writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid notification id"})
return
}
if errors.Is(err, pgx.ErrNoRows) {
writeJSON(w, http.StatusNotFound, map[string]string{"error": "notification not found"})
return
}
if err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "database error"})
return
}
if status != "DEAD_LETTER" {
writeJSON(w, http.StatusConflict, map[string]string{"error": "only DEAD_LETTER notifications can be replayed"})
return
}

payload := map[string]any{}
if req.Payload != nil {
payload = req.Payload
} else {
if len(redactedRaw) > 0 {
_ = json.Unmarshal(redactedRaw, &payload)
}
if hasRedactedValue(payload) {
writeJSON(w, http.StatusBadRequest, map[string]string{
"error": "sensitive payload fields were redacted; provide payload in request body to replay",
})
return
}
}

var requiredVars []string
if len(reqVarsRaw) > 0 {
_ = json.Unmarshal(reqVarsRaw, &requiredVars)
}

renderedSubject, renderedBody, err := render.RenderTemplate(subjectTmpl, bodyTmpl, requiredVars, payload)
if err != nil {
writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
return
}

redactedJSON, err := render.RedactPayload(payload)
if err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to redact payload"})
return
}

var rateLimitPerMin, dailySMSQuota int
if err := h.pool.QueryRow(r.Context(),
`SELECT rate_limit_per_min, daily_sms_quota FROM tenants WHERE id = $1`,
tenantID,
).Scan(&rateLimitPerMin, &dailySMSQuota); err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load tenant limits"})
return
}

rlRes, err := h.limiter.AllowPerMinute(r.Context(), tenantID, rateLimitPerMin)
if err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "rate limiter unavailable"})
return
}
if !rlRes.Allowed {
retrySec := int64(rlRes.RetryAfter.Seconds())
if retrySec < 1 {
retrySec = 1
}
w.Header().Set("Retry-After", strconv.FormatInt(retrySec, 10))
writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded"})
return
}

smsConsumed := false
if channel == "SMS" {
qRes, err := h.limiter.ConsumeDailySMSQuota(r.Context(), tenantID, dailySMSQuota)
if err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "quota check unavailable"})
return
}
if !qRes.Allowed {
retrySec := int64(qRes.RetryAfter.Seconds())
if retrySec < 1 {
retrySec = 1
}
w.Header().Set("Retry-After", strconv.FormatInt(retrySec, 10))
writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "daily sms quota exceeded"})
return
}
smsConsumed = true
}

var subjectArg any
if renderedSubject != "" {
subjectArg = renderedSubject
}

var out NotificationResponse
err = h.pool.QueryRow(r.Context(), `
UPDATE notifications
SET status = 'QUEUED',
    redacted_payload = $3,
    rendered_subject = $4,
    rendered_body = $5,
    next_attempt_at = now(),
    updated_at = now()
WHERE id = $1 AND tenant_id = $2 AND status = 'DEAD_LETTER'
RETURNING id::text, idempotency_key, channel, priority, status, attempt_count, provider_used, created_at, updated_at`,
id, tenantID, redactedJSON, subjectArg, renderedBody,
).Scan(
&out.ID, &out.IdempotencyKey, &out.Channel, &out.Priority,
&out.Status, &out.AttemptCount, &out.ProviderUsed, &out.CreatedAt, &out.UpdatedAt,
)
if errors.Is(err, pgx.ErrNoRows) {
if smsConsumed {
_ = h.limiter.RefundDailySMSQuota(r.Context(), tenantID)
}
writeJSON(w, http.StatusConflict, map[string]string{"error": "notification is no longer in DEAD_LETTER state"})
return
}
if err != nil {
if smsConsumed {
_ = h.limiter.RefundDailySMSQuota(r.Context(), tenantID)
}
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to replay notification"})
return
}

writeJSON(w, http.StatusAccepted, out)
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
tenantID, ok := h.tenantID(r.Context())
if !ok {
writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
return
}
id := chi.URLParam(r, "id")

var out NotificationResponse
var redactedRaw []byte
err := h.pool.QueryRow(r.Context(), `
SELECT id::text, idempotency_key, channel, recipient, priority, status,
       attempt_count, provider_used, redacted_payload, created_at, updated_at
FROM notifications
WHERE id = $1 AND tenant_id = $2`,
id, tenantID,
).Scan(
&out.ID, &out.IdempotencyKey, &out.Channel, &out.Recipient,
&out.Priority, &out.Status, &out.AttemptCount, &out.ProviderUsed,
&redactedRaw, &out.CreatedAt, &out.UpdatedAt,
)
if isInvalidUUID(err) {
writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid notification id"})
return
}
if errors.Is(err, pgx.ErrNoRows) {
writeJSON(w, http.StatusNotFound, map[string]string{"error": "notification not found"})
return
}
if err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "database error"})
return
}
if len(redactedRaw) > 0 {
_ = json.Unmarshal(redactedRaw, &out.RedactedPayload)
}
writeJSON(w, http.StatusOK, out)
}

func (h *Handler) ListAttempts(w http.ResponseWriter, r *http.Request) {
tenantID, ok := h.tenantID(r.Context())
if !ok {
writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
return
}
id := chi.URLParam(r, "id")

var exists bool
err := h.pool.QueryRow(r.Context(),
`SELECT EXISTS (SELECT 1 FROM notifications WHERE id = $1 AND tenant_id = $2)`,
id, tenantID,
).Scan(&exists)
if isInvalidUUID(err) {
writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid notification id"})
return
}
if err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "database error"})
return
}
if !exists {
writeJSON(w, http.StatusNotFound, map[string]string{"error": "notification not found"})
return
}

rows, err := h.pool.Query(r.Context(), `
SELECT attempt_no, provider_name, outcome, response_status, latency_ms, error_summary, created_at
FROM delivery_attempts
WHERE notification_id = $1
ORDER BY attempt_no ASC`,
id,
)
if err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "database error"})
return
}
defer rows.Close()

attempts := make([]AttemptResponse, 0)
for rows.Next() {
var a AttemptResponse
if err := rows.Scan(
&a.AttemptNo, &a.ProviderName, &a.Outcome,
&a.ResponseStatus, &a.LatencyMs, &a.ErrorSummary, &a.CreatedAt,
); err != nil {
writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "database error"})
return
}
attempts = append(attempts, a)
}
writeJSON(w, http.StatusOK, attempts)
}

func (h *Handler) findByIdempotencyKey(ctx context.Context, tenantID, idemKey string) (NotificationResponse, bool, error) {
var out NotificationResponse
err := h.pool.QueryRow(ctx, `
SELECT id::text, idempotency_key, channel, priority, status, attempt_count, provider_used, created_at, updated_at
FROM notifications
WHERE tenant_id = $1 AND idempotency_key = $2`,
tenantID, idemKey,
).Scan(
&out.ID, &out.IdempotencyKey, &out.Channel, &out.Priority,
&out.Status, &out.AttemptCount, &out.ProviderUsed, &out.CreatedAt, &out.UpdatedAt,
)
if errors.Is(err, pgx.ErrNoRows) {
return out, false, nil
}
if err != nil {
return out, false, err
}
return out, true, nil
}

func hasRedactedValue(payload map[string]any) bool {
for _, v := range payload {
if s, ok := v.(string); ok && s == "***REDACTED***" {
return true
}
}
return false
}

func isInvalidUUID(err error) bool {
var pgErr *pgconn.PgError
return errors.As(err, &pgErr) && pgErr.Code == "22P02"
}

func writeJSON(w http.ResponseWriter, status int, v any) {
w.Header().Set("Content-Type", "application/json")
w.WriteHeader(status)
_ = json.NewEncoder(w).Encode(v)
}