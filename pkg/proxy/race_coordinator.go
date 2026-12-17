package proxy

// ─────────────────────────────────────────────────────────────────────────────
// race_coordinator.go — race lifecycle coordination (owner of attempt
// orchestration, coordinator construction, and event fan-out)
// ─────────────────────────────────────────────────────────────────────────────
//
// What this file owns:
//
//   - Coordinator construction ........ newRaceCoordinator,
//                                         newRaceCoordinatorWithEvents
//                                         (raceCoordinator constructors,
//                                         eventBus wiring, snapshot of
//                                         the ConfigSnapshot for the
//                                         race lifetime).
//
//   - Attempt orchestration ........... Start, spawn, manage (the
//                                         select-loop that ticks the
//                                         race forward — spawn-replicas,
//                                         pick-winner, hand-back via
//                                         completion channels),
//                                         handleStreamingDeadline,
//                                         handleHardDeadline,
//                                         cancelAll / cancelAllExcept.
//
//   - Event fan-out .................... publishEvent (the race state
//                                         publishes to the events.Bus
//                                         so observability / metrics
//                                         layers can subscribe without
//                                         touching the race itself).
//
//   - Finalization + introspection ..... execute (the racing proxy's
//                                         single-attempt trampoline
//                                         into race_executor.go),
//                                         GetWinner / WaitForWinner
//                                         (winner hand-back to the
//                                         caller), GetStats,
//                                         GetRequestStatuses,
//                                         GetStreamDeadlineError,
//                                         GetFinalErrorInfo (post-race
//                                         diagnostics), FinalErrorInfo,
//                                         RaceStats types.
//
// Companion file:
//
//   - race_executor.go: per-attempt EXECUTION — the upstream HTTP
//     round-trip for ONE model attempt (header construction, request
//     body hydration via providers.convertRequest, response handling,
//     tool-call repair, reasoning translation, SSE streaming). The
//     coordinator calls into the executor's runOne helper once per
//     spawned attempt and routes the per-attempt result back through
//     the orchestration loop. If you are adding a per-upstream-call
//     behavior, you are in the wrong file — race_coordinator owns the
//     RACE; race_executor owns each ATTEMPT.
//
// Size rationale: this file sits in the 1000-3000 line band because
// the race lifecycle — Case-1 rate-limit classification, credential
// failover, idle-parallel spawning, fallback bookkeeping, and the
// all-failed teardown — is ONE interleaved manage() state machine.
// The lock discipline (c.mu hold/release points threaded through the
// spawn paths) is the load-bearing invariant; splitting by concern
// would scatter those hold/release boundaries across files and make
// the deadlock reasoning much weaker than the line count saves.
// TRIPWIRE: split the event-emission helpers out FIRST if this file
// passes ~2500 lines.
// ─────────────────────────────────────────────────────────────────────────────

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/credentiallb"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/events"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/modelcache"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/skipcache"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/stickyorder"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/usage"
)

// spawnTrigger indicates why parallel requests are being spawned
type spawnTrigger string

const (
	triggerIdleTimeout spawnTrigger = "idle_timeout"
	triggerMainError   spawnTrigger = "main_error"
	// triggerRateLimit (Phase 3 / Round 3b canonical naming) identifies
	// the Case-1 rate-limit trigger that spawns a modelTypeCredFailover
	// row (same model, re-selected credential) instead of a model
	// fallback. triggerMainError continues to identify the plain
	// Case-1 model-fallback trigger.
	triggerRateLimit spawnTrigger = "rate_limit"

	// triggerQuota (layered credential fallback — Fix 1) identifies the
	// QUOTA-class Case-1 trigger: the same same-model reselect-and-retry
	// shape as triggerRateLimit, driven by a quota/credit-exhaustion
	// failure (HTTP 402 / code 2067 / "Token Plan usage limit") instead
	// of a 429. The two classes share the mechanics and differ in the
	// cooldown policy (60s vs the configured quota cooldown) and in this
	// trigger vocabulary — the race_spawn payload and the FE EventLog
	// distinguish the classes by this field.
	triggerQuota spawnTrigger = "quota_exceeded"
)

// triggerForClass maps a credential-failover class onto its spawn
// trigger vocabulary. The zero-value class maps to triggerRateLimit —
// the legacy trigger — because every call site has already narrowed the
// class to an eligible one before consulting this mapping.
func triggerForClass(class credFailoverClass) spawnTrigger {
	if class == credFailoverQuota {
		return triggerQuota
	}
	return triggerRateLimit
}

// spawnTriggerInfo contains detailed information about why a spawn was triggered
type spawnTriggerInfo struct {
	trigger       spawnTrigger
	failedRequest int // Index of the failed request, -1 if not applicable

	// credentialID (Phase 3 / Round 3c C3(1)) is populated ONLY for
	// triggerRateLimit spawns: the reselected credential handed back by
	// engine.ExcludeAndReselect. It rides the trigger info from the
	// Case-1 classification site to spawn()/the executor, which applies
	// it to the new upstreamRequest BEFORE the attempt goroutine starts
	// (race-free by construction — the write happens-before `go execute`).
	// Empty for every other trigger type.
	credentialID string

	// modelID (Phase 3 / Round 3j C1 critical fix) is consumed ONLY
	// by modelTypeCredFailover spawns: the credFailover row MUST target
	// the SAME model that just 429'd (NOT c.models[0] — which is wrong
	// in a 2-model chain where the fallback row carries models[1]'s
	// modelID). It is populated at the Case-1 classification site from
	// latestReq.modelID for the rate-limit path.
	//
	// The modelTypeMain / modelTypeSecond spawn paths do NOT consume
	// this field — they read c.models[0] directly in spawn().
	// triggerMainError-driven modelTypeFallback rows left modelID
	// empty until the layered-credential-fallback fix (Fix 2), which
	// made spawn()'s modelTypeFallback arm a SECOND reader of the
	// field: the Case-1 classification site rides the ADVANCE TARGET
	// (models[i+1]) on it so the chain advances past models[1].
	// Final review A: error-path fallback rows ALWAYS carry the
	// advance target now — chain end schedules NO spawn (terminal).
	// Empty modelID reaches the modelTypeFallback arm only from the
	// idle-timeout path, which keeps the legacy defensive fallback
	// (credFailover → c.models[0], modelTypeFallback → c.models[1]).
	modelID string

	// reason (race-error-reason-classification) is the classified,
	// bounded failure reason for the spawn — populated by the Case-1
	// classification site in manage() from the failed attempt's error
	// + stored HTTP status. Zero-value (empty Class) for main spawns
	// and idle-timeout spawns (W4: no error exists to classify there).
	// Consumed by spawn()'s race_spawn publish as additive
	// reason/reason_class/reason_status payload fields.
	reason failureReason
}

// raceCoordinator manages multiple parallel upstream requests
type raceCoordinator struct {
	mu sync.RWMutex

	baseCtx context.Context
	cfg     *ConfigSnapshot
	req     *http.Request
	rawBody []byte

	// interleaved is the X-Proxy-Interleaved-Thinking flag parsed from the
	// incoming request header (handler.go entry). Threaded down through
	// executeRequest → executeInternalRequest (the sole arm since the
	// remove-external-upstream commission deleted the external arm) so
	// race-internal sites have the flag without needing *requestContext
	// (which never crosses into race_executor). See B3 (architecture §4.1).
	interleaved bool

	// Phase 3 / Round 3c C3 — engine + conversationKey reach the
	// race coordinator through the constructor; both are optional
	// (nil-safe) and consumed by execute() + manage().
	engine          *credentiallb.Engine
	conversationKey string

	// sticky is the sticky last-success order registry (constructor
	// injection; nil-safe). Read-only after construction; the attempt
	// failure funnel uses it to unpin a recorded winner whose own
	// attempt failed. Nil (tests, legacy paths) ⇒ no-op.
	sticky *stickyorder.Engine

	requests    []*upstreamRequest
	models      []string
	winner      *upstreamRequest
	winnerIdx   int
	failedCount int

	done     chan struct{} // Closed when a winner is found and finished, or all failed
	streamCh chan struct{} // Signals when streaming can start

	onceStream sync.Once
	onceDone   sync.Once

	// Metrics for logging/monitoring
	startTime     time.Time
	spawnTriggers []spawnTriggerInfo // Track detailed info about why requests were spawned

	// Phase 3 / Task 18 + R3-5 — credential failover bookkeeping. Lives
	// on the coordinator (NOT requestContext — R3-5 keeps the engine
	// stateless about retries; the coordinator is the single owner of
	// the per-race budget and is constructed fresh per race). Mutated
	// only from manage() under c.mu.
	triedCredIDs map[string]bool // mutated only from manage() under c.mu — race-free by construction

	// failoverAttempts is the GLOBAL rotation count (kept for the
	// model_credential_failover attempt_index payload); the rotation
	// BUDGET itself is per-model since the layered-credential-fallback
	// fix (failoverAttemptsByModel below) — the global counter cannot
	// express "m2 still has a rotation left after m1 spent its two".
	failoverAttempts int // mutated only from manage() under c.mu — race-free by construction

	// Layered credential fallback (Fix 2) — PER-MODEL credential
	// rotation state. The chain advances model-by-model
	// (models[0] → models[1] → …), and EACH model gets its own full
	// Layer-1 treatment, so the rotation budget and the W3
	// soonest-expiry single-shot must be tracked per model — the
	// global failoverAttempts counter (kept for the event
	// attempt_index) cannot express "m2 still has 1 rotation left
	// after m1 spent its 2".
	//
	//   failoverAttemptsByModel[m]      — rotations spent against model
	//                                     m's credential pool this
	//                                     request (budget: len(m's
	//                                     credentials)−1).
	//   soonestExpiryAttemptedByModel[m] — the W3 single-shot flag for
	//                                     m (once spent, m's next
	//                                     eligible failure routes
	//                                     straight to model advance).
	//
	// A NEW model entering the chain needs no explicit reset: both maps
	// read missing keys as zero (no rotations spent / single-shot
	// unspent) — "reset appropriately for the new model's credentials"
	// is the zero-value read, not a state mutation.
	//
	// triedCredIDs stays GLOBAL (credential-ID-keyed): a credential
	// already tried this request is the same account everywhere it
	// appears, so not re-rolling it on a later model is correct, and
	// the R3-5 no-double-try invariant stays one set.
	//
	// Mutated only from manage() under c.mu — race-free by construction.
	failoverAttemptsByModel       map[string]int
	soonestExpiryAttemptedByModel map[string]bool

	// Event publishing
	eventBus  *events.Bus
	requestID string

	// Stream deadline error info (set when stream deadline fires with no content)
	streamDeadlineError *FinalErrorInfo

	// liveFirstByteGate (Phase 2 / real-streaming-default) redefines the
	// winner-eligibility predicate from `IsCompleted()` to "first forwardable
	// data chunk" (`GetError()==nil && GetBuffer().TotalLen()>0`). Set by
	// handler.go BEFORE coordinator construction: liveFirstByteGate =
	// !rc.bufferMode && rc.isStream — isStream-scoped (NOT `!bufferMode`
	// alone, which would change non-stream deadline behavior, M3 amendment).
	// The constructor does NOT compute the gate — isStream is a
	// *requestContext field, not a *ConfigSnapshot, and the constructor
	// signature is ConfigSnapshot-based. Buffered mode (header present or
	// isStream=false) is byte-identical to today.
	liveFirstByteGate bool

	// groupPick (load-balance-groups / Q15) is the request's group
	// rewrite record, set by handler.go right after construction
	// (nil for non-group requests). The spawn path copies it onto
	// the MAIN attempt so the W-1 publish site can fire
	// model_member_selected newlyBound-only.
	groupPick *groupPickInfo

	// errorCounter is the ASYNC ERROR METER (2026-11-23 upstream-error
	// observability), injected by handler.go right after construction
	// (the same post-construction injection seam as groupPick above).
	//
	// MAY BE NIL: nil is a no-op (every read of it is nil-guarded), so
	// a legacy/test path that does not wire it keeps today's behavior
	// exactly — no metering, no goroutine, no database write.
	//
	// The counter NEVER writes to the database on the request path:
	// the attempt-failure receipt records into an in-memory map and a
	// background flusher owns every write.
	errorCounter *usage.ErrorCounter

	// wi-7769a812 part 2 — the EXHAUST-ARM FLIP latch (see the gate
	// comment in manage()): true once the Case-1 site has published
	// the chain-end model_failed + model_fallback_exhausted pair for
	// this coordinator (wi-4d2c8e17 LABELS: chain hops emit model_*).
	// One-shot per request; mutated only from manage() under c.mu.
	chainEndPublished bool

	// wi-7769a812 part 2 — the classified reason of the LATEST failed
	// attempt, stored at the Case-1 site for the handler's re-entry
	// gate (FinalFailureReason): the P2 client-attributable fail-fast
	// at the member level ("no more members"). Zero value = no
	// classified failure yet (deadline/idle-only paths) — reads as
	// advance-eligible. Mutated only from manage() under c.mu.
	lastFailReason failureReason
}

