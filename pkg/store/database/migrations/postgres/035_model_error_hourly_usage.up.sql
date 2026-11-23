-- Migration 035 (PostgreSQL): model_error_hourly_usage — the ERROR
-- metering table (2026-11-23 upstream-error observability).
--
-- WHY: the existing usage tables (token_hourly_usage /
-- model_hourly_usage) are SUCCESS-only — they carry no status column,
-- so an upstream OUTAGE leaves no trace in the usage data. The
-- 2026-11-23 incident (a deterministic upstream HTTP 400 on one
-- group member for ~12 minutes) was invisible in every table.
--
-- ADDITIVE ONLY: this migration CREATES one new table and one new
-- index set. It ALTERs nothing, drops nothing, and touches no
-- existing row. The down migration is a DROP TABLE (see the .down.sql
-- twin).
--
-- The hour_bucket column matches the existing convention exactly:
-- TEXT in "2006-01-02T15" (UTC) shape, same as token_hourly_usage /
-- model_hourly_usage.
--
-- error_fingerprint is the hex sha256 of "upstream_type|upstream_code|
-- status_code" — deterministic and aggregable, and NEVER derived from
-- the upstream message (a per-request message would split one
-- failure shape into thousands of rows).
--
-- The primary key is the full aggregation key: one row per
-- (model, hour bucket, status, fingerprint). The model_id is the
-- ATTEMPTED MODEL (the group member), never the group alias — a dead
-- member must be visible per-model.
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
