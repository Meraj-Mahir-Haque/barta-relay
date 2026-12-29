ALTER TABLE notifications
    ADD COLUMN IF NOT EXISTS rendered_subject TEXT,
    ADD COLUMN IF NOT EXISTS rendered_body    TEXT;