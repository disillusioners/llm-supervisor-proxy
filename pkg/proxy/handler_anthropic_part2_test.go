package proxy

// wi-7769a812 part 2 — exhaustive pre-commit group fallback,
// Anthropic route (coverage PARITY with group_fallback_part2_test.go,
// MANDATE #3):
//
//	1. LATCH RETIREMENT (Anthropic leg): an N-member group makes up
//	   to N attempts in pool order — no re-serves — and the
//	   model_member_failover event fires per real re-entry.
//	2. WINDOW PARITY (lazy-preamble boundary): the route's OWN
//	   commit flag (arc.payloadCommitted) is set by forwarded
//	   PAYLOAD events only — SSE comments and ping keep-alives are
//	   NON-COMMITTING framing even though they set headersSent via
//	   the lazy preamble (writeLiveStreamPreamble). The fallback
//	   iteration gate reads payloadCommitted, NEVER headersSent.
//	3. P2 FAIL-FAST (Anthropic leg): a client-attributable 400 stops
//	   the walk after the FIRST member — exactly ONE upstream call.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store"
)

// TestHandlerGroups_AnthropicReentry_ExhaustiveThreeMembers — the
// latch-retirement proof, Anthropic leg (MANDATE #6 parity): a
// 3-member group whose every attempt fails pre-commit makes EXACTLY 3
// upstream attempts, one per member (the tried-set refuses pool
// re-offers), with exactly 2 model_member_failover events (one per
// re-entry). The old one-re-entry latch stopped at 2 attempts.
func TestHandlerGroups_AnthropicReentry_ExhaustiveThreeMembers(t *testing.T) {
	h := newGroupHarness(t)
	defer h.close()
	seedExhaustGroup(t, h, "g-anth-exh")

	st := &exhaustStubState{status: http.StatusBadGateway}
	h.up.Close()
	h.up = httptest.NewServer(newExhaustStubUpstream(st))
	h.rebuildHandler(t)

	seen, stop := subscribeFailover(t, h)
	defer stop()

	rec := httptest.NewRecorder()
	req := makeAnthropicRequestNoAuth(t, map[string]interface{}{
		"model":      "g-anth-exh",
		"max_tokens": 16,
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "hi"},
		},
	})
	h.h.HandleAnthropicMessages(rec, req)

	calls, attempted := st.snapshot()
	if calls != 3 {
		t.Fatalf("upstream calls = %d, want exactly 3 (exhaustive member iteration — the latch is retired); attempted: %v", calls, attempted)
	}
	seenSet := map[string]bool{}
	for _, m := range attempted {
		seenSet[m] = true
	}
	for _, want := range []string{"x-one", "x-two", "x-three"} {
		if !seenSet[want] {
			t.Errorf("member %s was never attempted; attempted: %v", want, attempted)
		}
	}
	if len(attempted) != len(seenSet) {
		t.Errorf("a member was RE-SERVED: attempted %v (the tried-set must refuse pool re-offers)", attempted)
	}

	deadline := time.After(2 * time.Second)
	failovers := 0
collect:
	for {
		select {
		case <-seen:
			failovers++
			if failovers > 2 {
				break collect
			}
		case <-deadline:
			break collect
		}
	}
	if failovers != 2 {
		t.Errorf("model_member_failover events = %d, want exactly 2 (one per re-entry)", failovers)
	}
}

