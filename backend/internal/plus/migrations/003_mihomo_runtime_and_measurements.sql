-- Runtime rules, cached node measurements and account routing records owned by plus.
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
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS plus_mihomo_runtime_configs (
    id BIGSERIAL PRIMARY KEY,
    source_id BIGINT NULL REFERENCES plus_mihomo_subscription_sources(id) ON DELETE SET NULL,
    version BIGINT NOT NULL,
    config_json JSONB NOT NULL,
    status VARCHAR(32) NOT NULL DEFAULT 'generated',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS plus_mihomo_runtime_configs_latest_idx
    ON plus_mihomo_runtime_configs (created_at DESC, version DESC);
