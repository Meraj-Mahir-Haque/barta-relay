package templates

import (
"encoding/json"
"errors"
"net/http"
"strconv"
"strings"
"text/template"
"time"

"github.com/Meraj-Mahir-Haque/barta-relay/internal/api"
"github.com/go-chi/chi/v5"
"github.com/jackc/pgx/v5"
"github.com/jackc/pgx/v5/pgconn"
"github.com/jackc/pgx/v5/pgxpool"
)

type Handler struct {
pool *pgxpool.Pool
}

func NewHandler(pool *pgxpool.Pool) *Handler {
return &Handler{pool: pool}
}

type createTemplateRequest struct {
Slug    string `json:"slug"`
Channel string `json:"channel"`
}

type templateResponse struct {
ID        string    `json:"id"`
Slug      string    `json:"slug"`
Channel   string    `json:"channel"`
CreatedAt time.Time `json:"created_at"`
}

type createVersionRequest struct {
Subject      *string  `json:"subject"`
Body         string   `json:"body"`
RequiredVars []string `json:"required_vars"`
}

type versionResponse struct {
ID           string    `json:"id"`
TemplateID   string    `json:"template_id"`
Version      int       `json:"version"`
Subject      *string   `json:"subject,omitempty"`
Body         string    `json:"body"`
RequiredVars []string  `json:"required_vars"`
Status       string    `json:"status"`
CreatedAt    time.Time `json:"created_at"`
}

func isValidChannel(ch string) bool {
return ch == "EMAIL" || ch == "SMS" || ch == "WEBHOOK"
}

func (h *Handler) CreateTemplate(w http.ResponseWriter, r *http.Request) {
tenant, ok := api.TenantFromContext(r.Context())
if !ok {
api.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
return
}

var req createTemplateRequest
if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
api.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
return
}

slug := strings.ToLower(strings.TrimSpace(req.Slug))
channel := strings.ToUpper(strings.TrimSpace(req.Channel))
if slug == "" || !isValidChannel(channel) {
api.WriteJSON(w, http.StatusBadRequest, map[string]string{
"error": "slug is required and channel must be EMAIL, SMS, or WEBHOOK",
})
return
}

var resp templateResponse
err := h.pool.QueryRow(
r.Context(),
`INSERT INTO templates (tenant_id, slug, channel)
 VALUES ($1, $2, $3)
 RETURNING id::text, slug, channel, created_at`,
tenant.ID, slug, channel,
).Scan(&resp.ID, &resp.Slug, &resp.Channel, &resp.CreatedAt)
if err != nil {
var pgErr *pgconn.PgError
if errors.As(err, &pgErr) && pgErr.Code == "23505" {
api.WriteJSON(w, http.StatusConflict, map[string]string{"error": "template already exists"})
return
}
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create template"})
return
}

api.WriteJSON(w, http.StatusCreated, resp)
}

func (h *Handler) CreateVersion(w http.ResponseWriter, r *http.Request) {
tenant, ok := api.TenantFromContext(r.Context())
if !ok {
api.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
return
}

channel := strings.ToUpper(strings.TrimSpace(chi.URLParam(r, "channel")))
slug := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "slug")))
if slug == "" || !isValidChannel(channel) {
api.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid channel or slug"})
return
}

var req createVersionRequest
if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
api.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
return
}
if strings.TrimSpace(req.Body) == "" {
api.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "body is required"})
return
}
if _, err := template.New("body").Parse(req.Body); err != nil {
api.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body template syntax: " + err.Error()})
return
}
if req.Subject != nil && *req.Subject != "" {
if _, err := template.New("subject").Parse(*req.Subject); err != nil {
api.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid subject template syntax: " + err.Error()})
return
}
}

reqVars := req.RequiredVars
if reqVars == nil {
reqVars = []string{}
}
reqVarsJSON, err := json.Marshal(reqVars)
if err != nil {
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to encode required_vars"})
return
}

tx, err := h.pool.Begin(r.Context())
if err != nil {
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to start transaction"})
return
}
defer func() { _ = tx.Rollback(r.Context()) }()

var templateID string
err = tx.QueryRow(
r.Context(),
`SELECT id::text
 FROM templates
 WHERE tenant_id = $1 AND slug = $2 AND channel = $3
 FOR UPDATE`,
tenant.ID, slug, channel,
).Scan(&templateID)
if err != nil {
if errors.Is(err, pgx.ErrNoRows) {
api.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "template not found"})
return
}
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load template"})
return
}

var nextVersion int
if err := tx.QueryRow(
r.Context(),
`SELECT COALESCE(MAX(version), 0) + 1 FROM template_versions WHERE template_id = $1`,
templateID,
).Scan(&nextVersion); err != nil {
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to allocate version"})
return
}

