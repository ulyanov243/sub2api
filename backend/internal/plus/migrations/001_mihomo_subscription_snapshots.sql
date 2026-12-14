-- plus mihomo subscription archives and immutable parsed snapshots.
-- Provider rules are stored for inspection. Runtime rules remain owned by plus.

CREATE TABLE IF NOT EXISTS plus_mihomo_subscription_sources (
    id BIGSERIAL PRIMARY KEY,
    name VARCHAR(100) NOT NULL,
    subscription_url TEXT NOT NULL,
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
