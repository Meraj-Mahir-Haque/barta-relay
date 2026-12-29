package provider

import (
"context"
"errors"
"log/slog"
"time"

"github.com/sony/gobreaker/v2"
)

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
cb := gobreaker.NewCircuitBreaker[AttemptRecord](gobreaker.Settings{
Name:        primary.Name(),
MaxRequests: 1,
Interval:    30 * time.Second,
Timeout:     15 * time.Second,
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