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
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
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

	// 036 must be IN the registry (the Amendment-1 append is what
	// activates the SQL — an unappended file is silently inert). The
	// registry TAIL is now 037 (credential_groups.member_shares_json —
	// the credential-group internal shares commission, 2026-12-13);
	// each append moves the tail by house design (runner order is
	// slice order), so the tail pin asserts the CURRENT last entry and
	// 036's presence is asserted separately below.
	if last := migrations[len(migrations)-1]; last.version != "037" || last.name != "037_add_credential_group_member_shares.up" {
		t.Errorf("registry tail = {%s, %s}, want {037, 037_add_credential_group_member_shares.up}", last.version, last.name)
	}
	found036 := false
	for _, m := range migrations {
		if m.version == "036" && m.name == "036_add_api_type.up" {
			found036 = true
			break
		}
	}
	if !found036 {
		t.Error("registry lost the 036 entry — a later append removed it (registry appends never renumber)")
	}

	// Idempotent re-run: a second RunMigrations must not error and must
	// not re-apply (the registry skip).
	if err := store.RunMigrations(ctx); err != nil {
		t.Fatalf("second RunMigrations (idempotency): %v", err)
	}
}

// columnShapeSQLite returns (notNull, defaultText) of a column via
// PRAGMA table_info. SQLite reports a DEFAULT empty-string clause as
// the SQL text two single quotes (the quotes are part of the text).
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
// DEFAULT <empty>;`). SQLite has NO `IF NOT EXISTS` for ADD COLUMN, so the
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
// DEFAULT <empty>` clause, the 003/005 on-models house form). DDL and the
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
// EMPTY on every PRE-EXISTING row (no backfill, rows untouched): a
// pre-036 schema is seeded with a model row, 036 runs, and the row reads
// the empty string — which NormalizeAPIType resolves to chat_completions
// (A2-2).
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

// ──────────────────────────────────────────────────────────────────────
// (3) The enumerated SQL-site budget — AST walk
// ──────────────────────────────────────────────────────────────────────

// apiTypeGrepPattern is the plan's deterministic counting grep
// (phase1-plan.md §B Issue 2): `grep -n "FROM models\|INTO models\|UPDATE models SET"`.
var apiTypeGrepPattern = regexp.MustCompile(`FROM models|INTO models|UPDATE models SET`)

// apiTypeSite is one SQL string literal that touches the models table.
// isConst marks the two strict-read column-list consts (pure column
// lists — no SELECT keyword, no FROM — so they are classified as
// SELECT-class by flag rather than by prefix).
type apiTypeSite struct {
	file    string
	line    int
	text    string
	isConst bool
}

// apiTypeSites is the AST census of the models-table SQL literals in the
// NON-TEST Go sources of this package directory.
type apiTypeSites struct {
	// literals is every string literal matching the grep, in source order.
	literals []apiTypeSite
	// excluded is the subset falling in one of the three known
	// non-site classes (content-matched, see apiTypeExclusions).
	excluded []apiTypeSite
	// consts maps the two strict-read const identifiers to their values.
	consts map[string]string
	// files lists every non-test .go file walked.
	files []string
}

// apiTypeExclusions are the EXACT contents of the three known non-site
// classes (phase1-plan.md §B B7b) — matched by content, never by
// "doesn't contain api_type":
//
//   - the two DeleteModel literals in querybuilder.go;
//   - the two group-claim 2-column SELECTs in store.go (rebuildClaimsLocked);
//   - the two modelSelectQuery composer tails in store.go — these are
//     matched by content AND by context: each must sit inside a
//     `"SELECT " + <modelSelectColumns*> + …` concatenation chain that
//     references the strict-read const by identifier.
var apiTypeExclusions = map[string]string{
	"DELETE FROM models WHERE id = $1": "querybuilder.go DeleteModel (PG)",
	"DELETE FROM models WHERE id = ?":  "querybuilder.go DeleteModel (SQLite)",
	"SELECT coalesce(shadow_model_id, ''), id FROM models WHERE kind = 'group' AND enabled = 1":    "store.go rebuildClaimsLocked (SQLite)",
	"SELECT coalesce(shadow_model_id, ''), id FROM models WHERE kind = 'group' AND enabled = true": "store.go rebuildClaimsLocked (PG)",
	"\n\t\t\tFROM models WHERE ": "store.go modelSelectQuery composer (PG)",
	"\n\t\tFROM models WHERE ":   "store.go modelSelectQuery composer (SQLite)",
}

// apiTypeComposerConsts maps a composer tail to the strict-read const
// identifier its concatenation chain must reference.
var apiTypeComposerConsts = map[string]string{
	"\n\t\t\tFROM models WHERE ": "modelSelectColumnsPG",
	"\n\t\tFROM models WHERE ":   "modelSelectColumnsSQLite",
}

