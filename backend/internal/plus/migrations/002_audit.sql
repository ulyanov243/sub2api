-- plus audit metadata and object index.
-- Large request and response bodies stay in the configured object store.

CREATE TABLE IF NOT EXISTS plus_audit_captures (
    capture_id TEXT PRIMARY KEY,
    started_at TIMESTAMPTZ NOT NULL,
    finished_at TIMESTAMPTZ NULL,
    duration_ms BIGINT NOT NULL DEFAULT 0,
    method VARCHAR(16) NOT NULL,
    path TEXT NOT NULL,
    protocol VARCHAR(64) NOT NULL DEFAULT '',
    status INTEGER NOT NULL DEFAULT 0,
    is_stream BOOLEAN NOT NULL DEFAULT FALSE,
    client_request_id TEXT NULL,
    request_id TEXT NULL,
    upstream_request_id TEXT NULL,
    user_id BIGINT NULL,
    api_key_id BIGINT NULL,
    group_id BIGINT NULL,
    account_id BIGINT NULL,
    model TEXT NULL,
    platform VARCHAR(64) NULL,
    remote_addr TEXT NULL,
    user_agent TEXT NULL,
    request_bytes BIGINT NOT NULL DEFAULT 0,
    response_bytes BIGINT NOT NULL DEFAULT 0,
    request_sha256 CHAR(64) NULL,
    response_sha256 CHAR(64) NULL,
    request_complete BOOLEAN NOT NULL DEFAULT FALSE,
    response_complete BOOLEAN NOT NULL DEFAULT FALSE,
    response_started BOOLEAN NOT NULL DEFAULT FALSE,
    response_state VARCHAR(64) NOT NULL DEFAULT '',
    parser_version VARCHAR(32) NULL,
    response_summary JSONB NULL,
    protocol_complete BOOLEAN NOT NULL DEFAULT FALSE,
    parser_complete BOOLEAN NOT NULL DEFAULT FALSE,
    conversation_complete BOOLEAN NOT NULL DEFAULT FALSE,
    request_truncated BOOLEAN NOT NULL DEFAULT FALSE,
    response_truncated BOOLEAN NOT NULL DEFAULT FALSE,
    capture_state VARCHAR(32) NOT NULL DEFAULT 'pending',
    issues JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS plus_audit_captures_started_idx
    ON plus_audit_captures (started_at DESC);
CREATE INDEX IF NOT EXISTS plus_audit_captures_user_idx
    ON plus_audit_captures (user_id, started_at DESC);
CREATE INDEX IF NOT EXISTS plus_audit_captures_api_key_idx
    ON plus_audit_captures (api_key_id, started_at DESC);
CREATE INDEX IF NOT EXISTS plus_audit_captures_account_idx
    ON plus_audit_captures (account_id, started_at DESC);
CREATE INDEX IF NOT EXISTS plus_audit_captures_model_idx
    ON plus_audit_captures (model, started_at DESC);
CREATE INDEX IF NOT EXISTS plus_audit_captures_request_id_idx
    ON plus_audit_captures (request_id);
CREATE INDEX IF NOT EXISTS plus_audit_captures_upstream_request_id_idx
    ON plus_audit_captures (upstream_request_id);

CREATE TABLE IF NOT EXISTS plus_audit_bodies (
    capture_id TEXT NOT NULL REFERENCES plus_audit_captures(capture_id) ON DELETE CASCADE,
    body_type VARCHAR(16) NOT NULL,
    object_key TEXT NULL,
    content_type VARCHAR(128) NOT NULL DEFAULT 'application/octet-stream',
    content_encoding VARCHAR(32) NULL,
    byte_size BIGINT NOT NULL DEFAULT 0,
    sha256 CHAR(64) NULL,
    upload_status VARCHAR(32) NOT NULL DEFAULT 'pending',
    etag TEXT NULL,
    error_message TEXT NULL,
    uploaded_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (capture_id, body_type),
    CHECK (body_type IN ('request', 'response'))
);

CREATE INDEX IF NOT EXISTS plus_audit_bodies_status_idx
    ON plus_audit_bodies (upload_status, updated_at DESC);
CREATE INDEX IF NOT EXISTS plus_audit_bodies_object_key_idx
    ON plus_audit_bodies (object_key);

CREATE TABLE IF NOT EXISTS plus_audit_attempts (
    id BIGSERIAL PRIMARY KEY,
    capture_id TEXT NOT NULL REFERENCES plus_audit_captures(capture_id) ON DELETE CASCADE,
    stage VARCHAR(32) NOT NULL,
    attempt INTEGER NOT NULL DEFAULT 1,
    status VARCHAR(32) NOT NULL,
    error_message TEXT NULL,
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ NULL
);

CREATE INDEX IF NOT EXISTS plus_audit_attempts_capture_idx
    ON plus_audit_attempts (capture_id, started_at DESC);

CREATE TABLE IF NOT EXISTS plus_audit_body_access_logs (
    id BIGSERIAL PRIMARY KEY,
    capture_id TEXT NOT NULL REFERENCES plus_audit_captures(capture_id) ON DELETE CASCADE,
    body_type VARCHAR(16) NOT NULL,
    actor_user_id BIGINT NULL,
    remote_addr TEXT NULL,
    accessed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (body_type IN ('request', 'response'))
);

CREATE INDEX IF NOT EXISTS plus_audit_body_access_logs_capture_idx
    ON plus_audit_body_access_logs (capture_id, accessed_at DESC);
