-- +goose Up
ALTER TABLE route_groups ADD COLUMN fallback_group_ids_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE route_groups ADD COLUMN model_fallbacks_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE route_groups ADD COLUMN context_fallbacks_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE route_groups ADD COLUMN queue_policy TEXT NOT NULL DEFAULT 'block';
ALTER TABLE route_groups ADD COLUMN queue_max_size INTEGER NOT NULL DEFAULT 128;
ALTER TABLE route_groups ADD COLUMN queue_timeout_ms INTEGER NOT NULL DEFAULT 2000;
ALTER TABLE route_groups ADD COLUMN sticky_wait_ms INTEGER NOT NULL DEFAULT 1500;

ALTER TABLE upstreams ADD COLUMN param_overrides_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE upstreams ADD COLUMN param_deletes_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE upstreams ADD COLUMN header_overrides_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE upstreams ADD COLUMN header_deletes_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE upstreams ADD COLUMN disabled_capabilities_json TEXT NOT NULL DEFAULT '[]';

ALTER TABLE group_upstreams ADD COLUMN param_overrides_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE group_upstreams ADD COLUMN param_deletes_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE group_upstreams ADD COLUMN header_overrides_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE group_upstreams ADD COLUMN header_deletes_json TEXT NOT NULL DEFAULT '[]';

ALTER TABLE upstream_keys ADD COLUMN rpm_limit INTEGER NOT NULL DEFAULT 0;
ALTER TABLE upstream_keys ADD COLUMN tpm_limit INTEGER NOT NULL DEFAULT 0;
ALTER TABLE upstream_keys ADD COLUMN disabled_capabilities_json TEXT NOT NULL DEFAULT '[]';

ALTER TABLE client_keys ADD COLUMN rpm_limit INTEGER NOT NULL DEFAULT 0;
ALTER TABLE client_keys ADD COLUMN tpm_limit INTEGER NOT NULL DEFAULT 0;

ALTER TABLE request_logs ADD COLUMN client_agent TEXT NOT NULL DEFAULT '';
ALTER TABLE request_logs ADD COLUMN operation TEXT NOT NULL DEFAULT '';
ALTER TABLE request_logs ADD COLUMN reject_stage TEXT NOT NULL DEFAULT '';
ALTER TABLE request_logs ADD COLUMN request_shape_json TEXT NOT NULL DEFAULT '{}';

CREATE INDEX IF NOT EXISTS idx_request_logs_upstream_created ON request_logs(upstream_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_request_logs_key_created ON request_logs(upstream_key_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_request_logs_err_created ON request_logs(error_class, created_at DESC);

CREATE TABLE IF NOT EXISTS error_rules (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    priority INTEGER NOT NULL DEFAULT 100,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    scope_protocol TEXT NOT NULL DEFAULT '',
    scope_upstream_id TEXT NOT NULL DEFAULT '',
    status_codes_json TEXT NOT NULL DEFAULT '[]',
    keyword_pattern TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL,
    override_status_code INTEGER NOT NULL DEFAULT 0,
    cooldown_seconds INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS error_rules;

DROP INDEX IF EXISTS idx_request_logs_err_created;
DROP INDEX IF EXISTS idx_request_logs_key_created;
DROP INDEX IF EXISTS idx_request_logs_upstream_created;

ALTER TABLE request_logs DROP COLUMN request_shape_json;
ALTER TABLE request_logs DROP COLUMN reject_stage;
ALTER TABLE request_logs DROP COLUMN operation;
ALTER TABLE request_logs DROP COLUMN client_agent;

ALTER TABLE client_keys DROP COLUMN tpm_limit;
ALTER TABLE client_keys DROP COLUMN rpm_limit;

ALTER TABLE upstream_keys DROP COLUMN disabled_capabilities_json;
ALTER TABLE upstream_keys DROP COLUMN tpm_limit;
ALTER TABLE upstream_keys DROP COLUMN rpm_limit;

ALTER TABLE group_upstreams DROP COLUMN header_deletes_json;
ALTER TABLE group_upstreams DROP COLUMN header_overrides_json;
ALTER TABLE group_upstreams DROP COLUMN param_deletes_json;
ALTER TABLE group_upstreams DROP COLUMN param_overrides_json;

ALTER TABLE upstreams DROP COLUMN disabled_capabilities_json;
ALTER TABLE upstreams DROP COLUMN header_deletes_json;
ALTER TABLE upstreams DROP COLUMN header_overrides_json;
ALTER TABLE upstreams DROP COLUMN param_deletes_json;
ALTER TABLE upstreams DROP COLUMN param_overrides_json;

ALTER TABLE route_groups DROP COLUMN sticky_wait_ms;
ALTER TABLE route_groups DROP COLUMN queue_timeout_ms;
ALTER TABLE route_groups DROP COLUMN queue_max_size;
ALTER TABLE route_groups DROP COLUMN queue_policy;
ALTER TABLE route_groups DROP COLUMN context_fallbacks_json;
ALTER TABLE route_groups DROP COLUMN model_fallbacks_json;
ALTER TABLE route_groups DROP COLUMN fallback_group_ids_json;
