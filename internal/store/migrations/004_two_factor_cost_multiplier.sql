-- +goose Up
ALTER TABLE upstreams ADD COLUMN cost_multiplier DOUBLE PRECISION NOT NULL DEFAULT 1.0;
UPDATE upstreams
SET cost_multiplier = CASE WHEN default_cost_multiplier > 0 THEN default_cost_multiplier ELSE 1.0 END;

ALTER TABLE upstream_keys ADD COLUMN group_multiplier DOUBLE PRECISION NOT NULL DEFAULT 1.0;
UPDATE upstream_keys
SET group_multiplier = CASE
    WHEN cost_multiplier_override IS NULL OR cost_multiplier_override <= 0 THEN 1.0
    ELSE cost_multiplier_override / COALESCE(
        (SELECT CASE WHEN u.default_cost_multiplier > 0 THEN u.default_cost_multiplier ELSE 1.0 END
         FROM upstreams u WHERE u.id = upstream_keys.upstream_id),
        1.0
    )
END;

ALTER TABLE upstreams DROP COLUMN default_cost_multiplier;
ALTER TABLE upstream_keys DROP COLUMN cost_multiplier_override;
ALTER TABLE route_groups DROP COLUMN group_cost_multiplier;
ALTER TABLE group_upstreams DROP COLUMN cost_multiplier_override;
ALTER TABLE group_keys DROP COLUMN cost_multiplier_override;

-- +goose Down
ALTER TABLE group_keys ADD COLUMN cost_multiplier_override DOUBLE PRECISION;
ALTER TABLE group_upstreams ADD COLUMN cost_multiplier_override DOUBLE PRECISION;
ALTER TABLE route_groups ADD COLUMN group_cost_multiplier DOUBLE PRECISION NOT NULL DEFAULT 1.0;
ALTER TABLE upstream_keys ADD COLUMN cost_multiplier_override DOUBLE PRECISION;
ALTER TABLE upstreams ADD COLUMN default_cost_multiplier DOUBLE PRECISION NOT NULL DEFAULT 1.0;

UPDATE upstreams SET default_cost_multiplier = cost_multiplier;
UPDATE upstream_keys
SET cost_multiplier_override = group_multiplier * COALESCE(
    (SELECT u.cost_multiplier FROM upstreams u WHERE u.id = upstream_keys.upstream_id),
    1.0
);

ALTER TABLE upstream_keys DROP COLUMN group_multiplier;
ALTER TABLE upstreams DROP COLUMN cost_multiplier;
