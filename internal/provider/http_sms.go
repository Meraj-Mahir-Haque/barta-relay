package provider

import (
    "bytes"
    "context"
    "encoding/json"
    "io"
    "log/slog"
    "net/http"
    "strings"
    "time"
)

type HTTPSMSSender struct {
    name     string
    endpoint string
    client   *http.Client
    logger   *slog.Logger
}

func NewHTTPSMSSender(name, endpoint string, timeout time.Duration, logger *slog.Logger) *HTTPSMSSender {
    if timeout <= 0 {
        timeout = 3 * time.Second
    }
    return &HTTPSMSSender{
        name:     name,
        endpoint: strings.TrimSpace(endpoint),
        client:   &http.Client{Timeout: timeout},
        logger:   logger,
    }
}

func (s *HTTPSMSSender) Name() string { return s.name }

func (s *HTTPSMSSender) Send(ctx context.Context, msg Message) AttemptRecord {
    start := time.Now()
    if s.endpoint == "" {
        return AttemptRecord{
            ProviderName: s.name,
            Outcome:      OutcomeHTTP4XX,
            LatencyMs:    int(time.Since(start).Milliseconds()),
            ErrorSummary: "SMS provider endpoint URL is empty",
            Retryable:    false,
        }
    }

    payload, err := json.Marshal(map[string]string{
        "to":       msg.Recipient,
        "body":     msg.Body,
        "provider": s.name,
    })
    if err != nil {
        return AttemptRecord{
            ProviderName: s.name,
            Outcome:      OutcomeHTTP4XX,
            LatencyMs:    int(time.Since(start).Milliseconds()),
            ErrorSummary: truncateSummary("marshal sms payload: " + err.Error()),
            Retryable:    false,
        }
    }

    req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(payload))
    if err != nil {
        return AttemptRecord{
            ProviderName: s.name,
            Outcome:      OutcomeHTTP4XX,
            LatencyMs:    int(time.Since(start).Milliseconds()),
            ErrorSummary: truncateSummary("build sms request: " + err.Error()),
            Retryable:    false,
        }
    }
    req.Header.Set("Content-Type", "application/json")
    req.Header.Set("User-Agent", "barta-relay/1.1")

    resp, err := s.client.Do(req)
    if err != nil {
        if s.logger != nil {
            s.logger.Warn("sms send failed", "provider", s.name, "error", err)
        }
        return classifyHTTPError(s.name, start, err)
    }
    defer func() { _ = resp.Body.Close() }()

    snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
    rec := classifyHTTPStatus(s.name, start, resp.StatusCode, string(snippet))
    if s.logger != nil {
        s.logger.Info("sms delivery attempted",
            "provider", s.name,
            "status", resp.StatusCode,
            "outcome", rec.Outcome,
            "latency_ms", rec.LatencyMs,
        )
    }
    return rec
}