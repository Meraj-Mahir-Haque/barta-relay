package provider

import (
"context"
"log/slog"
"time"
)

const (
OutcomeSuccess         = "SUCCESS"
OutcomeTimeout         = "TIMEOUT"
OutcomeHTTP5XX         = "HTTP_5XX"
OutcomeHTTP4XX         = "HTTP_4XX"
OutcomeCircuitOpenSkip = "CIRCUIT_OPEN_SKIP"
)

type Message struct {
Channel   string
Recipient string
Subject   string
Body      string
}

type AttemptRecord struct {
ProviderName   string
Outcome        string
ResponseStatus *int
LatencyMs      int
ErrorSummary   string
Retryable      bool
}

type Sender interface {
Name() string
Send(ctx context.Context, msg Message) AttemptRecord
}

type MockSender struct {
name   string
logger *slog.Logger
}

func NewMockSender(name string, logger *slog.Logger) *MockSender {
return &MockSender{name: name, logger: logger}
}

func (m *MockSender) Name() string { return m.name }

func (m *MockSender) Send(_ context.Context, msg Message) AttemptRecord {
start := time.Now()
m.logger.Info("mock delivery sent",
"provider", m.name,
"channel", msg.Channel,
"recipient", msg.Recipient,
)
status := 200
return AttemptRecord{
ProviderName:   m.name,
Outcome:        OutcomeSuccess,
ResponseStatus: &status,
LatencyMs:      int(time.Since(start).Milliseconds()),
}
}