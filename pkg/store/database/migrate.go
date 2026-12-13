package database

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"time"
)

//go:embed migrations/sqlite/*.sql
var sqliteMigrations embed.FS

//go:embed migrations/postgres/*.sql
var postgresMigrations embed.FS

// migration represents a single database migration
type migration struct {
	version string
	name    string
}

// migrations is the ordered list of all migrations
var migrations = []migration{
	{"001", "001_initial.up"},
	{"002", "002_add_buffer.up"},
	{"003", "003_add_internal_fields.up"},
	{"004", "004_add_auth_tokens.up"},
	{"005", "005_add_credentials.up"},
	{"006", "006_add_upstream_credential.up"},
	{"007", "007_add_tool_repair.up"},
	{"008", "008_add_release_stream_chunk_deadline.up"},
	{"009", "009_add_ultimate_model.up"},
	{"010", "010_add_race_retry.up"},
	{"011", "011_add_stream_deadline.up"},
	{"012", "012_fix_race_max_buffer_bytes.up"},
	{"013", "013_add_sse_heartbeat.up"},
	{"014", "014_add_log_upstream_response.up"},
	{"015", "015_add_log_upstream_on_error.up"},
	{"016", "016_add_log_upstream_max_kb.up"},
	{"017", "017_config_json.up"},
	{"018", "018_add_peak_hours.up"},
	{"019", "019_token_hourly_usage.up"},
	{"020", "020_add_ultimate_model_enabled.up"},
	{"021", "021_add_secondary_upstream_model.up"},
	{"022", "022_add_allowed_models.up"},
	{"023", "023_add_ultimate_model.up"},
	{"024", "024_convert_allowed_models_to_ids.up"},
	{"025", "025_model_hourly_usage.up"},
	{"026", "026_add_mcp_servers.up"},
	{"027", "027_add_exclude_from_ultimate_switching.up"},
	{"028", "028_add_model_credentials.up"},
	// ImgGen Models commission / BE-M1 + Architect Amendment 1
	// (CRITICAL — unskippable). This registry is an ordered slice,
	// NOT a directory scanner; appending this entry is what
	// activates the 029 SQL files. Forgetting the append = silently
	// inert migration (the SQL files load fine but never run).
	{"029", "029_add_image_count.up"},
	// Ship-blocker fix 2026-10-06 (kind persistence): Amendment-1
	// trap applies — this registry is an ordered slice, NOT a
	// directory scanner; without this append the 030 SQL files are
	// silently inert and image-gen kind stays memory-only.
	{"030", "030_add_model_kind.up"},
	// load-balance-groups commission / P1.3 (Amendment-1 trap,
	// third occurrence): registry append activates the 031 SQL
	// files (models.members_json + models.shadow_model_id).
	// Without this append the columns never land and every group
	// write fails at the storage layer.
	{"031", "031_add_group_fields.up"},
	// remove-external-upstream commission / P4 (Amendment-1 trap,
	// fourth occurrence): this registry is an ordered slice, NOT
	// a directory scanner; this append activates the 032 SQL files
	// (data-only convergence: backfill fully-configurable legacy
	// external rows to internal=1, disable the rest). Without this
	// append the 032 files are silently inert and legacy external
	// rows stay on the 404 path.
	{"032", "032_internal_only_data.up"},
	// Amendment-1 trap (fifth occurrence): this registry is an ordered
	// slice, NOT a directory scanner; this append activates the 033 SQL
	// files. Without this append the 033 files are silently inert and
	// credential groups are unavailable.
	{"033", "033_add_credential_groups.up"},
	// Amendment-1 trap (sixth occurrence): this registry is an ordered
	// slice, NOT a directory scanner; this append activates the 034 SQL
	// files (auth_tokens.allowed_groups + the token-grant data
	// repartition). Without this append the 034 files are silently inert
	// and the allowed_groups token scope does not exist — and nothing in
	// the build fails; the failure surfaces at the first allowed_groups
	// SELECT.
	//
	// ORDER NOTE: 034 must run AFTER 030_add_model_kind (models.kind) and
	// 031_add_group_fields, because the repartition's WHERE clause filters
	// on `models.kind = 'group'`. Runner order is slice order, so this is
	// automatic — do not re-number.
	{"034", "034_add_allowed_groups.up"},
	// Amendment-1 trap (seventh occurrence): this registry is an
	// ordered slice, NOT a directory scanner; this append activates the
	// 035 SQL files (model_error_hourly_usage — the error-metering
	// table). Without this append the 035 files are silently inert and
	// the error flusher's UPSERTs fail on a missing table (the flusher
	// tolerates + logs that, so nothing crashes — but no error row is
	// ever written).
	//
	// ORDER NOTE: 035 is independent of every earlier migration (it
	// creates ONE new table and touches nothing existing), so it only
	// has to run LAST. Runner order is slice order, so this is
	// automatic — do not re-number.
	{"035", "035_model_error_hourly_usage.up"},
	// Amendment-1 trap (eighth occurrence): this registry is an ordered
	// slice, NOT a directory scanner; this append activates the 036 SQL
	// files (models.api_type — the model-level upstream wire protocol,
	// responses-api-adapter / wi-ac82df5d). Without this append
	// the 036 files are silently inert and the column never lands: the
	// 22-column model SELECTs then fail with "no such column: api_type"
	// on every model read — and nothing in the build fails; the failure
	// surfaces at the first boot.
	//
	// ORDER NOTE: 036 is a single additive ALTER on models and depends on
	// nothing after 001 (the models table), so it only has to run LAST.
	// Runner order is slice order, so this is automatic — do not
	// re-number.
	{"036", "036_add_api_type.up"},
	// Amendment-1 trap (ninth occurrence): this registry is an ordered
	// slice, NOT a directory scanner; this append activates the 037
	// SQL files (credential_groups.member_shares_json — the
	// credential-group INTERNAL SHARES commission, 2026-12-13). Without
	// this append the 037 files are silently inert and the column
	// never lands: the credential-group SELECTs then fail with
	// "no such column: member_shares_json" on every group read — and
	// nothing in the build fails; the failure surfaces at the first
	// boot.
	//
	// ORDER NOTE: 037 is a single additive ALTER on credential_groups
	// and depends on nothing after 033 (the credential_groups table),
	// so it only has to run LAST. Runner order is slice order, so this
	// is automatic — do not re-number.
	{"037", "037_add_credential_group_member_shares.up"},
}

