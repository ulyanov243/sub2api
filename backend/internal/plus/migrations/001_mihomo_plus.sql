-- plus mihomo subscription archives, runtime state, measurements and routes.
--
-- This file is intentionally the only plus migration for the pre-deployment
-- baseline. The plus schema has never been applied to a real database, so the
-- complete initial schema is kept in one file instead of replaying a local
-- chain of follow-up alterations.

CREATE TABLE IF NOT EXISTS plus_mihomo_subscription_sources (
    id BIGSERIAL PRIMARY KEY,
    name VARCHAR(100) NOT NULL,
    subscription_url_ciphertext TEXT NOT NULL,
    is_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    is_active BOOLEAN NOT NULL DEFAULT FALSE,
    last_fetched_at TIMESTAMPTZ NULL,
    last_status VARCHAR(32) NOT NULL DEFAULT 'never',
    last_error TEXT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS plus_mihomo_subscription_sources_name_uq
    ON plus_mihomo_subscription_sources (LOWER(name));

CREATE UNIQUE INDEX IF NOT EXISTS plus_mihomo_subscription_sources_active_uq
    ON plus_mihomo_subscription_sources (is_active)
    WHERE is_active = TRUE;

CREATE TABLE IF NOT EXISTS plus_mihomo_subscription_snapshots (
    id BIGSERIAL PRIMARY KEY,
    source_id BIGINT NOT NULL REFERENCES plus_mihomo_subscription_sources(id) ON DELETE CASCADE,
    fetched_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    format VARCHAR(32) NOT NULL,
    content_type VARCHAR(255) NULL,
    payload_sha256 CHAR(64) NOT NULL,
    node_count INTEGER NOT NULL DEFAULT 0,
    rule_count INTEGER NOT NULL DEFAULT 0,
    status VARCHAR(32) NOT NULL DEFAULT 'succeeded',
    error_message TEXT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS plus_mihomo_subscription_snapshots_source_idx
    ON plus_mihomo_subscription_snapshots (source_id, fetched_at DESC);

CREATE TABLE IF NOT EXISTS plus_mihomo_subscription_nodes (
    id BIGSERIAL PRIMARY KEY,
    snapshot_id BIGINT NOT NULL REFERENCES plus_mihomo_subscription_snapshots(id) ON DELETE CASCADE,
    ordinal INTEGER NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    node_type VARCHAR(64) NOT NULL DEFAULT '',
    raw_config JSONB NOT NULL DEFAULT '{}'::jsonb,
    raw_uri TEXT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (snapshot_id, ordinal)
);

CREATE INDEX IF NOT EXISTS plus_mihomo_subscription_nodes_name_idx
    ON plus_mihomo_subscription_nodes (LOWER(name));

CREATE TABLE IF NOT EXISTS plus_mihomo_subscription_rules (
    id BIGSERIAL PRIMARY KEY,
    snapshot_id BIGINT NOT NULL REFERENCES plus_mihomo_subscription_snapshots(id) ON DELETE CASCADE,
    ordinal INTEGER NOT NULL,
    rule_text TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (snapshot_id, ordinal)
);

CREATE TABLE IF NOT EXISTS plus_mihomo_node_measurements (
    id BIGSERIAL PRIMARY KEY,
    node_id BIGINT NOT NULL REFERENCES plus_mihomo_subscription_nodes(id) ON DELETE CASCADE,
    snapshot_id BIGINT NOT NULL REFERENCES plus_mihomo_subscription_snapshots(id) ON DELETE CASCADE,
    measured_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    status VARCHAR(32) NOT NULL,
    latency_ms BIGINT NULL,
    exit_ip VARCHAR(128) NULL,
    country VARCHAR(128) NULL,
    country_code VARCHAR(16) NULL,
    region VARCHAR(128) NULL,
    city VARCHAR(128) NULL,
    ip_quality_score INTEGER NULL,
    proxy_quality_score INTEGER NULL,
    quality_grade VARCHAR(8) NULL,
    error_message TEXT NULL,
    details JSONB NOT NULL DEFAULT '{}'::jsonb
);

CREATE INDEX IF NOT EXISTS plus_mihomo_node_measurements_latest_idx
    ON plus_mihomo_node_measurements (node_id, measured_at DESC);

CREATE INDEX IF NOT EXISTS plus_mihomo_node_measurements_country_idx
    ON plus_mihomo_node_measurements (country_code, status, measured_at DESC);

CREATE TABLE IF NOT EXISTS plus_mihomo_runtime_rules (
    id BIGSERIAL PRIMARY KEY,
    name VARCHAR(100) NOT NULL,
    provider VARCHAR(32) NOT NULL,
    match_type VARCHAR(32) NOT NULL DEFAULT 'domain_suffix',
    pattern TEXT NOT NULL,
    target_group VARCHAR(64) NOT NULL DEFAULT 'AI',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    priority INTEGER NOT NULL DEFAULT 100,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS plus_mihomo_runtime_rules_name_uq
    ON plus_mihomo_runtime_rules (LOWER(name));

INSERT INTO plus_mihomo_runtime_rules (name, provider, match_type, pattern, target_group, priority)
VALUES
    ('OpenAI', 'openai', 'domain_suffix', 'openai.com', 'AI', 10),
    ('Gemini', 'gemini', 'domain_suffix', 'googleapis.com', 'AI', 20),
    ('Grok', 'grok', 'domain_suffix', 'x.ai', 'AI', 30)
ON CONFLICT DO NOTHING;

CREATE TABLE IF NOT EXISTS plus_mihomo_account_routes (
    account_id BIGINT PRIMARY KEY,
    node_id BIGINT NOT NULL REFERENCES plus_mihomo_subscription_nodes(id) ON DELETE RESTRICT,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    notes TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    original_proxy_id BIGINT NULL,
    runtime_proxy_id BIGINT NULL
);

CREATE INDEX IF NOT EXISTS plus_mihomo_account_routes_runtime_proxy_idx
    ON plus_mihomo_account_routes (runtime_proxy_id);

CREATE TABLE IF NOT EXISTS plus_mihomo_runtime_configs (
    id BIGSERIAL PRIMARY KEY,
    source_id BIGINT NULL REFERENCES plus_mihomo_subscription_sources(id) ON DELETE SET NULL,
    version BIGINT NOT NULL,
    config_json JSONB NOT NULL,
    status VARCHAR(32) NOT NULL DEFAULT 'generated',
    last_error TEXT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS plus_mihomo_runtime_configs_latest_idx
    ON plus_mihomo_runtime_configs (created_at DESC, version DESC);
