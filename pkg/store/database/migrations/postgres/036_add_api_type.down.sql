-- Migration 036 (down, PostgreSQL): DROP the models.api_type column
-- (responses-api-adapter commission / wi-ac82df5d). Plain DROP COLUMN
-- (mirrors the SQLite twin / the 030/031 form; PG supports IF EXISTS
-- but the shape is kept consistent).
--
-- Operator note: this down is a MANUAL artifact. It is not auto-run by
-- runMigration(). schema_migrations records the .up application.
-- Operators who run the .down + re-apply .up should run
--   DELETE FROM schema_migrations WHERE version='036';
-- between the two steps to keep the record clean — without it the runner
-- treats 036 as applied and silently skips the re-add, leaving the
-- column missing under a binary that SELECTs it (every model read
-- fails). Rolling back drops the stored flag only; the ModelConfig field
-- in Go is untouched.

ALTER TABLE models DROP COLUMN api_type;