// TestHandlerGroups_Anthropic400_FailsFast — the P2 client-
// attributable fail-fast, Anthropic leg (MANDATE #5 parity): a 400
// stops the walk after the FIRST member — exactly ONE upstream call
// for a 3-member group, no member failover.
func TestHandlerGroups_Anthropic400_FailsFast(t *testing.T) {
	h := newGroupHarness(t)
	defer h.close()
	seedExhaustGroup(t, h, "g-anth-400")

	st := &exhaustStubState{status: http.StatusBadRequest}
	h.up.Close()
	h.up = httptest.NewServer(newExhaustStubUpstream(st))
	h.rebuildHandler(t)

	seen, stop := subscribeFailover(t, h)
	defer stop()

	rec := httptest.NewRecorder()
	req := makeAnthropicRequestNoAuth(t, map[string]interface{}{
		"model":      "g-anth-400",
		"max_tokens": 16,
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "hi"},
		},
	})
	h.h.HandleAnthropicMessages(rec, req)

	calls, attempted := st.snapshot()
	if calls != 1 {
		t.Fatalf("upstream calls = %d, want exactly 1 (client-attributable 400 must not thrash the pool); attempted: %v", calls, attempted)
	}
	deadline := time.After(300 * time.Millisecond)
	for {
		select {
		case d := <-seen:
			t.Errorf("unexpected model_member_failover on a client-attributable 400: %v", d)
		case <-deadline:
			return
		}
	}
}

// newLiveStreamTestArc builds a minimal anthropicRequestContext for
// direct handleAnthropicLiveStreamResponse calls (the handler and
// store are real; the sticky/metering paths are nil-safe).
func newLiveStreamTestArc(t *testing.T, h *Handler) *anthropicRequestContext {
	t.Helper()
	return &anthropicRequestContext{
		conf:          *newTestConfigSnapshot("claude-sonnet-4-5"),
		reqID:         "live-commit-test",
		startTime:     time.Now(),
		reqLog:        &store.RequestLog{Model: "claude-sonnet-4-5"},
		baseCtx:       context.Background(),
		originalModel: "claude-sonnet-4-5",
	}
}

