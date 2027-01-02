-- +goose Up
-- The old service's usual response time, for when nobody uses it any more.
ALTER TABLE migrations ADD COLUMN baseline_p95 bigint NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE migrations DROP COLUMN baseline_p95;
