-- Persist the last publish failure without exposing config or credentials.
ALTER TABLE plus_mihomo_runtime_configs
    ADD COLUMN IF NOT EXISTS last_error TEXT NULL;
