package ratelimit

import (
    "context"
    "fmt"
    "os"
    "testing"
    "time"

    "github.com/redis/go-redis/v9"
)

func TestZeroLimitsDenyWithoutRedis(t *testing.T) {
    l := New(nil)
    ctx := context.Background()

    rl, err := l.AllowPerMinute(ctx, "tenant-zero", 0)
    if err != nil {
        t.Fatalf("AllowPerMinute(0) returned unexpected error: %v", err)
    }
    if rl.Allowed || rl.Remaining != 0 || rl.RetryAfter != 60*time.Second {
        t.Fatalf("AllowPerMinute(0) = %+v, want Allowed=false Remaining=0 RetryAfter=60s", rl)
    }

    q, err := l.ConsumeDailySMSQuota(ctx, "tenant-zero", 0)
    if err != nil {
        t.Fatalf("ConsumeDailySMSQuota(0) returned unexpected error: %v", err)
    }
    if q.Allowed || q.Remaining != 0 || q.RetryAfter < time.Second {
        t.Fatalf("ConsumeDailySMSQuota(0) = %+v, want Allowed=false Remaining=0 RetryAfter>=1s", q)
    }
}

func TestRedisLuaScriptsIntegration(t *testing.T) {
    addr := os.Getenv("BARTA_TEST_REDIS_ADDR")
    if addr == "" {
        t.Skip("set BARTA_TEST_REDIS_ADDR (e.g. 127.0.0.1:6379) to run Redis Lua script tests")
    }

    rdb := redis.NewClient(&redis.Options{Addr: addr})
    t.Cleanup(func() { _ = rdb.Close() })

    ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
    defer cancel()
    if err := rdb.Ping(ctx).Err(); err != nil {
        t.Fatalf("redis ping failed: %v", err)
    }

    tenantID := fmt.Sprintf("test-%d", time.Now().UnixNano())
    now := time.Now().UTC()
    rlKey := fmt.Sprintf("rl:tenant:%s:%s", tenantID, now.Format("200601021504"))
    qKey := fmt.Sprintf("quota:sms:%s:%s", tenantID, now.Format("20060102"))
    t.Cleanup(func() {
        _ = rdb.Del(context.Background(), rlKey, qKey).Err()
    })

    l := New(rdb)

    for i := 1; i <= 2; i++ {
        res, err := l.AllowPerMinute(ctx, tenantID, 2)
        if err != nil || !res.Allowed {
            t.Fatalf("attempt %d: got (%+v, %v), want Allowed=true", i, res, err)
        }
    }
    blocked, err := l.AllowPerMinute(ctx, tenantID, 2)
    if err != nil || blocked.Allowed || blocked.RetryAfter < time.Second {
        t.Fatalf("attempt 3: got (%+v, %v), want Allowed=false RetryAfter>=1s", blocked, err)
    }

    q1, err := l.ConsumeDailySMSQuota(ctx, tenantID, 1)
    if err != nil || !q1.Allowed {
        t.Fatalf("quota 1: got (%+v, %v), want Allowed=true", q1, err)
    }
    q2, err := l.ConsumeDailySMSQuota(ctx, tenantID, 1)
    if err != nil || q2.Allowed {
        t.Fatalf("quota 2: got (%+v, %v), want Allowed=false", q2, err)
    }
    if err := l.RefundDailySMSQuota(ctx, tenantID); err != nil {
        t.Fatalf("refund failed: %v", err)
    }
    q3, err := l.ConsumeDailySMSQuota(ctx, tenantID, 1)
    if err != nil || !q3.Allowed {
        t.Fatalf("quota 3 after refund: got (%+v, %v), want Allowed=true", q3, err)
    }
}