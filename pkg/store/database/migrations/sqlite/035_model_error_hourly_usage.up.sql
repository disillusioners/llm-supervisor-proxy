-- Migration 035 (SQLite): model_error_hourly_usage — the ERROR
-- metering table (2026-11-23 upstream-error observability). See the
-- postgres twin for the full rationale.
--
-- ADDITIVE ONLY: CREATE TABLE + CREATE INDEX only. No ALTER of an
-- existing object, no destructive statement, no data rewrite.
--
-- SQLite has no "ADD COLUMN IF NOT EXISTS" and needs no idempotency
-- guard here: the runner tracks applied versions in schema_migrations
-- (migrate.go:isMigrationApplied), so the statement runs once. The
-- IF NOT EXISTS clause is the same belt-and-braces shape the 025
-- model_hourly_usage migration uses.
--
-- The hour_bucket column matches the existing convention exactly:
-- TEXT in "2006-01-02T15" (UTC) shape, same as token_hourly_usage /
-- model_hourly_usage.
CREATE TABLE IF NOT EXISTS model_error_hourly_usage (
    model_id          TEXT    NOT NULL,
    hour_bucket       TEXT    NOT NULL,
    status_code       INTEGER NOT NULL,
    error_fingerprint TEXT    NOT NULL,
    request_count     INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (model_id, hour_bucket, status_code, error_fingerprint)
);

CREATE INDEX IF NOT EXISTS idx_model_error_hourly_usage_model ON model_error_hourly_usage(model_id);
CREATE INDEX IF NOT EXISTS idx_model_error_hourly_usage_hour ON model_error_hourly_usage(hour_bucket);
