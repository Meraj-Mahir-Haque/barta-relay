package worker

import (
"context"
"errors"
"log/slog"
"math"
"math/rand/v2"
"sync"
"time"

"github.com/Meraj-Mahir-Haque/barta-relay/internal/provider"
"github.com/jackc/pgx/v5"
"github.com/jackc/pgx/v5/pgxpool"
)

type Dispatcher interface {
SendWithFailover(ctx context.Context, msg provider.Message) []provider.AttemptRecord
}

type Worker struct {
pool         *pgxpool.Pool
dispatchers  map[string]Dispatcher
logger       *slog.Logger
concurrency  int
pollInterval time.Duration
maxAttempts  int
}

type job struct {
id           string
channel      string
recipient    string
subject      string
body         string
attemptCount int
}

func New(pool *pgxpool.Pool, dispatchers map[string]Dispatcher, logger *slog.Logger, concurrency int) *Worker {
if concurrency <= 0 {
concurrency = 2
}
return &Worker{
pool:         pool,
dispatchers:  dispatchers,
logger:       logger,
concurrency:  concurrency,
pollInterval: 500 * time.Millisecond,
maxAttempts:  5,
}
}

func (w *Worker) Run(ctx context.Context) {
var wg sync.WaitGroup
for i := 0; i < w.concurrency; i++ {
wg.Add(1)
go func(id int) {
defer wg.Done()
w.loop(ctx, id)
}(i + 1)
}
wg.Wait()
}

func (w *Worker) loop(ctx context.Context, workerID int) {
w.logger.Info("worker started", "worker_id", workerID)
for {
if ctx.Err() != nil {
w.logger.Info("worker stopping", "worker_id", workerID)
return
}

j, err := w.claimNextJob(ctx)
if err != nil {
if ctx.Err() != nil {
return
}
w.logger.Error("claim job failed", "worker_id", workerID, "err", err)
sleepWithContext(ctx, w.pollInterval)
continue
}
if j == nil {
sleepWithContext(ctx, w.pollInterval)
continue
}

w.processJob(ctx, j)
}
}

func (w *Worker) claimNextJob(ctx context.Context) (*job, error) {
tx, err := w.pool.Begin(ctx)
if err != nil {
return nil, err
}
defer func() { _ = tx.Rollback(ctx) }()

const q = `
WITH next_job AS (
SELECT id
FROM notifications
WHERE status = 'QUEUED'
  AND next_attempt_at <= now()
ORDER BY priority DESC, next_attempt_at ASC
LIMIT 1
FOR UPDATE SKIP LOCKED
)
UPDATE notifications n
SET status = 'PROCESSING',
    updated_at = now()
FROM next_job
WHERE n.id = next_job.id
RETURNING n.id::text, n.channel, n.recipient,
          COALESCE(n.rendered_subject, ''), COALESCE(n.rendered_body, ''),
          n.attempt_count`

var j job
err = tx.QueryRow(ctx, q).Scan(
&j.id, &j.channel, &j.recipient,
&j.subject, &j.body, &j.attemptCount,
)
if errors.Is(err, pgx.ErrNoRows) {
return nil, nil
}
if err != nil {
return nil, err
}

if err := tx.Commit(ctx); err != nil {
return nil, err
}
return &j, nil
}

func (w *Worker) processJob(ctx context.Context, j *job) {
d, ok := w.dispatchers[j.channel]
if !ok {
w.logger.Error("no dispatcher registered for channel", "notification_id", j.id, "channel", j.channel)
persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
defer cancel()
_, _ = w.pool.Exec(persistCtx, `
UPDATE notifications
SET status = 'DEAD_LETTER', rendered_subject = NULL, rendered_body = NULL, updated_at = now()
WHERE id = $1`, j.id)
return
}

sendCtx, cancelSend := context.WithTimeout(ctx, 10*time.Second)
attempts := d.SendWithFailover(sendCtx, provider.Message{
Channel:   j.channel,
Recipient: j.recipient,
Subject:   j.subject,
Body:      j.body,
})
cancelSend()

persistCtx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
defer cancelPersist()

if err := w.persistAttempts(persistCtx, j, attempts); err != nil {
w.logger.Error("persist delivery attempts failed", "notification_id", j.id, "err", err)
}
}

func (w *Worker) persistAttempts(ctx context.Context, j *job, attempts []provider.AttemptRecord) error {
tx, err := w.pool.Begin(ctx)
if err != nil {
return err
}
defer func() { _ = tx.Rollback(ctx) }()

for i, rec := range attempts {
attemptNo := j.attemptCount + i + 1
_, err := tx.Exec(ctx, `
INSERT INTO delivery_attempts (
notification_id, attempt_no, provider_name, outcome,
response_status, latency_ms, error_summary
)
VALUES ($1, $2, $3, $4, $5, $6, $7)`,
j.id, attemptNo, rec.ProviderName, rec.Outcome,
rec.ResponseStatus, rec.LatencyMs, nullableString(rec.ErrorSummary),
)
if err != nil {
return err
}
}

newAttemptCount := j.attemptCount + len(attempts)
last := attempts[len(attempts)-1]

if last.Outcome == provider.OutcomeSuccess {
_, err = tx.Exec(ctx, `
UPDATE notifications
SET status = 'SENT',
    provider_used = $2,
    attempt_count = $3,
    rendered_subject = NULL,
    rendered_body = NULL,
    updated_at = now()
WHERE id = $1`,
j.id, last.ProviderName, newAttemptCount,
)
} else if !last.Retryable || newAttemptCount >= w.maxAttempts {
_, err = tx.Exec(ctx, `
UPDATE notifications
SET status = 'DEAD_LETTER',
    attempt_count = $2,
    rendered_subject = NULL,
    rendered_body = NULL,
    updated_at = now()
WHERE id = $1`,
j.id, newAttemptCount,
)
} else {
delay := backoffDuration(newAttemptCount)
_, err = tx.Exec(ctx, `
UPDATE notifications
SET status = 'QUEUED',
    attempt_count = $2,
    next_attempt_at = now() + ($3 * interval '1 millisecond'),
    updated_at = now()
WHERE id = $1`,
j.id, newAttemptCount, delay.Milliseconds(),
)
}
if err != nil {
return err
}

return tx.Commit(ctx)
}

func backoffDuration(attempt int) time.Duration {
base := 2.0 * math.Pow(2, float64(attempt-1))
if base > 60 {
base = 60
}
jitter := rand.Float64() * 0.5
return time.Duration((base + jitter) * float64(time.Second))
}

func nullableString(s string) any {
if s == "" {
return nil
}
return s
}

func sleepWithContext(ctx context.Context, d time.Duration) {
t := time.NewTimer(d)
defer t.Stop()
select {
case <-ctx.Done():
case <-t.C:
}
}