// newRaceCoordinator is the test-oriented 6-arg wrapper. It forwards
// the error verbatim (PD-10): an empty model list is a contract
// violation, never an invitation to guess.
func newRaceCoordinator(ctx context.Context, cfg *ConfigSnapshot, req *http.Request, rawBody []byte, models []string, interleaved bool) (*raceCoordinator, error) {
	return newRaceCoordinatorWithEvents(ctx, cfg, req, rawBody, models, nil, "", interleaved, nil, "", false, nil)
}

// newRaceCoordinatorWithEvents (Phase 3 / Round 3c C3) gains two more
// parameters: engine (the Load-Balancing engine; nil-safe) and
// conversationKey (the per-request affinity key). Constructor-only
// injection per W-3 holds end-to-end (cmd/main.go → NewHandler →
// coordinator). The 7th positional arg in NewHandler is the source.
//
// Phase 2 / real-streaming-default adds an 11th positional parameter:
// liveFirstByteGate. When true, the manage-loop winner-eligibility
// predicate swaps from `IsCompleted()` to the first-byte gate
// (GetError()==nil && GetBuffer().TotalLen()>0). The 6-arg wrapper
// (`newRaceCoordinator`) passes false, so direct-constructor test
// callers stay byte-identical to buffered/legacy semantics. The
// production call site is handler.go, which computes the flag
// as `!rc.bufferMode && rc.isStream`.
//
// Sticky last-success ordering adds the 12th positional parameter:
// sticky (the stickyorder.Engine; nil-safe — nil means the feature is
// absent, so the 6-arg wrapper and any direct test construction keep
// byte-identical semantics). The production call site passes
// h.stickyEngine.
func newRaceCoordinatorWithEvents(
	ctx context.Context,
	cfg *ConfigSnapshot,
	req *http.Request,
	rawBody []byte,
	models []string,
	eventBus *events.Bus,
	requestID string,
	interleaved bool,
	engine *credentiallb.Engine,
	conversationKey string,
	liveFirstByteGate bool,
	sticky *stickyorder.Engine,
) (*raceCoordinator, error) {
	// PD-10: an empty list is a CONTRACT VIOLATION, never an invitation
	// to guess. The callers must have already decided 403 (scope) or
	// 502 (unservability) BEFORE construction; the retired fallback
	// silently re-expanded the list to the snapshot's primary model and
	// re-introduced an OUT-OF-SCOPE model — converting the intended 403
	// ScopeExcluded into a real upstream attempt and a 502. The refusal
	// is the second line of defence (the caller guard is the first).
	if len(models) == 0 {
		return nil, fmt.Errorf("race coordinator: empty model list (the caller must resolve 403/502 before construction)")
	}
	return &raceCoordinator{
		baseCtx:           ctx,
		cfg:               cfg,
		req:               req,
		rawBody:           rawBody,
		interleaved:       interleaved,
		engine:            engine,
		conversationKey:   conversationKey,
		sticky:            sticky,
		models:            models,
		requests:          make([]*upstreamRequest, 0, len(models)),
		winnerIdx:         -1,
		done:              make(chan struct{}),
		streamCh:          make(chan struct{}),
		startTime:         time.Now(),
		spawnTriggers:     make([]spawnTriggerInfo, 0),
		liveFirstByteGate: liveFirstByteGate,
		// Phase 3 / Task 19 — per-request tried-set (R3-5: request
		// context, NOT engine state). Initialized here so manage()'s
		// first mutation never sees a nil map.
		triedCredIDs: make(map[string]bool),
		// Layered credential fallback (Fix 2) — per-model rotation
		// state maps (see the field docs above).
		failoverAttemptsByModel:       make(map[string]int),
		soonestExpiryAttemptedByModel: make(map[string]bool),
		eventBus:                      eventBus,
		requestID:                     requestID,
	}, nil
}

// publishEvent publishes an event to the event bus if available
func (c *raceCoordinator) publishEvent(eventType string, data map[string]interface{}) {
	if c.eventBus == nil {
		return
	}
	// Always include request ID for correlation
	if c.requestID != "" {
		data["id"] = c.requestID
	}
	c.eventBus.Publish(events.Event{
		Type:      eventType,
		Timestamp: time.Now().Unix(),
		Data:      data,
	})
}

// Start initiates the race
func (c *raceCoordinator) Start() {
	log.Printf("[RACE] Starting race coordinator with %d models: %v", len(c.models), c.models)

	// Publish race_started event
	c.publishEvent("race_started", map[string]interface{}{
		"models": c.models,
	})

	// 1. Spawn main request (no trigger - it's the initial request)
	c.spawn(modelTypeMain, spawnTriggerInfo{
		trigger:       "",
		failedRequest: -1,
	})

	// 2. Start manager loop
	go c.manage()
}

func (c *raceCoordinator) spawn(mType upstreamModelType, triggerInfo spawnTriggerInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()

	idx := len(c.requests)

	// Assign model based on request type
	var modelID string
	switch mType {
	case modelTypeMain:
		if idx >= len(c.models) {
			log.Printf("[RACE] Cannot spawn main: only %d model(s) available", len(c.models))
			return
		}
		modelID = c.models[0]
	case modelTypeSecond:
		// F1/R5 (wi-4d2c8e17): the hedge must be consumable even for a
		// SINGLE-model list (a member whose chain is empty still gets
		// its own resilience consumed before the group judges it
		// failed). The secondary upstream re-drives models[0] on the
		// model's secondary credential/model (credential-level hedge),
		// so it does not widen model coverage — the old
		// `idx >= len(c.models)` window check wrongly closed it for
		// len==1. Case 2 only fires with exactly one running request,
		// so at most one hedge row is ever created.
		if len(c.models) == 0 {
			log.Printf("[RACE] Cannot spawn second: no model available")
			return
		}
		modelID = c.models[0]
	case modelTypeFallback:
		if len(c.models) < 2 {
			log.Printf("[RACE] Cannot spawn fallback: only %d model(s) available", len(c.models))
			return
		}
		// Layered credential fallback (Fix 2) — the fallback row targets
		// the NEXT model in the chain (models[i+1] for the model that
		// just exhausted its Layer-1 credential rotation), not the
		// hard-coded c.models[1]. The advance target is computed at the
		// Case-1 classification site (fallbackAdvanceTargetLocked) and
		// rides triggerInfo.modelID — the same mechanism as the C1 fix
		// for credFailover rows (spawn never re-derives the model).
		// Final review A: error-path rows ALWAYS carry the advance
		// target — the Case-1 dispatch skips the spawn entirely when
		// none exists (chain end ⇒ terminal, no re-spawn). The legacy
		// empty ⇒ c.models[1] mapping below now serves only the
		// idle-timeout path, whose triggerInfo legitimately carries no
		// modelID (pre-Fix-2 behavior preserved verbatim there).
		if triggerInfo.modelID != "" {
			modelID = triggerInfo.modelID
		} else {
			modelID = c.models[1]
		}
	case modelTypeCredFailover:
		// Phase 3 / Round 3j C1 critical fix — the credFailover row MUST
		// target the SAME model that just 429'd, NOT c.models[0]. The
		// prior code's hard-coded c.models[0] was wrong in a 2-model
		// chain: a fallback-row 429 would have spawned a credFailover
		// attempt running models[1]'s InternalModel on models[0]'s
		// credential pool (wrong model served + wrong-account billing).
		//
		// The trigger info carries the source modelID (C3(2) wiring,
		// populated at the Case-1 classification site from
		// latestReq.modelID). If unset (defensive — should never happen
		// for a real triggerRateLimit spawn), fall back to c.models[0]
		// to preserve the legacy single-model chain.
		//
		// NOTE (B1 separate accounting): this row does NOT consume a
		// spawn-window slot — the idx guard below main/second/fallback
		// does NOT apply here (a 3-cred single-model chain spawns idx
		// 1 and 2 past len(c.models), by design).
		if len(c.models) == 0 {
			log.Printf("[RACE] Cannot spawn cred-failover: no model available")
			return
		}
		if triggerInfo.modelID != "" {
			modelID = triggerInfo.modelID
		} else {
			modelID = c.models[0]
		}
	}

	req := newUpstreamRequest(idx, mType, modelID, c.cfg.RaceMaxBufferBytes)

	// Set flag to use secondary upstream model for second requests
	if mType == modelTypeSecond {
		req.SetUseSecondaryUpstream(true)
	}

	// load-balance-groups / Q15: the group pick rides the MAIN (and
	// second) attempt — models[0] is the sticky-picked member after
	// the Am21 rewrite. Cred-failover and fallback attempts of the
	// member's own chain do not carry it (the member event fires
	// once, on the member's own resolution).
	if (mType == modelTypeMain || mType == modelTypeSecond) && c.groupPick != nil {
		req.groupPick = c.groupPick
	}

	// Phase 3 / Round 3c C3(1) — a credFailover row carries the
	// pre-resolved credential (engine.ExcludeAndReselect output) on the
	// trigger info. Applied BEFORE `go c.execute(req)` below, so the
	// executor's resolveSpecificInternalCredential read is race-free
	// (goroutine start is the happens-before edge).
	if mType == modelTypeCredFailover && triggerInfo.credentialID != "" {
		req.reselectedCredentialID = triggerInfo.credentialID
	}

	c.requests = append(c.requests, req)
	c.spawnTriggers = append(c.spawnTriggers, triggerInfo)

	log.Printf("[RACE] Spawning %s request (id=%d, model=%s, trigger=%s)", mType, idx, modelID, triggerInfo.trigger)

	// Build event data with detailed error info if available
	eventData := map[string]interface{}{
		"request_index": idx,
		"model":         modelID,
		"type":          string(mType),
		"trigger":       string(triggerInfo.trigger),
	}

	// Add detailed error information if this spawn was triggered by an error
	if triggerInfo.trigger == triggerMainError {
		// trigger_reason keeps its key (and its role: the failed
		// attempt's error text) but is now the BOUNDED, redacted
		// detail — an upstream body can no longer flood the payload.
		eventData["trigger_reason"] = triggerInfo.reason.Detail
		eventData["failed_request_index"] = triggerInfo.failedRequest
	}
	// Phase 3 / Task 18 — surface the reselected credential on
	// credFailover spawns (operator observability via the SSE feed).
	// Layered credential fallback Fix 1: the quota class spawns the
	// same modelTypeCredFailover rows, so quota_exceeded spawns carry
	// the identical credential_id + failed_request_index payload shape
	// as rate_limit spawns.
	if (triggerInfo.trigger == triggerRateLimit || triggerInfo.trigger == triggerQuota) && triggerInfo.credentialID != "" {
		eventData["credential_id"] = triggerInfo.credentialID
		eventData["failed_request_index"] = triggerInfo.failedRequest
	}

	// race-error-reason-classification — ADDITIVE enrichment: every
	// trigger that carries a classification publishes the bounded,
	// greppable reason (reason=… status=… detail="…") plus the
	// structured class/status fields. Event name, existing keys, and
	// key semantics are unchanged; idle_timeout spawns (no error to
	// classify) publish nothing extra, byte-identical to before.
	// appendReasonFields fixes the additive key sequence (reason →
	// reason_class → conditional reason_status) in one place.
	if triggerInfo.trigger != "" && triggerInfo.reason.Class != "" {
		appendReasonFields(eventData, triggerInfo.reason)
	}

	// Publish race_spawn event
	c.publishEvent("race_spawn", eventData)

	// Execute in background
	go c.execute(req)
}

