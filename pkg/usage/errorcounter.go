package usage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/store/database"
)

// DefaultErrorFlushInterval is the error-meter flusher cadence.
//
// The flusher is the ONLY writer of model_error_hourly_usage. One
// flush per interval per key ⇒ at most one UPSERT per (model, bucket,
// status, fingerprint) per interval.
const DefaultErrorFlushInterval = 60 * time.Second

// maxPendingErrorKeys bounds the in-memory pending map. BOTH the
// hot path (Record) and the flusher's requeue path enforce this
// cap (drop at bound, overflow visible in the log); without it a
// flusher that keeps failing (e.g. the table is absent because the
// binary rolled back under a live database) would grow the map
// without bound. The cap keeps the process's memory flat.
const maxPendingErrorKeys = 10000

// maxErrorSampleRunes bounds the logged raw-message sample. The
// sample is for human triage only — it never reaches the fingerprint
// and never reaches the database.
const maxErrorSampleRunes = 200

// flushWriteTimeout bounds ONE flush's database round-trips.
//
// WHY: a stalled database must not wedge the flusher past the next
// tick — the context deadline makes the write fail (and the
// observation requeue) instead of blocking the flusher goroutine.
const flushWriteTimeout = 30 * time.Second

// errorCountKey is the aggregation key of one error observation.
//
// The fingerprint is part of the key (not of the value) so that two
// DIFFERENT upstream failures on the same model in the same hour land
// in DIFFERENT rows — a dead member must be visible per-failure-shape,
// and the count of each shape must be aggregable.
type errorCountKey struct {
	ModelID     string
	HourBucket  string
	StatusCode  int
	Fingerprint string
}

// ErrorFingerprint returns the deterministic, aggregable fingerprint of
// an upstream error: the hex sha256 of "type|code|status".
//
// DETERMINISTIC: the same upstream failure shape always yields the
// same digest, on every host, in every process.
//
// AGGREGABLE: two failures with the same type/code/status share one
// fingerprint, so they share one row and one request_count.
//
// NEVER THE MESSAGE: the raw upstream message is NOT an input. A
// message that varies per request (request ids, echoed payloads)
// would split one failure shape into thousands of rows — the opposite
// of the goal. The raw message is sampled to the LOG only (rate
// limited), never stored and never hashed.
func ErrorFingerprint(upstreamType, upstreamCode string, statusCode int) string {
	sum := sha256.Sum256([]byte(upstreamType + "|" + upstreamCode + "|" + strconv.Itoa(statusCode)))
	return hex.EncodeToString(sum[:])
}

// ErrorCounter aggregates UPSTREAM ERROR observations per
// (model, hour bucket, status code, fingerprint) and flushes them to
// the model_error_hourly_usage table.
//
// WHY IT EXISTS: the existing usage counter is SUCCESS-only
// (token_hourly_usage / model_hourly_usage carry no status column),
// so an upstream outage is invisible in the usage data — the 2026-11-23
// incident (a deterministic upstream 400 on one group member for ~12
// minutes) left no trace in any table.
//
// ASYNC-AGGREGATED, NEVER SYNCHRONOUS: the request path performs an
// in-memory increment under a small mutex and NOTHING else. There is
// NO database write on the failure path — a synchronous write on the
// hot path is a standing no-go in this substrate (the live request
// path must never wait on a database round-trip). The background
// flusher owns every write.
//
// COVERAGE BOUNDARY: the OpenAI/race lane ONLY. The Anthropic lane and
// the internal (non-race) lanes carry no coordinator / SetHTTPStatus
// plumbing, so they are UNMETERED by design.
//
// Lifecycle:
//
//	c := usage.NewErrorCounter(db, dialect)
//	defer c.Stop()
//
// Stop is nil-safe, idempotent, and performs ONE graceful final flush
// before returning, so the last window's counts are not lost on
// shutdown.
type ErrorCounter struct {
	db      *sql.DB
	dialect database.Dialect

	// mu guards the two hot-path maps AND the two overflow-log flags.
	// It is held ONLY for the in-memory increment and for the flush
	// hand-off (a map swap) — never across a database write.
	mu      sync.Mutex
	counts  map[errorCountKey]int
	samples map[errorCountKey]string

	// dropLoggedRecord / dropLoggedRequeue are the ONCE-PER-FLUSH-WINDOW
	// guards for the two overflow log lines (the hot-path cap drop in
	// Record and the cap drop in requeue). The FIRST drop in a window
	// logs; the rest are silent — a sustained failure storm must not
	// flood the log with one line per dropped observation. Both flags
	// are cleared at the flush boundary (Flush) and are guarded by mu.
	dropLoggedRecord  bool
	dropLoggedRequeue bool

	// writeMu serializes the UPSERTs (the same rationale as
	// Counter.writeMu — SQLite is a single writer at the pager level
	// and the production pool is best-effort under contention).
	writeMu sync.Mutex

	flushInterval time.Duration

	stopCh   chan struct{}
	doneCh   chan struct{}
	stopOnce sync.Once

	// clock is the time source (hour bucket + sample window). It is a
	// nil-by-default-to-time.Now TEST SEAM: production never sets it.
	clock func() time.Time
}

