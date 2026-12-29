package provider

import (
"bytes"
"context"
"log/slog"
"strings"
"sync"
"testing"
"time"
)

type safeBuffer struct {
mu  sync.Mutex
buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
b.mu.Lock()
defer b.mu.Unlock()
return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
b.mu.Lock()
defer b.mu.Unlock()
return b.buf.String()
}

type stubSender struct {
mu     sync.Mutex
name   string
calls  int
record AttemptRecord
}

func (s *stubSender) Name() string { return s.name }

func (s *stubSender) SetRecord(r AttemptRecord) {
s.mu.Lock()
defer s.mu.Unlock()
s.record = r
}

func (s *stubSender) Calls() int {
s.mu.Lock()
defer s.mu.Unlock()
return s.calls
}

func (s *stubSender) Send(_ context.Context, _ Message) AttemptRecord {
s.mu.Lock()
defer s.mu.Unlock()
s.calls++
r := s.record
r.ProviderName = s.name
return r
}

func TestFailoverPrimarySuccess(t *testing.T) {
logger := slog.New(slog.NewJSONHandler(&safeBuffer{}, nil))
primary := &stubSender{name: "primary", record: AttemptRecord{Outcome: OutcomeSuccess}}
fallback := &stubSender{name: "fallback", record: AttemptRecord{Outcome: OutcomeSuccess}}

f := newFailoverSenderWithTimeout(primary, fallback, logger, 80*time.Millisecond)
attempts := f.SendWithFailover(context.Background(), Message{Channel: "EMAIL"})

if len(attempts) != 1 || attempts[0].ProviderName != "primary" || attempts[0].Outcome != OutcomeSuccess {
t.Fatalf("unexpected attempts: %+v", attempts)
}
if fallback.Calls() != 0 {
t.Fatalf("expected fallback not called, got %d", fallback.Calls())
}
if f.State() != "closed" {
t.Fatalf("expected closed state, got %s", f.State())
}
}

func TestFailoverNonRetryable4XXDoesNotTripOrFallback(t *testing.T) {
logger := slog.New(slog.NewJSONHandler(&safeBuffer{}, nil))
primary := &stubSender{name: "primary", record: AttemptRecord{Outcome: OutcomeHTTP4XX, Retryable: false, ErrorSummary: "bad request"}}
fallback := &stubSender{name: "fallback", record: AttemptRecord{Outcome: OutcomeSuccess}}

f := newFailoverSenderWithTimeout(primary, fallback, logger, 80*time.Millisecond)
for i := 0; i < 5; i++ {
attempts := f.SendWithFailover(context.Background(), Message{Channel: "EMAIL"})
if len(attempts) != 1 || attempts[0].Outcome != OutcomeHTTP4XX {
t.Fatalf("call %d: unexpected attempts %+v", i+1, attempts)
}
}
if fallback.Calls() != 0 {
t.Fatalf("expected fallback not called on 4xx, got %d", fallback.Calls())
}
if f.State() != "closed" {
t.Fatalf("expected breaker to remain closed on 4xx, got %s", f.State())
}
}

func TestFailoverOpensSkipsAndRecoversViaHalfOpen(t *testing.T) {
var logs safeBuffer
logger := slog.New(slog.NewJSONHandler(&logs, nil))
primary := &stubSender{name: "primary", record: AttemptRecord{Outcome: OutcomeHTTP5XX, Retryable: true, ErrorSummary: "503"}}
fallback := &stubSender{name: "fallback", record: AttemptRecord{Outcome: OutcomeSuccess}}

f := newFailoverSenderWithTimeout(primary, fallback, logger, 80*time.Millisecond)

// 1. Three consecutive retryable failures trip the breaker to open.
for i := 1; i <= 3; i++ {
attempts := f.SendWithFailover(context.Background(), Message{Channel: "EMAIL"})
if len(attempts) != 2 || attempts[0].Outcome != OutcomeHTTP5XX || attempts[1].Outcome != OutcomeSuccess {
t.Fatalf("failure %d: unexpected attempts %+v", i, attempts)
}
}
if f.State() != "open" {
t.Fatalf("expected open state after 3 failures, got %s", f.State())
}

// 2. While open, primary is skipped immediately and fallback handles the send.
attempts := f.SendWithFailover(context.Background(), Message{Channel: "EMAIL"})
if primary.Calls() != 3 {
t.Fatalf("expected primary skipped while open, got %d calls", primary.Calls())
}
if len(attempts) != 2 || attempts[0].Outcome != OutcomeCircuitOpenSkip || attempts[0].LatencyMs != 0 || attempts[1].Outcome != OutcomeSuccess {
t.Fatalf("unexpected open-state attempts: %+v", attempts)
}

// 3. After openTimeout, restore primary and confirm half-open probe recovers to closed.
time.Sleep(120 * time.Millisecond)
primary.SetRecord(AttemptRecord{Outcome: OutcomeSuccess})

attempts = f.SendWithFailover(context.Background(), Message{Channel: "EMAIL"})
if len(attempts) != 1 || attempts[0].ProviderName != "primary" || attempts[0].Outcome != OutcomeSuccess {
t.Fatalf("expected primary recovery success, got %+v", attempts)
}
if primary.Calls() != 4 || fallback.Calls() != 4 {
t.Fatalf("expected primary=4 fallback=4, got primary=%d fallback=%d", primary.Calls(), fallback.Calls())
}
if f.State() != "closed" {
t.Fatalf("expected closed state after recovery, got %s", f.State())
}

gotLogs := logs.String()
for _, want := range []string{
`"from":"closed","to":"open"`,
`"from":"open","to":"half-open"`,
`"from":"half-open","to":"closed"`,
} {
if !strings.Contains(gotLogs, want) {
t.Fatalf("expected transition %s in logs, got:\n%s", want, gotLogs)
}
}
}