func (c *raceCoordinator) manage() {
	// HEARTBEAT / MONITORING LOOP
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	// STREAMING DEADLINE TIMER
	// When StreamDeadline is reached, pick the best buffer and continue streaming.
	// This allows us to start streaming to the client even if the upstream hasn't finished.
	//
	// PRECEDENCE (Phase 1 + Phase 2 / real-streaming-default):
	//   - Buffered mode (X-LLMProxy-Buffer-Response header present OR isStream=false):
	//     coordinator runs with the IsCompleted winner gate; StreamDeadline behaves as
	//     today — promotes a 0-byte best winner and keeps streaming until the hard
	//     deadline or upstream completion.
	//   - Live mode (header absent AND isStream=true): coordinator runs with the
	//     first-byte winner gate (liveFirstByteGate = true). StreamDeadline here
	//     MEANS "no forwardable byte within StreamDeadline ⇒ terminal in-band SSE
	//     error envelope + cancelAll()" (see handleStreamingDeadline 0-byte guard).
	streamDeadlineTimer := time.NewTimer(c.cfg.StreamDeadline)
	defer streamDeadlineTimer.Stop()

	// HARD DEADLINE TIMER
	// When MaxGenerationTime is reached, forcefully terminate all requests.
	// This is the absolute hard timeout for the entire request lifecycle.
	hardDeadlineTimer := time.NewTimer(c.cfg.MaxGenerationTime)
	defer hardDeadlineTimer.Stop()

	// Track when we started monitoring for idle
	idleCheckStart := time.Now()

	for {
		select {
		case <-c.baseCtx.Done():
			c.cancelAll()
			c.onceDone.Do(func() { close(c.done) })
			c.onceStream.Do(func() { close(c.streamCh) })
			return
		case <-streamDeadlineTimer.C:
			// Streaming deadline reached - pick best buffer and continue streaming
			c.handleStreamingDeadline()
			return
		case <-hardDeadlineTimer.C:
			// Hard deadline reached - force end everything
			log.Printf("[RACE] Hard deadline reached after %v, forcing end", time.Since(c.startTime))
			c.handleHardDeadline()
			return
		case <-ticker.C:
			c.mu.Lock()

			// Check for winner eligibility
			// IMPORTANT: Winner is only selected when request is COMPLETED (received [DONE] signal)
			// BUG FIX: Previously selected winner when IsStreaming() was true, which caused
			// premature winner selection when request finishes within idle timeout.
			// The correct behavior: buffer > wait till DONE > select winner
			//
			// Phase 2 / real-streaming-default — live-mode winner eligibility
			// is REDEFINED to "first forwardable data chunk" (the attempt's
			// streamBuffer transitions from 0 to >=1 chunk):
			// `req.GetError()==nil && req.GetBuffer().TotalLen()>0`.
			// Buffered mode (and isStream=false requests, M3) keep the
			// original IsCompleted gate verbatim — byte-identical to today.
			//
			// CONSTRAINT (pinned gate form, amendment #8): the swap lands
			// in the EXISTING manage-loop ticker arm with `onceStream`
			// single-close semantics (:431), the deadline guard's reuse of
			// the winner-nil check (:653-655), and the cancel-and-exit
			// (:440-446) untouched. NO per-attempt atomic first-byte flag.
			if c.winner == nil {
				for i, req := range c.requests {
					// Phase 2 / real-streaming-default — STRICT mode switch
					// (review fix; plan :572-574, :640, CONSTRAINTS :609):
					// the live-mode gate REPLACES the IsCompleted gate, it
					// is not an OR-superset over it. The OR form had a
					// corner defect: a live-mode attempt that completed
					// with err==nil but TotalLen()==0 (upstream emitted
					// only [DONE]/comments) satisfied the IsCompleted arm
					// and WON — a phantom 0-byte 200 stream that preempts
					// fallback and sidesteps the task-2.2 0-byte guard.
					// In live mode ONLY `TotalLen()>0 && err==nil` is
					// eligible; buffered mode (and isStream=false, M3)
					// keeps the IsCompleted gate verbatim.
					var eligible bool
					if c.liveFirstByteGate {
						// F3 (wi-4d2c8e17): "forwardable data" means
						// real MODEL CONTENT, not framing. A
						// content-less 200 that emits only finish +
						// [DONE] bumps TotalLen but must NOT win.
						eligible = req.GetError() == nil && req.GetBuffer().HasModelContent()
					} else {
						// Buffered / non-stream: completed AND has
						// actual content (F3 — same empty-200 guard).
						eligible = req.IsCompleted() && req.GetError() == nil && req.GetBuffer().HasModelContent()
					}
					if eligible {
						// We found a potential winner!
						// Preference: earlier requests (lower index)
						if c.winner == nil || i < c.winnerIdx {
							c.winner = req
							c.winnerIdx = i

							// Enhanced logging with timing and buffer stats
							elapsed := time.Since(c.startTime)
							bufferLen := req.GetBuffer().TotalLen()
							log.Printf("[RACE] Winner selected: request %d (%s, %s) after %v, buffer=%d bytes",
								i, req.modelType, req.modelID, elapsed.Round(time.Millisecond), bufferLen)

							// Publish race_winner_selected event
							c.publishEvent("race_winner_selected", map[string]interface{}{
								"winner_index": c.winnerIdx,
								"winner_type":  string(c.winner.modelType),
								"winner_model": c.winner.modelID,
								"duration_ms":  elapsed.Milliseconds(),
								"buffer_bytes": bufferLen,
							})

							c.onceStream.Do(func() { close(c.streamCh) })
						}
					}
				}
			}

			// If we have a winner, stop all other attempts and exit management loop.
			// The winning attempt will continue to stream into its buffer,
			// and the handler will read from that buffer.
			if c.winner != nil {
				c.mu.Unlock()
				c.cancelAllExcept(c.winner)
				// We don't close c.done here yet, but we can exit the manager loop.
				// c.done will be closed when the context is cancelled.
				return
			}
			// Spawning logic (on failure or idle)
			//
			// Phase 3 / Round 3c — C1 HOISTED ADMISSION GATE (replaces the
			// pre-Phase-3 window check `len(c.requests) < len(c.models)`):
			//    gate := modelAttempts < len(models) || credFailoverEligibleWithBudget()
			// modelAttempts counts ONLY modelType ∈ {main, second, fallback}
			// (B1 separate accounting — modelTypeCredFailover rows are EXEMPT
			// from the window count and from the all-failed accounting below).
			// The hoisted form is what lets the core scenario (3 creds /
			// 1 model / no fallback chain: `1 < 1` false from the first
			// failure) get its FULL failover chain before terminal.
			modelAttempts := c.modelAttemptCountLocked()
			credEligible := c.credFailoverEligibleLocked()
			// wi-7769a812 part 2 — the EXHAUST-ARM FLIP. In part-1 code
			// the gate rode solely on `modelAttempts < len || credEligible`;
			// at a chain-end member's failure modelAttempts == len exactly,
			// so when the rotation budget was spent/W3 one-shot closed the
			// rest, the gate shut BEFORE the Case-1 site could run and the
			// chain-end failure resolved silently — the exhaust arm at the
			// advance site was UNREACHABLE (POK
			// group-fallback-exhaust-arm-unreachable-p1). Part 2's
			// exhaustive fallback makes the arm live: a chain-end failure
			// that no spawn branch will consume must STILL reach Case-1
			// once, to publish model_failed + model_fallback_exhausted
			// (payload contract: to_model ABSENT). chainEndPublished is
			// a one-shot latch under c.mu — after the publish, the gate
			// shuts again and the all-failed resolution below proceeds.
			chainEndPending := modelAttempts >= len(c.models) && !c.chainEndPublished
			gate := modelAttempts < len(c.models) || credEligible || chainEndPending
			spawnedCredFailover := false
			if c.winner == nil && gate {
				running := 0
				for _, r := range c.requests {
					if !r.IsDone() {
						running++
					}
				}

				shouldSpawn := false
				var triggerInfo spawnTriggerInfo

				if running < c.cfg.RaceMaxParallel {
					// Case 1: Latest request failed - spawn fallback directly (skip retry with same model)
					latestReq := c.requests[len(c.requests)-1]
					if latestReq.IsDone() && latestReq.GetError() != nil {

						// race-error-reason-classification — classify ONCE
						// per failed attempt (bounded + redacted detail),
						// then reuse across the credFailover branch, the
						// model-fallback branch, and the log line. The raw
						// error string never reaches an event payload or a
						// [RACE] log line unbounded again.
						failReason := classifyRequestFailure(latestReq)

						// wi-7769a812 part 2 — store the classified reason
						// of the LATEST failed attempt on the coordinator
						// (under c.mu, mutated only from manage()). The
						// handler's re-entry gate reads it via
						// FinalFailureReason() to apply the P2
						// client-attributable fail-fast at the member level
						// ("no more members").
						c.lastFailReason = failReason

						// wi-7769a812 part 2 / USER RULING D3 — feed the
						// skip cache on LIMIT-CLASS failures ONLY (never
						// 5xx/timeouts/auth). The mark benches the failed
						// (credential, wire-model) AND (provider,
						// wire-model) pair for the config TTL so selection
						// becomes health-aware (Phase-0 A2 fix). Read of
						// latestReq.resolved mirrors the existing
						// credFailoverPlanLocked site (:1823-era precedent):
						// the row is DONE-failed here, its executor write
						// long since retired.
						modelScope, modelMarked, upstreamDemoted := c.markUpstreamSkipLocked(latestReq)

						// ── HOISTED CRED-FAILOVER BRANCH (Round 3c C1;
						// Tasks 18-20; layered credential fallback Fix 1) ──
						// rate-limit OR quota-class failure AND internal
						// multi-credential model AND pre-first-byte (race
						// guard: c.winner == nil per Task 23 — framing
						// headers + ": connected" carry no model content)
						// AND per-model retry budget remaining ⇒
						// ExcludeAndReselect + same-model
						// modelTypeCredFailover spawn INSTEAD of model
						// fallback. Precedence: credential failover
						// BEFORE model switching — per model, not just
						// for models[0] (Fix 2).
						plan := c.credFailoverPlanLocked(latestReq)
						// [MODEL-SKIP] — emitted AFTER the rotation
						// decision and with the REAL outcome: the
						// credential-layer cooldown exists only when the
						// rotation actually happened (the F-8 shape: the
						// rotation budget can be spent before the
						// exclusion is written).
						if upstreamDemoted && !modelMarked {
							var rotation string
							var cooldown time.Duration
							if plan != nil {
								rotation = plan.credentialID
								cooldown = plan.cooldown
							}
							logModelScopeSkip(modelScopeSkipLog{
								lane:        "race",
								model:       latestReq.modelID,
								credID:      latestReq.resolved.CredentialID,
								scope:       modelScope,
								upstreamTTL: c.cfg.UpstreamSkipCacheTTL,
								rotation:    rotation,
								cooldown:    cooldown,
							})
						}
						if plan != nil {
							c.mu.Unlock()
							c.publishCredentialFailover(latestReq.modelID, plan.fromCredentialID, plan.credentialID, plan)
							c.spawn(modelTypeCredFailover, spawnTriggerInfo{
								trigger:       triggerForClass(plan.class),
								failedRequest: latestReq.id,
								credentialID:  plan.credentialID,
								// Phase 3 / Round 3j C1 critical fix —
								// ride the source modelID on the trigger
								// info so spawn() targets the SAME model
								// that failed (not c.models[0]).
								modelID: latestReq.modelID,
								// race-error-reason-classification — the
								// classified reason rides the trigger
								// info into the race_spawn payload.
								reason: failReason,
							})
							c.mu.Lock()
							// Budget bookkeeping (Task 19 / R3-5 — mutated only
							// from manage() under c.mu — race-free by construction).
							c.failoverAttempts++
							c.triedCredIDs[plan.credentialID] = true
							c.failoverAttemptsByModel[latestReq.modelID]++
							if plan.soonestExpiry {
								// W3 single-shot: the SoonestExpiry attempt is
								// spent for THIS model; the NEXT eligible
								// failure of the same model routes straight to
								// model advance (no double spawn, no loop).
								// Fix 2: per-model flag — a later model in the
								// chain starts with its own unspent single-shot.
								c.soonestExpiryAttemptedByModel[latestReq.modelID] = true
							}
							spawnedCredFailover = true
							// Skip the model-fallback spawn this tick — the
							// credFailover row IS this tick's spawn.
						} else {
							// Bounded classified log line — the raw errMsg
							// (which can embed a whole upstream error body
							// on the context-overflow path) stays out of
							// the server log.
							// Layered credential fallback (Fix 2) — the
							// chain advances to the NEXT model after the
							// failed one, so every model in the chain gets
							// its Layer-1 credential rotation.
							// Final review A: hasAdvance distinguishes a
							// real advance target from chain-end /
							// not-in-chain. NO advance target ⇒ genuinely
							// TERMINAL — no spawn is scheduled (the
							// legacy empty ⇒ c.models[1] mapping would
							// re-spawn an already-exhausted model, a
							// wrong-model retry in the C1 family); the
							// race resolves as failed for this path.
							advanceTarget, hasAdvance := c.fallbackAdvanceTargetLocked(latestReq.modelID)
							// wi-7769a812 part 2 — P2 fail-fast (spec item 6):
							// a client-attributable failure (400/413/415/422/
							// client-cancelled) stops the CHAIN here — no
							// advance, the group's fallback is honestly
							// exhausted for this request. The failure is the
							// client payload's, not the pool's; advancing
							// would thrash every member with the same
							// guaranteed-400 bytes.
							if hasAdvance && !memberAdvanceBlocked(failReason) {
								log.Printf("[RACE] Latest request %d failed: %s, spawning fallback directly", latestReq.id, failReason)
								// MODEL-layer observability (wi-4d2c8e17 —
								// LABELS): a CHAIN hop is a MODEL fallback,
								// not a group-member event. Emits the
								// model_* vocabulary and NEVER asserts
								// group membership (no group_id /
								// member_id) — the chain target may not be
								// a group member at all.
								c.publishModelFallback("model_failed", latestReq.modelID, latestReq.modelID, failReason.String())
								c.publishModelFallback("model_fallback_attempted", latestReq.modelID, advanceTarget, failReason.String())
								c.publishModelFallback("model_fallback_advanced", latestReq.modelID, advanceTarget, failReason.String())
								shouldSpawn = true
								triggerInfo = spawnTriggerInfo{
									trigger:       triggerMainError,
									failedRequest: latestReq.id,
									reason:        failReason,
									modelID:       advanceTarget,
								}
							} else {
								log.Printf("[RACE] Latest request %d failed: %s; advance ended — no untried target or client-attributable failure; chain end, terminal", latestReq.id, failReason)
								// MODEL-layer observability: the failed model
								// was the chain's LAST (or not in the chain,
								// or the failure is client-attributable and
								// the chain MUST NOT advance) — the MODEL
								// fallback is exhausted (not the group's).
								c.publishModelFallback("model_failed", latestReq.modelID, latestReq.modelID, failReason.String())
								c.publishModelFallback("model_fallback_exhausted", latestReq.modelID, "", failReason.String())
								c.chainEndPublished = true
							}
						}
					}

					// Case 2: Main request is idle (Parallel race retry)
					// Phase 3 / Round 3c W4 (RE-SCOPE of Round-3b ruling iii):
					// this path spawns second/fallback UNCHANGED — at
					// idle-spawn time NO error exists to classify
					// (latestReq.GetError() is nil for a stalled-but-
					// unfinished request). The stalled attempt's eventual
					// 429 is adjudicated by Case 1 above, which the C1
					// hoisted gate makes reachable in the multi-attempt
					// environment this spawn creates.
					// FIXED: Now uses IsIdle() which tracks last activity time during streaming
					// This correctly detects idle even after the request has started streaming
					if !shouldSpawn && !spawnedCredFailover && c.cfg.RaceParallelOnIdle && len(c.requests) == 1 {
						mainReq := c.requests[0]
						// Check for idle in two ways:
						// 1. statusRunning: hasn't received first byte yet (use start time)
						// 2. statusStreaming: has received data but is now idle (use last activity time)
						if mainReq.GetStatus() == statusRunning {
							// Haven't received first byte yet - check from start time
							if time.Since(idleCheckStart) > time.Duration(c.cfg.IdleTimeout) {
								log.Printf("[RACE] Main request idle (no first byte), spawning parallel request")
								shouldSpawn = true
								triggerInfo = spawnTriggerInfo{
									trigger:       triggerIdleTimeout,
									failedRequest: -1,
								}
							}
						} else if mainReq.IsIdle(time.Duration(c.cfg.IdleTimeout)) {
							// Has received data but is now idle
							log.Printf("[RACE] Main request idle (no data for %v), spawning parallel request", time.Duration(c.cfg.IdleTimeout))
							shouldSpawn = true
							triggerInfo = spawnTriggerInfo{
								trigger:       triggerIdleTimeout,
								failedRequest: -1,
							}
						}
					}
				}

				if spawnedCredFailover {
					// credFailover row already spawned this tick — skip the
					// model-fallback spawn path below.
				} else if shouldSpawn {

					c.mu.Unlock()

					if triggerInfo.trigger == triggerIdleTimeout {
						// On idle timeout: spawn both second AND fallback together
						c.spawn(modelTypeSecond, triggerInfo)
						if len(c.models) > 1 {
							c.spawn(modelTypeFallback, triggerInfo)
						}
					} else {
						// On error: spawn fallback directly (skip retry with same model)
						if len(c.models) > 1 {
							c.spawn(modelTypeFallback, triggerInfo)
						} else {
							log.Printf("[RACE] Main failed but no fallback available")
						}
					}

					c.mu.Lock()
				}
			}

			// If no winner and reached max parallel attempts, check if all failed
			//
			// Phase 3 / B1 amendment: the accounting counts MODEL attempts only
			// (modelTypeCredFailover rows are exempt). Terminal fires when every
			// request has failed AND no credFailover row was just spawned (that
			// row is still running); after credential exhaustion the flow falls
			// through to the model-fallback spawn above when len(c.models) > 1
			// — the spawn advances to the next model in the chain (see
			// fallbackAdvanceTargetLocked). Final review A: an error-path
			// tick with NO advance target (failed model is the chain's
			// last) is TERMINAL — no spawn is scheduled and the
			// all-failed resolution below fires; the legacy c.models[1]
			// mapping survives only on the idle-timeout path.
			// F2 (wi-4d2c8e17) — the terminal resolution must ALSO fire
			// when the chain-end latch is set, even though
			// modelAttempts < len(c.models). A client-attributable
			// head failure (400/413/415/422/cancel) legitimately STOPS
			// the chain (P2 fail-fast) without spawning the remaining
			// models; the old `modelAttempts >= len` gate then never
			// opened, nothing armed, and the manage loop spun to the
			// hard deadline returning "Request timeout" instead of the
			// upstream 400. c.chainEndPublished is the one-shot latch
			// the else-branch above sets for exactly that terminal.
			if c.winner == nil && !spawnedCredFailover && (modelAttempts >= len(c.models) || c.chainEndPublished) {
				allFailed := true
				for _, r := range c.requests {
					if !r.IsDone() || r.GetError() == nil {
						allFailed = false
						break
					}
				}
				if allFailed {
					log.Printf("[RACE] All requests failed")

					// Collect all error details. Per-row `error` is the
					// bounded/redacted text; `reason` is the additive
					// classified form (race-error-reason-classification).
					errors := make([]map[string]interface{}, 0, len(c.requests))
					for _, r := range c.requests {
						if r.GetError() != nil {
							rReason := classifyRequestFailure(r)
							row := map[string]interface{}{
								"request_index": r.id,
								"model":         r.modelID,
								"type":          string(r.modelType),
								"error":         rReason.Detail,
							}
							appendReasonFields(row, rReason)
							errors = append(errors, row)
						}
					}

					// Publish race_all_failed event with detailed error info
					c.publishEvent("race_all_failed", map[string]interface{}{
						"total_attempts": len(c.requests),
						"duration_ms":    time.Since(c.startTime).Milliseconds(),
						"errors":         errors,
					})

					c.mu.Unlock()
					c.onceDone.Do(func() { close(c.done) })
					c.onceStream.Do(func() { close(c.streamCh) })
					return
				}
			}

			c.mu.Unlock()
		}
	}
}