// collectAPITypeSites walks every non-test .go file directly in the
// package directory with go/parser and collects (a) string literals
// matching the counting grep and (b) the two strict-read const values,
// keyed by identifier. Comments are not literals, so the two prose
// mentions elsewhere in the repo never enter the census (and the walk is
// scoped to this directory anyway).
func collectAPITypeSites(t *testing.T) apiTypeSites {
	t.Helper()
	out := apiTypeSites{consts: map[string]string{}}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir(.): %v", err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		out.files = append(out.files, name)
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}

		// (b) strict-read consts by identifier.
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, ident := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					if ident.Name != "modelSelectColumnsPG" && ident.Name != "modelSelectColumnsSQLite" {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						t.Fatalf("%s: const %s is not a string literal — the census cannot read it", name, ident.Name)
					}
					val, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatalf("%s: unquote %s: %v", name, ident.Name, err)
					}
					out.consts[ident.Name] = val
				}
			}
		}

		// Composer chains: every ADD chain that references a strict-read
		// const identifier (the modelSelectQuery composers).
		type chain struct {
			start, end token.Pos
			idents     map[string]bool
		}
		var chains []chain
		ast.Inspect(f, func(n ast.Node) bool {
			be, ok := n.(*ast.BinaryExpr)
			if !ok || be.Op != token.ADD {
				return true
			}
			c := chain{start: be.Pos(), end: be.End(), idents: map[string]bool{}}
			ast.Inspect(be, func(m ast.Node) bool {
				if _, isCall := m.(*ast.CallExpr); isCall {
					return false
				}
				if id, ok := m.(*ast.Ident); ok {
					c.idents[id.Name] = true
				}
				return true
			})
			chains = append(chains, c)
			return true
		})
		inChainWith := func(pos token.Pos, ident string) bool {
			for _, c := range chains {
				if c.start <= pos && pos < c.end && c.idents[ident] {
					return true
				}
			}
			return false
		}

		// (a) literals matching the counting grep.
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			val, err := strconv.Unquote(lit.Value)
			if err != nil || !apiTypeGrepPattern.MatchString(val) {
				return true
			}
			site := apiTypeSite{file: name, line: fset.Position(lit.Pos()).Line, text: val}
			out.literals = append(out.literals, site)
			_, isExcluded := apiTypeExclusions[val]
			if isExcluded {
				// The composer tails are excluded by content AND context.
				if constIdent, isComposer := apiTypeComposerConsts[val]; isComposer && !inChainWith(lit.Pos(), constIdent) {
					t.Fatalf("%s:%d: literal %q matches the composer tail by content but does not sit in a concatenation chain referencing %s — it is a NEW site, not the known composer", site.file, site.line, val, constIdent)
				}
				out.excluded = append(out.excluded, site)
			}
			return true
		})
	}
	sort.Strings(out.files)
	return out
}

// apiTypeDescribe renders the site census as the plan's numbered table
// (for the failure message and the run log).
func apiTypeDescribe(sites []apiTypeSite) string {
	var b strings.Builder
	for i, s := range sites {
		oneLine := strings.Join(strings.Fields(s.text), " ")
		if len(oneLine) > 70 {
			oneLine = oneLine[:70] + "…"
		}
		fmt.Fprintf(&b, "\n  #%d %s:%d  %s", i+1, s.file, s.line, oneLine)
	}
	return b.String()
}

// TestStore_ColumnSiteCount — AC-SCH-1, authored FROM the phase1-plan.md
// §B Issue-2 enumerated table. Deterministic counting method:
//
//	grep -n "FROM models|INTO models|UPDATE models SET" over non-test files
//	  → 22 matching literals
//	− 6 exclusions (2 DELETE literals, 2 group-claim 2-column SELECTs,
//	  the 2 modelSelectQuery composer strings)      = 16 grep-visible
//	+ 2 strict-read consts (modelSelectColumnsPG / SQLite — pure
//	  column-list strings, invisible to the grep)   = 18 sites
//
// Asserts: grep-visible == 16, consts == 2, total == 18; every one of the
// 18 contains `api_type`; the PG INSERT (literal #15) contains
// `api_type = EXCLUDED.api_type` (and it is the ONLY literal that does);
// no other non-test file in pkg/store/database contributes a matching
// literal. The per-file split pins the enumeration: querybuilder.go
// 8 SELECT + 4 write, store.go 4 inline SELECT + the 6 exclusions.
//
// If a genuine 19th site ever appears this test fails on the count —
// widen the budget ONLY together with the plumbing (scan +1, binds +1).
func TestStore_ColumnSiteCount(t *testing.T) {
	census := collectAPITypeSites(t)

	// Non-test files walked (the census must see BOTH carrier files).
	sawQB, sawStore := false, false
	for _, f := range census.files {
		if f == "querybuilder.go" {
			sawQB = true
		}
		if f == "store.go" {
			sawStore = true
		}
	}
	if !sawQB || !sawStore {
		t.Fatalf("census did not walk querybuilder.go/store.go — walked %v", census.files)
	}

	// ── exclusions: exactly the six known non-sites, each once ──
	if len(census.excluded) != len(apiTypeExclusions) {
		t.Errorf("excluded literals = %d, want %d:%s", len(census.excluded), len(apiTypeExclusions), apiTypeDescribe(census.excluded))
	}
	seenExcl := map[string]int{}
	for _, s := range census.excluded {
		seenExcl[s.text]++
	}
	for text, label := range apiTypeExclusions {
		if seenExcl[text] != 1 {
			t.Errorf("known non-site %q (%s) matched %d times, want exactly once", text, label, seenExcl[text])
		}
	}

	// ── grep-visible sites = matching literals − exclusions ──
	visible := make([]apiTypeSite, 0, len(census.literals))
	for _, s := range census.literals {
		if _, excl := apiTypeExclusions[s.text]; !excl {
			visible = append(visible, s)
		}
	}
	if len(census.literals) != len(apiTypeExclusions)+16 {
		t.Errorf("grep-visible matching literals (before exclusions) = %d, want %d (16 sites + 6 exclusions)", len(census.literals), len(apiTypeExclusions)+6)
	}
	if len(visible) != 16 {
		t.Errorf("grep-visible sites = %d, want 16:%s", len(visible), apiTypeDescribe(visible))
	}

	// ── strict-read consts ──
	if len(census.consts) != 2 {
		t.Errorf("strict-read consts found = %d (%v), want 2 (modelSelectColumnsPG + modelSelectColumnsSQLite)", len(census.consts), keysOf(census.consts))
	}

	// ── per-file distribution (the §B table) ──
	perFile := map[string]int{}
	for _, s := range visible {
		perFile[s.file]++
	}
	if perFile["querybuilder.go"] != 12 {
		t.Errorf("querybuilder.go grep-visible sites = %d, want 12 (8 SELECT + 4 write)", perFile["querybuilder.go"])
	}
	if perFile["store.go"] != 4 {
		t.Errorf("store.go grep-visible sites = %d, want 4 (getModelRowByID ×2 + GetModelByName ×2 inline SELECTs)", perFile["store.go"])
	}
	for f, n := range perFile {
		if f != "querybuilder.go" && f != "store.go" && n != 0 {
			t.Errorf("non-test file %s contributes %d models-table SQL literal(s) — a new site outside the enumerated budget:%s", f, n, apiTypeDescribe(visible))
		}
	}

	// ── total budget: 16 + 2 = 18 ──
	all := make([]apiTypeSite, 0, 18)
	for _, s := range visible {
		all = append(all, s)
	}
	constOrder := []string{"modelSelectColumnsPG", "modelSelectColumnsSQLite"}
	for _, ident := range constOrder {
		val, ok := census.consts[ident]
		if !ok {
			continue
		}
		all = append(all, apiTypeSite{file: "store.go const " + ident, text: val, isConst: true})
	}
	if len(all) != 18 {
		t.Errorf("total sites = %d, want 18 (16 grep-visible + 2 strict-read consts):%s", len(all), apiTypeDescribe(all))
	}

	// ── every site carries api_type ──
	for _, s := range all {
		if !strings.Contains(s.text, "api_type") {
			t.Errorf("site without api_type: %s:%d %q", s.file, s.line, strings.Join(strings.Fields(s.text), " "))
		}
	}

	// ── the PG INSERT (literal #15) embeds the EXCLUDED set entry ──
	excludedSetCount := 0
	pgInsertFound := false
	for _, s := range visible {
		if strings.Contains(s.text, "api_type = EXCLUDED.api_type") {
			excludedSetCount++
		}
		if s.file == "querybuilder.go" && strings.HasPrefix(s.text, "INSERT INTO models (") && strings.Contains(s.text, "ON CONFLICT (id) DO UPDATE SET") {
			pgInsertFound = true
			if !strings.Contains(s.text, "api_type = EXCLUDED.api_type") {
				t.Errorf("PG INSERT literal (plan site #15) lacks `api_type = EXCLUDED.api_type` in its SET list — a conflicting re-insert would drop the stored api_type")
			}
			// Column list AND value list both grew (the SET entry alone
			// would reference a column the INSERT never writes).
			if !strings.Contains(s.text, "shadow_model_id, api_type)") {
				t.Errorf("PG INSERT literal does not list api_type after shadow_model_id in its column list")
			}
		}
	}
	if !pgInsertFound {
		t.Error("PG INSERT literal (plan site #15) not found in querybuilder.go")
	}
	if excludedSetCount != 1 {
		t.Errorf("literals containing `api_type = EXCLUDED.api_type` = %d, want exactly 1 (inside the PG INSERT literal — NOT a separate site)", excludedSetCount)
	}

	// ── 14 SELECT + 4 write ──
	selects, writes := 0, 0
	for _, s := range all {
		head := strings.TrimSpace(s.text)
		switch {
		case s.isConst, strings.HasPrefix(head, "SELECT"):
			selects++
		case strings.HasPrefix(head, "INSERT"), strings.HasPrefix(head, "UPDATE"):
			writes++
		default:
			t.Errorf("site %s:%d is neither SELECT nor INSERT/UPDATE: %q", s.file, s.line, head[:min(len(head), 40)])
		}
	}
	if selects != 14 || writes != 4 {
		t.Errorf("site mix = %d SELECT + %d write, want 14 + 4", selects, writes)
	}

	t.Logf("api_type SQL-site census: %d grep-visible + %d consts = %d (%d SELECT + %d write); exclusions = %d%s",
		len(visible), len(census.consts), len(all), selects, writes, len(census.excluded), apiTypeDescribe(all))
}

