package provider

import (
    "bytes"
    "context"
    "crypto/hmac"
    "crypto/sha256"
    "encoding/hex"
    "encoding/json"
    "io"
    "log/slog"
    "net/http"
    "net/url"
    "strconv"
    "strings"
    "time"
)

type WebhookSender struct {
    name        string
    secret      string
    overrideURL string
    client      *http.Client
    logger      *slog.Logger
}

func NewWebhookSender(name, secret, overrideURL string, timeout time.Duration, logger *slog.Logger) *WebhookSender {
    if timeout <= 0 {
        timeout = 3 * time.Second
    }
    return &WebhookSender{
        name:        name,
        secret:      strings.TrimSpace(secret),
        overrideURL: strings.TrimSpace(overrideURL),
        client:      &http.Client{Timeout: timeout},
        logger:      logger,
    }
}

func (w *WebhookSender) Name() string { return w.name }

func SignWebhookPayload(secret, timestamp string, body []byte) string {
    mac := hmac.New(sha256.New, []byte(secret))
    mac.Write([]byte(timestamp))
    mac.Write([]byte("."))
    mac.Write(body)
    return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func VerifyWebhookSignature(secret, timestamp, header string, body []byte) bool {
    secret = strings.TrimSpace(secret)
    timestamp = strings.TrimSpace(timestamp)
    header = strings.TrimSpace(header)
    if secret == "" || timestamp == "" || header == "" {
        return false
    }
    expected := SignWebhookPayload(secret, timestamp, body)
    return hmac.Equal([]byte(strings.ToLower(header)), []byte(expected))
}

func (w *WebhookSender) Send(ctx context.Context, msg Message) AttemptRecord {
    start := time.Now()
    target := strings.TrimSpace(msg.Recipient)
    if w.overrideURL != "" {
        target = w.overrideURL
    }

    parsed, err := url.Parse(target)
    if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
        return AttemptRecord{
            ProviderName: w.name,
            Outcome:      OutcomeHTTP4XX,
            LatencyMs:    int(time.Since(start).Milliseconds()),
            ErrorSummary: "invalid webhook target URL (must be http/https)",
            Retryable:    false,
        }
    }

    payload, err := json.Marshal(map[string]any{
        "channel": msg.Channel,
        "subject": msg.Subject,
        "body":    msg.Body,
        "sent_at": time.Now().UTC().Format(time.RFC3339Nano),
    })
    if err != nil {
        return AttemptRecord{
            ProviderName: w.name,
            Outcome:      OutcomeHTTP4XX,
            LatencyMs:    int(time.Since(start).Milliseconds()),
            ErrorSummary: truncateSummary("marshal webhook payload: " + err.Error()),
            Retryable:    false,
        }
    }

    req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
    if err != nil {
        return AttemptRecord{
            ProviderName: w.name,
            Outcome:      OutcomeHTTP4XX,
            LatencyMs:    int(time.Since(start).Milliseconds()),
            ErrorSummary: truncateSummary("build webhook request: " + err.Error()),
            Retryable:    false,
        }
    }
    req.Header.Set("Content-Type", "application/json")
    req.Header.Set("User-Agent", "barta-relay/1.1")
    if w.overrideURL != "" {
        req.Header.Set("X-Barta-Original-Recipient", msg.Recipient)
    }
    if w.secret != "" {
        ts := strconv.FormatInt(time.Now().UTC().Unix(), 10)
        req.Header.Set("X-Barta-Timestamp", ts)
        req.Header.Set("X-Barta-Signature-256", SignWebhookPayload(w.secret, ts, payload))
    }

    resp, err := w.client.Do(req)
    if err != nil {
        if w.logger != nil {
            w.logger.Warn("webhook send failed", "provider", w.name, "error", err)
        }
        return classifyHTTPError(w.name, start, err)
    }
    defer func() { _ = resp.Body.Close() }()

    snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
    rec := classifyHTTPStatus(w.name, start, resp.StatusCode, string(snippet))
    if w.logger != nil {
        w.logger.Info("webhook delivery attempted",
            "provider", w.name,
            "status", resp.StatusCode,
            "outcome", rec.Outcome,
            "latency_ms", rec.LatencyMs,
        )
    }
    return rec
}