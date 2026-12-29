CREATE TABLE IF NOT EXISTS tenants (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name               TEXT NOT NULL,
    api_key_hash       TEXT NOT NULL UNIQUE,
    rate_limit_per_min INT  NOT NULL DEFAULT 60 CHECK (rate_limit_per_min > 0),
    daily_sms_quota    INT  NOT NULL DEFAULT 1000 CHECK (daily_sms_quota >= 0),
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS templates (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    slug       TEXT NOT NULL,
    channel    TEXT NOT NULL CHECK (channel IN ('EMAIL', 'SMS', 'WEBHOOK')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, slug, channel)
);

CREATE TABLE IF NOT EXISTS template_versions (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    template_id   UUID NOT NULL REFERENCES templates(id) ON DELETE CASCADE,
    version       INT  NOT NULL CHECK (version > 0),
    subject       TEXT,
    body          TEXT NOT NULL,
    required_vars JSONB NOT NULL DEFAULT '[]'::jsonb,
    status        TEXT NOT NULL DEFAULT 'DRAFT'
                  CHECK (status IN ('DRAFT', 'ACTIVE', 'ARCHIVED')),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (template_id, version)
);

-- At most one ACTIVE version per template.
CREATE UNIQUE INDEX IF NOT EXISTS uq_template_one_active_version
    ON template_versions (template_id)
    WHERE status = 'ACTIVE';

CREATE TABLE IF NOT EXISTS notifications (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id           UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    idempotency_key     TEXT NOT NULL,
    channel             TEXT NOT NULL CHECK (channel IN ('EMAIL', 'SMS', 'WEBHOOK')),
    recipient           TEXT NOT NULL,
    template_version_id UUID NOT NULL REFERENCES template_versions(id) ON DELETE RESTRICT,
    redacted_payload    JSONB NOT NULL DEFAULT '{}'::jsonb,
    priority            TEXT NOT NULL DEFAULT 'NORMAL'
                        CHECK (priority IN ('OTP_HIGH', 'NORMAL')),
    status              TEXT NOT NULL DEFAULT 'QUEUED'
                        CHECK (status IN ('QUEUED', 'PROCESSING', 'SENT', 'FAILED', 'DEAD_LETTER')),
    attempt_count       INT  NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    next_attempt_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    provider_used       TEXT,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, idempotency_key)
);

-- Partial index for SKIP LOCKED worker polling ('OTP_HIGH' sorts before 'NORMAL' in DESC order).
CREATE INDEX IF NOT EXISTS idx_notifications_poll
    ON notifications (priority DESC, next_attempt_at ASC)
    WHERE status = 'QUEUED';

CREATE TABLE IF NOT EXISTS delivery_attempts (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    notification_id UUID NOT NULL REFERENCES notifications(id) ON DELETE RESTRICT,
    attempt_no      INT  NOT NULL CHECK (attempt_no > 0),
    provider_name   TEXT NOT NULL,
    outcome         TEXT NOT NULL
                    CHECK (outcome IN ('SUCCESS', 'TIMEOUT', 'HTTP_5XX', 'HTTP_4XX', 'CIRCUIT_OPEN_SKIP')),
    response_status INT,
    latency_ms      INT  CHECK (latency_ms IS NULL OR latency_ms >= 0),
    error_summary   TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (notification_id, attempt_no)
);

CREATE INDEX IF NOT EXISTS idx_delivery_attempts_notification
    ON delivery_attempts (notification_id, attempt_no ASC);