// TestStore_CoalesceInAll14SelectLiterals — AC-SCH-2: every one of the
// 14 SELECT column-list literals wraps the column as
// the empty-string coalesce of api_type (the house style for every string column,
// and the defensive read for a nullable hand-run column shape). The 4
// write literals are the complement (exactly 18 − 14).
func TestStore_CoalesceInAll14SelectLiterals(t *testing.T) {
	census := collectAPITypeSites(t)
	const coalesce = "coalesce(api_type, '')"

	selects := 0
	for _, s := range census.literals {
		if _, excl := apiTypeExclusions[s.text]; excl {
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(s.text), "SELECT") {
			continue
		}
		selects++
		if !strings.Contains(s.text, coalesce) {
			t.Errorf("SELECT literal %s:%d lacks `%s`:%s", s.file, s.line, coalesce, apiTypeDescribe([]apiTypeSite{s}))
		}
	}
	for _, ident := range []string{"modelSelectColumnsPG", "modelSelectColumnsSQLite"} {
		val, ok := census.consts[ident]
		if !ok {
			t.Fatalf("strict-read const %s not found", ident)
		}
		selects++
		if !strings.Contains(val, coalesce) {
			t.Errorf("strict-read const %s (the OUTAGE path — GetModelStrict / GetModelByNameStrict) lacks `%s`", ident, coalesce)
		}
	}
	if selects != 14 {
		t.Errorf("SELECT literals seen = %d, want 14", selects)
	}
}

// keysOf renders a map's keys (sorted) for failure messages.
func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ──────────────────────────────────────────────────────────────────────
// (2) Store plumbing 21 → 22 columns
// ──────────────────────────────────────────────────────────────────────

// apiTypeStoreManager opens a migrated SQLite store + ModelsManager and
// seeds the openai credential the fixtures reference (closed via
// t.Cleanup). Returns the manager and the raw store (for column-level
// assertions that bypass the manager).
func apiTypeStoreManager(t *testing.T) (*ModelsManager, *Store) {
	t.Helper()
	store := newMigratedSQLiteStoreForAPIType(t)
	mgr, err := NewModelsManager(store, nil)
	if err != nil {
		t.Fatalf("NewModelsManager: %v", err)
	}
	t.Cleanup(mgr.Close)
	if err := mgr.AddCredential(models.CredentialConfig{
		ID: "api-type-cred", Provider: "openai", APIKey: "k",
	}); err != nil {
		t.Fatalf("AddCredential: %v", err)
	}
	return mgr, store
}

