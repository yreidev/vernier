-- +goose Up
ALTER TABLE model_prices ADD COLUMN source TEXT NOT NULL DEFAULT 'manual';
UPDATE model_prices SET source = 'seed' WHERE model_pattern LIKE '%*%';

-- +goose Down
ALTER TABLE model_prices DROP COLUMN source;
