-- +goose Up
CREATE TABLE IF NOT EXISTS route_groups (
    id TEXT PRIMARY KEY,
    slug TEXT UNIQUE NOT NULL,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    routing_strategy TEXT NOT NULL DEFAULT 'auto_cost',
    allow_cross_protocol BOOLEAN NOT NULL DEFAULT TRUE,
    hedge_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    first_content_timeout_ms INTEGER NOT NULL DEFAULT 15000,
    max_switches INTEGER NOT NULL DEFAULT 3,
    outlier_max_ejection_pct INTEGER NOT NULL DEFAULT 10,
    sticky_enabled BOOLEAN NOT NULL DEFAULT TRUE,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL
);

CREATE TABLE IF NOT EXISTS upstreams (
    id TEXT PRIMARY KEY,
    name TEXT UNIQUE NOT NULL,
    protocol TEXT NOT NULL,
    base_url TEXT NOT NULL,
    proxy_url TEXT NOT NULL DEFAULT '',
    extra_headers_json TEXT NOT NULL DEFAULT '{}',
    auth_header TEXT NOT NULL DEFAULT '',
    default_cost_multiplier DOUBLE PRECISION NOT NULL DEFAULT 1.0,
    default_priority INTEGER NOT NULL DEFAULT 100,
    default_weight INTEGER NOT NULL DEFAULT 100,
    supported_models_json TEXT NOT NULL DEFAULT '[]',
    model_aliases_json TEXT NOT NULL DEFAULT '{}',
    probe_model TEXT NOT NULL DEFAULT '',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL
);

CREATE TABLE IF NOT EXISTS upstream_keys (
    id TEXT PRIMARY KEY,
    upstream_id TEXT NOT NULL REFERENCES upstreams(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    secret_ciphertext TEXT NOT NULL,
    secret_hint TEXT NOT NULL,
    max_concurrency INTEGER NOT NULL DEFAULT 10,
    priority_override INTEGER,
    weight_override INTEGER,
    cost_multiplier_override DOUBLE PRECISION,
    model_allowlist_json TEXT NOT NULL DEFAULT '[]',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_upstream_keys_upstream_id ON upstream_keys(upstream_id);

CREATE TABLE IF NOT EXISTS group_upstreams (
    group_id TEXT NOT NULL REFERENCES route_groups(id) ON DELETE CASCADE,
    upstream_id TEXT NOT NULL REFERENCES upstreams(id) ON DELETE CASCADE,
    priority_override INTEGER,
    weight_override INTEGER,
    cost_multiplier_override DOUBLE PRECISION,
    model_rewrites_json TEXT NOT NULL DEFAULT '{}',
    PRIMARY KEY (group_id, upstream_id)
);

CREATE INDEX IF NOT EXISTS idx_group_upstreams_upstream_id ON group_upstreams(upstream_id);

CREATE TABLE IF NOT EXISTS model_prices (
    id TEXT PRIMARY KEY,
    model_pattern TEXT UNIQUE NOT NULL,
    vendor TEXT NOT NULL DEFAULT 'default',
    input_per_million DOUBLE PRECISION NOT NULL,
    output_per_million DOUBLE PRECISION NOT NULL,
    cache_read_ratio DOUBLE PRECISION NOT NULL DEFAULT 0.1,
    cache_write_ratio DOUBLE PRECISION NOT NULL DEFAULT 1.25,
    updated_at TIMESTAMP NOT NULL
);

CREATE TABLE IF NOT EXISTS client_keys (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    token_hash TEXT UNIQUE NOT NULL,
    token_prefix TEXT NOT NULL,
    allowed_group_ids_json TEXT NOT NULL DEFAULT '[]',
    default_group_id TEXT NOT NULL DEFAULT '',
    model_allowlist_json TEXT NOT NULL DEFAULT '[]',
    max_concurrency INTEGER NOT NULL DEFAULT 0,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    total_requests BIGINT NOT NULL DEFAULT 0,
    total_input_tokens BIGINT NOT NULL DEFAULT 0,
    total_output_tokens BIGINT NOT NULL DEFAULT 0,
    total_cache_read_tokens BIGINT NOT NULL DEFAULT 0,
    last_used_at TIMESTAMP,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL
);

CREATE TABLE IF NOT EXISTS request_logs (
    id TEXT PRIMARY KEY,
    created_at TIMESTAMP NOT NULL,
    client_key_id TEXT NOT NULL,
    group_id TEXT NOT NULL,
    routing_strategy TEXT NOT NULL,
    inbound_protocol TEXT NOT NULL,
    upstream_protocol TEXT NOT NULL,
    is_passthrough BOOLEAN NOT NULL,
    requested_model TEXT NOT NULL,
    upstream_model TEXT NOT NULL,
    upstream_id TEXT NOT NULL DEFAULT '',
    upstream_key_id TEXT NOT NULL DEFAULT '',
    status_code INTEGER NOT NULL,
    error_class TEXT NOT NULL DEFAULT '',
    error_message TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 1,
    hedged BOOLEAN NOT NULL DEFAULT FALSE,
    hedge_won BOOLEAN NOT NULL DEFAULT FALSE,
    cache_affinity_hit BOOLEAN NOT NULL DEFAULT FALSE,
    ttft_ms BIGINT NOT NULL DEFAULT 0,
    total_ms BIGINT NOT NULL DEFAULT 0,
    input_tokens BIGINT NOT NULL DEFAULT 0,
    output_tokens BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens BIGINT NOT NULL DEFAULT 0,
    cache_write_tokens BIGINT NOT NULL DEFAULT 0,
    estimated_cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
    score_trace_json TEXT NOT NULL DEFAULT '{}',
    attempt_trail_json TEXT NOT NULL DEFAULT '[]'
);

CREATE INDEX IF NOT EXISTS idx_request_logs_created_at ON request_logs(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_request_logs_group_created ON request_logs(group_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_request_logs_client_created ON request_logs(client_key_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_request_logs_model_created ON request_logs(requested_model, created_at DESC);

CREATE TABLE IF NOT EXISTS runtime_checkpoints (
    key TEXT PRIMARY KEY,
    payload_zstd BYTEA NOT NULL,
    updated_at TIMESTAMP NOT NULL
);

-- +goose Down
DROP TABLE IF EXISTS runtime_checkpoints;
DROP TABLE IF EXISTS request_logs;
DROP TABLE IF EXISTS client_keys;
DROP TABLE IF EXISTS model_prices;
DROP TABLE IF EXISTS group_upstreams;
DROP TABLE IF EXISTS upstream_keys;
DROP TABLE IF EXISTS upstreams;
DROP TABLE IF EXISTS route_groups;
