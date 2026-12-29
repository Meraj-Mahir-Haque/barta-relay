package provider

import (
    "context"
    "errors"
    "fmt"
    "net"
    "strings"
    "time"
)

func classifyHTTPError(providerName string, start time.Time, err error) AttemptRecord {
    latency := int(time.Since(start).Milliseconds())
    outcome := OutcomeHTTP5XX
    var netErr net.Error
    if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
        outcome = OutcomeTimeout
    }
    return AttemptRecord{
        ProviderName: providerName,
        Outcome:      outcome,
        LatencyMs:    latency,
        ErrorSummary: truncateSummary(err.Error()),
        Retryable:    true,
    }
}

func classifyHTTPStatus(providerName string, start time.Time, status int, bodySnippet string) AttemptRecord {
    latency := int(time.Since(start).Milliseconds())
    st := status
    rec := AttemptRecord{
        ProviderName:   providerName,
        ResponseStatus: &st,
        LatencyMs:      latency,
    }
    switch {
    case status >= 200 && status < 300:
        rec.Outcome = OutcomeSuccess
        rec.Retryable = false
    case status >= 400 && status < 500:
        rec.Outcome = OutcomeHTTP4XX
        rec.Retryable = false
        rec.ErrorSummary = truncateSummary(fmt.Sprintf("HTTP %d: %s", status, strings.TrimSpace(bodySnippet)))
    default:
        rec.Outcome = OutcomeHTTP5XX
        rec.Retryable = true
        rec.ErrorSummary = truncateSummary(fmt.Sprintf("HTTP %d: %s", status, strings.TrimSpace(bodySnippet)))
    }
    return rec
}

func truncateSummary(s string) string {
    const maxLen = 240
    s = strings.TrimSpace(s)
    if len(s) <= maxLen {
        return s
    }
    return s[:maxLen] + "..."
}