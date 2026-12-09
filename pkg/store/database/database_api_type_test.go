package database

// database_api_type_test.go — responses-api-adapter / wi-ac82df5d (T1.8):
// the models.api_type column end to end at the store layer.
//
// In-package (database_test.go / migrations_test.go precedent: the tests
// call the unexported runMigration / loadMigrationSQL and read the
// `migrations` registry directly).
//
// Sections:
//   (1) Migration 036 — registry pin (the Amendment-1 trap: the registry
//       is an ordered slice, NOT a directory scanner), DDL shape per
//       dialect (AC-SCH-2), the down-file operator note, the SQLite
//       up/down round trip, and additivity (existing rows untouched).
//   (2) Store plumbing 21 → 22 columns (AC-SCH-1) — insert/update round
//       trip, absent/empty/NULL reads, the STRICT-read matrix (the consts
//       path — the only one that catches a modelSelectColumns* omission,
//       the 503 outage path), every read path, the three dummy scans,
//       and the write-path validation mirror.
//   (3) The enumerated SQL-site budget (phase1-plan.md §B Issue-2 table):
//       TestStore_ColumnSiteCount is a go/parser AST walk pinning
//       16 grep-visible + 2 strict-read consts = 18 distinct SQL string
//       literals, every one carrying api_type, the PG INSERT embedding
//       api_type = EXCLUDED.api_type; TestStore_CoalesceInAll14SelectLiterals
//       pins coalesce(api_type, '') in all 14 SELECT literals.

import (
	"context"
	"database/sql"
	"embed"
	"path/filepath"
	"strings"
	"testing"
)

// embedFS is the type of the two package-level embedded migration
// filesystems (sqliteMigrations / postgresMigrations).
type embedFS = embed.FS

// ──────────────────────────────────────────────────────────────────────
// (1) Migration 036
// ──────────────────────────────────────────────────────────────────────

// TestMigration036_ForwardFreshDB pins that 036 (models.api_type) is IN
// THE REGISTRY (Amendment-1 trap, eighth occurrence — the migrations
// slice is an ordered list, NOT a directory scanner; the SQL files alone
// are silently inert) AND the column is present on models after a fresh
// RunMigrations. Same shape as TestMigration031_ForwardFreshDB.
func TestMigration036_ForwardFreshDB(t *testing.T) {
	store, err := newSQLiteConnectionAtPath(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	if err := store.RunMigrations(ctx); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}

	// schema_migrations must contain row 036 (the registry-append pin).
	versions, err := store.GetAppliedMigrations(ctx)
	if err != nil {
		t.Fatalf("GetAppliedMigrations: %v", err)
	}
	found := false
	for _, v := range versions {
		if v == "036" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("schema_migrations missing 036 (registry append missing) — applied versions: %v", versions)
	}

	// The column must be present, NOT NULL, with the '' default (the 021
	// shape) — absent/null/'' all mean chat_completions.
	if !columnExists(t, store.DB, "models", "api_type") {
		t.Fatal("api_type column missing from models (036 SQL not applied)")
	}
	notNull, dflt := columnShapeSQLite(t, store.DB, "models", "api_type")
	if !notNull {
		t.Error("models.api_type must be NOT NULL (the 021 house shape)")
	}
	if dflt != "''" {
		t.Errorf("models.api_type default = %q, want '' (the 021 house shape)", dflt)
	}

	// The registry entry must be the LAST slice element (runner order is
	// slice order; 036 depends on nothing after 001's models table).
	if last := migrations[len(migrations)-1]; last.version != "036" || last.name != "036_add_api_type.up" {
		t.Errorf("registry tail = {%s, %s}, want {036, 036_add_api_type.up}", last.version, last.name)
	}

	// Idempotent re-run: a second RunMigrations must not error and must
	// not re-apply (the registry skip).
	if err := store.RunMigrations(ctx); err != nil {
		t.Fatalf("second RunMigrations (idempotency): %v", err)
	}
}

// columnShapeSQLite returns (notNull, defaultText) of a column via
// PRAGMA table_info. SQLite reports a `DEFAULT ”` clause as the SQL
// text "”" (quotes included).
func columnShapeSQLite(t *testing.T, db *sql.DB, table, column string) (bool, string) {
	t.Helper()
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt interface{}
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info: %v", err)
		}
		if name != column {
			continue
		}
		dfltText := ""
		switch v := dflt.(type) {
		case nil:
		case string:
			dfltText = v
		case []byte:
			dfltText = string(v)
		default:
			t.Fatalf("table_info(%s.%s): unexpected default value type %T", table, column, dflt)
		}
		return notnull == 1, dfltText
	}
	t.Fatalf("column %s.%s not found", table, column)
	return false, ""
}