// handleStreamingDeadline picks the best buffer when StreamDeadline is reached
// Per the unified race retry design:
// - Pick the request with the most content (best candidate to continue)
// - DON'T cancel the winner - let it continue streaming until complete or hard deadline
// - Cancel only the other requests
//
// Phase 2 / real-streaming-default — live-mode 0-byte guard (M3 + amendment #8).
// When liveFirstByteGate is true, the predicate inside the manage-loop ticker
// arm is the first-byte gate, so a deadline fire with all buffers empty MUST
// surface as an in-band SSE error envelope + all attempts cancelled (today's
// behavior promotes a 0-byte winner and keeps streaming — wrong for live mode).
// Buffered mode keeps today's behavior byte-identical.
func (c *raceCoordinator) handleStreamingDeadline() {
	c.mu.Lock()

	if c.winner != nil {
		c.mu.Unlock()
		return // Already have a winner
	}

	log.Printf("[RACE] Streaming deadline reached after %v, picking best buffer", time.Since(c.startTime))

	// Find request with most content (best candidate to continue)
	// If all buffers are equal, prefer the first (main) request
	var best *upstreamRequest
	var bestLen int64 = -1 // Start at -1 so first request always gets selected

	for _, req := range c.requests {
		if req != nil && !req.IsDone() {
			bufferLen := req.GetBuffer().TotalLen()
			if bufferLen > bestLen {
				best = req
				bestLen = bufferLen
			}
		}
	}

	// If we have a winner (even with 0 bytes), stream it
	// Only error if no requests exist at all
	if best != nil {
		// Phase 2 / real-streaming-default — LIVE-MODE 0-BYTE GUARD.
		// In buffered mode, today promotes a 0-byte winner and keeps
		// streaming (unaffected). In live mode, a 0-byte deadline fire
		// means "no forwardable byte within StreamDeadline" — surface as
		// an in-band SSE error envelope + cancelAll (the no-content
		// branch below), instead of forwarding a phantom 0-byte winner.
		if c.liveFirstByteGate && bestLen == 0 {
			log.Printf("[RACE] Live-mode deadline 0-byte guard firing: no forwardable byte within StreamDeadline")

			// Build error info for the handler to use
			errInfo := c.getFinalErrorInfoLocked()
			errInfo.Message = "Request timeout - no response received"
			c.streamDeadlineError = &errInfo

			c.publishEvent("race_all_failed", map[string]interface{}{
				"total_attempts": len(c.requests),
				"duration_ms":    time.Since(c.startTime).Milliseconds(),
				"reason":         "streaming_deadline_no_content_live",
			})

			c.onceDone.Do(func() { close(c.done) })
			c.onceStream.Do(func() { close(c.streamCh) })

			// PINNED cancellation form (C2 / W1): capture the request
			// set under the held c.mu, RELEASE the lock, THEN cancel.
			// cancelAll → cancelAllExcept → c.mu re-acquires at :760;
			// `req.Cancel()` itself only acquires `r.mu` and is not the
			// deadlock source, but the pinned form keeps one shape.
			// Releasing first also matches the codebase pattern at
			// :441-446 (cancel-and-exit). The deferred unlock is
			// REMOVED in this live-guard branch (W1) — the explicit
			// Unlock() below replaces it; double-unlock would fail-fast.
			c.mu.Unlock()
			c.cancelAll()
			return
		}

		c.winner = best
		c.winnerIdx = best.id
		// Sticky last-success: a deadline pick is a best-partial
		// artifact, never a delivered success — mark it so the
		// record sites skip it.
		best.deadlinePick = true

		log.Printf("[RACE] Picked best buffer: request %d (%s, %s) with %d bytes",
			best.id, best.modelType, best.modelID, bestLen)

		// Publish race_deadline_pick event
		c.publishEvent("race_deadline_pick", map[string]interface{}{
			"winner_index": c.winnerIdx,
			"winner_type":  string(best.modelType),
			"winner_model": best.modelID,
			"buffer_bytes": bestLen,
			"duration_ms":  time.Since(c.startTime).Milliseconds(),
		})

		// Signal that streaming can start
		c.onceStream.Do(func() { close(c.streamCh) })

		// DON'T cancel the winner - let it continue streaming until complete or hardDeadline
		// This is per the unified race retry design: "Continue streaming winner until complete or hard deadline"
		// The winner was picked because it has the most content, so we want to keep receiving more data.

		// Cancel only the other requests
		for _, req := range c.requests {
			if req != nil && req != best {
				req.Cancel()
			}
		}
		c.mu.Unlock()
	} else {
		// No content at all - all failed or no requests started
		log.Printf("[RACE] Streaming deadline reached, no content available")

		// Build error info for the handler to use
		errInfo := c.getFinalErrorInfoLocked()
		errInfo.Message = "Request timeout - no response received"
		c.streamDeadlineError = &errInfo

		c.publishEvent("race_all_failed", map[string]interface{}{
			"total_attempts": len(c.requests),
			"duration_ms":    time.Since(c.startTime).Milliseconds(),
			"reason":         "streaming_deadline_no_content",
		})

		c.onceDone.Do(func() { close(c.done) })
		c.onceStream.Do(func() { close(c.streamCh) })

		// Match the live-guard sequencing: release c.mu before cancelAll
		// to avoid the c.mu re-entrance chain (cancelAllExcept :760).
		// Buffered mode callers benefit from the same safe ordering
		// (today's defer-form Unlock would also be safe, but this
		// single form keeps both branches consistent).
		c.mu.Unlock()
		c.cancelAll()
	}
}

// handleHardDeadline forcefully terminates all requests when MaxGenerationTime is reached
// This is the absolute hard timeout - no requests are allowed to continue past this point.
func (c *raceCoordinator) handleHardDeadline() {
	c.mu.Lock()
	defer c.mu.Unlock()

	log.Printf("[RACE] Hard deadline reached, cancelling all requests")

	// Publish race_hard_deadline event
	c.publishEvent("race_hard_deadline", map[string]interface{}{
		"duration_ms": time.Since(c.startTime).Milliseconds(),
	})

	// Cancel ALL requests immediately (including winner if any)
	for _, req := range c.requests {
		if req != nil {
			req.Cancel()
		}
	}

	// Signal done
	c.onceDone.Do(func() { close(c.done) })
	c.onceStream.Do(func() { close(c.streamCh) })
}

func (c *raceCoordinator) cancelAll() {
	c.cancelAllExcept(nil)
}

// cancelAllExcept cancels all requests except the winner.
// Each call to req.Cancel() performs full cleanup:
//   - Cancels the request context
//   - Drains and closes the HTTP response body
//   - Releases the stream buffer
func (c *raceCoordinator) cancelAllExcept(winner *upstreamRequest) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, req := range c.requests {
		if req != winner {
			req.Cancel()
		}
	}
}

