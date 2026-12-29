package ratelimit

import (
"context"
"fmt"
"time"

"github.com/redis/go-redis/v9"
)

var fixedWindowScript = redis.NewScript(`
local key = KEYS[1]
local limit = tonumber(ARGV[1])
local window = tonumber(ARGV[2])

local current = redis.call('INCR', key)
if current == 1 then
redis.call('EXPIRE', key, window)
end

local ttl = redis.call('TTL', key)
if ttl < 0 then
redis.call('EXPIRE', key, window)
ttl = window
end

if current > limit then
return {0, 0, ttl}
end
return {1, limit - current, ttl}
`)

var dailyQuotaScript = redis.NewScript(`
local key = KEYS[1]
local limit = tonumber(ARGV[1])
local window = tonumber(ARGV[2])

local current = tonumber(redis.call('GET', key) or '0')
if current >= limit then
local ttl = redis.call('TTL', key)
if ttl < 0 then
ttl = window
end
return {0, 0, ttl}
end

current = redis.call('INCR', key)
if current == 1 then
redis.call('EXPIRE', key, window)
end

local ttl = redis.call('TTL', key)
if ttl < 0 then
redis.call('EXPIRE', key, window)
ttl = window
end
return {1, limit - current, ttl}
`)

var refundQuotaScript = redis.NewScript(`
local key = KEYS[1]
local current = tonumber(redis.call('GET', key) or '0')
if current > 0 then
return redis.call('DECR', key)
end
return 0
`)

type Result struct {
Allowed    bool
Remaining  int64
RetryAfter time.Duration
}

type Limiter struct {
rdb *redis.Client
}

func New(rdb *redis.Client) *Limiter {
return &Limiter{rdb: rdb}
}

func (l *Limiter) AllowPerMinute(ctx context.Context, tenantID string, limit int) (Result, error) {
if limit <= 0 {
return Result{Allowed: false, Remaining: 0, RetryAfter: 60 * time.Second}, nil
}
now := time.Now().UTC()
key := fmt.Sprintf("rl:tenant:%s:%s", tenantID, now.Format("200601021504"))

res, err := fixedWindowScript.Run(ctx, l.rdb, []string{key}, limit, 65).Int64Slice()
if err != nil {
return Result{}, fmt.Errorf("run rate limit script: %w", err)
}
if len(res) < 3 {
return Result{}, fmt.Errorf("unexpected rate limit script result length: %d", len(res))
}
return Result{
Allowed:    res[0] == 1,
Remaining:  res[1],
RetryAfter: time.Duration(res[2]) * time.Second,
}, nil
}

func (l *Limiter) ConsumeDailySMSQuota(ctx context.Context, tenantID string, dailyQuota int) (Result, error) {
now := time.Now().UTC()
nextMidnight := now.Truncate(24 * time.Hour).Add(24 * time.Hour)
ttlSec := int64(nextMidnight.Sub(now).Seconds()) + 1
if ttlSec < 1 {
ttlSec = 1
}

if dailyQuota <= 0 {
return Result{Allowed: false, Remaining: 0, RetryAfter: time.Duration(ttlSec) * time.Second}, nil
}

key := fmt.Sprintf("quota:sms:%s:%s", tenantID, now.Format("20060102"))
res, err := dailyQuotaScript.Run(ctx, l.rdb, []string{key}, dailyQuota, ttlSec).Int64Slice()
if err != nil {
return Result{}, fmt.Errorf("run sms quota script: %w", err)
}
if len(res) < 3 {
return Result{}, fmt.Errorf("unexpected sms quota script result length: %d", len(res))
}
return Result{
Allowed:    res[0] == 1,
Remaining:  res[1],
RetryAfter: time.Duration(res[2]) * time.Second,
}, nil
}

func (l *Limiter) RefundDailySMSQuota(ctx context.Context, tenantID string) error {
key := fmt.Sprintf("quota:sms:%s:%s", tenantID, time.Now().UTC().Format("20060102"))
return refundQuotaScript.Run(ctx, l.rdb, []string{key}).Err()
}