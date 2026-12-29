package provider

import (
"context"
"errors"
"log/slog"
"strings"
"time"

"github.com/sony/gobreaker/v2"
)

type HealthSnapshot struct {
Channel              string    `json:"channel"`
Provider             string    `json:"provider"`
Fallback             string    `json:"fallback,omitempty"`
State                string    `json:"state"`
Requests             uint32    `json:"requests"`
TotalSuccesses       uint32    `json:"total_successes"`
TotalFailures        uint32    `json:"total_failures"`
ConsecutiveFailures  uint32    `json:"consecutive_failures"`
ConsecutiveSuccesses uint32    `json:"consecutive_successes"`
UpdatedAt            time.Time `json:"updated_at"`
}

type providerErr struct {
record AttemptRecord
}

func (e *providerErr) Error() string { return e.record.ErrorSummary }

type FailoverSender struct {
primary  Sender
fallback Sender
breaker  *gobreaker.CircuitBreaker[AttemptRecord]
}

func NewFailoverSender(primary, fallback Sender, logger *slog.Logger) *FailoverSender {
return newFailoverSenderWithTimeout(primary, fallback, logger, 15*time.Second)
}

func newFailoverSenderWithTimeout(primary, fallback Sender, logger *slog.Logger, openTimeout time.Duration) *FailoverSender {
cb := gobreaker.NewCircuitBreaker[AttemptRecord](gobreaker.Settings{
Name:        primary.Name(),
MaxRequests: 1,
Interval:    30 * time.Second,
Timeout:     openTimeout,
ReadyToTrip: func(counts gobreaker.Counts) bool {
return counts.ConsecutiveFailures >= 3
},
IsSuccessful: func(err error) bool {
if err == nil {
return true
}
var pe *providerErr
return errors.As(err, &pe) && !pe.record.Retryable
},
OnStateChange: func(name string, from gobreaker.State, to gobreaker.State) {
logger.Warn("circuit breaker state changed",
"provider", name,
"from", from.String(),
"to", to.String(),
)
},
})

return &FailoverSender{
primary:  primary,
fallback: fallback,
breaker:  cb,
}
}

func (f *FailoverSender) State() string {
return f.breaker.State().String()
}

func (f *FailoverSender) Snapshot(channel string) HealthSnapshot {
counts := f.breaker.Counts()
state := strings.ToUpper(strings.ReplaceAll(f.breaker.State().String(), "-", "_"))
var fbName string
if f.fallback != nil {
fbName = f.fallback.Name()
}
return HealthSnapshot{
Channel:              channel,
Provider:             f.primary.Name(),
Fallback:             fbName,
State:                state,
Requests:             counts.Requests,
TotalSuccesses:       counts.TotalSuccesses,
TotalFailures:        counts.TotalFailures,
ConsecutiveFailures:  counts.ConsecutiveFailures,
ConsecutiveSuccesses: counts.ConsecutiveSuccesses,
UpdatedAt:            time.Now().UTC(),
}
}

func (f *FailoverSender) SendWithFailover(ctx context.Context, msg Message) []AttemptRecord {
rec, err := f.breaker.Execute(func() (AttemptRecord, error) {
r := f.primary.Send(ctx, msg)
if r.Outcome == OutcomeSuccess {
return r, nil
}
return r, &providerErr{record: r}
})

if err == nil {
return []AttemptRecord{rec}
}

if errors.Is(err, gobreaker.ErrOpenState) || errors.Is(err, gobreaker.ErrTooManyRequests) {
skip := AttemptRecord{
ProviderName: f.primary.Name(),
Outcome:      OutcomeCircuitOpenSkip,
LatencyMs:    0,
ErrorSummary: err.Error(),
Retryable:    true,
}
if f.fallback != nil {
fb := f.fallback.Send(ctx, msg)
return []AttemptRecord{skip, fb}
}
return []AttemptRecord{skip}
}

var pe *providerErr
if errors.As(err, &pe) {
if pe.record.Retryable && f.fallback != nil {
fb := f.fallback.Send(ctx, msg)
return []AttemptRecord{pe.record, fb}
}
return []AttemptRecord{pe.record}
}

return []AttemptRecord{{
ProviderName: f.primary.Name(),
Outcome:      OutcomeHTTP5XX,
ErrorSummary: err.Error(),
Retryable:    true,
}}
}