// execute is a wrapper for executeRequest.
//
// Phase 3 / Tasks 4 + 6 + race-coordinator-level wiring (Round 3c C3):
// receive the per-coordinator engine + conversationKey from the
// constructor; forward them down to executeRequest on every call so
// the publish site has them.
func (c *raceCoordinator) execute(req *upstreamRequest) {
	// Create context for this specific attempt
	ctx, cancel := context.WithCancel(c.baseCtx)
	req.SetContext(ctx, cancel)

	// Build the per-request "publish model_credential_selected" callback
	// bound to this coordinator's eventBus. The callback reads
	// NewlyBound off the resolved struct (already populated by
	// executeInternalRequest) and fires the event on the bus.
	var publish func(modelID string, cred models.ResolvedCredential)
	if c.eventBus != nil && c.engine != nil {
		publish = func(modelID string, cred models.ResolvedCredential) {
			keyPrefix := c.conversationKey
			if len(keyPrefix) > 8 {
				keyPrefix = keyPrefix[:8]
			}
			c.eventBus.Publish(events.Event{
				Type:      "model_credential_selected",
				Timestamp: time.Now().Unix(),
				Data: map[string]interface{}{
					"model_id":                modelID,
					"credential_id":           cred.CredentialID,
					"conversation_key_prefix": keyPrefix,
					"id":                      c.requestID,
				},
			})
		}
	}

	// load-balance-groups / Q15: the member-resolution observability
	// event, published at the SAME W-1 site — newlyBound-ONLY (the
	// GROUP pick's W-1 signal, mirroring the
	// model_credential_selected first-binding asymmetry; do not spam
	// every request). Payload per the plan: {group_id, member
	// model_id, upstream_provider, upstream_model}. Non-group
	// traffic keeps model_credential_selected unchanged.
	var publishMember func(memberID string, cred models.ResolvedCredential)
	if c.eventBus != nil && c.groupPick != nil {
		gp := c.groupPick
		publishMember = func(memberID string, cred models.ResolvedCredential) {
			payload := map[string]interface{}{
				"group_id":          gp.GroupID,
				"member_id":         memberID,
				"upstream_provider": cred.Provider,
				"upstream_model":    cred.InternalModel,
				"id":                c.requestID,
			}
			// group-backup-members / D5 observability: the
			// additive `pool` field rides on the same event as
			// reason / reason_class. It is emitted ONLY for a
			// BACKUP-pool serve ("backup" — every default member
			// in the run's exclusion set had failed); a
			// default-pool serve leaves the field ABSENT (the
			// FE's existing default branch — no "default" value
			// is ever emitted). The enclosing `c.groupPick != nil`
			// guard means a group rewrite always happened.
			if gp.Pool == models.PoolBackup {
				payload["pool"] = models.PoolBackup
			}
			// group-backup-members / D8 observability: the
			// additive `binding` field marks a selection-time
			// repair — the conversation's sticky binding pointed
			// at a member that left the group, so the binding was
			// discarded and the member re-picked. Omitted unless
			// the condition occurs (same additive style as the
			// `pool` field above: present only on the condition,
			// absent otherwise).
			if gp.BindingStale {
				payload["binding"] = "stale"
			}
			c.eventBus.Publish(events.Event{
				Type:      "model_member_selected",
				Timestamp: time.Now().Unix(),
				Data:      payload,
			})
		}
	}
	req.onMemberSelected = publishMember

	err := executeRequest(ctx, c.cfg, c.req, c.rawBody, req, c.interleaved, c.conversationKey, c.engine, publish)

	// F3 (wi-4d2c8e17): a completed attempt with NO forwardable model
	// content (an empty 200 that emitted only finish + [DONE] framing)
	// is NOT a usable success. Treat it as a failure so the chain
	// advances instead of the empty payload being declared a winner
	// (or, after the winner-gate fix, hanging the race).
	if err == nil && !req.GetBuffer().HasModelContent() {
		err = fmt.Errorf("empty upstream response (no model content)")
	}

	if err != nil {
		req.MarkFailed(err)
		// Sticky last-success invalidation (winner-matched inside the
		// engine): a failed attempt of the RECORDED winner unpins the
		// slot; any other model's failure is a no-op. Cred-failover
		// exhaustion needs no separate hook — every failover attempt
		// already flowed through here. Mid-attempt cancels surface as
		// ctx.Err()/context.Canceled through executeRequest and land
		// here too (accepted transient unpin, design §8.12).
		//
		// #5 (toolcall-buffer-integrity): a LOCAL tool-call-id rejection
		// is client-attributable — no upstream was contacted, so the
		// failure says NOTHING about the recorded winner's health.
		// Unpinning it would discard a healthy binding over a payload no
		// upstream ever saw (the same mis-attribution class the D-1
		// meter exclusion closed). Every other failure still invalidates.
		if c.cfg.stickyActive(c.conversationKey) && !isLocalValidationFailure(req.GetError()) {
			c.sticky.InvalidateOnFailure(c.conversationKey, req.modelID)
		}
		// race-error-reason-classification — the [RACE] log line and the
		// event payload carry the classified, bounded reason; the raw
		// error (which can embed an entire upstream error body on the
		// context-overflow path) never reaches a log or payload
		// unbounded.
		failReason := classifyRequestFailure(req)
		log.Printf("[RACE] Request %d failed: %s", req.id, failReason)

		// 2026-11-23 upstream-error observability — meter the FAILED
		// ATTEMPT here: this is the one site where the attempted
		// model id, the upstream HTTP status and the upstream error
		// envelope are simultaneously known.
		c.meterAttemptError(req, failReason)

		// Publish race_request_failed event with detailed error info.
		// Existing keys unchanged (`error` is the same error text, now
		// bounded + redacted); reason/reason_class/reason_status are
		// additive (appendReasonFields fixes their key sequence).
		failEventData := map[string]interface{}{
			"request_index": req.id,
			"model":         req.modelID,
			"type":          string(req.modelType),
			"error":         failReason.Detail,
		}
		appendReasonFields(failEventData, failReason)
		c.publishEvent("race_request_failed", failEventData)
	} else {
		req.MarkCompleted()
		log.Printf("[RACE] Request %d completed successfully", req.id)
	}
}

// meterAttemptError records ONE upstream failure observation for the
// ATTEMPTED MODEL (the group member — never the group alias), keyed by
// the TRUE UPSTREAM status.
//
// 2026-11-23 upstream-error observability. The attempt-failure receipt
// is the capture point because it is the only site where all three
// facts are simultaneously known: the attempted model id, the upstream
// HTTP status, and the upstream error envelope.
//
// THE STATUS IS THE UPSTREAM'S, NEVER THE CLIENT'S: it comes from
// upstreamRequest.GetHTTPStatus() — the value the executor stored via
// SetHTTPStatus when the provider answered with a non-2xx. The
// client-facing status (the 200 of an already-committed SSE stream, or
// the derived envelope status the relay sends) is a DIFFERENT wire and
// is never recorded here.
//
// NOTHING IS WRITTEN ON THIS PATH: the counter aggregates into an
// in-memory map under a small mutex and its background flusher owns
// every database write. A synchronous write here would put a database
// round-trip on the live request path — a standing no-go.
//
// ONLY REAL UPSTREAM HTTP FAILURES ARE METERED (status >= 400): a
// cancelled attempt (the race loser), a connection error and a
// proxy-side failure carry no upstream status and are not upstream
// errors.
//
// F1 (FIX ITERATION 1): the MODEL-LAYER suppression path
// (race_executor.go:507) fabricates a 429 — it sets
// SetHTTPStatus(429) and returns a *suppressedAttemptError, but
// there is NO upstream HTTP response behind it. isSuppressedAttempt
// is the PRECISE discriminator: it is true ONLY for that synthetic
// error (created at that single site and nowhere else), so no real
// upstream failure is excluded and no fabricated status is recorded.
// The exclusion is OBSERVATION-ONLY: it does not change suppression,
// classification, rotation or advance semantics.
func (c *raceCoordinator) meterAttemptError(req *upstreamRequest, fr failureReason) {
	if c == nil || c.errorCounter == nil || req == nil {
		return
	}
	// F1: the suppression path fabricates a 429 — never meter it.
	if isSuppressedAttempt(req.GetError()) {
		return
	}
	// toolcall-buffer-integrity: the LOCAL tool-call-id validation
	// fabricates a 400 — the rejection is decided BEFORE any upstream is
	// contacted (race_executor.go convertToProviderRequest →
	// executeInternalRequest stamps SetHTTPStatus(400)). Recording it
	// would inflate the model's upstream-error rate/heat for a failure
	// the upstream never saw. isLocalValidationFailure is the PRECISE
	// discriminator (errors.Is on that one sentinel — the F1 pattern), so
	// no real upstream 400 is excluded. OBSERVATION-ONLY: it does not
	// change the client-facing 400, the common-status agreement, the
	// rotation gate (401/403/limit classes only) or the fail-fast advance
	// (clientAttributableStatuses rides the STATUS, not this exclusion).
	if isLocalValidationFailure(req.GetError()) {
		return
	}
	status := req.GetHTTPStatus()
	if status < 400 {
		return
	}
	modelID := req.modelID
	if modelID == "" {
		return
	}
	upstreamType, upstreamCode := upstreamErrorEnvelope(req.GetError())
	// The SAMPLE is the already-sanitized, already-bounded reason
	// detail — the same text the [RACE] log line above carries. The
	// raw upstream body never reaches the counter, and the message is
	// NEVER part of the fingerprint.
	c.errorCounter.Record(modelID, status, upstreamType, upstreamCode, fr.Detail)
}

// GetWinner returns the winner request
func (c *raceCoordinator) GetWinner() *upstreamRequest {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.winner
}

// WaitForWinner blocks until a winner is found or all requests fail
func (c *raceCoordinator) WaitForWinner() *upstreamRequest {
	select {
	case <-c.streamCh:
		return c.GetWinner()
	case <-c.done:
		return c.GetWinner()
	case <-c.baseCtx.Done():
		return nil
	}
}

// GetCommonFailureStatus returns the HTTP status code if all failed requests share the same status, else 0
func (c *raceCoordinator) GetCommonFailureStatus() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.getCommonFailureStatusLocked()
}

// RaceStats contains statistics about a completed race
type RaceStats struct {
	TotalRequests   int           `json:"total_requests"`
	WinnerType      string        `json:"winner_type"`
	WinnerModel     string        `json:"winner_model"`
	WinnerIndex     int           `json:"winner_index"`
	Duration        time.Duration `json:"duration"`
	SpawnTriggers   []string      `json:"spawn_triggers"`
	FailedCount     int           `json:"failed_count"`
	WinnerBufferLen int64         `json:"winner_buffer_bytes"`
}

// GetStats returns statistics about the race for logging/metrics
func (c *raceCoordinator) GetStats() RaceStats {
	c.mu.RLock()
	defer c.mu.RUnlock()

	stats := RaceStats{
		TotalRequests: len(c.requests),
		WinnerIndex:   c.winnerIdx,
		Duration:      time.Since(c.startTime),
		FailedCount:   c.failedCount,
	}

	// Convert spawn triggers to strings
	for _, t := range c.spawnTriggers {
		stats.SpawnTriggers = append(stats.SpawnTriggers, string(t.trigger))
	}

	// Winner info
	if c.winner != nil {
		stats.WinnerType = string(c.winner.modelType)
		stats.WinnerModel = c.winner.modelID
		stats.WinnerBufferLen = c.winner.GetBuffer().TotalLen()
	}

	return stats
}

// GetRequestStatuses now lives with the Phase 3 Task 18 helpers at the
// bottom of this file (S4 — credFailover rows surfacing). The original
// three-key shape (main/second/fallback) is preserved; the additive
// cred_failover_<n> keys extend it without breaking legacy readers.

// GetStreamDeadlineError returns the error info if stream deadline fired with no content
func (c *raceCoordinator) GetStreamDeadlineError() *FinalErrorInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.streamDeadlineError
}

// FinalErrorInfo contains information for building the final error response
//
// It is an IN-PROCESS CARRIER, not a wire shape: its fields are read
// one by one and passed as explicit arguments to the relay helpers
// (pkg/proxy/handler.go) — the struct is never JSON-serialized, so it
// carries no struct tags by design.
type FinalErrorInfo struct {
	HTTPStatus int    // HTTP status code to return
	ErrorType  string // Error type (e.g., "rate_limit", "upstream_error")
	ErrorCode  string // Error code for retry detection (e.g., "rate_limit", "unavailable")
	Message    string // Human-readable error message

	// UpstreamErrorType / UpstreamErrorCode carry the UPSTREAM's own
	// error-envelope type/code (2026-11-23 upstream-error
	// observability). They are ADDITIVE: ErrorType / ErrorCode keep
	// today's derived values verbatim (including the SSE path's
	// type-overwrite), and these two fields carry the upstream
	// vocabulary that used to be discarded at the relay.
	//
	// EMPTY when the failure carried no upstream envelope (a
	// proxy-side failure, a cancelled attempt, a synthetic deadline
	// error) — the relayed envelope then serializes exactly as it did
	// before (the two keys are omitempty).
	UpstreamErrorType string
	UpstreamErrorCode string
}

// upstreamErrorEnvelope extracts the UPSTREAM's own error-envelope
// type/code from a failed attempt's error.
//
// The provider layer already decoded them: providers.ProviderError
// mirrors the upstream body's {error:{type,code}} shape (the
// openai.go handleError wire-up), so no raw-body re-parse happens here.
//
// errors.As (not a type assertion): callers up the stack may wrap the
// *ProviderError, and the envelope must be found through the wrapping.
//
// Returns ("", "") when the error is not a ProviderError or carries no
// envelope — the relay then omits both keys.
func upstreamErrorEnvelope(err error) (upstreamType string, upstreamCode string) {
	if err == nil {
		return "", ""
	}
	var pe *providers.ProviderError
	if errors.As(err, &pe) && pe != nil {
		return pe.ErrorType, pe.ErrorCode
	}
	return "", ""
}

