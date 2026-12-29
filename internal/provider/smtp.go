package provider

import (
"context"
"errors"
"fmt"
"net"
"net/smtp"
"net/textproto"
"strings"
"time"
)

type SMTPSender struct {
name        string
host        string
port        string
from        string
dialTimeout time.Duration
}

func NewSMTPSender(name, host, port, from string, dialTimeout time.Duration) *SMTPSender {
if dialTimeout <= 0 {
dialTimeout = 3 * time.Second
}
return &SMTPSender{
name:        name,
host:        host,
port:        port,
from:        sanitizeHeader(from),
dialTimeout: dialTimeout,
}
}

func (s *SMTPSender) Name() string { return s.name }

func (s *SMTPSender) Send(ctx context.Context, msg Message) AttemptRecord {
start := time.Now()
addr := net.JoinHostPort(s.host, s.port)

dialer := net.Dialer{Timeout: s.dialTimeout}
conn, err := dialer.DialContext(ctx, "tcp", addr)
if err != nil {
return s.classifyError(int(time.Since(start).Milliseconds()), err)
}

if dl, ok := ctx.Deadline(); ok {
_ = conn.SetDeadline(dl)
} else {
_ = conn.SetDeadline(time.Now().Add(s.dialTimeout))
}

client, err := smtp.NewClient(conn, s.host)
if err != nil {
_ = conn.Close()
return s.classifyError(int(time.Since(start).Milliseconds()), err)
}
defer func() { _ = client.Close() }()

to := sanitizeHeader(msg.Recipient)
subject := sanitizeHeader(msg.Subject)
if subject == "" {
subject = "Notification"
}

if err := client.Mail(s.from); err != nil {
return s.classifyError(int(time.Since(start).Milliseconds()), err)
}
if err := client.Rcpt(to); err != nil {
return s.classifyError(int(time.Since(start).Milliseconds()), err)
}

w, err := client.Data()
if err != nil {
return s.classifyError(int(time.Since(start).Milliseconds()), err)
}

raw := fmt.Sprintf(
"From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n",
s.from, to, subject, msg.Body,
)
if _, err := w.Write([]byte(raw)); err != nil {
_ = w.Close()
return s.classifyError(int(time.Since(start).Milliseconds()), err)
}
if err := w.Close(); err != nil {
return s.classifyError(int(time.Since(start).Milliseconds()), err)
}
_ = client.Quit()

status := 250
return AttemptRecord{
ProviderName:   s.name,
Outcome:        OutcomeSuccess,
ResponseStatus: &status,
LatencyMs:      int(time.Since(start).Milliseconds()),
}
}

func (s *SMTPSender) classifyError(latencyMs int, err error) AttemptRecord {
var netErr net.Error
if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
return AttemptRecord{
ProviderName: s.name,
Outcome:      OutcomeTimeout,
LatencyMs:    latencyMs,
ErrorSummary: err.Error(),
Retryable:    true,
}
}

var tpErr *textproto.Error
if errors.As(err, &tpErr) {
code := tpErr.Code
// In SMTP, 550/551/553/554 indicate permanent recipient/policy rejection; 4xx are transient.
if code == 550 || code == 551 || code == 553 || code == 554 {
return AttemptRecord{
ProviderName:   s.name,
Outcome:        OutcomeHTTP4XX,
ResponseStatus: &code,
LatencyMs:      latencyMs,
ErrorSummary:   tpErr.Error(),
Retryable:      false,
}
}
return AttemptRecord{
ProviderName:   s.name,
Outcome:        OutcomeHTTP5XX,
ResponseStatus: &code,
LatencyMs:      latencyMs,
ErrorSummary:   tpErr.Error(),
Retryable:      true,
}
}

return AttemptRecord{
ProviderName: s.name,
Outcome:      OutcomeHTTP5XX,
LatencyMs:    latencyMs,
ErrorSummary: err.Error(),
Retryable:    true,
}
}

func sanitizeHeader(s string) string {
s = strings.ReplaceAll(s, "\r", "")
s = strings.ReplaceAll(s, "\n", "")
return strings.TrimSpace(s)
}