package worker

import (
"context"
"testing"
"time"
)

func TestBackoffDuration(t *testing.T) {
cases := []struct {
attempt int
min     time.Duration
max     time.Duration
}{
{1, 2 * time.Second, 2500 * time.Millisecond},
{2, 4 * time.Second, 4500 * time.Millisecond},
{3, 8 * time.Second, 8500 * time.Millisecond},
{4, 16 * time.Second, 16500 * time.Millisecond},
{5, 32 * time.Second, 32500 * time.Millisecond},
{6, 60 * time.Second, 60500 * time.Millisecond},
{7, 60 * time.Second, 60500 * time.Millisecond},
}

for _, tc := range cases {
for i := 0; i < 20; i++ {
got := backoffDuration(tc.attempt)
if got < tc.min || got >= tc.max {
t.Fatalf("attempt %d: got %v, want [%v, %v)", tc.attempt, got, tc.min, tc.max)
}
}
}
}

func TestNullableString(t *testing.T) {
if nullableString("") != nil {
t.Fatal("expected nil for empty string")
}
if got := nullableString("timeout"); got != "timeout" {
t.Fatalf("expected timeout, got %v", got)
}
}

func TestSleepWithContextCancelsPromptly(t *testing.T) {
ctx, cancel := context.WithCancel(context.Background())
go func() {
time.Sleep(20 * time.Millisecond)
cancel()
}()

start := time.Now()
sleepWithContext(ctx, 5*time.Second)
if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
t.Fatalf("expected prompt cancellation, took %v", elapsed)
}
}