// RunMigrations executes database schema migrations
func (s *Store) RunMigrations(ctx context.Context) error {
	// Ensure migrations tracking table exists
	if err := s.ensureMigrationsTable(ctx); err != nil {
		return err
	}

	// Run each migration in order
	for _, m := range migrations {
		if err := s.runMigration(ctx, m); err != nil {
			return err
		}
	}
	return nil
}

// runMigration executes a single migration if not already applied
func (s *Store) runMigration(ctx context.Context, m migration) error {
	applied, err := s.isMigrationApplied(ctx, m.version)
	if err != nil {
		return fmt.Errorf("failed to check migration %s: %w", m.version, err)
	}
	if applied {
		return nil
	}

	// Load SQL from file
	sql, err := s.loadMigrationSQL(m.name)
	if err != nil {
		return fmt.Errorf("failed to load migration %s: %w", m.version, err)
	}

	// Execute migration
	if _, err := s.DB.ExecContext(ctx, sql); err != nil {
		// Phase-1 S1 hardening: defensive ROLLBACK on error. The
		// modernc.org/sqlite v1.46.1 driver does NOT auto-rollback
		// when a multi-statement ExecContext fails mid-way — the
		// driver returns the error but leaves any successful
		// statements in the implicit transaction in a "pending"
		// state. Subsequent statements auto-commit (carrying the
		// partial state forward) when the next Exec runs. The
		// explicit ROLLBACK here rolls back partial state from a
		// failed file-level BEGIN...COMMIT migration (currently
		// only 028 uses the form); for migrations without an
		// active transaction, ROLLBACK returns "cannot rollback -
		// no transaction is active" which we ignore — the
		// best-effort cleanup is harmless.
		//
		// The ROLLBACK error is intentionally discarded; the
		// original migration error is what the caller wants to
		// see.
		_, _ = s.DB.ExecContext(ctx, "ROLLBACK")
		return fmt.Errorf("migration %s failed: %w", m.version, err)
	}

	// Record migration as applied
	if err := s.recordMigration(ctx, m.version); err != nil {
		return err
	}

	return nil
}

