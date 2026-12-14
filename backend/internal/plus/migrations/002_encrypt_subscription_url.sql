-- Move the subscription URL column to an explicitly encrypted storage name.
-- The value is encrypted by the plus service with the shared AES-GCM key.
ALTER TABLE plus_mihomo_subscription_sources
    RENAME COLUMN subscription_url TO subscription_url_ciphertext;
