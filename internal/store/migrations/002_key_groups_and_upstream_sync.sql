-- +goose Up
ALTER TABLE route_groups ADD COLUMN group_cost_multiplier DOUBLE PRECISION NOT NULL DEFAULT 1.0;
ALTER TABLE route_groups ADD COLUMN model_allowlist_json TEXT NOT NULL DEFAULT '[]';

ALTER TABLE upstreams ADD COLUMN upstream_type TEXT NOT NULL DEFAULT 'auto';
ALTER TABLE upstreams ADD COLUMN mgmt_user_id TEXT NOT NULL DEFAULT '';
ALTER TABLE upstreams ADD COLUMN mgmt_token_ciphertext TEXT NOT NULL DEFAULT '';
ALTER TABLE upstreams ADD COLUMN mgmt_token_hint TEXT NOT NULL DEFAULT '';
ALTER TABLE upstreams ADD COLUMN sync_config_json TEXT NOT NULL DEFAULT '{}';

ALTER TABLE upstream_keys ADD COLUMN model_sync_exclusions_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE upstream_keys ADD COLUMN upstream_group TEXT NOT NULL DEFAULT '';
ALTER TABLE upstream_keys ADD COLUMN managed_source TEXT NOT NULL DEFAULT '';
ALTER TABLE upstream_keys ADD COLUMN managed_token_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE upstream_keys ADD COLUMN ratio_source TEXT NOT NULL DEFAULT '';
ALTER TABLE upstream_keys ADD COLUMN ratio_synced_at TIMESTAMP;

CREATE TABLE IF NOT EXISTS group_keys (
    group_id TEXT NOT NULL REFERENCES route_groups(id) ON DELETE CASCADE,
    upstream_key_id TEXT NOT NULL REFERENCES upstream_keys(id) ON DELETE CASCADE,
    priority_override INTEGER,
    weight_override INTEGER,
    cost_multiplier_override DOUBLE PRECISION,
    PRIMARY KEY (group_id, upstream_key_id)
);

CREATE INDEX IF NOT EXISTS idx_group_keys_key_id ON group_keys(upstream_key_id);

-- +goose Down
DROP INDEX IF EXISTS idx_group_keys_key_id;
DROP TABLE IF EXISTS group_keys;

ALTER TABLE upstream_keys DROP COLUMN ratio_synced_at;
ALTER TABLE upstream_keys DROP COLUMN ratio_source;
ALTER TABLE upstream_keys DROP COLUMN managed_token_id;
ALTER TABLE upstream_keys DROP COLUMN managed_source;
ALTER TABLE upstream_keys DROP COLUMN upstream_group;
ALTER TABLE upstream_keys DROP COLUMN model_sync_exclusions_json;

ALTER TABLE upstreams DROP COLUMN sync_config_json;
ALTER TABLE upstreams DROP COLUMN mgmt_token_hint;
ALTER TABLE upstreams DROP COLUMN mgmt_token_ciphertext;
ALTER TABLE upstreams DROP COLUMN mgmt_user_id;
ALTER TABLE upstreams DROP COLUMN upstream_type;

ALTER TABLE route_groups DROP COLUMN model_allowlist_json;
ALTER TABLE route_groups DROP COLUMN group_cost_multiplier;
