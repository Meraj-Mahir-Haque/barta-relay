package notification

import (
    "bytes"
    "context"
    "net/http"
    "net/http/httptest"
    "testing"

    "github.com/go-chi/chi/v5"
)

func newTestRouter(tenantID string, ok bool) *chi.Mux {
    h := NewHandler(nil, nil, func(context.Context) (string, bool) {
        return tenantID, ok
    })
    r := chi.NewRouter()
    h.RegisterRoutes(r)
    return r
}

func TestEndpointsRejectMissingTenant(t *testing.T) {
    r := newTestRouter("", false)

    cases := []struct {
        method string
        path   string
        body   string
    }{
        {http.MethodPost, "/notifications", `{}`},
        {http.MethodGet, "/notifications/123", ""},
        {http.MethodGet, "/notifications/123/attempts", ""},
        {http.MethodPost, "/notifications/123/replay", `{}`},
    }

    for _, tc := range cases {
        req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
        rec := httptest.NewRecorder()
        r.ServeHTTP(rec, req)
        if rec.Code != http.StatusUnauthorized {
            t.Errorf("%s %s: status = %d, want %d", tc.method, tc.path, rec.Code, http.StatusUnauthorized)
        }
    }
}

func TestCreateValidationErrors(t *testing.T) {
    r := newTestRouter("tenant-1", true)

    cases := []struct {
        name    string
        idemKey string
        body    string
    }{
        {"invalid json", "k1", `{bad`},
        {"missing idempotency key", "", `{"channel":"SMS","recipient":"+8801","template_slug":"otp"}`},
        {"invalid channel", "k2", `{"channel":"PUSH","recipient":"x","template_slug":"otp"}`},
        {"invalid priority", "k3", `{"channel":"SMS","recipient":"+8801","template_slug":"otp","priority":"LOW"}`},
        {"missing recipient", "k4", `{"channel":"SMS","recipient":"","template_slug":"otp"}`},
        {"missing template slug", "k5", `{"channel":"SMS","recipient":"+8801","template_slug":""}`},
    }

    for _, tc := range cases {
        t.Run(tc.name, func(t *testing.T) {
            req := httptest.NewRequest(http.MethodPost, "/notifications", bytes.NewBufferString(tc.body))
            if tc.idemKey != "" {
                req.Header.Set("Idempotency-Key", tc.idemKey)
            }
            rec := httptest.NewRecorder()
            r.ServeHTTP(rec, req)
            if rec.Code != http.StatusBadRequest {
                t.Errorf("status = %d, want %d (body=%s)", rec.Code, http.StatusBadRequest, rec.Body.String())
            }
        })
    }
}