// NewErrorCounter creates an error counter and starts its flusher.
// A nil db yields a counter that records in memory but never writes
// (the flush logs and skips) — it never panics and never crashes the
// process.
func NewErrorCounter(db *sql.DB, dialect database.Dialect) *ErrorCounter {
	return NewErrorCounterWithInterval(db, dialect, DefaultErrorFlushInterval)
}

// NewErrorCounterWithInterval is NewErrorCounter with an explicit flush
// cadence.
//
// It exists for two reasons: a TEST that must observe the "no row
// before the flush" invariant cannot race a 60s ticker (a long
// interval makes the async proof deterministic), and an operator may
// want a different cadence. A non-positive interval falls back to
// DefaultErrorFlushInterval.
//
// Call it BEFORE the first Record — the flusher reads the interval
// once, when it starts.
func NewErrorCounterWithInterval(db *sql.DB, dialect database.Dialect, interval time.Duration) *ErrorCounter {
	if interval <= 0 {
		interval = DefaultErrorFlushInterval
	}
	c := &ErrorCounter{
		db:            db,
		dialect:       dialect,
		counts:        make(map[errorCountKey]int),
		samples:       make(map[errorCountKey]string),
		flushInterval: interval,
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
		clock:         time.Now,
	}
	go c.run()
	return c
}

// now returns the counter's current time (test seam aware).
func (c *ErrorCounter) now() time.Time {
	if c.clock == nil {
		return time.Now()
	}
	return c.clock()
}

// Record aggregates ONE upstream error observation.
//
// HOT PATH CONTRACT: in-memory increment under a small mutex, nothing
// else. No database access, no I/O, no allocation beyond the key.
//
// modelID is the ATTEMPTED MODEL (the group member, not the group
// alias) — a dead member must be visible per-model.
//
// statusCode is the TRUE UPSTREAM HTTP status (the one the upstream
// answered with), never a client-facing status. A non-error status
// (< 400) is ignored: the counter meters upstream failures only.
//
// upstreamType / upstreamCode are the upstream error envelope's own
// type/code; they feed the fingerprint. message is a SAMPLE for the
// log only — it is never hashed and never stored.
//
// MEMORY BOUND: the pending map is capped at maxPendingErrorKeys.
// An existing key keeps incrementing (no cap check), so a hot failure
// shape on a single model never drops observations. A NEW key that
// arrives while the map is at the cap is dropped (not recorded) and
// the overflow is logged ONCE PER FLUSH WINDOW (the first dropped
// observation in the window logs, the rest are silent), so the
// process's memory stays flat and the overflow stays visible. The
// cap is also enforced on the flusher's requeue path
// (requeue()) — with the same once-per-window log discipline.
//
// No-op on a nil receiver, an empty modelID, or a non-error status.
func (c *ErrorCounter) Record(modelID string, statusCode int, upstreamType, upstreamCode, message string) {
	if c == nil || modelID == "" || statusCode < 400 {
		return
	}
	key := errorCountKey{
		ModelID:     modelID,
		HourBucket:  c.now().UTC().Format("2006-01-02T15"),
		StatusCode:  statusCode,
		Fingerprint: ErrorFingerprint(upstreamType, upstreamCode, statusCode),
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// Existing key: keep incrementing — no cap check, so a hot
	// failure shape never loses observations.
	if _, ok := c.counts[key]; ok {
		c.counts[key]++
		if _, ok := c.samples[key]; !ok {
			c.samples[key] = message
		}
		return
	}
	// NEW key: enforce the bound. Drop (do not record) at the cap.
	if len(c.counts) >= maxPendingErrorKeys {
		// ONCE PER FLUSH WINDOW: the FIRST dropped observation in the
		// window logs (the overflow stays visible without flooding the
		// log — the cap is only reached on a sustained high-cardinality
		// failure storm or a flusher that keeps failing); the rest are
		// silent. The flag is cleared at the next flush boundary.
		if !c.dropLoggedRecord {
			c.dropLoggedRecord = true
			log.Printf("[ERROR-METER] pending key cap (%d) reached — dropping new observations model=%s status=%d fingerprint=%s",
				maxPendingErrorKeys, modelID, statusCode, key.Fingerprint)
		}
		return
	}
	c.counts[key] = 1
	if _, ok := c.samples[key]; !ok {
		c.samples[key] = message
	}
}

// PendingCount reports the number of pending (unflushed) aggregation
// keys. Test/diagnostic seam — the production path never reads it.
func (c *ErrorCounter) PendingCount() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.counts)
}