// runLiveStreamAgainst drives handleAnthropicLiveStreamResponse with
// an upstream serving the given raw SSE body.
func runLiveStreamAgainst(t *testing.T, h *Handler, arc *anthropicRequestContext, sseBody string) *httptest.ResponseRecorder {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseBody))
	}))
	t.Cleanup(up.Close)

	resp, err := http.Get(up.URL)
	if err != nil {
		t.Fatalf("upstream GET: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })

	rec := httptest.NewRecorder()
	h.handleAnthropicLiveStreamResponse(rec, resp, arc)
	return rec
}

// TestAnthropicLiveStream_PingOnlyDoesNotCommit — window parity,
// framing leg (MANDATE #1, Anthropic side): SSE comments and ping
// keep-alives forwarded through the lazy preamble set headersSent but
// NEVER payloadCommitted — framing-only progress leaves the fallback
// window OPEN (the old headersSent guard would have closed it here —
// the lazy-preamble boundary gets its OWN gate flag).
func TestAnthropicLiveStream_PingOnlyDoesNotCommit(t *testing.T) {
	h := &Handler{store: store.NewRequestStore(10)}
	arc := newLiveStreamTestArc(t, h)

	rec := runLiveStreamAgainst(t, h, arc, ": keepalive\n\n: keepalive\n\n")
	if !arc.headersSent {
		t.Fatal("precondition: the lazy preamble must have set headersSent on the comment forwarding (framing flowed)")
	}
	if !strings.Contains(rec.Body.String(), ": connected") {
		t.Fatalf("recorder body %q missing the preamble — framing precondition unmet", rec.Body.String())
	}
	if arc.payloadCommitted {
		t.Fatal("SSE comments/pings are NON-COMMITTING framing — payloadCommitted must stay false")
	}
}

// TestAnthropicLiveStream_PayloadCommits — window parity, payload leg
// (MANDATE #2, Anthropic side): the first forwarded non-ping
// translated event (message_start from a real upstream chunk) IS the
// commit — the window CLOSES.
func TestAnthropicLiveStream_PayloadCommits(t *testing.T) {
	h := &Handler{store: store.NewRequestStore(10)}
	arc := newLiveStreamTestArc(t, h)

	chunk := makeOpenAITextChunk("hi")
	runLiveStreamAgainst(t, h, arc, "data: "+chunk+"\n\ndata: [DONE]\n\n")
	if !arc.payloadCommitted {
		t.Fatal("the first forwarded non-ping payload event must SET payloadCommitted (window closes)")
	}
}

// TestAnthropicEventIsPing — the commit predicate's vocabulary:
// pure ping events are framing; content-bearing events are payload.
func TestAnthropicEventIsPing(t *testing.T) {
	if !anthropicEventIsPing("event: ping\ndata: {\"type\":\"ping\"}\n\n") {
		t.Fatal("a pure ping event must classify as framing")
	}
	if anthropicEventIsPing("event: content_block_delta\ndata: {\"type\":\"content_block_delta\"}\n\n") {
		t.Fatal("a content event must classify as payload")
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// model-not-in-plan 400 — the END-TO-END advance proof, Anthropic route.
//
// The Anthropic lane walks the model list SEQUENTIALLY and its advance
// gate is the SAME predicate (memberAdvanceBlocked over
// classifyAnthropicFailure) — so the provider-side plan rejection must
// advance here too, and must NOT reach the caller.
// ─────────────────────────────────────────────────────────────────────────────

// TestAnthropicLane_ModelNotInPlan400_AdvancesToNextCandidate — the
// Anthropic leg of the carve-out: the entry model is rejected by the
// provider-side plan check and the lane advances to the chain's next
// candidate, which serves the caller. The upstream's rejection NEVER
// reaches the caller, and the failing candidate is attempted EXACTLY
// ONCE.
func TestAnthropicLane_ModelNotInPlan400_AdvancesToNextCandidate(t *testing.T) {
	h := newGroupHarness(t)
	defer h.close()
	seedNotInPlanChain(t, h, "nip-anth-entry", "nip-anth-next")

	st := &notInPlanStub{
		failModel: "nip-fail",
		status:    http.StatusBadRequest,
		body:      notInPlanIncidentJSON,
	}
	h.up.Close()
	h.up = httptest.NewServer(st)
	h.rebuildHandler(t)

	rec := httptest.NewRecorder()
	req := makeAnthropicRequestNoAuth(t, map[string]interface{}{
		"model":      "nip-anth-entry",
		"max_tokens": 16,
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "hi"},
		},
	})
	h.h.HandleAnthropicMessages(rec, req)

	calls, attempted := st.snapshot()
	if calls != 2 {
		t.Fatalf("upstream calls = %d, want 2 (the failing candidate + the chain's next candidate); attempted: %v", calls, attempted)
	}
	failCalls := 0
	for _, m := range attempted {
		if m == "nip-fail" {
			failCalls++
		}
	}
	if failCalls != 1 {
		t.Errorf("failing candidate attempted %d times, want exactly 1 (the failing candidate must not be re-served); attempted: %v", failCalls, attempted)
	}
	body := rec.Body.String()
	if strings.Contains(body, "isn't included in OpenCode Go") {
		t.Errorf("the upstream's rejection REACHED the caller on the Anthropic lane: %s", body)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("caller status = %d, want %d (the provider-side plan rejection must not reach the caller); body: %s", rec.Code, http.StatusOK, body)
	}
	if !strings.Contains(body, "fallback-served") {
		t.Errorf("caller body does not carry the next candidate's content: %s", body)
	}
}

// TestAnthropicLane_Malformed400_StillFailsFast — the must-not-swallow
// neighbour on the Anthropic leg: a MALFORMED-request 400 stays
// client-attributable — the lane does NOT advance, the failing candidate
// is attempted EXACTLY ONCE, and the error REACHES the caller.
func TestAnthropicLane_Malformed400_StillFailsFast(t *testing.T) {
	h := newGroupHarness(t)
	defer h.close()
	seedNotInPlanChain(t, h, "nip-anth-entry", "nip-anth-next")

	st := &notInPlanStub{
		failModel: "nip-fail",
		status:    http.StatusBadRequest,
		body:      `{"error":{"type":"invalid_request_error","message":"Invalid API parameter"}}`,
	}
	h.up.Close()
	h.up = httptest.NewServer(st)
	h.rebuildHandler(t)

	rec := httptest.NewRecorder()
	req := makeAnthropicRequestNoAuth(t, map[string]interface{}{
		"model":      "nip-anth-entry",
		"max_tokens": 16,
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "hi"},
		},
	})
	h.h.HandleAnthropicMessages(rec, req)

	calls, attempted := st.snapshot()
	if calls != 1 {
		t.Fatalf("upstream calls = %d, want exactly 1 (a client-attributable 400 must not thrash the pool); attempted: %v", calls, attempted)
	}
	if rec.Code != http.StatusBadRequest {
		t.Errorf("caller status = %d, want %d (the malformed request's error must reach the caller); body: %s", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Invalid API parameter") {
		t.Errorf("caller body does not carry the upstream's message: %s", body)
	}
	if strings.Contains(body, "fallback-served") {
		t.Errorf("the lane advanced on a malformed-request 400 — it must fail fast: %s", body)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// model-not-in-plan 400 — the PASSTHROUGH leg of the Anthropic carve-out.
//
// The two e2e Anthropic pins above exercise the INTERNAL path: the
// upstream's 400 is decoded by the adapter into a *providers.ProviderError
// and the lane stores err.Error() bytes (anthropicStoreUpstreamFailure).
//
// The PASSTHROUGH path never builds a ProviderError — the lane stores
// the RAW upstream body bytes (arc.lastError = bodyBytes). Both shapes
// flow through the SAME matcher (isModelNotInPlanBytes), so both must
// reach the same verdict; the passthrough leg had no pin until now.
//
// The harness makes the integration pin cheap: the resolved CREDENTIAL's
// provider (not the model's internal flag) selects the dispatch, so one
// anthropic-provider credential pointed at the stub is enough.
// ─────────────────────────────────────────────────────────────────────────────

// TestAnthropicLane_ModelNotInPlan400_PassthroughRawBody_AdvancesToNextCandidate
// — the passthrough integration pin: the entry candidate's credential is
// an ANTHROPIC-provider credential ⇒ the lane forwards the original
// Anthropic body to the stub; the stub answers a raw HTTP 400 whose body
// carries the incident message; the lane must ADVANCE to the next
// candidate, and the upstream's rejection must NEVER reach the caller.
func TestAnthropicLane_ModelNotInPlan400_PassthroughRawBody_AdvancesToNextCandidate(t *testing.T) {
	h := newGroupHarness(t)
	defer h.close()

	// Swap the stub FIRST so the credentials below capture the FINAL
	// upstream URL (the harness's own credential is re-pointed by
	// rebuildHandler).
	st := &notInPlanStub{
		failModel: "nip-anth-pass",
		status:    http.StatusBadRequest,
		body:      notInPlanIncidentJSON,
	}
	h.up.Close()
	h.up = httptest.NewServer(st)

	// The PASSTHROUGH candidate: an anthropic-provider credential ⇒ the
	// lane forwards the ORIGINAL Anthropic body to the stub and stores
	// the raw response bytes on a non-200.
	const passCredID = "nip-anth-pass-cred"
	if err := h.mgr.AddCredential(models.CredentialConfig{
		ID: passCredID, Provider: "anthropic", APIKey: "test-anthropic-key", BaseURL: h.up.URL,
	}); err != nil {
		t.Fatalf("AddCredential(%s): %v", passCredID, err)
	}
	if err := h.mgr.AddModel(models.ModelConfig{
		ID: "nip-anth-pass", Name: "nip-anth-pass", Enabled: true, Kind: models.KindChat,
		Internal: true, InternalModel: "nip-anth-pass",
		Credentials:   models.TestRefs(passCredID),
		FallbackChain: []string{"nip-anth-next"},
	}); err != nil {
		t.Fatalf("AddModel(nip-anth-pass): %v", err)
	}
	// The SERVING candidate: the openai-provider credential ⇒ the
	// internal translation path (a different dispatch, so the raw-body
	// path is exercised ONLY by the entry candidate).
	if err := h.mgr.AddModel(models.ModelConfig{
		ID: "nip-anth-next", Name: "nip-anth-next", Enabled: true, Kind: models.KindChat,
		Internal: true, InternalModel: "nip-anth-next",
		Credentials: models.TestRefs(p5FixtureCredID),
	}); err != nil {
		t.Fatalf("AddModel(nip-anth-next): %v", err)
	}
	h.rebuildHandler(t)

	rec := httptest.NewRecorder()
	req := makeAnthropicRequestNoAuth(t, map[string]interface{}{
		"model":      "nip-anth-pass",
		"max_tokens": 16,
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "hi"},
		},
	})
	h.h.HandleAnthropicMessages(rec, req)

	calls, attempted := st.snapshot()
	if calls != 2 {
		t.Fatalf("upstream calls = %d, want 2 (the passthrough candidate + the candidate the lane advanced to); attempted: %v", calls, attempted)
	}
	if attempted[0] != "nip-anth-pass" {
		t.Errorf("first attempted wire model = %q, want nip-anth-pass (the passthrough candidate must be attempted first)", attempted[0])
	}
	failCalls := 0
	for _, m := range attempted {
		if m == "nip-anth-pass" {
			failCalls++
		}
	}
	if failCalls != 1 {
		t.Errorf("the passthrough candidate attempted %d times, want exactly 1 (the failing candidate must not be re-served); attempted: %v", failCalls, attempted)
	}
	body := rec.Body.String()
	if strings.Contains(body, "isn't included in OpenCode Go") {
		t.Errorf("the upstream's raw rejection REACHED the caller on the passthrough path: %s", body)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("caller status = %d, want %d (the provider-side plan rejection must not reach the caller); body: %s", rec.Code, http.StatusOK, body)
	}
	if !strings.Contains(body, "fallback-served") {
		t.Errorf("caller body does not carry the next candidate's content: %s", body)
	}
}

