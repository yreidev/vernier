-- +goose Up
ALTER TABLE upstreams ADD COLUMN balance_config_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE upstreams ADD COLUMN balance_snapshot_json TEXT NOT NULL DEFAULT '';
ALTER TABLE upstream_keys ADD COLUMN balance_snapshot_json TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS app_settings (
    key TEXT PRIMARY KEY,
    value_json TEXT NOT NULL DEFAULT '{}',
    updated_at TIMESTAMP NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS app_settings;
ALTER TABLE upstream_keys DROP COLUMN balance_snapshot_json;
ALTER TABLE upstreams DROP COLUMN balance_snapshot_json;
ALTER TABLE upstreams DROP COLUMN balance_config_json;
