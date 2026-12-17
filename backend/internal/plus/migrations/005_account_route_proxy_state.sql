-- Keep the upstream account proxy assignment reversible while a plus route is active.
-- This remains in plus-owned migration history and never touches upstream migration numbering.
ALTER TABLE plus_mihomo_account_routes
    ADD COLUMN IF NOT EXISTS original_proxy_id BIGINT NULL,
    ADD COLUMN IF NOT EXISTS runtime_proxy_id BIGINT NULL;

CREATE INDEX IF NOT EXISTS plus_mihomo_account_routes_runtime_proxy_idx
    ON plus_mihomo_account_routes (runtime_proxy_id);
