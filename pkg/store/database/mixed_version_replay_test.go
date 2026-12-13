package database

// Phase-3 gate leg LSTORE2 (mixed-version supplement) — IN-PROCESS
// OLD-BINARY SQL REPLAY against the 037 schema (design §2.3 compat).
//
// Scenario: the image-only rollback / rolling window has a PRE-037
// binary (origin/latest 3a71ae3) issuing its exact credential-group SQL
// against a store the NEW binary already migrated to 037, next to rows
// the NEW binary wrote with member shares.
//
// Proof, all in-process on one temp SQLite store:
//   R1 — the chain reached 037 (ledger row + member_shares_json column);
//   R2 — every OLD literal (SELECT all / SELECT by id / INSERT / UPDATE)
//        executes without "no such column";
//   R3 — the OLD UPDATE leaves member_shares_json byte-unchanged on a
//        NEW-written shares row (explicit column lists — no clobber) and
//        NULL on an OLD-written row;
//   R4 — the OLD INSERT lands a NULL-shares row that the NEW store reads
//        as legacy (MemberShares nil, members intact);
//   R5 — the NEW store still reads the shares row with shares intact
//        after the OLD UPDATE (old-written rename visible, shares kept).
//
// Production code is FROZEN.

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

// OLD-BINARY LITERALS — verbatim from the pre-037 binary:
// git show 3a71ae3:pkg/store/database/credential_group.go (SQLite arms).
const (
	// 3a71ae3 credential_group.go:115 — scanCredentialGroups.
	oldBinarySelectAll = `SELECT id, name, provider, members_json, created_at, updated_at FROM credential_groups ORDER BY id`
	// 3a71ae3 credential_group.go:148 — getCredentialGroupRow (SQLite arm).
	oldBinarySelectByID = `SELECT id, name, provider, members_json, created_at, updated_at FROM credential_groups WHERE id = ?`
	// 3a71ae3 credential_group.go:264 — AddCredentialGroup INSERT (SQLite arm).
	oldBinaryInsert = `INSERT INTO credential_groups (id, name, provider, members_json, created_at, updated_at) VALUES (?, ?, ?, ?, datetime('now'), datetime('now'))`
	// 3a71ae3 credential_group.go:309 — UpdateCredentialGroup UPDATE (SQLite arm).
	oldBinaryUpdate = `UPDATE credential_groups SET name = ?, provider = ?, members_json = ?, updated_at = datetime('now') WHERE id = ?`
	// 3a71ae3 credential_group.go:96 — marshalCredentialGroupMembersJSON
	// is json.Marshal([]string), i.e. this exact byte shape.
	oldBinaryMembersJSON = `["cred-A","cred-B"]`
)

// assertOldSQLOkStore2 fails on any OLD-SQL error, naming the
// mixed-version tell "no such column" explicitly.
func assertOldSQLOkStore2(t *testing.T, label string, err error) {
	t.Helper()
	if err == nil {
		return
	}
	if strings.Contains(err.Error(), "no such column") {
		t.Fatalf("OLD %s hit a missing column on the 037 schema: %v", label, err)
	}
	t.Fatalf("OLD %s: %v", label, err)
}

