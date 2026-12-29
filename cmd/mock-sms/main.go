package main

import (
    "context"
    "encoding/json"
    "errors"
    "io"
    "log/slog"
    "net/http"
    "os"
    "os/signal"
    "strings"
    "sync"
    "syscall"
    "time"

    "github.com/Meraj-Mahir-Haque/barta-relay/internal/config"
    "github.com/Meraj-Mahir-Haque/barta-relay/internal/provider"
)

type targetMode struct {
    Mode    string `json:"mode"`     // ok | 500 | 400 | timeout
    DelayMs int    `json:"delay_ms"` // used when mode == "timeout"
}

type deliveryLog struct {
    Target         string    `json:"target"`
    Status         int       `json:"status"`
    SignatureValid *bool     `json:"signature_valid,omitempty"`
    Bytes          int       `json:"bytes"`
    ReceivedAt     time.Time `json:"received_at"`
}

type state struct {
    mu      sync.Mutex
    modes   map[string]targetMode
    history []deliveryLog
}

func newState() *state {
    return &state{
        modes: map[string]targetMode{
            "sms-primary":      {Mode: "ok", DelayMs: 4000},
            "sms-fallback":     {Mode: "ok", DelayMs: 4000},
            "webhook-primary":  {Mode: "ok", DelayMs: 4000},
            "webhook-fallback": {Mode: "ok", DelayMs: 4000},
        },
        history: make([]deliveryLog, 0, 20),
    }
}

func (s *state) getMode(target string) targetMode {
    s.mu.Lock()
    defer s.mu.Unlock()
    if m, ok := s.modes[target]; ok {
        return m
    }
    return targetMode{Mode: "ok", DelayMs: 4000}
}

func (s *state) setMode(target, mode string, delayMs int) bool {
    s.mu.Lock()
    defer s.mu.Unlock()
    if _, ok := s.modes[target]; !ok {
        return false
    }
    if delayMs <= 0 {
        delayMs = 4000
    }
    s.modes[target] = targetMode{Mode: mode, DelayMs: delayMs}
    return true
}

func (s *state) record(entry deliveryLog) {
    s.mu.Lock()
    defer s.mu.Unlock()
    s.history = append(s.history, entry)
    if len(s.history) > 20 {
        s.history = s.history[len(s.history)-20:]
    }
}

func main() {
    logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
    cfg := config.Load()

    port := strings.TrimSpace(os.Getenv("MOCK_PROVIDER_PORT"))
    if port == "" {
        port = "8090"
    }
    secret := cfg.WebhookSigningSecret
    st := newState()

    mux := http.NewServeMux()
    mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
        writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
    })

    handleTarget := func(target string, verifyHMAC bool) http.HandlerFunc {
        return func(w http.ResponseWriter, r *http.Request) {
            body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
            var sigValidPtr *bool
            if verifyHMAC && secret != "" {
                ts := r.Header.Get("X-Barta-Timestamp")
                sig := r.Header.Get("X-Barta-Signature-256")
                valid := provider.VerifyWebhookSignature(secret, ts, sig, body)
                sigValidPtr = &valid
                if !valid {
                    st.record(deliveryLog{Target: target, Status: http.StatusUnauthorized, SignatureValid: sigValidPtr, Bytes: len(body), ReceivedAt: time.Now().UTC()})
                    writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid webhook signature"})
                    return
                }
            }

            m := st.getMode(target)
            switch m.Mode {
            case "500":
                st.record(deliveryLog{Target: target, Status: http.StatusInternalServerError, SignatureValid: sigValidPtr, Bytes: len(body), ReceivedAt: time.Now().UTC()})
                writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "injected 500 failure"})
            case "400":
                st.record(deliveryLog{Target: target, Status: http.StatusBadRequest, SignatureValid: sigValidPtr, Bytes: len(body), ReceivedAt: time.Now().UTC()})
                writeJSON(w, http.StatusBadRequest, map[string]string{"error": "injected 400 client error"})
            case "timeout":
                t := time.NewTimer(time.Duration(m.DelayMs) * time.Millisecond)
                defer t.Stop()
                select {
                case <-t.C:
                    st.record(deliveryLog{Target: target, Status: http.StatusGatewayTimeout, SignatureValid: sigValidPtr, Bytes: len(body), ReceivedAt: time.Now().UTC()})
                    writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "injected timeout"})
                case <-r.Context().Done():
                    st.record(deliveryLog{Target: target, Status: 499, SignatureValid: sigValidPtr, Bytes: len(body), ReceivedAt: time.Now().UTC()})
                }
            default:
                st.record(deliveryLog{Target: target, Status: http.StatusOK, SignatureValid: sigValidPtr, Bytes: len(body), ReceivedAt: time.Now().UTC()})
                logger.Info("mock provider accepted request", "target", target, "bytes", len(body), "hmac_checked", sigValidPtr != nil)
                writeJSON(w, http.StatusOK, map[string]any{"status": "accepted", "target": target})
            }
        }
    }

    mux.HandleFunc("POST /sms/primary/send", handleTarget("sms-primary", false))
    mux.HandleFunc("POST /sms/fallback/send", handleTarget("sms-fallback", false))
    mux.HandleFunc("POST /webhook/primary", handleTarget("webhook-primary", true))
    mux.HandleFunc("POST /webhook/fallback", handleTarget("webhook-fallback", true))

    mux.HandleFunc("POST /admin/mode", func(w http.ResponseWriter, r *http.Request) {
        var req struct {
            Target  string `json:"target"`
            Mode    string `json:"mode"`
            DelayMs int    `json:"delay_ms"`
        }
        if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
            writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
            return
        }
        mode := strings.ToLower(strings.TrimSpace(req.Mode))
        if mode != "ok" && mode != "500" && mode != "400" && mode != "timeout" {
            writeJSON(w, http.StatusBadRequest, map[string]string{"error": "mode must be ok, 500, 400, or timeout"})
            return
        }
        if !st.setMode(strings.TrimSpace(req.Target), mode, req.DelayMs) {
            writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown target"})
            return
        }
        logger.Warn("mock provider chaos mode updated", "target", req.Target, "mode", mode, "delay_ms", req.DelayMs)
        writeJSON(w, http.StatusOK, map[string]any{"target": req.Target, "mode": mode})
    })

    mux.HandleFunc("GET /admin/state", func(w http.ResponseWriter, _ *http.Request) {
        st.mu.Lock()
        defer st.mu.Unlock()
        writeJSON(w, http.StatusOK, map[string]any{
            "modes":   st.modes,
            "history": st.history,
        })
    })

    srv := &http.Server{
        Addr:              ":" + port,
        Handler:           mux,
        ReadHeaderTimeout: 5 * time.Second,
        ReadTimeout:       10 * time.Second,
        WriteTimeout:      15 * time.Second,
    }

    stop := make(chan os.Signal, 1)
    signal.Notify(stop, os.Interrupt, syscall.SIGTERM)

    go func() {
        logger.Info("mock-sms/webhook chaos server listening", "port", port, "hmac_verification_enabled", secret != "")
        if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
            logger.Error("mock server error", "error", err)
            os.Exit(1)
        }
    }()

    <-stop
    ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
    defer cancel()
    _ = srv.Shutdown(ctx)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
    w.Header().Set("Content-Type", "application/json")
    w.WriteHeader(status)
    _ = json.NewEncoder(w).Encode(payload)
}