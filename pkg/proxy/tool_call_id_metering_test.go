package proxy

// toolcall-buffer-integrity, review fix D-1: the LOCAL tool-call-id
// validation fabricates a 400 — the rejection is decided BEFORE any
// upstream is contacted — so it must never be recorded in
// model_error_hourly_usage against the model.
//
// The meter's own contract says "ONLY REAL UPSTREAM HTTP FAILURES ARE
// METERED (status >= 400)" (race_coordinator.go meterAttemptError). The
// F1 precedent needed an explicit exclusion (isSuppressedAttempt) for
// exactly this class of fabricated status; this file pins the same pin
// for the local-validation 400.
//
// D1 PIN: if the exclusion (isLocalValidationFailure) is removed, the
// fabricated 400 is recorded as (model, 400, "", "") and this test goes
// RED — proving the exclusion is the only thing keeping the synthetic
// status out of the signal.

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/events"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store/database"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/usage"
)

// TestLocalValidationFailure_IsNotMeteredAsUpstreamError drives an
// unpairable-tool-id request through the race coordinator with a REAL
// error counter wired, and asserts:
//
//	(a) no upstream is contacted (hits == 0),
//	(b) the fabricated 400 is NOT metered — no pending observation, no
//	    flushed row, no model_error_hourly_usage row for the model,
//	(c) the client-facing 400 still surfaces (nothing else about the 400
//	    path changed).
func TestLocalValidationFailure_IsNotMeteredAsUpstreamError(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	t.Cleanup(srv.Close)

	mock := &mockModelsConfig{}
	mock.AddCredential(models.CredentialConfig{ID: "cred-tc", Provider: "openai", APIKey: "k", BaseURL: srv.URL})
	mock.AddModel(models.ModelConfig{
		ID: "m-tc", Name: "m-tc", Enabled: true, Internal: true,
		InternalModel: "internal-m-tc",
		Credentials:   models.TestRefs("cred-tc"),
	})

	cfg := newTestConfigSnapshot("m-tc")
	cfg.ModelsConfig = mock
	cfg.StreamDeadline = 5 * time.Second
	cfg.MaxGenerationTime = 10 * time.Second

	// Real SQLite with the migration-035 table shape — the same harness
	// the F1 suppression meter test uses.
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS model_error_hourly_usage (
		model_id TEXT NOT NULL, hour_bucket TEXT NOT NULL, status_code INTEGER NOT NULL,
		error_fingerprint TEXT NOT NULL, request_count INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (model_id, hour_bucket, status_code, error_fingerprint))`); err != nil {
		t.Fatal(err)
	}
	counter := usage.NewErrorCounterWithInterval(db, database.SQLite, time.Hour)
	t.Cleanup(counter.Stop)

	// The incident shape: the assistant declared a tool call and the tool
	// result carries an EMPTY tool_call_id.
	rawBody := []byte(`{"model":"m-tc","stream":false,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"","content":"ok"}]}`)

	coord, err := newRaceCoordinatorWithEvents(
		context.Background(), cfg, newTestRequest(), rawBody,
		[]string{"m-tc"}, events.NewBus(), "obs-tc-id", false, nil, "", false, nil,
	)
	if err != nil {
		t.Fatalf("newRaceCoordinatorWithEvents: %v", err)
	}
	coord.errorCounter = counter
	coord.Start()

	if winner := coord.WaitForWinner(); winner != nil {
		t.Fatalf("expected NO winner (the request must be rejected locally), got model=%s", winner.modelID)
	}
	select {
	case <-coord.done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the race coordinator to finish")
	}

	// (a) — no upstream HTTP call at all.
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("upstream hit count = %d, want 0 (the rejection is decided before the provider call)", got)
	}

	// (b) — the fabricated 400 must never reach the meter.
	if pending := counter.PendingCount(); pending != 0 {
		t.Fatalf("pending observations = %d, want 0 (a locally-rejected request is NOT an upstream error)", pending)
	}
	if written := counter.Flush(context.Background()); written != 0 {
		t.Fatalf("flush wrote %d keys, want 0", written)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM model_error_hourly_usage`).Scan(&n); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if n != 0 {
		t.Fatalf("model_error_hourly_usage has %d row(s), want 0 (the fabricated 400 must never reach the meter)", n)
	}

	// (c) — nothing else about the 400 path changed: the client still
	// sees the 400 with the client-attributable envelope type.
	errInfo := coord.GetFinalErrorInfo()
	if errInfo.HTTPStatus != http.StatusBadRequest {
		t.Errorf("HTTP status = %d, want %d (the client-facing rejection is unchanged)", errInfo.HTTPStatus, http.StatusBadRequest)
	}
	if errInfo.ErrorType != models.ErrorTypeInvalidRequest {
		t.Errorf("error type = %q, want %q", errInfo.ErrorType, models.ErrorTypeInvalidRequest)
	}
}

// TestMeterAttemptError_LocalValidationDiscriminator pins the
// discriminator itself at the meter seam (no coordinator needed): a
// fabricated 400 carrying the sentinel is never recorded, while a REAL
// upstream 400 with a different error still is.
func TestMeterAttemptError_LocalValidationDiscriminator(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS model_error_hourly_usage (
		model_id TEXT NOT NULL, hour_bucket TEXT NOT NULL, status_code INTEGER NOT NULL,
		error_fingerprint TEXT NOT NULL, request_count INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (model_id, hour_bucket, status_code, error_fingerprint))`); err != nil {
		t.Fatal(err)
	}
	counter := usage.NewErrorCounterWithInterval(db, database.SQLite, time.Hour)
	t.Cleanup(counter.Stop)

	req := &upstreamRequest{modelID: "m-tc"}
	req.SetHTTPStatus(http.StatusBadRequest)
	req.MarkFailed(fmt.Errorf("failed to convert request: %w", ErrInvalidToolCallID))

	coord := &raceCoordinator{errorCounter: counter}
	coord.meterAttemptError(req, failureReason{Class: reasonClassUpstream4xx, Detail: "local validation"})

	if pending := counter.PendingCount(); pending != 0 {
		t.Fatalf("pending observations = %d, want 0 (the fabricated 400 must NOT be metered)", pending)
	}

	// Control: the SAME status with a real upstream-shaped error IS
	// metered — proving the exclusion is precise (it excludes only the
	// sentinel, never a genuine upstream failure).
	real := &upstreamRequest{modelID: "m-tc"}
	real.SetHTTPStatus(http.StatusBadRequest)
	real.MarkFailed(fmt.Errorf("upstream returned error: 400 Bad Request"))
	coord.meterAttemptError(real, failureReason{Class: reasonClassUpstream4xx, Detail: "real upstream 400"})

	if pending := counter.PendingCount(); pending != 1 {
		t.Fatalf("pending observations = %d, want 1 (a REAL upstream 400 must still be metered)", pending)
	}
}