// readSharesJSONStore2 reads the RAW member_shares_json column.
func readSharesJSONStore2(t *testing.T, db *sql.DB, id string) sql.NullString {
	t.Helper()
	var raw sql.NullString
	if err := db.QueryRowContext(context.Background(),
		`SELECT member_shares_json FROM credential_groups WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("read member_shares_json for %q: %v", id, err)
	}
	return raw
}

func hasColumnStore2(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "PRAGMA table_info("+table+")")
	if err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, pk int
		var colName, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &colName, &colType, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("PRAGMA table_info(%s) scan: %v", table, err)
		}
		if colName == column {
			return true
		}
	}
	return false
}

func sharesStringStore2(p *map[string]int) string {
	if p == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%v", *p)
}

// TestSTORE2_MixedVersion_OldBinarySQLReplaysOn037Schema runs the
// PRE-037 binary's exact credential-group SQL against the 037 schema.
func TestSTORE2_MixedVersion_OldBinarySQLReplaysOn037Schema(t *testing.T) {
	mgr, store, cleanup := setupCredGroupManager(t)
	defer cleanup()
	if store.Dialect == PostgreSQL {
		t.Skip("mixed-version replay is pinned on the SQLite (dev) dialect; the OLD literals are the SQLite arms")
	}
	ctx := context.Background()
	db := store.DB

	// R1 — the chain reached 037: ledger row + the column.
	var ledger int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version LIKE '037%'`).Scan(&ledger); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if ledger != 1 {
		t.Fatalf("schema_migrations rows for 037 = %d, want 1 (chain must have reached 037)", ledger)
	}
	if !hasColumnStore2(t, db, "credential_groups", "member_shares_json") {
		t.Fatal("credential_groups.member_shares_json missing: 037 not applied")
	}

	// A NEW-binary row WITH shares (the manager is the column's writer).
	shares := map[string]int{"cred-A": 60, "cred-B": 40}
	if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
		ID: "mix-new", Name: "Mix New", Provider: "openai",
		Members: []string{"cred-A", "cred-B"}, MemberShares: &shares,
	}); err != nil {
		t.Fatalf("AddCredentialGroup(mix-new): %v", err)
	}
	rawBefore := readSharesJSONStore2(t, db, "mix-new")
	if !rawBefore.Valid || rawBefore.String == "" {
		t.Fatalf("NEW-written row has no member_shares_json: %+v", rawBefore)
	}

	// R2 — OLD INSERT (pre-037 column list) on the 037 schema.
	res, err := db.ExecContext(ctx, oldBinaryInsert, "mix-old", "Mix Old", "openai", oldBinaryMembersJSON)
	assertOldSQLOkStore2(t, "INSERT (3a71ae3:264)", err)
	if n, _ := res.RowsAffected(); err == nil && n != 1 {
		t.Fatalf("OLD INSERT rows affected = %d, want 1", n)
	}

	// R2 — OLD SELECT all (6-column scan, as scanCredentialGroups does).
	rows, err := db.QueryContext(ctx, oldBinarySelectAll)
	assertOldSQLOkStore2(t, "SELECT all (3a71ae3:115)", err)
	seen := map[string]bool{}
	for rows.Next() {
		var id, name, provider, members string
		var createdAt, updatedAt sql.NullString
		if err := rows.Scan(&id, &name, &provider, &members, &createdAt, &updatedAt); err != nil {
			t.Fatalf("OLD SELECT all scan: %v", err)
		}
		seen[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("OLD SELECT all: %v", err)
	}
	rows.Close()
	if !seen["mix-new"] || !seen["mix-old"] {
		t.Fatalf("OLD SELECT all saw %v, want both mix-new and mix-old", seen)
	}

	// R2 — OLD SELECT by id.
	var id, name, provider, members string
	var createdAt, updatedAt sql.NullString
	err = db.QueryRowContext(ctx, oldBinarySelectByID, "mix-new").Scan(&id, &name, &provider, &members, &createdAt, &updatedAt)
	assertOldSQLOkStore2(t, "SELECT by id (3a71ae3:148)", err)
	if id != "mix-new" {
		t.Fatalf("OLD SELECT by id returned %q, want mix-new", id)
	}

	// R3 — OLD UPDATE (rename) on the NEW-written row: shares untouched.
	_, err = db.ExecContext(ctx, oldBinaryUpdate, "Mix New renamed by OLD", "openai", oldBinaryMembersJSON, "mix-new")
	assertOldSQLOkStore2(t, "UPDATE (3a71ae3:309)", err)
	rawAfter := readSharesJSONStore2(t, db, "mix-new")
	if !rawAfter.Valid || rawAfter.String != rawBefore.String {
		t.Fatalf("OLD UPDATE clobbered member_shares_json: before=%q after=%q", rawBefore.String, rawAfter.String)
	}

	// R5 — NEW store reads the row the OLD binary just updated.
	got, err := mgr.GetCredentialGroupStrict(ctx, "mix-new")
	if err != nil {
		t.Fatalf("NEW GetCredentialGroupStrict(mix-new): %v", err)
	}
	if got.Name != "Mix New renamed by OLD" {
		t.Fatalf("NEW read name = %q, want the OLD-written rename (DB read path)", got.Name)
	}
	if got.MemberShares == nil || (*got.MemberShares)["cred-A"] != 60 || (*got.MemberShares)["cred-B"] != 40 {
		t.Fatalf("NEW read MemberShares = %s, want map[cred-A:60 cred-B:40] intact under the OLD UPDATE", sharesStringStore2(got.MemberShares))
	}

	// R4 — the OLD-INSERTed row through the NEW store: legacy.
	if raw := readSharesJSONStore2(t, db, "mix-old"); raw.Valid {
		t.Fatalf("OLD INSERT left member_shares_json = %q, want SQL NULL (column absent from its list)", raw.String)
	}
	oldRow, err := mgr.GetCredentialGroupStrict(ctx, "mix-old")
	if err != nil {
		t.Fatalf("NEW GetCredentialGroupStrict(mix-old): %v", err)
	}
	if oldRow.MemberShares != nil {
		t.Fatalf("OLD-written row read back with MemberShares=%s, want nil (legacy equal split)", sharesStringStore2(oldRow.MemberShares))
	}
	if len(oldRow.Members) != 2 || oldRow.Members[0] != "cred-A" || oldRow.Members[1] != "cred-B" {
		t.Fatalf("OLD-written members read back as %v, want [cred-A cred-B]", oldRow.Members)
	}

	// R3 — OLD UPDATE on the OLD-written row: NULL stays NULL.
	_, err = db.ExecContext(ctx, oldBinaryUpdate, "Mix Old renamed", "openai", oldBinaryMembersJSON, "mix-old")
	assertOldSQLOkStore2(t, "UPDATE on OLD row (3a71ae3:309)", err)
	if raw := readSharesJSONStore2(t, db, "mix-old"); raw.Valid {
		t.Fatalf("OLD UPDATE turned NULL shares into %q, want still NULL", raw.String)
	}
	t.Logf("MIXED-VERSION REPLAY PASS: 037 schema accepted OLD SELECT/INSERT/UPDATE (3a71ae3); shares row %q preserved under OLD UPDATE; OLD row reads legacy", rawBefore.String)
}