// apiTypeModel builds a valid internal chat row carrying the api_type
// under test; Name is derived so the by-name reads can find it.
func apiTypeModel(id, apiType, secondary string) models.ModelConfig {
	return models.ModelConfig{
		ID:                     id,
		Name:                   id + "-name",
		Enabled:                true,
		Internal:               true,
		Credentials:            models.TestRefs("api-type-cred"),
		InternalModel:          "glm-5.0",
		SecondaryUpstreamModel: secondary,
		APIType:                apiType,
		TruncateParams:         []string{"max_completion_tokens", "store"},
		FallbackChain:          []string{id + "-fallback"},
	}
}

// rawAPITypeColumn reads the raw column value (NULL ⇒ "<NULL>") straight
// off the table — the store must never normalize what it persisted.
func rawAPITypeColumn(t *testing.T, store *Store, id string) string {
	t.Helper()
	var raw sql.NullString
	if err := store.DB.QueryRow("SELECT api_type FROM models WHERE id = ?", id).Scan(&raw); err != nil {
		t.Fatalf("select raw api_type for %s: %v", id, err)
	}
	if !raw.Valid {
		return "<NULL>"
	}
	return raw.String
}

// assertAPITypeAllReadPaths drives EVERY model read path (the 6 scan
// lists: scanModelsContext via the list reads, getModelRowByID,
// GetModelByName, getModelStrict, GetTruncateParams, GetFallbackChain)
// and asserts the row's api_type reads back as want — RAW, never
// normalized. GetTruncateParams / GetFallbackChain return derived
// values, so their 22-column scan is proven by the derived value coming
// back non-empty (a scan/SELECT column mismatch makes both return nil).
func assertAPITypeAllReadPaths(t *testing.T, mgr *ModelsManager, row models.ModelConfig, want string) {
	t.Helper()
	ctx := context.Background()
	id, name := row.ID, row.Name

	readOne := func(label string, m *models.ModelConfig) {
		t.Helper()
		if m == nil {
			t.Errorf("%s: returned nil for %s (a scan mismatch surfaces here as not-found)", label, id)
			return
		}
		if m.APIType != want {
			t.Errorf("%s: APIType = %q, want %q (raw)", label, m.APIType, want)
		}
	}
	findIn := func(label string, list []models.ModelConfig) *models.ModelConfig {
		t.Helper()
		for i := range list {
			if list[i].ID == id {
				return &list[i]
			}
		}
		t.Errorf("%s: %s missing from the list", label, id)
		return nil
	}

	// Non-strict reads (silent-nil on error — a mismatch reads as nil).
	readOne("GetModel", mgr.GetModel(id))
	readOne("GetModelNative", mgr.GetModelNative(id))
	readOne("GetModelByName", mgr.GetModelByName(name))
	readOne("GetModels", findIn("GetModels", mgr.GetModels()))
	readOne("GetEnabledModels", findIn("GetEnabledModels", mgr.GetEnabledModels()))

	// Strict reads (error-propagating — the cache decorator's fill path;
	// a consts omission surfaces HERE as "expected 22 destination
	// arguments in Scan, not 21" → markUnhealthy → 503 in production).
	if m, err := mgr.GetModelStrict(ctx, id); err != nil {
		t.Errorf("GetModelStrict(%s): %v", id, err)
	} else {
		readOne("GetModelStrict", m)
	}
	if m, err := mgr.GetModelByNameStrict(ctx, name); err != nil {
		t.Errorf("GetModelByNameStrict(%s): %v", name, err)
	} else {
		readOne("GetModelByNameStrict", m)
	}
	if list, err := mgr.GetModelsStrict(ctx); err != nil {
		t.Errorf("GetModelsStrict: %v", err)
	} else {
		readOne("GetModelsStrict", findIn("GetModelsStrict", list))
	}
	if list, err := mgr.GetEnabledModelsStrict(ctx); err != nil {
		t.Errorf("GetEnabledModelsStrict: %v", err)
	} else {
		readOne("GetEnabledModelsStrict", findIn("GetEnabledModelsStrict", list))
	}

	// The two derived-value scans of the full row (scan lists #5 and #6).
	if got := mgr.GetTruncateParams(id); len(got) != 2 || got[0] != "max_completion_tokens" {
		t.Errorf("GetTruncateParams(%s) = %v, want the 2 seeded params — the 22-column scan of GetTruncateParams is broken (it swallows the error and returns nil)", id, got)
	}
	if got := mgr.GetFallbackChain(id); len(got) != 2 || got[0] != id || got[1] != id+"-fallback" {
		t.Errorf("GetFallbackChain(%s) = %v, want [id, seeded fallback] — the 22-column scan of GetFallbackChain is broken", id, got)
	}
}

// TestStore_APIType_InsertUpdateRoundTrip — A2-3: the flag persists per
// row through AddModel and UpdateModel, read back RAW on every read
// path, in both directions (responses → chat_completions → empty →
// responses again).
func TestStore_APIType_InsertUpdateRoundTrip(t *testing.T) {
	mgr, store := apiTypeStoreManager(t)

	row := apiTypeModel("api-type-rt", models.APITypeResponses, "glm-4-flash")
	if err := mgr.AddModel(row); err != nil {
		t.Fatalf("AddModel(api_type=responses): %v", err)
	}
	if raw := rawAPITypeColumn(t, store, row.ID); raw != models.APITypeResponses {
		t.Errorf("raw column after INSERT = %q, want %q", raw, models.APITypeResponses)
	}
	assertAPITypeAllReadPaths(t, mgr, row, models.APITypeResponses)

	for _, next := range []string{models.APITypeChatCompletions, "", models.APITypeResponses} {
		row.APIType = next
		if err := mgr.UpdateModel(row.ID, row); err != nil {
			t.Fatalf("UpdateModel(api_type=%q): %v", next, err)
		}
		if raw := rawAPITypeColumn(t, store, row.ID); raw != next {
			t.Errorf("raw column after UPDATE = %q, want %q", raw, next)
		}
		assertAPITypeAllReadPaths(t, mgr, row, next)
	}

	// Anti-crosstalk: a SECOND row written while the first holds
	// "responses" keeps its own value (the flag is per row, not global).
	other := apiTypeModel("api-type-rt-other", models.APITypeChatCompletions, "")
	if err := mgr.AddModel(other); err != nil {
		t.Fatalf("AddModel(second row): %v", err)
	}
	assertAPITypeAllReadPaths(t, mgr, row, models.APITypeResponses)
	assertAPITypeAllReadPaths(t, mgr, other, models.APITypeChatCompletions)
}