var resp versionResponse
err = tx.QueryRow(
r.Context(),
`INSERT INTO template_versions (template_id, version, subject, body, required_vars, status)
 VALUES ($1, $2, $3, $4, $5::jsonb, 'DRAFT')
 RETURNING id::text, template_id::text, version, subject, body, status, created_at`,
templateID, nextVersion, req.Subject, req.Body, reqVarsJSON,
).Scan(&resp.ID, &resp.TemplateID, &resp.Version, &resp.Subject, &resp.Body, &resp.Status, &resp.CreatedAt)
if err != nil {
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to insert template version"})
return
}
resp.RequiredVars = reqVars

if err := tx.Commit(r.Context()); err != nil {
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to commit version"})
return
}

api.WriteJSON(w, http.StatusCreated, resp)
}

func (h *Handler) ActivateVersion(w http.ResponseWriter, r *http.Request) {
tenant, ok := api.TenantFromContext(r.Context())
if !ok {
api.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
return
}

channel := strings.ToUpper(strings.TrimSpace(chi.URLParam(r, "channel")))
slug := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "slug")))
versionNum, err := strconv.Atoi(chi.URLParam(r, "version"))
if slug == "" || !isValidChannel(channel) || err != nil || versionNum <= 0 {
api.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid channel, slug, or version"})
return
}

tx, err := h.pool.Begin(r.Context())
if err != nil {
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to start transaction"})
return
}
defer func() { _ = tx.Rollback(r.Context()) }()

var templateID string
err = tx.QueryRow(
r.Context(),
`SELECT id::text
 FROM templates
 WHERE tenant_id = $1 AND slug = $2 AND channel = $3
 FOR UPDATE`,
tenant.ID, slug, channel,
).Scan(&templateID)
if err != nil {
if errors.Is(err, pgx.ErrNoRows) {
api.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "template not found"})
return
}
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load template"})
return
}

var versionID, currentStatus string
err = tx.QueryRow(
r.Context(),
`SELECT id::text, status
 FROM template_versions
 WHERE template_id = $1 AND version = $2`,
templateID, versionNum,
).Scan(&versionID, &currentStatus)
if err != nil {
if errors.Is(err, pgx.ErrNoRows) {
api.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "template version not found"})
return
}
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load version"})
return
}

if currentStatus == "ACTIVE" {
if err := tx.Commit(r.Context()); err != nil {
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to commit"})
return
}
api.WriteJSON(w, http.StatusOK, map[string]any{
"id":      versionID,
"version": versionNum,
"status":  "ACTIVE",
})
return
}

if _, err := tx.Exec(
r.Context(),
`UPDATE template_versions
 SET status = 'ARCHIVED'
 WHERE template_id = $1 AND status = 'ACTIVE'`,
templateID,
); err != nil {
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to archive active version"})
return
}

if _, err := tx.Exec(
r.Context(),
`UPDATE template_versions SET status = 'ACTIVE' WHERE id = $1`,
versionID,
); err != nil {
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to activate version"})
return
}

if err := tx.Commit(r.Context()); err != nil {
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to commit activation"})
return
}

api.WriteJSON(w, http.StatusOK, map[string]any{
"id":      versionID,
"version": versionNum,
"status":  "ACTIVE",
})
}

func (h *Handler) ListVersions(w http.ResponseWriter, r *http.Request) {
tenant, ok := api.TenantFromContext(r.Context())
if !ok {
api.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
return
}

channel := strings.ToUpper(strings.TrimSpace(chi.URLParam(r, "channel")))
slug := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "slug")))
if slug == "" || !isValidChannel(channel) {
api.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid channel or slug"})
return
}

rows, err := h.pool.Query(
r.Context(),
`SELECT tv.id::text, tv.template_id::text, tv.version, tv.subject, tv.body, tv.required_vars, tv.status, tv.created_at
 FROM template_versions tv
 JOIN templates t ON t.id = tv.template_id
 WHERE t.tenant_id = $1 AND t.slug = $2 AND t.channel = $3
 ORDER BY tv.version DESC`,
tenant.ID, slug, channel,
)
if err != nil {
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to query versions"})
return
}
defer rows.Close()

versions := make([]versionResponse, 0)
for rows.Next() {
var v versionResponse
var rawVars []byte
if err := rows.Scan(&v.ID, &v.TemplateID, &v.Version, &v.Subject, &v.Body, &rawVars, &v.Status, &v.CreatedAt); err != nil {
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to scan version"})
return
}
if len(rawVars) > 0 {
_ = json.Unmarshal(rawVars, &v.RequiredVars)
}
if v.RequiredVars == nil {
v.RequiredVars = []string{}
}
versions = append(versions, v)
}
if err := rows.Err(); err != nil {
api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed reading versions"})
return
}

api.WriteJSON(w, http.StatusOK, map[string]any{"versions": versions})
}