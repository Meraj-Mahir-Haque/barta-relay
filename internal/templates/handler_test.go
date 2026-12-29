package templates

import (
    "context"
    "net/http"
    "net/http/httptest"
    "strings"
    "testing"

    "github.com/Meraj-Mahir-Haque/barta-relay/internal/api"
    "github.com/go-chi/chi/v5"
)

func TestIsValidChannel(t *testing.T) {
    for _, ch := range []string{"EMAIL", "SMS", "WEBHOOK"} {
        if !isValidChannel(ch) {
            t.Errorf("expected %q to be valid", ch)
        }
    }
    for _, ch := range []string{"", "email", "PUSH", "SLACK"} {
        if isValidChannel(ch) {
            t.Errorf("expected %q to be invalid", ch)
        }
    }
}

func TestHandlersRequireTenant(t *testing.T) {
    h := NewHandler(nil)
    cases := []struct {
        name    string
        method  string
        path    string
        handler http.HandlerFunc
    }{
        {"CreateTemplate", http.MethodPost, "/v1/templates", h.CreateTemplate},
        {"CreateVersion", http.MethodPost, "/v1/templates/SMS/otp/versions", h.CreateVersion},
        {"ActivateVersion", http.MethodPost, "/v1/templates/SMS/otp/versions/1/activate", h.ActivateVersion},
        {"ListVersions", http.MethodGet, "/v1/templates/SMS/otp/versions", h.ListVersions},
    }

    for _, tc := range cases {
        t.Run(tc.name, func(t *testing.T) {
            req := httptest.NewRequest(tc.method, tc.path, nil)
            rec := httptest.NewRecorder()
            tc.handler(rec, req)
            if rec.Code != http.StatusUnauthorized {
                t.Fatalf("expected 401, got %d (%s)", rec.Code, rec.Body.String())
            }
        })
    }
}

func newRequestWithTenantAndParams(method, target, body string, params map[string]string) *http.Request {
    req := httptest.NewRequest(method, target, strings.NewReader(body))
    ctx := api.WithTenant(req.Context(), api.Tenant{
        ID:              "00000000-0000-0000-0000-000000000001",
        Name:            "test-tenant",
        RateLimitPerMin: 60,
        DailySMSQuota:   500,
    })
    if len(params) > 0 {
        rctx := chi.NewRouteContext()
        for k, v := range params {
            rctx.URLParams.Add(k, v)
        }
        ctx = context.WithValue(ctx, chi.RouteCtxKey, rctx)
    }
    return req.WithContext(ctx)
}

func TestCreateTemplateValidation(t *testing.T) {
    h := NewHandler(nil)
    cases := []struct {
        name string
        body string
    }{
        {"invalid JSON", `{`},
        {"missing slug", `{"slug":"   ","channel":"SMS"}`},
        {"invalid channel", `{"slug":"otp","channel":"PUSH"}`},
    }
    for _, tc := range cases {
        t.Run(tc.name, func(t *testing.T) {
            req := newRequestWithTenantAndParams(http.MethodPost, "/v1/templates", tc.body, nil)
            rec := httptest.NewRecorder()
            h.CreateTemplate(rec, req)
            if rec.Code != http.StatusBadRequest {
                t.Fatalf("expected 400, got %d (%s)", rec.Code, rec.Body.String())
            }
        })
    }
}

func TestCreateVersionValidation(t *testing.T) {
    h := NewHandler(nil)
    cases := []struct {
        name   string
        params map[string]string
        body   string
    }{
        {"invalid channel", map[string]string{"channel": "PUSH", "slug": "otp"}, `{"body":"hi"}`},
        {"invalid JSON", map[string]string{"channel": "SMS", "slug": "otp"}, `{`},
        {"empty body", map[string]string{"channel": "SMS", "slug": "otp"}, `{"body":"  "}`},
        {"bad body template", map[string]string{"channel": "SMS", "slug": "otp"}, `{"body":"Hello {{.Name"}`},
        {"bad subject template", map[string]string{"channel": "EMAIL", "slug": "otp"}, `{"subject":"Hi {{.Who","body":"ok"}`},
    }
    for _, tc := range cases {
        t.Run(tc.name, func(t *testing.T) {
            req := newRequestWithTenantAndParams(http.MethodPost, "/v1/templates/x/y/versions", tc.body, tc.params)
            rec := httptest.NewRecorder()
            h.CreateVersion(rec, req)
            if rec.Code != http.StatusBadRequest {
                t.Fatalf("expected 400, got %d (%s)", rec.Code, rec.Body.String())
            }
        })
    }
}

func TestActivateAndListValidation(t *testing.T) {
    h := NewHandler(nil)
    for _, tc := range []struct {
        name   string
        params map[string]string
    }{
        {"non-numeric version", map[string]string{"channel": "SMS", "slug": "otp", "version": "abc"}},
        {"zero version", map[string]string{"channel": "SMS", "slug": "otp", "version": "0"}},
        {"negative version", map[string]string{"channel": "SMS", "slug": "otp", "version": "-2"}},
        {"invalid channel", map[string]string{"channel": "PUSH", "slug": "otp", "version": "1"}},
    } {
        t.Run("activate_"+tc.name, func(t *testing.T) {
            req := newRequestWithTenantAndParams(http.MethodPost, "/v1/templates/x/y/versions/z/activate", "", tc.params)
            rec := httptest.NewRecorder()
            h.ActivateVersion(rec, req)
            if rec.Code != http.StatusBadRequest {
                t.Fatalf("expected 400, got %d (%s)", rec.Code, rec.Body.String())
            }
        })
    }

    req := newRequestWithTenantAndParams(http.MethodGet, "/v1/templates/PUSH/otp/versions", "", map[string]string{"channel": "PUSH", "slug": "otp"})
    rec := httptest.NewRecorder()
    h.ListVersions(rec, req)
    if rec.Code != http.StatusBadRequest {
        t.Fatalf("ListVersions expected 400, got %d (%s)", rec.Code, rec.Body.String())
    }
}