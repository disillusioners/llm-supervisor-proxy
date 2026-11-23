package usage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/store/database"
)

// setupErrorTestDB creates an in-memory SQLite database with the
// model_error_hourly_usage table (the migration 035 shape).
func setupErrorTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS model_error_hourly_usage (
		model_id          TEXT    NOT NULL,
		hour_bucket       TEXT    NOT NULL,
		status_code       INTEGER NOT NULL,
		error_fingerprint TEXT    NOT NULL,
		request_count     INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (model_id, hour_bucket, status_code, error_fingerprint)
	)`)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// readErrorRows reads the error table (the raw read — no production
// helper is involved).
func readErrorRows(t *testing.T, db *sql.DB) []struct {
	ModelID     string
	HourBucket  string
	StatusCode  int
	Fingerprint string
	Count       int
} {
	t.Helper()
	rows, err := db.Query(`SELECT model_id, hour_bucket, status_code, error_fingerprint, request_count
		FROM model_error_hourly_usage ORDER BY model_id, hour_bucket, status_code, error_fingerprint`)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	var out []struct {
		ModelID     string
		HourBucket  string
		StatusCode  int
		Fingerprint string
		Count       int
	}
	for rows.Next() {
		var r struct {
			ModelID     string
			HourBucket  string
			StatusCode  int
			Fingerprint string
			Count       int
		}
		if err := rows.Scan(&r.ModelID, &r.HourBucket, &r.StatusCode, &r.Fingerprint, &r.Count); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, r)
	}
	return out
}

// TestErrorFingerprint_IsDeterministicAndMessageFree — the
// fingerprint is the sha256 of "type|code|status" and NEVER depends on
// the message.
func TestErrorFingerprint_IsDeterministicAndMessageFree(t *testing.T) {
	sum := sha256.Sum256([]byte("invalid_request_error|1210|400"))
	want := hex.EncodeToString(sum[:])

	if got := ErrorFingerprint("invalid_request_error", "1210", 400); got != want {
		t.Fatalf("ErrorFingerprint = %q, want %q", got, want)
	}
	// A different type / code / status yields a different fingerprint.
	if ErrorFingerprint("invalid_request_error", "1210", 500) == want {
		t.Fatal("a different status must yield a different fingerprint")
	}
	if ErrorFingerprint("invalid_request_error", "1211", 400) == want {
		t.Fatal("a different code must yield a different fingerprint")
	}
	if ErrorFingerprint("server_error", "1210", 400) == want {
		t.Fatal("a different type must yield a different fingerprint")
	}
}

// TestErrorCounter_FlushUpsertsAndIncrements — the increment pattern
// is request_count = request_count + N on conflict.
func TestErrorCounter_FlushUpsertsAndIncrements(t *testing.T) {
	db := setupErrorTestDB(t)
	counter := NewErrorCounterWithInterval(db, database.SQLite, time.Hour)
	defer counter.Stop()
	ctx := context.Background()

	counter.Record("glm-5.3", 400, "invalid_request_error", "1210", "Invalid API parameter")
	if written := counter.Flush(ctx); written != 1 {
		t.Fatalf("first flush wrote %d keys, want 1", written)
	}
	// A second observation of the SAME shape must INCREMENT the row,
	// not replace it.
	counter.Record("glm-5.3", 400, "invalid_request_error", "1210", "another message")
	if written := counter.Flush(ctx); written != 1 {
		t.Fatalf("second flush wrote %d keys, want 1", written)
	}

	rows := readErrorRows(t, db)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1 (the increment must land on the same row)", len(rows))
	}
	if rows[0].Count != 2 {
		t.Fatalf("request_count = %d, want 2", rows[0].Count)
	}
	if rows[0].ModelID != "glm-5.3" || rows[0].StatusCode != 400 {
		t.Fatalf("row = %+v, want model_id=glm-5.3 status_code=400", rows[0])
	}
}

// TestErrorCounter_NoWriteBeforeFlush — the async contract: the
// request path never writes.
func TestErrorCounter_NoWriteBeforeFlush(t *testing.T) {
	db := setupErrorTestDB(t)
	counter := NewErrorCounterWithInterval(db, database.SQLite, time.Hour)
	defer counter.Stop()

	counter.Record("glm-5.3", 400, "invalid_request_error", "1210", "boom")
	if rows := readErrorRows(t, db); len(rows) != 0 {
		t.Fatalf("rows = %d before the flush, want 0 (no database write on the hot path)", len(rows))
	}
	if counter.PendingCount() != 1 {
		t.Fatalf("PendingCount = %d, want 1", counter.PendingCount())
	}
}

// TestErrorCounter_StopPerformsGracefulFinalFlush — the shutdown
// flush writes the last window.
func TestErrorCounter_StopPerformsGracefulFinalFlush(t *testing.T) {
	db := setupErrorTestDB(t)
	counter := NewErrorCounterWithInterval(db, database.SQLite, time.Hour)

	counter.Record("glm-5.3", 503, "upstream_error", "", "down")
	counter.Stop()
	// Idempotent: a second Stop is a no-op.
	counter.Stop()

	rows := readErrorRows(t, db)
	if len(rows) != 1 {
		t.Fatalf("rows = %d after Stop, want 1 (the graceful final flush must write)", len(rows))
	}
	if rows[0].Count != 1 || rows[0].StatusCode != 503 {
		t.Fatalf("row = %+v, want count=1 status_code=503", rows[0])
	}
}

// TestErrorCounter_IgnoresNonErrorStatusAndEmptyModel — only real
// upstream failures are metered.
func TestErrorCounter_IgnoresNonErrorStatusAndEmptyModel(t *testing.T) {
	db := setupErrorTestDB(t)
	counter := NewErrorCounterWithInterval(db, database.SQLite, time.Hour)
	defer counter.Stop()

	counter.Record("glm-5.3", 200, "ok", "", "fine")
	counter.Record("glm-5.3", 0, "unknown", "", "no status")
	counter.Record("", 400, "invalid_request_error", "1210", "no model")
	if counter.PendingCount() != 0 {
		t.Fatalf("PendingCount = %d, want 0 (a non-error status and an empty model are not metered)", counter.PendingCount())
	}
}

// TestErrorCounter_NilReceiverIsNoOp — nil safety.
func TestErrorCounter_NilReceiverIsNoOp(t *testing.T) {
	var counter *ErrorCounter
	counter.Record("glm-5.3", 400, "t", "c", "m")
	if counter.PendingCount() != 0 {
		t.Fatal("PendingCount on a nil receiver must be 0")
	}
	if counter.Flush(context.Background()) != 0 {
		t.Fatal("Flush on a nil receiver must write nothing")
	}
	counter.Stop()
}

// TestErrorCounter_MissingTableIsTolerated — a flusher whose table is
// absent logs and keeps running; it never crashes the process.
func TestErrorCounter_MissingTableIsTolerated(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	counter := NewErrorCounterWithInterval(db, database.SQLite, time.Hour)
	defer counter.Stop()

	counter.Record("glm-5.3", 400, "invalid_request_error", "1210", "boom")
	// The flush fails (no table) — the call must return without
	// panicking and the observation is re-queued.
	if written := counter.Flush(context.Background()); written != 0 {
		t.Fatalf("Flush wrote %d keys against a missing table, want 0", written)
	}
	if counter.PendingCount() != 1 {
		t.Fatalf("PendingCount = %d, want 1 (a failed observation is re-queued)", counter.PendingCount())
	}
}