// newMigratedSQLiteStoreForAPIType opens a fully migrated SQLite test
// store (closed via t.Cleanup) — the shared fixture of the 036 tests.
func newMigratedSQLiteStoreForAPIType(t *testing.T) *Store {
	t.Helper()
	store, err := newSQLiteConnectionAtPath(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.RunMigrations(context.Background()); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	return store
}

// mustReadMigration reads an embedded migration file or fails the test
// (a missing file IS the failure under test — report it, not a panic).
func mustReadMigration(t *testing.T, fs embedFS, path string) string {
	t.Helper()
	data, err := fs.ReadFile(path)
	if err != nil {
		t.Fatalf("read embedded %s: %v (the migration file is missing from the embedded directory)", path, err)
	}
	return string(data)
}

// migrationRecorded reports whether schema_migrations carries version.
func migrationRecorded(t *testing.T, store *Store, version string) bool {
	t.Helper()
	versions, err := store.GetAppliedMigrations(context.Background())
	if err != nil {
		t.Fatalf("GetAppliedMigrations: %v", err)
	}
	for _, v := range versions {
		if v == version {
			return true
		}
	}
	return false
}

// TestMigration036_SQLite_DDL_021Form — AC-SCH-2: the SQLite up file is
// the plain 021 form (`ALTER TABLE models ADD COLUMN … TEXT NOT NULL
// DEFAULT ”;`). SQLite has NO `IF NOT EXISTS` for ADD COLUMN, so the
// statement must be byte-equal to the 021 precedent modulo the column
// name — pinned by DERIVING the expected statement from the real 021
// file instead of restating it.
func TestMigration036_SQLite_DDL_021Form(t *testing.T) {
	store := newMigratedSQLiteStoreForAPIType(t)
	defer store.Close()

	upSQL, err := store.loadMigrationSQL("036_add_api_type.up")
	if err != nil {
		t.Fatalf("loadMigrationSQL 036 up: %v", err)
	}
	executable := stripSQLLineComments(upSQL)

	if strings.Contains(executable, "IF NOT EXISTS") {
		t.Error("SQLite 036 up uses IF NOT EXISTS — SQLite's grammar has no IF NOT EXISTS for ADD COLUMN (keep the 021 form)")
	}

	stmt036 := strings.TrimSpace(executable)
	want := strings.TrimSpace(stripSQLLineComments(mustReadMigration(t, sqliteMigrations, "migrations/sqlite/021_add_secondary_upstream_model.up.sql")))
	want = strings.Replace(want, "secondary_upstream_model", "api_type", 1)
	if stmt036 != want {
		t.Errorf("SQLite 036 up is not the 021 form:\n got: %q\nwant: %q", stmt036, want)
	}
	if !strings.HasPrefix(stmt036, "ALTER TABLE models ADD COLUMN api_type TEXT NOT NULL DEFAULT ''") {
		t.Errorf("SQLite 036 up must add models.api_type TEXT NOT NULL DEFAULT '' — got %q", stmt036)
	}
	// Additive: exactly ONE statement, and it is not a backfill.
	if got := strings.Count(stmt036, ";"); got != 1 {
		t.Errorf("SQLite 036 up has %d statements, want 1 (additive column add, no backfill)", got)
	}
}

// TestMigration036_PostgresDDL_IfNotExists — AC-SCH-2 / B10: the PG up
// file is IDEMPOTENT (`ADD COLUMN IF NOT EXISTS api_type TEXT NOT NULL
// DEFAULT ”`, the 003/005 on-models house form). DDL and the
// schema_migrations record are separate non-transactional ExecContext
// calls (migrate.go runMigration) — a kill in that window leaves the
// column present but 036 unrecorded, and a non-idempotent re-run would
// crash-loop the next boot on "duplicate column name". Structural
// (file text): no PostgreSQL instance is needed.
func TestMigration036_PostgresDDL_IfNotExists(t *testing.T) {
	upSQL := mustReadMigration(t, postgresMigrations, "migrations/postgres/036_add_api_type.up.sql")
	executable := stripSQLLineComments(upSQL)
	stmt := strings.TrimSpace(executable)

	if !strings.HasPrefix(stmt, "ALTER TABLE models ADD COLUMN IF NOT EXISTS api_type TEXT NOT NULL DEFAULT ''") {
		t.Errorf("PG 036 up must be `ALTER TABLE models ADD COLUMN IF NOT EXISTS api_type TEXT NOT NULL DEFAULT ''` — got %q", stmt)
	}
	// Idempotent means RE-RUNNABLE: executing the statement twice against
	// the same table must not error. No PG instance is required to prove
	// the text carries the clause — the structural pin above is the
	// contract; this guards the clause against a later "simplification".
	if !strings.Contains(stmt, "ADD COLUMN IF NOT EXISTS api_type") {
		t.Error("PG 036 up lost IF NOT EXISTS (B10 idempotency)")
	}
	if got := strings.Count(stmt, ";"); got != 1 {
		t.Errorf("PG 036 up has %d statements, want 1 (additive column add, no backfill)", got)
	}
	// The house form is the 003/005 precedent (NOT 007, which lacks the
	// clause) — assert the same clause shape those files use.
	for _, precedent := range []string{"003_add_internal_fields.up.sql", "005_add_credentials.up.sql"} {
		p := stripSQLLineComments(mustReadMigration(t, postgresMigrations, "migrations/postgres/"+precedent))
		if !strings.Contains(p, "ALTER TABLE models ADD COLUMN IF NOT EXISTS") {
			t.Errorf("precedent %s no longer uses `ALTER TABLE models ADD COLUMN IF NOT EXISTS` — the cited house form moved; re-verify the 036 rationale", precedent)
		}
	}
}

// TestMigration036_DownFile_OperatorNote — AC-SCH-2 / S10, both
// dialects: the down file drops the column AND carries the
// schema_migrations operator note (`DELETE FROM schema_migrations WHERE
// version='036'`). The note is a COMMENT (the 031/034 precedent): the
// executable down is exactly the DROP — a hand-run down never edits the
// migration ledger implicitly, and the operator runs the DELETE between
// down and up. Without the note a hand-run down leaves the 036 row and
// the next boot silently skips the re-add (TestMigration036_SQLiteRoundTrip
// demonstrates that hazard live).
func TestMigration036_DownFile_OperatorNote(t *testing.T) {
	const note = "DELETE FROM schema_migrations WHERE version='036'"
	cases := []struct {
		dialect string
		fs      string
	}{
		{"sqlite", "migrations/sqlite/036_add_api_type.down.sql"},
		{"postgres", "migrations/postgres/036_add_api_type.down.sql"},
	}
	for _, tc := range cases {
		t.Run(tc.dialect, func(t *testing.T) {
			var raw string
			if tc.dialect == "sqlite" {
				raw = mustReadMigration(t, sqliteMigrations, tc.fs)
			} else {
				raw = mustReadMigration(t, postgresMigrations, tc.fs)
			}
			if !strings.Contains(raw, note) {
				t.Errorf("%s down file lacks the operator note `%s` — a hand-run down leaves the 036 row and the next boot silently skips the re-add", tc.dialect, note)
			}
			executable := stripSQLLineComments(raw)
			if strings.Contains(executable, "DELETE FROM schema_migrations") {
				t.Errorf("%s down file EXECUTES the schema_migrations DELETE — the house form (031/034) carries it as an operator note only", tc.dialect)
			}
			if !strings.Contains(executable, "ALTER TABLE models DROP COLUMN api_type;") {
				t.Errorf("%s down file lacks `ALTER TABLE models DROP COLUMN api_type;`", tc.dialect)
			}
			if strings.Contains(executable, "IF EXISTS") {
				t.Errorf("%s down file uses DROP COLUMN IF EXISTS — keep the plain 030/031 form for shape consistency", tc.dialect)
			}
		})
	}
}

// TestMigration036_SQLiteRoundTrip — up → column present + registry row
// recorded → down (verbatim, the house loadMigrationSQL + ExecContext
// shape of TestMigration035_DownDropsTable) → column gone. Then the
// hazard the operator note exists for, demonstrated live: while the 036
// row remains, RunMigrations does NOT re-add the column; after the
// operator-note DELETE, RunMigrations re-applies 036.
func TestMigration036_SQLiteRoundTrip(t *testing.T) {
	store, err := newSQLiteConnectionAtPath(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer store.Close()
	ctx := context.Background()

	// ── UP ──
	if err := store.RunMigrations(ctx); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	if !columnExists(t, store.DB, "models", "api_type") {
		t.Fatal("precondition: api_type present after up")
	}
	if !migrationRecorded(t, store, "036") {
		t.Fatal("precondition: schema_migrations row 036 recorded after up")
	}

	// ── DOWN (verbatim) ──
	downSQL, err := store.loadMigrationSQL("036_add_api_type.down")
	if err != nil {
		t.Fatalf("loadMigrationSQL down: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx, downSQL); err != nil {
		t.Fatalf("exec 036 down: %v", err)
	}
	if columnExists(t, store.DB, "models", "api_type") {
		t.Fatal("api_type still present after the down migration (the rollback is not the inverse of the additive up)")
	}

	// The down file does not touch the ledger (comment-form note).
	if !migrationRecorded(t, store, "036") {
		t.Fatal("precondition: the 036 ledger row survives a verbatim down (the note is comment-form)")
	}

	// ── HAZARD: the ledger row still says "applied" ⇒ the runner skips ──
	if err := store.RunMigrations(ctx); err != nil {
		t.Fatalf("RunMigrations after down (hazard leg): %v", err)
	}
	if columnExists(t, store.DB, "models", "api_type") {
		t.Fatal("hazard leg: RunMigrations re-added api_type while the 036 ledger row was present — runner semantics changed; re-verify the operator note")
	}
	// A 22-column SELECT against this schema is exactly the outage the
	// note prevents: the column is gone while the image expects it.
	if err := store.DB.QueryRowContext(ctx, "SELECT coalesce(api_type, '') FROM models LIMIT 1").Scan(new(string)); err == nil {
		t.Fatal("hazard leg: SELECT api_type unexpectedly succeeded on a schema without the column")
	}

	// ── OPERATOR NOTE → re-apply ──
	if _, err := store.DB.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version='036'"); err != nil {
		t.Fatalf("operator note DELETE: %v", err)
	}
	if err := store.RunMigrations(ctx); err != nil {
		t.Fatalf("RunMigrations after the operator note: %v", err)
	}
	if !columnExists(t, store.DB, "models", "api_type") {
		t.Fatal("api_type not re-added after the operator note + RunMigrations")
	}
	if !migrationRecorded(t, store, "036") {
		t.Fatal("schema_migrations row 036 not re-recorded")
	}
}

// TestMigration036_Additive_ExistingRowsDefaultEmpty — the column lands
// with ” on every PRE-EXISTING row (no backfill, rows untouched): a
// pre-036 schema is seeded with a model row, 036 runs, and the row reads
// ” — which NormalizeAPIType resolves to chat_completions (A2-2).
func TestMigration036_Additive_ExistingRowsDefaultEmpty(t *testing.T) {
	store, err := newSQLiteConnectionAtPath(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer store.Close()
	ctx := context.Background()

	// Bring the schema to pre-036 (explicit per-version skip — the
	// house style; never `len(migrations)-N` arithmetic).
	if err := store.ensureMigrationsTable(ctx); err != nil {
		t.Fatalf("ensureMigrationsTable: %v", err)
	}
	for _, m := range migrations {
		if m.version == "036" {
			continue
		}
		if err := store.runMigration(ctx, m); err != nil {
			t.Fatalf("migration %s: %v", m.version, err)
		}
	}
	if columnExists(t, store.DB, "models", "api_type") {
		t.Fatal("precondition: api_type exists before 036 — the fixture DB is not pre-036")
	}

	// A legacy row (the 021-era column list — no api_type).
	if _, err := store.DB.ExecContext(ctx,
		`INSERT INTO models (id, name, enabled, fallback_chain_json, truncate_params_json, internal, credentials_json, credential_id, internal_base_url, internal_model)
		 VALUES ('legacy-row', 'Legacy Row', 1, '[]', '[]', 1, '[]', '', '', 'glm-5.0')`); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}

	if err := store.runMigration(ctx, migrationByVersion(t, "036")); err != nil {
		t.Fatalf("runMigration 036: %v", err)
	}

	var got string
	if err := store.DB.QueryRowContext(ctx, "SELECT api_type FROM models WHERE id = 'legacy-row'").Scan(&got); err != nil {
		t.Fatalf("select api_type from the legacy row: %v", err)
	}
	if got != "" {
		t.Errorf("legacy row api_type = %q, want '' (additive: no backfill, existing rows untouched)", got)
	}
	// The rest of the row is byte-identical (the migration only ADDs a column).
	var name, internalModel string
	if err := store.DB.QueryRowContext(ctx, "SELECT name, internal_model FROM models WHERE id = 'legacy-row'").Scan(&name, &internalModel); err != nil {
		t.Fatalf("select legacy row: %v", err)
	}
	if name != "Legacy Row" || internalModel != "glm-5.0" {
		t.Errorf("legacy row was rewritten by 036: name=%q internal_model=%q", name, internalModel)
	}
}
