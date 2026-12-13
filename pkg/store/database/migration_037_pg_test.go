//go:build pg_integration
// +build pg_integration

// Migration 037 PG forward test (credential-group internal shares
// commission, 2026-12-13 — Phase-3 gate leg LPG, AC-07a PG / AC-07c).
//
// Gated behind `//go:build pg_integration` so the default build skips
// it. Run with:
//
//	TEST_DATABASE_URL="postgres://user@/db?host=/var/run/postgresql&sslmode=disable" \
//	  go test -tags pg_integration -run TestMigration037 ./pkg/store/database/
//
// Proves on a REAL PostgreSQL that (a) the boot runner records 037 in
// schema_migrations and the idempotent re-run neither crashes nor
// re-adds (ADD COLUMN IF NOT EXISTS + recorded version), (b) the
// column is TEXT / nullable / no default, (c) a pre-037-shaped INSERT
// (explicit column list, never names member_shares_json) reads NULL,
// (d) a shares round-trip stores the canonical JSON bytes and parses
// back through the store's own row parser, and (e) a pre-037-shaped
// UPDATE (the old binary's explicit column list) preserves the stored
// shares — the IMAGE-ONLY rollback basis (plan §10).
//
// If TEST_DATABASE_URL is not set the test is skipped cleanly — no
// failure on machines without PG access (same contract as
// migrations_pg_test.go).

package database

import (
	"context"
	"database/sql"
	"os"
	"testing"
)

func TestMigration037_PGForward(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("Skipping: TEST_DATABASE_URL not set. Set it to run PG migration tests.")
	}

	ctx := context.Background()
	store, err := newPostgreSQLConnection(ctx, dsn)
	if err != nil {
		t.Fatalf("PG connect: %v", err)
	}
	defer store.Close()

	// Idempotent re-run through the SAME runner the boot uses: 037 is
	// applied now or already recorded — neither path may fail.
	if err := store.RunMigrations(ctx); err != nil {
		t.Fatalf("RunMigrations (PG): %v", err)
	}

	// (a) 037 recorded exactly once.
	var n int
	if err := store.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schema_migrations WHERE version = $1`, "037",
	).Scan(&n); err != nil {
		t.Fatalf("schema_migrations read: %v", err)
	}
	if n != 1 {
		t.Fatalf("schema_migrations: 037 rows = %d, want 1", n)
	}

	// (b) column shape: TEXT, nullable, no default.
	var dataType, isNullable, colDefault sql.NullString
	if err := store.DB.QueryRowContext(ctx, `
		SELECT data_type, is_nullable, column_default
		FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'credential_groups'
		  AND column_name = 'member_shares_json'`).Scan(&dataType, &isNullable, &colDefault); err != nil {
		t.Fatalf("information_schema: %v", err)
	}
	if dataType.String != "text" || isNullable.String != "YES" || colDefault.Valid {
		t.Fatalf("member_shares_json shape = %s/%s/default=%q, want text/YES/NULL",
			dataType.String, isNullable.String, colDefault.String)
	}

	// Sentinel lifecycle (migrations_pg_test.go precedent): pre-DELETE
	// so the fixed-PK INSERT is repeatable; teardown via defer (not
	// t.Cleanup, which would run after store.Close()).
	const gid = "pg-037-sentinel"
	const shares = `{"cred-a":60,"cred-b":40}`
	if _, err := store.DB.ExecContext(ctx,
		`DELETE FROM credential_groups WHERE id = $1`, gid,
	); err != nil {
		t.Fatalf("pre-clean sentinel: %v", err)
	}
	defer func() {
		if _, err := store.DB.ExecContext(ctx,
			`DELETE FROM credential_groups WHERE id = $1`, gid,
		); err != nil {
			t.Errorf("teardown sentinel: %v", err)
		}
	}()

	// (c) pre-037-shaped INSERT -> NULL (no backfill, no default).
	if _, err := store.DB.ExecContext(ctx, `
		INSERT INTO credential_groups (id, name, provider, members_json, created_at, updated_at)
		VALUES ($1, 'pg-037 sentinel', 'openai', '["cred-a","cred-b"]', now(), now())`, gid); err != nil {
		t.Fatalf("insert sentinel: %v", err)
	}
	var raw sql.NullString
	if err := store.DB.QueryRowContext(ctx,
		`SELECT member_shares_json FROM credential_groups WHERE id = $1`, gid).Scan(&raw); err != nil {
		t.Fatalf("read sentinel: %v", err)
	}
	if raw.Valid {
		t.Fatalf("pre-037 row member_shares_json = %q, want NULL", raw.String)
	}

	// (d) shares round-trip: canonical bytes in, same bytes out, and
	// the store's row parser yields the map.
	if _, err := store.DB.ExecContext(ctx,
		`UPDATE credential_groups SET member_shares_json = $1, updated_at = now() WHERE id = $2`,
		shares, gid); err != nil {
		t.Fatalf("write shares: %v", err)
	}
	raw = sql.NullString{}
	if err := store.DB.QueryRowContext(ctx,
		`SELECT member_shares_json FROM credential_groups WHERE id = $1`, gid).Scan(&raw); err != nil {
		t.Fatalf("read shares: %v", err)
	}
	if raw.String != shares {
		t.Fatalf("shares round-trip = %q, want %q", raw.String, shares)
	}
	parsed := credentialGroupMemberSharesFromRow(gid, raw.String)
	if parsed == nil || (*parsed)["cred-a"] != 60 || (*parsed)["cred-b"] != 40 {
		t.Fatalf("store parser: got %v, want map[cred-a:60 cred-b:40]", parsed)
	}

	// (e) nil-preserving: a pre-037-shaped UPDATE (explicit column list
	// that never names member_shares_json) leaves the stored shares
	// intact — the IMAGE-ONLY rollback basis.
	if _, err := store.DB.ExecContext(ctx, `
		UPDATE credential_groups SET name = $1, members_json = $2, updated_at = now() WHERE id = $3`,
		"pg-037 sentinel renamed", `["cred-a","cred-b","cred-c"]`, gid); err != nil {
		t.Fatalf("pre-037-shaped update: %v", err)
	}
	raw = sql.NullString{}
	if err := store.DB.QueryRowContext(ctx,
		`SELECT member_shares_json FROM credential_groups WHERE id = $1`, gid).Scan(&raw); err != nil {
		t.Fatalf("read after legacy-shaped update: %v", err)
	}
	if raw.String != shares {
		t.Fatalf("legacy-shaped update clobbered shares: %q, want %q", raw.String, shares)
	}
}