// GetFinalErrorInfo builds the final error info based on all failed requests.
// This implements the OpenCode-compatible error format with proper rate_limit detection.
// Key rules:
// - Rate limit code is only added after ALL models are exhausted with 429
// - Context overflow errors never get rate_limit code (triggers compaction instead)
// - HTTP 503 maps to type "too_many_requests" with code "unavailable"
func (c *raceCoordinator) GetFinalErrorInfo() FinalErrorInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if len(c.requests) == 0 {
		return FinalErrorInfo{
			HTTPStatus: http.StatusBadGateway,
			ErrorType:  models.ErrorTypeServerError,
			ErrorCode:  "",
			Message:    "No upstream requests were made",
		}
	}

	// Collect all failed requests and their errors
	var failedRequests []*upstreamRequest
	var lastError error
	anyModel429 := false
	allModelsExhausted := true
	hasContextOverflow := false

	for _, req := range c.requests {
		err := req.GetError()
		if err != nil {
			failedRequests = append(failedRequests, req)
			// D6: prefer a REAL upstream error over a synthetic
			// suppression marker for the final message.
			if isSuppressedAttempt(err) {
				if lastError == nil {
					lastError = err
				}
			} else {
				lastError = err
			}

			// Check for 429 rate limit
			if req.GetHTTPStatus() == http.StatusTooManyRequests {
				anyModel429 = true
			}

			// Check for context overflow
			if models.IsContextOverflowError(err) {
				hasContextOverflow = true
			}
		} else {
			// A request succeeded (shouldn't happen if we're building error, but check)
			allModelsExhausted = false
		}
	}

	// If no errors, this shouldn't be called
	if lastError == nil {
		return FinalErrorInfo{
			HTTPStatus: http.StatusBadGateway,
			ErrorType:  models.ErrorTypeServerError,
			ErrorCode:  "",
			Message:    "Unknown error",
		}
	}

	// Determine HTTP status from common status
	httpStatus := c.getCommonFailureStatusLocked()

	// Build error message
	message := "All upstream models failed"
	if lastError != nil {
		message = lastError.Error()
	}

	// CRITICAL: Never add rate_limit code to context overflow errors
	// OpenCode checks context overflow BEFORE retry logic to trigger compaction
	if hasContextOverflow {
		upstreamType, upstreamCode := upstreamErrorEnvelope(lastError)
		return FinalErrorInfo{
			HTTPStatus:        http.StatusBadRequest,
			ErrorType:         models.ErrorTypeContextOverflow,
			ErrorCode:         "", // No code - let OpenCode trigger compaction
			Message:           message,
			UpstreamErrorType: upstreamType,
			UpstreamErrorCode: upstreamCode,
		}
	}

	// Determine error type and code based on HTTP status
	var errType string
	var errCode string

	switch httpStatus {
	case http.StatusTooManyRequests: // 429
		// Only add rate_limit code if ALL models exhausted
		// If we have working models, no need to signal retry
		if allModelsExhausted && anyModel429 {
			errType = models.ErrorTypeRateLimit
			errCode = models.ErrorCodeRateLimit
			message = "All models rate limited"
		} else {
			errType = models.ErrorTypeRateLimit
			// No code if fallback worked (but this shouldn't happen since all failed)
			errCode = ""
		}
	case http.StatusBadGateway: // 502
		errType = models.ErrorTypeUpstreamError
		errCode = models.ErrorCodeUnavailable
	case http.StatusNotFound: // 404
		errType = models.ErrorTypeServerError
		errCode = "model_not_found"
	case http.StatusInternalServerError: // 500
		errType = models.ErrorTypeServerError
		errCode = ""
	case http.StatusServiceUnavailable: // 503
		errType = models.ErrorTypeTooManyRequests
		errCode = models.ErrorCodeUnavailable
	case http.StatusGatewayTimeout: // 504
		errType = models.ErrorTypeUpstreamError
		errCode = ""
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity: // 400/413/415/422
		// F2 (wi-4d2c8e17) — client-attributable: surface the upstream
		// status to the caller verbatim instead of masking it as a
		// 502/timeout. The chain correctly stopped (P2 fail-fast).
		errType = models.ErrorTypeInvalidRequest
		errCode = ""
	default:
		// httpStatus 0 means mismatched statuses (e.g., 429 + context canceled)
		// Default to BadGateway to ensure valid HTTP status
		httpStatus = http.StatusBadGateway
		errType = models.ErrorTypeServerError
		errCode = ""
	}

	// The UPSTREAM's own error envelope (2026-11-23 upstream-error
	// observability) — carried ADDITIVELY beside the derived
	// ErrorType/ErrorCode, which keep today's values verbatim.
	//
	// It describes the SAME error whose message is relayed above
	// (lastError — the last REAL upstream error, never a synthetic
	// suppression marker), so the envelope and the message can never
	// disagree. EMPTY when the failure carried no upstream envelope.
	upstreamType, upstreamCode := upstreamErrorEnvelope(lastError)

	return FinalErrorInfo{
		HTTPStatus:        httpStatus,
		ErrorType:         errType,
		ErrorCode:         errCode,
		Message:           message,
		UpstreamErrorType: upstreamType,
		UpstreamErrorCode: upstreamCode,
	}
}

// getFinalErrorInfoLocked is the internal version of GetFinalErrorInfo that assumes lock is held
func (c *raceCoordinator) getFinalErrorInfoLocked() FinalErrorInfo {
	if len(c.requests) == 0 {
		return FinalErrorInfo{
			HTTPStatus: http.StatusBadGateway,
			ErrorType:  models.ErrorTypeServerError,
			ErrorCode:  "",
			Message:    "No upstream requests were made",
		}
	}

	// Collect all failed requests and their errors
	var failedRequests []*upstreamRequest
	var lastError error
	anyModel429 := false
	allModelsExhausted := true
	hasContextOverflow := false

	for _, req := range c.requests {
		err := req.GetError()
		if err != nil {
			failedRequests = append(failedRequests, req)
			// D6: prefer a REAL upstream error over a synthetic
			// suppression marker for the final message.
			if isSuppressedAttempt(err) {
				if lastError == nil {
					lastError = err
				}
			} else {
				lastError = err
			}

			// Check for 429 rate limit
			if req.GetHTTPStatus() == http.StatusTooManyRequests {
				anyModel429 = true
			}

			// Check for context overflow
			if models.IsContextOverflowError(err) {
				hasContextOverflow = true
			}
		} else {
			allModelsExhausted = false
		}
	}

	if lastError == nil {
		return FinalErrorInfo{
			HTTPStatus: http.StatusBadGateway,
			ErrorType:  models.ErrorTypeServerError,
			ErrorCode:  "",
			Message:    "Unknown error",
		}
	}

	httpStatus := c.getCommonFailureStatusLocked()

	message := "All upstream models failed"
	if lastError != nil {
		message = lastError.Error()
	}

	if hasContextOverflow {
		upstreamType, upstreamCode := upstreamErrorEnvelope(lastError)
		return FinalErrorInfo{
			HTTPStatus:        http.StatusBadRequest,
			ErrorType:         models.ErrorTypeContextOverflow,
			ErrorCode:         "",
			Message:           message,
			UpstreamErrorType: upstreamType,
			UpstreamErrorCode: upstreamCode,
		}
	}

	var errType string
	var errCode string

	switch httpStatus {
	case http.StatusTooManyRequests:
		if allModelsExhausted && anyModel429 {
			errType = models.ErrorTypeRateLimit
			errCode = models.ErrorCodeRateLimit
			message = "All models rate limited"
		} else {
			errType = models.ErrorTypeRateLimit
			errCode = ""
		}
	case http.StatusBadGateway:
		errType = models.ErrorTypeUpstreamError
		errCode = models.ErrorCodeUnavailable
	case http.StatusNotFound: // 404
		errType = models.ErrorTypeServerError
		errCode = "model_not_found"
	case http.StatusInternalServerError: // 500
		errType = models.ErrorTypeServerError
		errCode = ""
	case http.StatusServiceUnavailable:
		errType = models.ErrorTypeTooManyRequests
		errCode = models.ErrorCodeUnavailable
	case http.StatusGatewayTimeout:
		errType = models.ErrorTypeUpstreamError
		errCode = ""
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity: // 400/413/415/422
		// F2 (wi-4d2c8e17) — client-attributable passthrough (mirror of
		// GetFinalErrorInfo).
		errType = models.ErrorTypeInvalidRequest
		errCode = ""
	default:
		// httpStatus 0 means mismatched statuses (e.g., 429 + context canceled)
		// Default to BadGateway to ensure valid HTTP status
		httpStatus = http.StatusBadGateway
		errType = models.ErrorTypeServerError
		errCode = ""
	}

	// The UPSTREAM's own error envelope (2026-11-23 upstream-error
	// observability) — carried ADDITIVELY beside the derived
	// ErrorType/ErrorCode, which keep today's values verbatim.
	//
	// It describes the SAME error whose message is relayed above
	// (lastError — the last REAL upstream error, never a synthetic
	// suppression marker), so the envelope and the message can never
	// disagree. EMPTY when the failure carried no upstream envelope.
	upstreamType, upstreamCode := upstreamErrorEnvelope(lastError)

	return FinalErrorInfo{
		HTTPStatus:        httpStatus,
		ErrorType:         errType,
		ErrorCode:         errCode,
		Message:           message,
		UpstreamErrorType: upstreamType,
		UpstreamErrorCode: upstreamCode,
	}
}

// getCommonFailureStatusLocked is the internal version of GetCommonFailureStatus that assumes lock is held.
//
// D6 (wi-4d2c8e17): a MODEL-layer suppressed attempt carries a
// FABRICATED 429 (no upstream answered). It is excluded from the
// status-agreement so a real co-failure's status surfaces (e.g.
// suppressed head + chain 500 ⇒ 500, not 502). When EVERY failed
// attempt is suppressed (the whole list is model-walled) the status is
// the suppression semantic, 429.
func (c *raceCoordinator) getCommonFailureStatusLocked() int {
	if len(c.requests) == 0 {
		return 0
	}

	var commonStatus int
	anySuppressed := false
	for _, req := range c.requests {
		err := req.GetError()
		if err == nil {
			return 0 // Not failed yet or didn't fail
		}
		if isSuppressedAttempt(err) {
			anySuppressed = true
			continue
		}

		// First check if we have the HTTP status stored
		httpStatus := req.GetHTTPStatus()
		if httpStatus >= 400 {
			// Use the stored HTTP status directly
			if commonStatus == 0 {
				commonStatus = httpStatus
			} else if commonStatus != httpStatus {
				return 0 // Mismatch
			}
			continue
		}

		// Fallback: Parse status text
		errStr := err.Error()
		var status int
		if strings.Contains(errStr, "upstream returned error: ") {
			fmt.Sscanf(errStr, "upstream returned error: %d", &status)
		} else if strings.Contains(errStr, "idle timeout") || strings.Contains(errStr, "context") || strings.Contains(errStr, "timeout") {
			status = http.StatusGatewayTimeout
		} else if strings.Contains(errStr, "buffer limit") {
			status = http.StatusRequestEntityTooLarge
		} else {
			status = http.StatusBadGateway
		}

		if status == 0 {
			status = http.StatusBadGateway
		}

		if commonStatus == 0 {
			commonStatus = status
		} else if commonStatus != status {
			return 0 // Mismatch
		}
	}

	if commonStatus == 0 && anySuppressed {
		return http.StatusTooManyRequests
	}
	return commonStatus
}

// ─────────────────────────────────────────────────────────────────────────────
// Phase 3 / Task 18 (Round 3b B1/B3 + Round 3c C1/C3/W3) — coordinator
// credential-failover helpers. All *Locked functions run under c.mu from
// the manage() loop (single-goroutine mutation invariant, R3-5).
// ─────────────────────────────────────────────────────────────────────────────

// credFailoverPlan is the decision output of credFailoverPlanLocked: the
// spawn the Case-1 branch should perform INSTEAD of a model fallback.
type credFailoverPlan struct {
	credentialID     string            // reselected credential (engine output) — rides spawnTriggerInfo.credentialID
	fromCredentialID string            // the credential that 429'd / quota-failed
	class            credFailoverClass // failure class — drives the trigger vocabulary + event reason + cooldown policy
	retryAfter       time.Duration     // from the upstream Retry-After header (0 ⇒ class default cooldown)
	// cooldown is the EFFECTIVE seed the engine applied for this
	// failover (CooldownFor(class, retryAfter)) — mirrors
	// model_credential_failover's cooldown_ms payload key.
	cooldown      time.Duration
	soonestExpiry bool // W3: single-shot SoonestExpiry attempt
}