// TestStore_APIType_EmptyReadsAsChatCompletions — A2-2: an EMPTY stored
// value reads back as "" on every path (no rewrite on read — the raw
// column stays "") and resolves to chat_completions through the serve
// reader.
func TestStore_APIType_EmptyReadsAsChatCompletions(t *testing.T) {
	mgr, store := apiTypeStoreManager(t)

	row := apiTypeModel("api-type-empty", "", "glm-4-flash")
	if err := mgr.AddModel(row); err != nil {
		t.Fatalf("AddModel(api_type empty): %v", err)
	}
	if raw := rawAPITypeColumn(t, store, row.ID); raw != "" {
		t.Errorf("raw column = %q, want the empty string (the 036 DEFAULT)", raw)
	}
	assertAPITypeAllReadPaths(t, mgr, row, "")

	m := mgr.GetModel(row.ID)
	if got := models.NormalizeAPIType(m.APIType); got != models.APITypeChatCompletions {
		t.Errorf("NormalizeAPIType(empty row) = %q, want %q", got, models.APITypeChatCompletions)
	}
	// No rewrite on read: reading did not persist "chat_completions".
	if raw := rawAPITypeColumn(t, store, row.ID); raw != "" {
		t.Errorf("a read rewrote the stored value to %q — reads must never normalize the row", raw)
	}
}