// loadMigrationSQL reads the migration SQL file for the current dialect
func (s *Store) loadMigrationSQL(name string) (string, error) {
	var fs embed.FS
	var dir string

	switch s.Dialect {
	case SQLite:
		fs = sqliteMigrations
		dir = "migrations/sqlite"
	case PostgreSQL:
		fs = postgresMigrations
		dir = "migrations/postgres"
	default:
		return "", fmt.Errorf("unsupported dialect: %s", s.Dialect)
	}

	filename := fmt.Sprintf("%s/%s.sql", dir, name)
	data, err := fs.ReadFile(filename)
	if err != nil {
		return "", fmt.Errorf("failed to read migration file %s: %w", filename, err)
	}

	return string(data), nil
}

// isMigrationApplied checks if a migration version has already been applied
func (s *Store) isMigrationApplied(ctx context.Context, version string) (bool, error) {
	var query string

	switch s.Dialect {
	case PostgreSQL:
		query = `SELECT COUNT(*) FROM schema_migrations WHERE version = $1`
	default:
		query = `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`
	}

	// First, ensure the table exists (for edge cases)
	if err := s.ensureMigrationsTable(ctx); err != nil {
		return false, err
	}

	var count int64
	err := s.DB.QueryRowContext(ctx, query, version).Scan(&count)
	if err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, err
	}

	return count > 0, nil
}

// recordMigration records a migration as applied with timestamp
func (s *Store) recordMigration(ctx context.Context, version string) error {
	var timestamp string
	var query string

	switch s.Dialect {
	case SQLite:
		timestamp = time.Now().UTC().Format("2006-01-02 15:04:05")
		query = `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`
	case PostgreSQL:
		timestamp = time.Now().UTC().Format(time.RFC3339)
		query = `INSERT INTO schema_migrations (version, applied_at) VALUES ($1, $2)`
	default:
		timestamp = time.Now().UTC().Format(time.RFC3339)
		query = `INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`
	}

	_, err := s.DB.ExecContext(ctx, query, version, timestamp)
	if err != nil {
		return fmt.Errorf("failed to record migration %s: %w", version, err)
	}

	return nil
}

// ensureMigrationsTable creates the schema_migrations table if it doesn't exist
func (s *Store) ensureMigrationsTable(ctx context.Context) error {
	var query string

	switch s.Dialect {
	case SQLite:
		query = `
			CREATE TABLE IF NOT EXISTS schema_migrations (
				version TEXT PRIMARY KEY,
				applied_at TEXT NOT NULL
			)
		`
	case PostgreSQL:
		query = `
			CREATE TABLE IF NOT EXISTS schema_migrations (
				version TEXT PRIMARY KEY,
				applied_at TIMESTAMPTZ NOT NULL
			)
		`
	default:
		return fmt.Errorf("unsupported dialect: %s", s.Dialect)
	}

	_, err := s.DB.ExecContext(ctx, query)
	if err != nil {
		return fmt.Errorf("failed to create schema_migrations table: %w", err)
	}

	return nil
}

// GetAppliedMigrations returns a list of applied migration versions
func (s *Store) GetAppliedMigrations(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var versions []string
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			return nil, err
		}
		versions = append(versions, version)
	}

	return versions, nil
}