// modelAttemptCountLocked returns the B1 separate-accounting count of
// MODEL attempts: rows with modelType ∈ {main, second, fallback} only.
// modelTypeCredFailover rows are EXEMPT from the spawn-window gate and
// from the all-failed accounting (Round 3b B1 / Round 3c C1).
func (c *raceCoordinator) modelAttemptCountLocked() int {
	n := 0
	for _, r := range c.requests {
		switch r.modelType {
		case modelTypeMain, modelTypeSecond, modelTypeFallback:
			n++
		}
	}
	return n
}

// credFailoverEligibleLocked is the cheap (side-effect-free) form of
// credFailoverEligibleWithBudget() used by the C1-hoisted admission
// gate. It performs NO engine calls (ExcludeAndReselect has cooldown
// side effects and must run at most once per Case-1 decision).
//
// Layered credential fallback (Fix 1) widens the error class from
// rate-limit-only to rate-limit + quota (classifyCredFailure), and
// (Fix 2) moves the rotation budget from the GLOBAL failoverAttempts
// counter to a PER-MODEL counter — every model in the chain gets its
// own full len(credentials)−1 Layer-1 budget.
func (c *raceCoordinator) credFailoverEligibleLocked() bool {
	if c.engine == nil || c.cfg == nil || c.cfg.ModelsConfig == nil || len(c.requests) == 0 {
		return false
	}
	latest := c.requests[len(c.requests)-1]
	if !latest.IsDone() || latest.GetError() == nil {
		return false
	}
	// Fix 1 — the rotation gate rides P1 (rotationEligible): BOTH
	// limit classes (rate_limit 429-style, quota_exceeded 402 /
	// insufficient credit) plus — wi-7769a812 part 2 ruling #6 —
	// upstream 401/403 (pooled-credential rejection upstream rotates
	// AND advances; the proxy-boundary client-auth 401/403 never
	// reaches the coordinator). 5xx/timeouts stay rotation-INELIGIBLE
	// here while remaining advance-eligible via P2
	// (memberAdvanceBlocked) — the predicates are not complements.
	if !rotationEligible(latest.GetError(), latest.GetHTTPStatus()) {
		return false
	}
	// Task 23 pre-first-byte guard (race path): c.winner == nil. Framing
	// headers + ": connected\n\n" precede coordinator.Start() but carry
	// NO model content (handler.go:783-797); the guard is the winner,
	// not headersSent.
	if c.winner != nil {
		return false
	}
	// P0 shadowfix — resolve by ROW IDENTITY (directGetModel →
	// GetModelNative), not by the client-facing claims-first GetModel.
	// This read decides the CREDENTIAL-FAILOVER eligibility of the
	// failed attempt: the credential count comes from the attempt's
	// own model row. For a member ID claimed by its own group (the
	// day-1 self-shadow shape coding-group[coding]) the claims-first
	// read returned the GROUP row (zero credentials) ⇒ the count
	// check `len(Credentials) <= 1` failed ⇒ credential failover was
	// SILENTLY DISABLED for that member and the upstream 429 bubbled
	// out of the member instead of being absorbed by the member's own
	// credential LB. Execution-resolution reads are row-identity reads
	// (Am22 L1); the client-facing seam is untouched.
	modelCfg := directGetModel(c.cfg, latest.modelID)
	// remove-external-upstream P1 (A20): the `!modelCfg.Internal`
	// conjunct is GONE — every resolvable model is internal by
	// construction (the boundary 404 gate rejects the rest), so
	// credential failover eligibility keys on credential count only.
	if modelCfg == nil {
		return false
	}
	// A-2 (credential-groups / T-23d): the credential count comes from
	// the FLATTENED list — a single GROUP ref with N members is a
	// MULTI-credential model (raw len 1 ⇒ failover was silently
	// disabled for every group-primary model).
	flatCreds := flatCredentialRefs(c.cfg.ModelsConfig, modelCfg)
	if len(flatCreds) <= 1 {
		return false
	}
	// W3: once the single SoonestExpiry attempt is spent FOR THIS
	// MODEL, the next eligible failure routes straight to model
	// advance. Fix 2: per-model flag — a later model in the chain
	// starts with its own unspent single-shot.
	if c.soonestExpiryAttemptedByModel[latest.modelID] {
		return false
	}
	// R3-5 budget, per model (Fix 2): each remaining credential of THE
	// FAILED MODEL at most once per request; the model's total
	// failover attempts ≤ len(its credentials)−1. The legacy global
	// failoverAttempts counter (kept for the event attempt_index) no
	// longer bounds eligibility — under it, a second model in the
	// chain inherited the first model's spend and got ZERO rotations
	// (the documented WIP limitation in
	// TestHandler_TwoModelFallback429_WrongModelRegression).
	//
	// A-2 (credential-groups / T-23d): the budget counts the FLATTENED
	// credentials (members−1), so a group-primary model gets a real
	// rotation budget instead of 0.
	return c.failoverAttemptsByModel[latest.modelID] < len(flatCreds)-1
}

// fallbackAdvanceTargetLocked (layered credential fallback — Fix 2)
// returns the NEXT model in the chain after failedModelID — the model a
// modelTypeFallback row must target once failedModelID's Layer-1
// credential rotation is exhausted. The bool reports whether an advance
// target exists at all: false ⇒ the failed model is the chain's LAST
// (or isn't in the chain) and the error path is genuinely TERMINAL —
// the Case-1 site schedules no spawn (final review A; the legacy
// empty ⇒ c.models[1] mapping would re-spawn an already-exhausted
// model). The legacy default survives ONLY on the idle-timeout path,
// whose triggerInfo legitimately carries no modelID.
//
// Derived from the chain (index-of-failed + 1), not stored: the failed
// attempt's own modelID is the single source of truth, so the order is
// exactly the layered spec (models[0] → models[1] → models[2] → …)
// with no drift between a tracked index and the requests actually
// spawned. Runs under c.mu from the manage() loop.
func (c *raceCoordinator) fallbackAdvanceTargetLocked(failedModelID string) (target string, hasAdvance bool) {
	if len(c.models) < 2 {
		return "", false
	}
	for i, m := range c.models {
		if m == failedModelID {
			if i+1 < len(c.models) {
				return c.models[i+1], true
			}
			return "", false
		}
	}
	return "", false
}

// credFailoverPlanLocked runs the full Round-3b/3c decision chain for
// the failed latestReq: classify the failure class (rate-limit vs
// quota — Fix 1), extract Retry-After (errors.As — the executor
// propagates the raw *ProviderError up to the coordinator), resolve the
// class's effective cooldown (CooldownFor), call
// engine.ExcludeAndReselectForClass (mode-aware per B3/C2), and map the mode:
//
//   - ReselectHealthy (incl. B2 no-op + empty-key fresh pick) → proceed
//     with the returned credential (spawn below).
//   - ReselectSoonestExpiry → single attempt (soonestExpiry=true; the
//     caller sets the W3 single-shot flag after spawning).
//   - ReselectNone → fall through to model fallback (plan == nil).
//
// The tried-set intersection (R3-5) makes re-selection of a
// tried-this-request credential impossible — no loops by construction.
func (c *raceCoordinator) credFailoverPlanLocked(latestReq *upstreamRequest) *credFailoverPlan {
	if !c.credFailoverEligibleLocked() {
		return nil
	}

	err := latestReq.GetError()

	// Fix 1 — classify ONCE here: the class drives the trigger
	// vocabulary, the event reason, AND the cooldown policy.
	class := classifyCredFailure(err)

	// Retry-After from the extended ProviderError (Task 17 — survives
	// wrapping; errors.As sees through fmt.Errorf("%w", ...) up the
	// executor's return path). Zero ⇒ the class default applies (the
	// classifier itself does NOT default).
	var retryAfter time.Duration
	var providerErr *providers.ProviderError
	if errors.As(err, &providerErr) {
		retryAfter = providerErr.RetryAfter
	}
	cooldown := effectiveCooldown(c.engine, class, retryAfter)

	// The credential that failed: the attempt's resolved credential.
	// modelTypeSecond rows resolve the PRIMARY credential at the
	// executor layer (race_executor.go secondary branch) — a failure
	// there re-keys failover to the primary credential of c.models[0]
	// (specified behavior per Round 3b, not an accident).
	fromCred := latestReq.resolved.CredentialID
	if fromCred == "" {
		// Resolution itself failed (no credential was used) — not a
		// credential failover candidate.
		return nil
	}

	reselected, mode := c.engine.ExcludeAndReselectForClass(
		latestReq.modelID,
		c.conversationKey, // Round 3c C3(3): injected via constructor
		fromCred,
		class.toEngineClass(),
		retryAfter,
	)

	switch mode {
	case credentiallb.ReselectHealthy:
		if reselected == "" || reselected == fromCred || c.triedCredIDs[reselected] {
			// Engine returned nothing new (or a credential this request
			// already tried — belt-and-braces on top of the engine's
			// cooldown skip): fall through to model advance.
			log.Printf("[LB-FAILOVER] model=%s %s on cred=%s but no healthy untried credential (reselected=%q); advancing to next model",
				latestReq.modelID, class.readable(), fromCred, reselected)
			return nil
		}
		log.Printf("[LB-FAILOVER] model=%s %s on cred=%s; failing over to cred=%s (class=%s, cooldown=%s, rotation %d/%d)",
			latestReq.modelID, class.readable(), fromCred, reselected, class, cooldown,
			c.failoverAttemptsByModel[latestReq.modelID]+1, modelBudget(c, latestReq.modelID))
		return &credFailoverPlan{
			credentialID:     reselected,
			fromCredentialID: fromCred,
			class:            class,
			retryAfter:       retryAfter,
			cooldown:         cooldown,
		}

	case credentiallb.ReselectSoonestExpiry:
		// 0-of-N healthy (Round 3b 0-of-N pin): the engine already
		// emitted its WARN; caller performs a SINGLE attempt then falls
		// through (W3 flag + F.4 contract).
		if reselected == "" || reselected == fromCred || c.triedCredIDs[reselected] {
			return nil
		}
		log.Printf("[WARN] [LB-FAILOVER] model=%s all credentials cooling (%s); single attempt with soonest-expiring cred=%s then model advance",
			latestReq.modelID, class, reselected)
		return &credFailoverPlan{
			credentialID:     reselected,
			fromCredentialID: fromCred,
			class:            class,
			retryAfter:       retryAfter,
			cooldown:         cooldown,
			soonestExpiry:    true,
		}

	default: // credentiallb.ReselectNone — no credential available
		// (single-credential model or 0 valid credentials; B2 no-op and
		// empty-key are ReselectHealthy per the C2 unified enum).
		log.Printf("[LB-FAILOVER] model=%s no reselectable credential (mode=%v, class=%s); advancing to next model",
			latestReq.modelID, mode, class)
		return nil
	}
}

// modelBudget returns len(credentials)−1 (R3-5 budget cap) for the
// INFO log line; 0 when the model config is unavailable.
//
// P0 shadowfix — row-identity read (directGetModel), matching the
// eligibility gate above: the budget is derived from the ATTEMPT's
// own model row, so a member ID claimed by its own group is counted
// from the member (not from the credential-less group row).
//
// A-2 (credential-groups / T-23d): the count is the FLATTENED one —
// the log line ("[LB-FAILOVER] rotation %d/%d") must not lie about a
// group-primary model (raw len 1 ⇒ "rotation 1/0"). LOG-ONLY: no
// behaviour change.
func modelBudget(c *raceCoordinator, modelID string) int {
	if c.cfg == nil || c.cfg.ModelsConfig == nil {
		return 0
	}
	mc := directGetModel(c.cfg, modelID)
	if mc == nil {
		return 0
	}
	return len(flatCredentialRefs(c.cfg.ModelsConfig, mc)) - 1
}

// publishCredentialFailover (Task 20 / R3-8) emits the canonical
// model_credential_failover event with the payload
// {model_id, from_credential_id, to_credential_id, reason,
// retry_after_ms, cooldown_ms, attempt_index}. reason carries the
// FAILURE CLASS vocabulary ("rate_limit" | "quota_exceeded" — Fix 1);
// cooldown_ms mirrors the engine's effective seed for that class
// (plan.cooldown — CooldownFor output: retryAfter when the upstream
// supplied it [rate-limit], the configured quota cooldown otherwise
// [quota]) — the engine itself never publishes (it must not import
// pkg/events).
func (c *raceCoordinator) publishCredentialFailover(modelID, fromID, toID string, plan *credFailoverPlan) {
	if c.eventBus == nil {
		return
	}
	class := credFailoverNone
	retryAfter := time.Duration(0)
	cooldown := credentiallb.DefaultCooldown
	if plan != nil {
		class = plan.class
		retryAfter = plan.retryAfter
		cooldown = plan.cooldown
		if cooldown <= 0 {
			cooldown = credentiallb.DefaultCooldown
		}
	}
	data := map[string]interface{}{
		"model_id":           modelID,
		"from_credential_id": fromID,
		"to_credential_id":   toID,
		"reason":             class.String(),
		"retry_after_ms":     retryAfter.Milliseconds(),
		"cooldown_ms":        cooldown.Milliseconds(),
		"attempt_index":      c.failoverAttempts + 1,
	}
	if c.requestID != "" {
		data["id"] = c.requestID
	}
	c.eventBus.Publish(events.Event{
		Type:      credentiallb.EventCredentialFailover,
		Timestamp: time.Now().Unix(),
		Data:      data,
	})
}

