# barta-relay

[![CI](https://github.com/Meraj-Mahir-Haque/barta-relay/actions/workflows/ci.yml/badge.svg)](https://github.com/Meraj-Mahir-Haque/barta-relay/actions/workflows/ci.yml)

Multi-channel notification & OTP dispatcher API in **Go** with circuit-breaker failover, HMAC-signed webhook delivery, per-tenant Redis rate caps, immutable template versioning, append-only delivery auditing, and an embedded zero-dependency Ops Console.

Built as the backend-systems companion to [`baki-ledger`](https://github.com/Meraj-Mahir-Haque/baki-ledger) (*barta* = message in Bangla).

## Architecture

API callers never block on slow or failing SMS/email/webhook endpoints. Requests are validated, rate-checked in Redis, persisted in PostgreSQL, and acknowledged immediately with `202 Accepted`; background workers handle priority polling, retries, circuit breaking, and failover.

```mermaid
flowchart LR
    C[Tenant / baki-ledger] -->|"POST /v1/notifications + Idempotency-Key"| A[Go API Server + Ops Console :8080]
    A -->|Lua rate limit & daily SMS quota| R[(Redis 8)]
    A -->|Tx: enqueue QUEUED| P[(PostgreSQL 19)]
    W[Go Worker Pool] -->|"SELECT ... FOR UPDATE SKIP LOCKED"| P
    W --> CB{gobreaker/v2}
    CB -->|"EMAIL"| M[Mailpit SMTP :1025]
    CB -->|"SMS (HTTP JSON)"| S[mock-sms / Chaos Server :8090]
    CB -->|"WEBHOOK (HMAC-SHA256)"| WH[Target URL / mock-sms :8090]
    CB -->|"Timeout, 5xx, or OPEN"| FB[Fallback Sender]
    W -->|Append attempt row| P
    W -->|Publish breaker state| R
    A -->|GET /v1/providers/health & /metrics| R
```

## Key Design Decisions

- **Durable Postgres queue & priority lane:** Workers claim jobs with `SELECT ... FOR UPDATE SKIP LOCKED` ordered by `priority DESC, next_attempt_at ASC` so `OTP_HIGH` dispatches ahead of `NORMAL` alerts without duplicate claims across concurrent workers.
- **4xx vs. 5xx/timeout isolation:** `gobreaker/v2` trips only after 3 consecutive retryable failures (timeouts/5xx), logs `CIRCUIT_OPEN_SKIP` while open, routes directly to the fallback sender, and probes recovery via `HALF_OPEN` after 15s. Client `4xx` responses never trip the breaker.
- **Real HTTP SMS & HMAC-signed webhooks:** SMS dispatches via HTTP JSON POST (`SMS_PRIMARY_URL` / `SMS_FALLBACK_URL`), and webhooks include `X-Barta-Timestamp` and `X-Barta-Signature-256` (`sha256=<hmac>`). A bundled `cmd/mock-sms` chaos server supports live `ok` / `500` / `400` / `timeout` injection and verifies HMAC signatures without logging raw OTP bodies.
- **No plaintext OTPs at rest:** Sensitive/OTP payload fields are redacted in `redacted_payload`, and rendered bodies are cleared on terminal states. Dead-letter replay (`POST /v1/notifications/{id}/replay`) refuses to re-send redacted records without a fresh payload.
- **Immutable versioned templates:** Versions transition `DRAFT` → `ACTIVE` → `ARCHIVED`, with at most one `ACTIVE` version per `(tenant_id, slug, channel)`. Notifications pin to the exact `template_version_id`.
- **Append-only delivery audit:** Every attempt, skip, retry, and failover is stored in `delivery_attempts` with monotonic `attempt_no`, provider name, outcome, and latency.
- **Embedded Ops Console (`web/`):** Zero-dependency HTML/CSS/JS dashboard embedded directly into the `api` binary via `//go:embed` (no Node/npm build step), served with a strict CSP. API keys stay strictly in browser `sessionStorage`.

## Tech Stack

| Layer | Choice |
| :--- | :--- |
| Language & HTTP | Go 1.27 (`go-chi/chi/v5`) |
| Embedded Ops UI | Vanilla HTML/CSS/JS via Go `//go:embed` (`web/`) |
| Database | PostgreSQL 19 (`jackc/pgx/v5`) |
| Rate Caps & Health State | Redis 8 (`redis:8.12-alpine`, `redis/go-redis/v9`) |
| Circuit Breaker | `sony/gobreaker/v2` |
| Email Sink | Mailpit (`axllent/mailpit:v1.35.1`, SMTP `:1025`, UI `:8025`) |
| SMS & Webhook Chaos Target | `cmd/mock-sms` HTTP/HMAC server (`:8090`) |
| Containerization | Multi-stage `Dockerfile` (`golang:1.27-alpine` → non-root `alpine:3.24`) |

## Project Structure

```text
barta-relay/
├── .github/workflows/ci.yml      # go vet, go build, go test -race
├── cmd/
│   ├── api/                      # HTTP API server + embedded Ops Console (/, /console, /v1/*)
│   ├── worker/                   # Dispatcher pool + Redis breaker publisher
│   ├── mock-sms/                 # Local HTTP SMS & HMAC webhook chaos server
│   └── loadtest/                 # Standalone concurrent enqueue load-tester
├── internal/
│   ├── api/                      # Tenant X-API-Key middleware & JSON helpers
│   ├── config/                   # Environment configuration loader
│   ├── db/                       # pgxpool setup
│   ├── notification/             # Enqueue, status, attempts, DLQ replay + tests
│   ├── provider/                 # SMTP, HTTP SMS, HMAC webhook, gobreaker/v2 + tests
│   ├── ratelimit/                # Redis Lua limiter & daily SMS quota + tests
│   ├── render/                   # Template rendering & sensitive/OTP redaction
│   ├── templates/                # Versioned template endpoints + tests
│   └── worker/                   # SKIP LOCKED polling, backoff/jitter, DLQ transitions
├── web/                          # Embedded Ops Console (embed.go, index.html, styles.css, app.js)
├── migrations/
│   ├── 001_init.sql
│   └── 002_week2_rendered_content.sql
├── scripts/
│   └── demo_baki_ledger.ps1      # Low-stock email & webhook reminder demo
├── .dockerignore
├── .env.example
├── Dockerfile
├── docker-compose.yml            # Full 6-service stack (Postgres, Redis, Mailpit, mock-sms, api, worker)
├── LICENSE
└── README.md
```

## API & UI Endpoints

All `/v1/*` routes require `X-API-Key`. Tenant identity is derived strictly from the SHA-256 hash of the API key.

| Method & Path | Purpose |
| :--- | :--- |
| `GET /`, `GET /console` | Embedded Ops Console (live breakers, test send, attempts timeline, DLQ replay) |
| `GET /healthz` | Readiness check for PostgreSQL and Redis |
| `GET /metrics` | Prometheus text metrics (queue counts, attempts, breaker state) |
| `GET /v1/templates` | List active templates and required variables for the authenticated tenant |
| `POST /v1/templates` | Create a template (`slug`, `channel`) |
| `GET /v1/templates/{channel}/{slug}/versions` | List versions for a template |
| `POST /v1/templates/{channel}/{slug}/versions` | Create a new immutable `DRAFT` version |
| `POST /v1/templates/{channel}/{slug}/versions/{version}/activate` | Activate a version (archives previous `ACTIVE`) |
| `GET /v1/notifications` | List recent tenant notifications (optional `?status=&limit=`) |
| `POST /v1/notifications` | Enqueue notification (`Idempotency-Key` required; `202` queued, `200` duplicate, `429` capped) |
| `GET /v1/notifications/{id}` | Fetch notification status and redacted payload |
| `GET /v1/notifications/{id}/attempts` | Fetch ordered append-only `delivery_attempts` |
| `POST /v1/notifications/{id}/replay` | Re-queue a `DEAD_LETTER` notification (supply fresh `payload` if redacted) |
| `GET /v1/providers/health` | Live `gobreaker/v2` state (`CLOSED` / `HALF_OPEN` / `OPEN`) & counts from Redis |

**Local chaos server (`http://127.0.0.1:8090`, dev/testing only):** `POST /admin/mode` switches `sms-primary`, `sms-fallback`, `webhook-primary`, or `webhook-fallback` between `ok`, `500`, `400`, and `timeout` (`delay_ms`). `GET /admin/state` returns current modes and the last 20 delivery metadata records (status, `signature_valid`, byte count, timestamp).

## Quick Start (Full Docker Compose Stack)

1. **Copy env config and start all 6 services** (Postgres binds to `127.0.0.1:5433` to avoid colliding with a local Postgres on `5432`):

   ```powershell
   Copy-Item .env.example .env
   docker compose up -d --build
   ```

2. **Seed a dev tenant:**

   ```powershell
   docker compose exec postgres psql -U barta -d barta_relay -c "INSERT INTO tenants (name, api_key_hash) VALUES ('dev-shop', encode(sha256(convert_to('barta_dev_key_123', 'UTF8')), 'hex')) ON CONFLICT (api_key_hash) DO NOTHING;"
   ```

3. **Open the Ops Console & run the `baki-ledger` sample demo:**

   Open `http://127.0.0.1:8080`, paste `barta_dev_key_123` into **X-API-Key**, and click **Connect**. You can trigger test sends directly in the browser, or run the sample script:

   ```powershell
   powershell -ExecutionPolicy Bypass -File .\scripts\demo_baki_ledger.ps1
   ```

   Inspect delivered emails at `http://127.0.0.1:8025` and webhook HMAC verification records at `http://127.0.0.1:8090/admin/state`.

4. **Run tests locally:**

   ```powershell
   go vet ./...
   go test ./...
   # Optional Redis Lua integration test (requires running Redis)
   $env:BARTA_TEST_REDIS_ADDR="127.0.0.1:6379"; go test -v ./internal/ratelimit
   ```

## Local Benchmark & Live Failover Snapshot

Measured locally on `2026-12-30` against the full 6-service Docker Compose stack (`dev-shop` rate cap temporarily lifted during load testing and restored to `60/min` afterward).

**Enqueue benchmark (`.\bin\loadtest.exe -requests 300 -concurrency 20 -recipient "http://mock-sms:8090/webhook/primary"`):**

```text
total=300 concurrency=20 elapsed=87ms rps=3446.4
status: 202=300 200=0 429=0 other=0
latency(accepted): p50=4.72ms p95=16.023ms p99=20.786ms max=20.786ms
```

**Live SMS failover & `HALF_OPEN` recovery (`sms-primary` injected with `500` via `POST /admin/mode`, then restored to `ok`):**

```text
open_state=OPEN trip_wall_ms=1556
sms-4: primary-sms:CIRCUIT_OPEN_SKIP(0ms) -> fallback-sms:SUCCESS(0ms)
probe: primary-sms:SUCCESS(0ms)
final_state=CLOSED recover_wall_ms=16734
```

*(`trip_wall_ms` and `recover_wall_ms` are wall-clock measurements that include the worker poll interval, 15s `gobreaker/v2` open timeout, and 1s Redis health publish cadence.)*

## License

Released under the [MIT License](LICENSE).