// TestStore_APIType_NullReadsAsChatCompletions — A2-2, the NULL leg.
//
// HOW THE NULL IS PRODUCED: the production column is `TEXT NOT NULL
// DEFAULT <empty string>` (migration 036), so a NULL cannot exist by construction on
// a migrated database. The nullable shape is nevertheless a real
// possibility — a hand-run DDL or a pre-release dev schema that added the
// column as plain `TEXT` (the 031 style) — so the fixture BUILDS that
// shape: the schema is brought to pre-036 (migrations ≤ 035, explicit
// per-version skip), the column is added NULLABLE by hand, and a row is
// inserted with an explicit NULL. The read must then yield "" (the
// coalesce(api_type, <empty string>) in all 14 SELECT literals) and serve
// chat_completions — never an error, never a garbage protocol.
func TestStore_APIType_NullReadsAsChatCompletions(t *testing.T) {
	store, err := newSQLiteConnectionAtPath(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := context.Background()

	// Pre-036 schema (the house explicit per-version skip).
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
	// The nullable hand-run shape (NOT the 036 NOT NULL shape).
	if _, err := store.DB.ExecContext(ctx, "ALTER TABLE models ADD COLUMN api_type TEXT"); err != nil {
		t.Fatalf("add nullable api_type: %v", err)
	}
	if _, err := store.DB.ExecContext(ctx,
		`INSERT INTO models (id, name, enabled, fallback_chain_json, truncate_params_json, internal, credentials_json, credential_id, internal_base_url, internal_model, api_type)
		 VALUES ('api-type-null', 'api-type-null-name', 1, '[]', '[]', 1, '[]', '', '', 'glm-5.0', NULL)`); err != nil {
		t.Fatalf("seed NULL row: %v", err)
	}

	// Precondition: the raw value really IS NULL.
	var isNull bool
	if err := store.DB.QueryRow("SELECT api_type IS NULL FROM models WHERE id = 'api-type-null'").Scan(&isNull); err != nil {
		t.Fatalf("NULL precondition: %v", err)
	}
	if !isNull {
		t.Fatal("precondition: the fixture row's api_type is not NULL")
	}

	mgr, err := NewModelsManager(store, nil)
	if err != nil {
		t.Fatalf("NewModelsManager: %v", err)
	}
	t.Cleanup(mgr.Close)

	// Every read path coalesces NULL to '' (the derived-value scans are
	// driven too — the seeded row has neither params nor chain, so they
	// are asserted through the strict list reads below instead).
	row := models.ModelConfig{ID: "api-type-null", Name: "api-type-null-name"}
	assertAPITypeNullableReads(t, mgr, row)
	if got := models.NormalizeAPIType(mgr.GetModel(row.ID).APIType); got != models.APITypeChatCompletions {
		t.Errorf("NormalizeAPIType(NULL row) = %q, want %q", got, models.APITypeChatCompletions)
	}
	// The NULL survives the read (no rewrite on read).
	if err := store.DB.QueryRow("SELECT api_type IS NULL FROM models WHERE id = 'api-type-null'").Scan(&isNull); err != nil || !isNull {
		t.Errorf("a read rewrote the NULL (isNull=%v, err=%v)", isNull, err)
	}
}

// assertAPITypeNullableReads is the NULL fixture's read sweep (the
// apiTypeStoreManager fixtures carry params/chain; this row does not,
// so the two derived scans are asserted only for "no error path").
func assertAPITypeNullableReads(t *testing.T, mgr *ModelsManager, row models.ModelConfig) {
	t.Helper()
	ctx := context.Background()
	for _, tc := range []struct {
		label string
		read  func() *models.ModelConfig
	}{
		{"GetModel", func() *models.ModelConfig { return mgr.GetModel(row.ID) }},
		{"GetModelNative", func() *models.ModelConfig { return mgr.GetModelNative(row.ID) }},
		{"GetModelByName", func() *models.ModelConfig { return mgr.GetModelByName(row.Name) }},
	} {
		m := tc.read()
		if m == nil {
			t.Errorf("%s: nil for the NULL row (the coalesce must turn NULL into '')", tc.label)
			continue
		}
		if m.APIType != "" {
			t.Errorf("%s: APIType = %q, want the empty string for a NULL column", tc.label, m.APIType)
		}
	}
	strict, err := mgr.GetModelStrict(ctx, row.ID)
	if err != nil || strict == nil || strict.APIType != "" {
		t.Errorf("GetModelStrict(NULL row) = (%v, %v), want api_type ''", strict, err)
	}
	byName, err := mgr.GetModelByNameStrict(ctx, row.Name)
	if err != nil || byName == nil || byName.APIType != "" {
		t.Errorf("GetModelByNameStrict(NULL row) = (%v, %v), want api_type ''", byName, err)
	}
	for label, list := range map[string][]models.ModelConfig{"GetModels": mgr.GetModels(), "GetEnabledModels": mgr.GetEnabledModels()} {
		for i := range list {
			if list[i].ID == row.ID && list[i].APIType != "" {
				t.Errorf("%s: APIType = %q, want ''", label, list[i].APIType)
			}
		}
	}
	for label, fn := range map[string]func(context.Context) ([]models.ModelConfig, error){"GetModelsStrict": mgr.GetModelsStrict, "GetEnabledModelsStrict": mgr.GetEnabledModelsStrict} {
		list, err := fn(ctx)
		if err != nil {
			t.Errorf("%s: %v", label, err)
			continue
		}
		for i := range list {
			if list[i].ID == row.ID && list[i].APIType != "" {
				t.Errorf("%s: APIType = %q, want ''", label, list[i].APIType)
			}
		}
	}
}

// TestStore_APIType_StrictReadMatrix — the OUTAGE path. The strict
// single-row reads (GetModelStrict / GetModelByNameStrict) are fed by
// the modelSelectColumnsPG/SQLite consts; a scan-at-22 / SELECT-at-21
// mismatch surfaces as "sql: expected 21 destination arguments in Scan,
// not 22" → the cache decorator's markUnhealthy → 503
// config_store_unavailable on every model-dependent request. The matrix
// runs every accepted value (and the raw passthrough of a hand-written
// unknown value) through BOTH strict reads.
//
// Non-vacuity: temporarily dropping api_type from modelSelectColumnsSQLite
// makes this test RED with exactly that scan error.
func TestStore_APIType_StrictReadMatrix(t *testing.T) {
	mgr, store := apiTypeStoreManager(t)
	ctx := context.Background()

	values := []string{models.APITypeResponses, models.APITypeChatCompletions, ""}
	for i, v := range values {
		row := apiTypeModel("api-type-strict-"+strconv.Itoa(i), v, "glm-4-flash")
		if err := mgr.AddModel(row); err != nil {
			t.Fatalf("AddModel(api_type=%q): %v", v, err)
		}
		strict, err := mgr.GetModelStrict(ctx, row.ID)
		if err != nil {
			t.Fatalf("GetModelStrict(api_type=%q): %v — a strict-read consts omission is the 503 outage path", v, err)
		}
		if strict.APIType != v {
			t.Errorf("GetModelStrict(api_type=%q).APIType = %q, want the raw value", v, strict.APIType)
		}
		byName, err := mgr.GetModelByNameStrict(ctx, row.Name)
		if err != nil {
			t.Fatalf("GetModelByNameStrict(api_type=%q): %v", v, err)
		}
		if byName.APIType != v {
			t.Errorf("GetModelByNameStrict(api_type=%q).APIType = %q, want the raw value", v, byName.APIType)
		}
	}

	// RAW passthrough: a value written OUTSIDE the write gate (direct SQL
	// — the write path rejects "weird") is returned verbatim by the
	// strict reads. The store never normalizes; NormalizeAPIType is the
	// serve-path reader.
	if _, err := store.DB.ExecContext(ctx, "UPDATE models SET api_type = 'weird' WHERE id = 'api-type-strict-1'"); err != nil {
		t.Fatalf("hand-write unknown api_type: %v", err)
	}
	for _, read := range []struct {
		label string
		fn    func() (*models.ModelConfig, error)
	}{
		{"GetModelStrict", func() (*models.ModelConfig, error) { return mgr.GetModelStrict(ctx, "api-type-strict-1") }},
		{"GetModelByNameStrict", func() (*models.ModelConfig, error) { return mgr.GetModelByNameStrict(ctx, "api-type-strict-1-name") }},
	} {
		m, err := read.fn()
		if err != nil {
			t.Fatalf("%s(hand-written row): %v", read.label, err)
		}
		if m.APIType != "weird" {
			t.Errorf("%s rewrote the stored value: %q, want %q (raw)", read.label, m.APIType, "weird")
		}
		if got := models.NormalizeAPIType(m.APIType); got != models.APITypeChatCompletions {
			t.Errorf("NormalizeAPIType(hand-written unknown) = %q, want %q", got, models.APITypeChatCompletions)
		}
	}
}

// TestStore_APIType_AllReadPathsRoundTrip — one sweep of every read
// path per value, two rows at a time with DIFFERENT values so a scan
// that shifted columns (reading another row's value) cannot pass.
func TestStore_APIType_AllReadPathsRoundTrip(t *testing.T) {
	mgr, _ := apiTypeStoreManager(t)

	pairs := [][2]string{
		{models.APITypeResponses, models.APITypeChatCompletions},
		{models.APITypeChatCompletions, ""},
		{"", models.APITypeResponses},
	}
	for i, p := range pairs {
		a := apiTypeModel("api-type-all-a-"+strconv.Itoa(i), p[0], "glm-4-flash")
		b := apiTypeModel("api-type-all-b-"+strconv.Itoa(i), p[1], "glm-4-flash")
		if err := mgr.AddModel(a); err != nil {
			t.Fatalf("AddModel(a): %v", err)
		}
		if err := mgr.AddModel(b); err != nil {
			t.Fatalf("AddModel(b): %v", err)
		}
		assertAPITypeAllReadPaths(t, mgr, a, p[0])
		assertAPITypeAllReadPaths(t, mgr, b, p[1])
	}
}

// TestStore_APIType_DummyScansAt22 — the three existence scans (AddModel
// duplicate check, UpdateModel, RemoveModel) must scan the 22-column
// row. They swallow errors, so a 21-target scan against a 22-column
// SELECT would silently read as "not found": AddModel would then reach
// the UPSERT and overwrite a live row; UpdateModel / RemoveModel would
// answer ErrModelNotFound for an existing row.
func TestStore_APIType_DummyScansAt22(t *testing.T) {
	mgr, store := apiTypeStoreManager(t)

	row := apiTypeModel("api-type-dummy", models.APITypeResponses, "glm-4-flash")
	if err := mgr.AddModel(row); err != nil {
		t.Fatalf("AddModel: %v", err)
	}

	// AddModel: a duplicate id is refused and the live row is intact.
	dup := apiTypeModel("api-type-dummy", models.APITypeChatCompletions, "other-secondary")
	if err := mgr.AddModel(dup); !errors.Is(err, models.ErrDuplicateModelID) {
		t.Fatalf("duplicate AddModel: err = %v, want ErrDuplicateModelID (a broken 21-target existence scan lets the UPSERT overwrite the live row)", err)
	}
	var liveSecondary, liveAPIType string
	if err := store.DB.QueryRow("SELECT secondary_upstream_model, api_type FROM models WHERE id = 'api-type-dummy'").Scan(&liveSecondary, &liveAPIType); err != nil {
		t.Fatalf("read live row: %v", err)
	}
	if liveSecondary != "glm-4-flash" || liveAPIType != models.APITypeResponses {
		t.Errorf("the refused duplicate OVERWROTE the live row: secondary=%q api_type=%q", liveSecondary, liveAPIType)
	}

	// UpdateModel: an existing row updates (ErrModelNotFound would mean
	// the existence scan failed).
	row.APIType = models.APITypeChatCompletions
	if err := mgr.UpdateModel(row.ID, row); err != nil {
		t.Fatalf("UpdateModel(existing): %v — the existence dummy scan is broken", err)
	}
	if err := mgr.UpdateModel("api-type-missing", apiTypeModel("api-type-missing", "", "")); !errors.Is(err, models.ErrModelNotFound) {
		t.Errorf("UpdateModel(missing): err = %v, want ErrModelNotFound", err)
	}

	// RemoveModel: an existing row deletes.
	if err := mgr.RemoveModel(row.ID); err != nil {
		t.Fatalf("RemoveModel(existing): %v — the existence dummy scan is broken", err)
	}
	if err := mgr.RemoveModel(row.ID); !errors.Is(err, models.ErrModelNotFound) {
		t.Errorf("RemoveModel(missing): err = %v, want ErrModelNotFound", err)
	}
}

// TestStore_APIType_WritePathRejectsInvalid — the store-layer mirror of
// the WRITE rule (validateModelAgainstCredentials →
// models.ValidateAPIType, plus the per-kind rules through
// ValidateKindRules / validateGroupWrite). A rejected write leaves no
// row and never mutates the stored value.
//
// api-type-01 (2026-12-11): the WRITE rule no longer couples api_type to
// secondary_upstream_model — "responses" WITHOUT a secondary is ACCEPTED
// (and persists verbatim) at both AddModel and UpdateModel.
func TestStore_APIType_WritePathRejectsInvalid(t *testing.T) {
	mgr, store := apiTypeStoreManager(t)

	// AddModel: unknown value.
	unknown := apiTypeModel("api-type-reject-unknown", "weird", "glm-4-flash")
	err := mgr.AddModel(unknown)
	if err == nil || !strings.Contains(err.Error(), "unknown api_type") {
		t.Errorf("AddModel(unknown api_type): err = %v, want the unknown-api_type rejection", err)
	}
	if mgr.GetModel(unknown.ID) != nil {
		t.Error("the rejected AddModel reached the store")
	}

	// AddModel: responses WITHOUT a secondary is ACCEPTED (api-type-01,
	// 2026-12-11: api_type is a MODEL-LEVEL property — it is effective on
	// its own, so the write path must not demand a secondary binding). The
	// row persists with the flag; the store never rewrites it.
	noSecondary := apiTypeModel("api-type-accept-no-secondary", models.APITypeResponses, "")
	if err = mgr.AddModel(noSecondary); err != nil {
		t.Errorf("AddModel(responses without secondary): err = %v, want nil (api_type is a MODEL-LEVEL property — the write path must accept it)", err)
	} else if got := mgr.GetModel(noSecondary.ID); got == nil || got.APIType != models.APITypeResponses {
		t.Errorf("the accepted AddModel did not persist api_type=%q (got %+v)", models.APITypeResponses, got)
	}
	if raw := rawAPITypeColumn(t, store, noSecondary.ID); raw != models.APITypeResponses {
		t.Errorf("stored api_type = %q, want %q", raw, models.APITypeResponses)
	}

	// Non-chat kinds (no secondary binding): image-gen / decision via
	// the credential validator, group via validateGroupWrite.
	imgGen := apiTypeModel("api-type-reject-imggen", models.APITypeChatCompletions, "")
	imgGen.Kind = models.KindImageGen
	imgGen.FallbackChain = nil // image-gen rejects fallback_chain (unrelated rule)
	imgGen.TruncateParams = nil
	if err := mgr.AddCredential(models.CredentialConfig{ID: "api-type-minimax", Provider: "minimax", APIKey: "k"}); err != nil {
		t.Fatalf("AddCredential(minimax): %v", err)
	}
	imgGen.Credentials = models.TestRefs("api-type-minimax")
	if err := mgr.AddModel(imgGen); err == nil || !strings.Contains(err.Error(), "does not support api_type") {
		t.Errorf("AddModel(image-gen + api_type): err = %v, want the kind rejection", err)
	}
	decision := apiTypeModel("api-type-reject-decision", models.APITypeResponses, "")
	decision.Kind = models.KindDecision
	decision.FallbackChain = nil // decision rejects fallback_chain (D5, unrelated rule)
	decision.TruncateParams = nil
	if err := mgr.AddModel(decision); err == nil || !strings.Contains(err.Error(), "does not support api_type") {
		t.Errorf("AddModel(decision + api_type): err = %v, want the kind rejection", err)
	}
	member := apiTypeModel("api-type-reject-member", "", "")
	if err := mgr.AddModel(member); err != nil {
		t.Fatalf("AddModel(member): %v", err)
	}
	group := models.ModelConfig{
		ID: "api-type-reject-group", Name: "api-type-reject-group-name", Enabled: true,
		Kind: models.KindGroup, Internal: true,
		Members: []models.GroupMember{{ModelID: member.ID, Weight: 1}},
		APIType: models.APITypeChatCompletions,
	}
	if err := mgr.AddModel(group); err == nil || !strings.Contains(err.Error(), "does not support api_type") {
		t.Errorf("AddModel(group + api_type): err = %v, want the group kind rejection (validateGroupWrite path)", err)
	}
	for _, id := range []string{imgGen.ID, decision.ID, group.ID} {
		if mgr.GetModel(id) != nil {
			t.Errorf("the rejected AddModel(%s) reached the store", id)
		}
	}

	// The clean twins of the same kinds are accepted (anti-vacuous).
	imgGen.APIType = ""
	if err := mgr.AddModel(imgGen); err != nil {
		t.Errorf("AddModel(image-gen without api_type): %v", err)
	}
	group.APIType = ""
	if err := mgr.AddModel(group); err != nil {
		t.Errorf("AddModel(group without api_type): %v", err)
	}

	// UpdateModel: unknown value rejected, the stored value untouched.
	row := apiTypeModel("api-type-reject-update", models.APITypeResponses, "glm-4-flash")
	if err := mgr.AddModel(row); err != nil {
		t.Fatalf("AddModel: %v", err)
	}
	bad := row
	bad.APIType = "weird"
	if err := mgr.UpdateModel(row.ID, bad); err == nil || !strings.Contains(err.Error(), "unknown api_type") {
		t.Errorf("UpdateModel(unknown api_type): err = %v, want the rejection", err)
	}
	if raw := rawAPITypeColumn(t, store, row.ID); raw != models.APITypeResponses {
		t.Errorf("the rejected UpdateModel changed the stored value: %q", raw)
	}
	// Removing the secondary from a responses row on update is ACCEPTED
	// too (api-type-01) — and the stored value stays "responses".
	bad2 := row
	bad2.SecondaryUpstreamModel = ""
	if err := mgr.UpdateModel(row.ID, bad2); err != nil {
		t.Errorf("UpdateModel(responses without secondary): err = %v, want nil (api_type is a MODEL-LEVEL property — the write path must accept it)", err)
	}
	if raw := rawAPITypeColumn(t, store, row.ID); raw != models.APITypeResponses {
		t.Errorf("stored api_type after the accepted UpdateModel = %q, want %q", raw, models.APITypeResponses)
	}
}

// TestStore_APIType_PostgresUpsertConflictPropagates — the PG upsert's
// `api_type = EXCLUDED.api_type` SET entry (plan literal #15) executed
// for real: a conflicting re-INSERT of the same id must propagate the
// NEW api_type (and the rest of the EXCLUDED row) rather than keep the
// stale stored value. Gated on TEST_DATABASE_URL like every PG test in
// this package (skipped cleanly when unset).
func TestStore_APIType_PostgresUpsertConflictPropagates(t *testing.T) {
	store := skipIfNoPostgreSQL(t)
	defer store.Close()
	ctx := context.Background()

	mgr, err := NewModelsManager(store, nil)
	if err != nil {
		t.Fatalf("NewModelsManager: %v", err)
	}
	if err := mgr.AddCredential(models.CredentialConfig{ID: "api-type-cred", Provider: "openai", APIKey: "k"}); err != nil {
		t.Fatalf("AddCredential: %v", err)
	}

	row := apiTypeModel("api-type-pg-upsert", models.APITypeChatCompletions, "glm-4-flash")
	if err := mgr.AddModel(row); err != nil {
		t.Fatalf("AddModel: %v", err)
	}

	// Raw conflicting re-INSERT with the SAME bind order as AddModel
	// (the query builder's contract) and a different api_type.
	fallbackJSON, _ := json.Marshal(row.FallbackChain)
	truncateJSON, _ := json.Marshal(row.TruncateParams)
	qb := NewQueryBuilder(PostgreSQL)
	if _, err := store.DB.ExecContext(ctx, qb.InsertModel(),
		row.ID, row.Name, true,
		string(fallbackJSON), string(truncateJSON), true,
		marshalCredentialsJSON(row.Credentials), row.PrimaryCredentialID(),
		row.InternalBaseURL, row.InternalModel, int64(0),
		false, row.PeakHourStart, row.PeakHourEnd, row.PeakHourTimezone, row.PeakHourModel,
		row.SecondaryUpstreamModel, row.Kind,
		marshalGroupMembersJSON(row.Members), row.ShadowModelID,
		models.APITypeResponses, // api_type — the EXCLUDED value
	); err != nil {
		t.Fatalf("conflicting re-INSERT: %v", err)
	}

	strict, err := mgr.GetModelStrict(ctx, row.ID)
	if err != nil {
		t.Fatalf("GetModelStrict after the upsert: %v", err)
	}
	if strict.APIType != models.APITypeResponses {
		t.Errorf("api_type after the conflicting upsert = %q, want %q — the EXCLUDED set entry is missing or mis-ordered", strict.APIType, models.APITypeResponses)
	}
	if strict.SecondaryUpstreamModel != row.SecondaryUpstreamModel || strict.InternalModel != row.InternalModel {
		t.Errorf("the upsert disturbed sibling columns: secondary=%q internal_model=%q", strict.SecondaryUpstreamModel, strict.InternalModel)
	}
}