// Flush writes the pending observations to the database NOW and
// returns the number of keys written. It is the flusher's body and
// the test seam (the async proof forces it instead of waiting a
// minute).
//
// The pending map is SWAPPED under the lock, so the hot path is not
// blocked while the writes run. A failed key is re-queued (bounded by
// maxPendingErrorKeys) so a transient database blip does not lose the
// observations.
func (c *ErrorCounter) Flush(ctx context.Context) int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	batch := c.counts
	samples := c.samples
	c.counts = make(map[errorCountKey]int)
	c.samples = make(map[errorCountKey]string)
	// The FLUSH BOUNDARY: the overflow-log guards are cleared here, so
	// the NEXT window logs its own first overflow (once per window).
	c.dropLoggedRecord = false
	c.dropLoggedRequeue = false
	c.mu.Unlock()

	if len(batch) == 0 {
		return 0
	}

	if c.db == nil {
		log.Printf("[ERROR-METER] no database configured — dropping %d pending error observation(s)", len(batch))
		return 0
	}

	written := 0
	for key, n := range batch {
		if err := c.upsert(ctx, key, n); err != nil {
			log.Printf("[ERROR-METER] flush failed model=%s status=%d fingerprint=%s count=%d: %v",
				key.ModelID, key.StatusCode, key.Fingerprint, n, err)
			c.requeue(key, n, samples[key])
			continue
		}
		written++
		// ONE raw-message sample per key per flush window. The
		// sample is truncated; the fingerprint never contains it.
		if sample, ok := samples[key]; ok && sample != "" {
			log.Printf("[ERROR-METER] upstream error model=%s status=%d fingerprint=%s count=%d sample=%q",
				key.ModelID, key.StatusCode, key.Fingerprint, n, truncateErrorSample(sample))
		}
	}
	return written
}

// requeue puts a failed observation back into the pending map.
//
// The SAMPLE travels with the count: a failed flush must not lose the
// raw-message sample that belongs to the requeued observations (the
// sample is LOG-ONLY — it never reaches the fingerprint and never
// reaches the database — but dropping it would blind the next flush
// window). An already-present sample wins (the first sample for a key
// is kept — the same rule Record applies).
func (c *ErrorCounter) requeue(key errorCountKey, n int, sample string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.counts) >= maxPendingErrorKeys {
		// ONCE PER FLUSH WINDOW (the same discipline as the Record
		// drop): the FIRST dropped requeue in the window logs, the rest
		// are silent. This drop was SILENT before — the observation
		// loss must stay visible.
		if !c.dropLoggedRequeue {
			c.dropLoggedRequeue = true
			log.Printf("[ERROR-METER] pending key cap (%d) reached — dropping requeued observation model=%s status=%d fingerprint=%s count=%d",
				maxPendingErrorKeys, key.ModelID, key.StatusCode, key.Fingerprint, n)
		}
		return
	}
	c.counts[key] += n
	if _, ok := c.samples[key]; !ok && sample != "" {
		c.samples[key] = sample
	}
}

// upsert writes one aggregation row (request_count = request_count + N
// on conflict — the same increment shape as Counter.IncrementModelUsage).
func (c *ErrorCounter) upsert(ctx context.Context, key errorCountKey, n int) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	var query string
	if c.dialect == database.PostgreSQL {
		query = `INSERT INTO model_error_hourly_usage (model_id, hour_bucket, status_code, error_fingerprint, request_count)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (model_id, hour_bucket, status_code, error_fingerprint) DO UPDATE SET
				request_count = model_error_hourly_usage.request_count + EXCLUDED.request_count`
	} else {
		query = `INSERT INTO model_error_hourly_usage (model_id, hour_bucket, status_code, error_fingerprint, request_count)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (model_id, hour_bucket, status_code, error_fingerprint) DO UPDATE SET
				request_count = request_count + excluded.request_count`
	}

	_, err := c.db.ExecContext(ctx, query, key.ModelID, key.HourBucket, key.StatusCode, key.Fingerprint, n)
	if err != nil {
		return fmt.Errorf("failed to increment model error usage: %w", err)
	}
	return nil
}

// run is the single background flusher goroutine.
func (c *ErrorCounter) run() {
	defer close(c.doneCh)
	ticker := time.NewTicker(c.flushInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.stopCh:
			// Graceful final flush — the last window's counts are
			// written before the process goes away.
			c.flushSafely()
			return
		case <-ticker.C:
			c.flushSafely()
		}
	}
}

// flushSafely runs one flush with panic recovery (the house pattern —
// a panic is logged and the next tick runs another flush instead of
// silently killing the flusher).
func (c *ErrorCounter) flushSafely() {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[WARN] [ERROR-METER] flusher recovered from panic: %v", r)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), flushWriteTimeout)
	defer cancel()
	c.Flush(ctx)
}

// Stop stops the flusher and performs ONE graceful final flush.
//
// Nil-safe and idempotent: a nil receiver and a repeated call are
// both no-ops.
func (c *ErrorCounter) Stop() {
	if c == nil {
		return
	}
	c.stopOnce.Do(func() {
		close(c.stopCh)
		<-c.doneCh
	})
}

// truncateErrorSample bounds the logged sample (rune-safe).
func truncateErrorSample(s string) string {
	if utf8.RuneCountInString(s) <= maxErrorSampleRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxErrorSampleRunes]) + "…"
}