// TestAnthropicLane_NotInPlanBytes_RawBodyRows — the RAW-BYTE rows of
// the Anthropic matcher, pinned at the unit level: the JSON envelope
// body, the PLAIN-TEXT body, the same bytes at a non-400 status, and the
// Anthropic lane's own classifier over an arc that holds the raw body.
func TestAnthropicLane_NotInPlanBytes_RawBodyRows(t *testing.T) {
	// The raw upstream body the passthrough path stores
	// (handler_anthropic.go: arc.lastError = bodyBytes).
	if !isModelNotInPlanBytes(http.StatusBadRequest, []byte(notInPlanIncidentJSON)) {
		t.Error("isModelNotInPlanBytes(400, incident JSON body) = false, want true (the passthrough raw body carries the phrase)")
	}
	// A PLAIN-TEXT body — the same phrase without the JSON envelope.
	if !isModelNotInPlanBytes(http.StatusBadRequest, []byte("Model x isn't included in OpenCode Go.")) {
		t.Error("isModelNotInPlanBytes(400, plain-text body) = false, want true")
	}
	// The SAME bytes at another status → NOT the family (the AND-gate
	// on 400 keeps the phrase inside the 400 family).
	for _, status := range []int{
		http.StatusUnauthorized,
		http.StatusPaymentRequired,
		http.StatusTooManyRequests,
		http.StatusServiceUnavailable,
	} {
		if isModelNotInPlanBytes(status, []byte(notInPlanIncidentJSON)) {
			t.Errorf("isModelNotInPlanBytes(%d, incident body) = true, want false", status)
		}
	}

	// The Anthropic lane's own classifier over an arc holding the raw
	// body (the exact shape the passthrough path leaves behind).
	arc := &anthropicRequestContext{
		baseCtx:        context.Background(),
		lastStatusCode: http.StatusBadRequest,
		lastError:      []byte(notInPlanIncidentJSON),
	}
	fr := classifyAnthropicFailure(arc)
	if fr.Class != reasonClassModelNotInPlan {
		t.Errorf("classifyAnthropicFailure class = %q, want %q", fr.Class, reasonClassModelNotInPlan)
	}
	if fr.Status != http.StatusBadRequest {
		t.Errorf("classifyAnthropicFailure status = %d, want %d", fr.Status, http.StatusBadRequest)
	}
	if memberAdvanceBlocked(fr) {
		t.Error("memberAdvanceBlocked = true, want false (the passthrough raw body ADVANCES)")
	}
}
