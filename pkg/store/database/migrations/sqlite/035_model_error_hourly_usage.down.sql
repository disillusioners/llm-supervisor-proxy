-- Migration 035 (down, SQLite): DOCUMENTATION-ONLY artifact. No
-- down-runner exists in this repo; rollback = restore backup.
--
-- See the postgres twin for the full rationale. The up migration was
-- ADDITIVE ONLY (one new table, no ALTER of any existing object), so
-- the rollback is exactly the inverse: drop the new table. Its two
-- indexes go with it.
--
-- TRANSACTION WRAPPER (028/032/034 precedent): modernc.org/sqlite
-- does not auto-rollback a partial multi-statement Exec.
BEGIN TRANSACTION;

DROP TABLE IF EXISTS model_error_hourly_usage;

COMMIT;