// publishModelFallback (wi-4d2c8e17 — LABELS) publishes one of the
// MODEL-fallback events for a CHAIN hop inside the coordinator. It is
// the MODEL layer's observability: it names MODELS only and NEVER
// asserts group membership (no group_id / member_id) — a chain target
// may be inactive / not group-exposed by design, so claiming
// membership there would be a lie. Event types (single source of truth
// with the FE EventLog renderers):
//
//	model_failed              — a chain attempt failed
//	model_fallback_attempted  — a fallback to the next chain model was decided
//	model_fallback_advanced   — the chain actually advanced to that model
//	model_fallback_exhausted  — no chain advance target (terminal for the chain)
//
// GROUP-level events (group_member_failed / group_fallback_*) are
// published by the HANDLER's member re-entry, on the real member hop —
// not here. Bounded + redacted by construction (ids + the classified
// reason token only — no upstream error bodies).
func (c *raceCoordinator) publishModelFallback(eventType, fromModel, toModel, reason string) {
	if c.eventBus == nil {
		return
	}
	data := map[string]interface{}{
		"model_id":   fromModel,
		"from_model": fromModel,
		"reason":     reason,
	}
	if toModel != "" {
		data["to_model"] = toModel
	}
	if c.requestID != "" {
		data["id"] = c.requestID
	}
	c.eventBus.Publish(events.Event{
		Type:      eventType,
		Timestamp: time.Now().Unix(),
		Data:      data,
	})
}

// markUpstreamSkipLocked (wi-7769a812 part 2 / USER RULING D3) feeds
// the global upstream skip cache from a FAILED attempt. LIMIT-CLASS
// failures ONLY (classifyCredFailure != none — 429/402 family):
// never 5xx, never timeouts, never auth, never client-attributable
// 4xx. The mark benches BOTH identities the failure implicates:
//
//	(credential, wireModel) — this account is walled for this model
//	(provider, wireModel)   — the whole provider may be walled for
//	                        this model (a provider-wide wall skips
//	                        every member on that provider)
//
// for the CONFIG-OWNED TTL (hot snapshot value; Clone normalizes to
// the 60s default).
//
//	LAYER-SEPARATED DOCTRINE (wi-4d2c8e17; supersedes the part-3
//	group-ordering wording): the cache is an optimization, not the
//	truth: it may reorder candidates, never exclude them — and it may
//	suppress an ATTEMPT, never a PICK or a CHAIN. These marks are the
//	UPSTREAM layer: they reorder credential preference in the attempt
//	path (preferUnmarkedUpstreamCredential) and never touch the group
//	pick. A WIN clears the winner's own marks (clearWinnerLayerState).
//
// Called from the Case-1 site with c.mu held (the _Locked suffix
// documents the call discipline, not the cache's own lock).
// latestReq.resolved is read the same way credFailoverPlanLocked
// reads it (attempt DONE-failed — the executor's resolution write
// has long since landed).
func (c *raceCoordinator) markUpstreamSkipLocked(latestReq *upstreamRequest) (scope modelcache.Scope, modelMarked bool, upstreamDemoted bool) {
	cache := c.cfg.UpstreamSkipCache
	if cache == nil {
		return modelcache.ScopeUnknown, false, false
	}
	if classifyCredFailure(latestReq.GetError()) == credFailoverNone {
		return modelcache.ScopeUnknown, false, false
	}
	credID := latestReq.resolved.CredentialID
	provider := strings.ToLower(latestReq.resolved.Provider)
	wireModel := latestReq.resolved.InternalModel
	if wireModel == "" {
		// Unresolved rows (legacy/non-internal): the row ID is the
		// only model identity available. The provider-scope mark below
		// still lands; the credential-scope mark is a no-op when
		// credID is empty (no account to wall).
		wireModel = latestReq.modelID
	}
	ttl := c.cfg.UpstreamSkipCacheTTL
	cache.Mark(skipcache.ScopeCredential, credID, wireModel, ttl)
	cache.Mark(skipcache.ScopeProvider, provider, wireModel, ttl)
	upstreamDemoted = ttl > 0

	// wi-4d2c8e17 / ruling 2 — MODEL layer. A MODEL-SCOPED wall (the
	// wall's subject is the MODEL itself) marks the MODEL identity; the
	// chain layer then SUPPRESSES that model's next attempt at zero
	// cost and proceeds into its chain.
	//
	// wi-4b8d21e7 / ruling 2026-11-17 — MINT-SCOPE: an ACCOUNT-scoped
	// body (the Token-Plan class, the quota/credit family, the "your
	// plan" family — every observed limit body names the ACCOUNT) must
	// NOT mark the model layer: the account ≈ the credential, so a
	// walled account must not hide the model's healthy sibling
	// credentials. Such a body stays at the CREDENTIAL layer (the
	// quota cooldown) and the UPSTREAM layer (the demotion written
	// above). The scope decision lives in pkg/modelcache (scope.go).
	//
	// NOTE (review S-8): the "Usage limit reached for 5 hour. Your
	// limit will reset at …" body is ScopeACCOUNT — it names the
	// account's 5-hour usage window ("your limit"), NOT the model — so
	// it is NOT an example of a model-scoped body.
	//
	// Keyed by the ROW identity (latestReq.modelID) — the same key
	// the attempt-suppression site reads.
	scope, modelMarked = c.markModelWallForErrorLocked(latestReq, latestReq.modelID)
	return scope, modelMarked, upstreamDemoted
}

// markModelWallForErrorLocked classifies the attempt's failure as a
// MODEL-attributable wall and, when it is, marks the model layer for
// the reset instant (clamped [1m,24h]) or the configured fixed TTL
// when no reset parses. modelKey is the ROW identity the suppression
// site reads. Caller holds c.mu (call discipline only).
//
// MINT-SCOPE (wi-4b8d21e7, user ruling 2026-11-17): an ACCOUNT-scoped
// body NEVER marks the model layer. The account ≈ the credential — a
// walled account is a walled credential, and the model's OTHER
// credentials must stay reachable. The scope decision lives in
// pkg/modelcache (scope.go); the classify→clamp→mark policy lives in
// ONE place (tidier High-1): modelcache.ApplyScopedWall owns the
// scope gate, the DefaultTTL fallback, the [1m,24h] clamp (fixed AND
// reset windows) and the MarkUntil-vs-Mark branch.
//
// This is the 03:56:55Z incident's fix site: a Token-Plan (account)
// body used to mark the MODEL, and the same request's credential-
// failover attempt was then suppressed at zero cost by the model-layer
// read site (race_executor.go) — one dry account hid the model's
// healthy sibling credential.
func (c *raceCoordinator) markModelWallForErrorLocked(latestReq *upstreamRequest, modelKey string) (modelcache.Scope, bool) {
	if c.cfg.ModelSkipCache == nil || modelKey == "" {
		return modelcache.ScopeUnknown, false
	}
	err := latestReq.GetError()
	if err == nil {
		return modelcache.ScopeUnknown, false
	}
	// The empty-message guard: a failure with no message carries no
	// vocabulary at all — it must not be classified (and the Anthropic
	// lane already guards it).
	if err.Error() == "" {
		return modelcache.ScopeUnknown, false
	}
	return modelcache.ApplyScopedWall(c.cfg.ModelSkipCache, modelKey, err.Error(), c.cfg.ModelSkipCacheTTL, time.Now())
}

// FinalFailureReason (wi-7769a812 part 2) exposes the classified
// reason of the LATEST failed attempt so the HANDLER's member-level
// re-entry gate can apply the same P2 fail-fast the coordinator
// applies to the chain: a client-attributable final failure stops the
// member iteration ("no more members") without thrashing the pool.
// Zero value (no classified failure — deadline/idle-only resolution)
// reads as advance-eligible.
func (c *raceCoordinator) FinalFailureReason() failureReason {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastFailReason
}

// ─────────────────────────────────────────────────────────────────────────────
// F6 (wi-7769a812 part 3) — request-scoped tried-set persistence.
//
// Each group re-entry iteration constructs a FRESH coordinator; the
// per-coordinator credential tried-set (triedCredIDs) and W3
// single-shot flags die with it, so a fresh coordinator could re-spawn
// a credential that 402'd seconds earlier under the previous
// coordinator (the incident's race-#2 back-rotation onto
// opendesign-flash). The race-retry loop now HARVESTS this state from
// every failed coordinator and SEEDS it into the next — the tried-set
// becomes request-scoped while staying coordinator-owned inside one
// race. Mutated/read under c.mu like the fields they carry.
// ─────────────────────────────────────────────────────────────────────────────

// SeedRaceState pre-loads the coordinator's credential-layer tried
// bookkeeping from the request-scoped harvest (F6). Nil maps: no-op.
// Call once after construction, before Start.
func (c *raceCoordinator) SeedRaceState(triedCredIDs, soonestExpiryByModel map[string]bool) {
	if len(triedCredIDs) == 0 && len(soonestExpiryByModel) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range triedCredIDs {
		c.triedCredIDs[id] = true
	}
	for m := range soonestExpiryByModel {
		c.soonestExpiryAttemptedByModel[m] = true
	}
}

// HarvestRaceState returns copies of the credential-layer tried-set
// and W3 single-shot flags for the request-scoped hand-off (F6). Call
// after the race resolved (manage() has exited — the maps are stable;
// the lock guards against late executor bookkeeping reads).
func (c *raceCoordinator) HarvestRaceState() (triedCredIDs, soonestExpiryByModel map[string]bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	tried := make(map[string]bool, len(c.triedCredIDs))
	for id := range c.triedCredIDs {
		tried[id] = true
	}
	soon := make(map[string]bool, len(c.soonestExpiryAttemptedByModel))
	for m := range c.soonestExpiryAttemptedByModel {
		soon[m] = true
	}
	return tried, soon
}

// AttemptedModelIDs returns the distinct upstream model ids this race
// attempted (chain entries included) — the handler unions them into
// the request's groupTriedMembers so the re-entry cannot re-offer a
// member that already ran as a chain fallback of another member (the
// incident's opendesign-flash double-run). Bounded by the chain
// length; deduplicated, attempt order preserved.
func (c *raceCoordinator) AttemptedModelIDs() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	seen := make(map[string]bool, len(c.requests))
	out := make([]string, 0, len(c.requests))
	for _, r := range c.requests {
		if r == nil || seen[r.modelID] {
			continue
		}
		seen[r.modelID] = true
		out = append(out, r.modelID)
	}
	return out
}

// GetRequestStatuses (Phase 3 / Round 3c — S4): credFailover rows are
// surfaced as additive "cred_failover_<n>" keys alongside the legacy
// main/second/fallback slots (B1 separate accounting keeps the legacy
// three keys model-attempt-only). Each row's reselected credential is
// exposed as "cred_failover_<n>_credential" for operator visibility.
//
// Round 3j W4 — the fallback to `req.resolved.CredentialID` was DROPPED
// rather than reading it under `req.mu`: the only meaningful credential
// identity for a credFailover row is the one the coordinator pre-resolved
// at the Case-1 classification site (`req.reselectedCredentialID`, set
// under c.mu before `go execute(req)` — race-free by construction).
// Reading `req.resolved.CredentialID` here without locking would race
// against `executeInternalRequest`'s lock-free write at
// race_executor.go:293. The belt-and-braces check in
// resolveSpecificInternalCredential (Round 3j C1 step 4) already
// guarantees that a row whose reselected credential was rejected never
// gets past the executor — so the resolved-fallback was both racy AND
// redundant.
func (c *raceCoordinator) GetRequestStatuses() map[string]string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	statuses := make(map[string]string)
	// Initialize all as not_started
	statuses["main"] = "not_started"
	statuses["second"] = "not_started"
	statuses["fallback"] = "not_started"

	credIdx := 0
	for _, req := range c.requests {
		var status string
		switch req.GetStatus() {
		case statusCompleted:
			status = "success"
		case statusFailed:
			status = "failed"
		default:
			// pending, running, streaming - treat as not_started (cancelled or in-progress)
			status = "not_started"
		}

		switch req.modelType {
		case modelTypeMain:
			statuses["main"] = status
		case modelTypeSecond:
			statuses["second"] = status
		case modelTypeFallback:
			statuses["fallback"] = status
		case modelTypeCredFailover:
			key := fmt.Sprintf("cred_failover_%d", credIdx)
			statuses[key] = status
			// Round 3j W4 — use ONLY reselectedCredentialID.
			// Reading req.resolved.CredentialID here would race the
			// executor's lock-free write (race_executor.go:293); the
			// reselected credential IS the row's identity for operator
			// observability.
			if req.reselectedCredentialID != "" {
				statuses[key+"_credential"] = req.reselectedCredentialID
			}
			credIdx++
		}
	}

	return statuses
}
