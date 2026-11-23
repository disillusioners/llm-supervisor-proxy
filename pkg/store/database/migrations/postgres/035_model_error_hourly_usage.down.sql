-- Migration 035 (down, PostgreSQL): DOCUMENTATION-ONLY artifact. No
-- down-runner exists in this repo; rollback = restore backup.
--
-- OPERATOR NOTE: running this by hand REQUIRES deleting the
-- schema_migrations row for version '035' (migrate.go:103), or the
-- runner treats 035 as applied and never re-runs it.
--
-- ROLLBACK POSTURE: the up migration is ADDITIVE ONLY — it created
-- one new table and two new indexes and altered NOTHING existing. The
-- rollback is therefore exactly the inverse: drop the new table (and
-- its indexes, which go with it). No existing object is touched, so
-- an image rollback under a live database is safe: a pre-035 binary
-- simply never reads this table.
--
-- The rows are observability data (counts), not configuration: losing
-- them costs the error history of the current window, nothing else.
BEGIN;

DROP TABLE IF EXISTS model_error_hourly_usage;

COMMIT;
