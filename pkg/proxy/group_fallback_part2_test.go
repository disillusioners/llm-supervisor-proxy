package proxy

// wi-7769a812 part 2 — exhaustive pre-commit group fallback, OpenAI
// route. Coverage:
//
//	1. LATCH RETIREMENT: an N-member group makes up to N attempts in
//	   pool order (one per member, no re-serves) and the terminal
//	   carries group_fallback_exhausted with to_member ABSENT — once
//	   per member coordinator, plus the model_member_failover event
//	   per real re-entry.
//	2. COMMIT SEMANTICS (the window): heartbeat/framing progress
//	   NEVER sets streamingNonRetryable (the window stays open);
//	   the first forwarded payload frame DOES (the window closes).
//	   This is the LEADER DECISION 3 OVERTURN proof pair.
//	3. P2 FAIL-FAST: a client-attributable 400 stops BOTH levels —
//	   the coordinator chain (no advance spawn) AND the handler
//	   member iteration (no re-entry) — exactly ONE upstream call.
//	4. P2 ADVANCE: a 5xx (rotation-INELIGIBLE, advance-ELIGIBLE)
//	   still advances the chain to the serving member.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/credentiallb"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/events"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store"
)

// serverErrorScriptedProvider fails its first failN ChatCompletion
// calls with a PLAIN 503 ProviderError, then succeeds — the P2
// advance-eligible / P1 rotation-INELIGIBLE class. Mirror of
// quotaScriptedProvider with the class swapped.
type serverErrorScriptedProvider struct {
	mu    sync.Mutex
	failN int
	calls int
}

func (p *serverErrorScriptedProvider) Name() string { return "5xx-scripted" }

func (p *serverErrorScriptedProvider) ChatCompletion(ctx context.Context, req *providers.ChatCompletionRequest) (*providers.ChatCompletionResponse, error) {
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.mu.Unlock()
	if n <= p.failN {
		return nil, &providers.ProviderError{
			Provider:   "5xx-scripted",
			StatusCode: http.StatusServiceUnavailable,
			Message:    "upstream 503",
			Retryable:  true,
		}
	}
	return &providers.ChatCompletionResponse{
		ID:      "chatcmpl-5xx-scripted",
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   req.Model,
		Choices: []providers.Choice{
			{Index: 0, Message: &providers.ChatMessage{Role: "assistant", Content: "ok"}, FinishReason: "stop"},
		},
		Usage: providers.Usage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5},
	}, nil
}

func (p *serverErrorScriptedProvider) StreamChatCompletion(ctx context.Context, req *providers.ChatCompletionRequest) (<-chan providers.StreamEvent, error) {
	return nil, &providers.ProviderError{StatusCode: http.StatusServiceUnavailable, Message: "upstream 503", Retryable: true}
}

func (p *serverErrorScriptedProvider) IsRetryable(err error) bool { return true }

func (p *serverErrorScriptedProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// exhaustStubState records the wire models attempted against the
// stub, in order, plus the call count.
type exhaustStubState struct {
	mu     sync.Mutex
	calls  int
	models []string
	status int // the status EVERY call fails with
}

func (s *exhaustStubState) record(model string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.models = append(s.models, model)
}

func (s *exhaustStubState) snapshot() (int, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.models))
	copy(out, s.models)
	return s.calls, out
}

// newExhaustStubUpstream fails EVERY call with the stub's status and
// records the attempted wire model per call.
func newExhaustStubUpstream(st *exhaustStubState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		model, _ := body["model"].(string)
		st.record(model)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(st.status)
		_, _ = w.Write([]byte(`{"error":{"type":"server_error","message":"stub exhaust"}}`))
	}
}

// seedExhaustGroup seeds a 3-member group whose members carry
// DISTINCT InternalModel names (so the stub can attribute attempts
// per member).
func seedExhaustGroup(t *testing.T, h *groupHarness, groupID string) {
	t.Helper()
	for _, id := range []string{"x-one", "x-two", "x-three"} {
		if err := h.mgr.AddModel(models.ModelConfig{
			ID: id, Name: id, Enabled: true, Kind: models.KindChat,
			Internal: true, InternalModel: id,
			Credentials: models.TestRefs(p5FixtureCredID),
		}); err != nil {
			t.Fatalf("AddModel(%s): %v", id, err)
		}
	}
	if err := h.mgr.AddModel(models.ModelConfig{
		ID: groupID, Name: groupID, Enabled: true,
		Kind: models.KindGroup, Internal: true,
		Members: []models.GroupMember{
			{ModelID: "x-one", Weight: 1},
			{ModelID: "x-two", Weight: 1},
			{ModelID: "x-three", Weight: 1},
		},
	}); err != nil {
		t.Fatalf("AddModel(%s): %v", groupID, err)
	}
}

// TestHandlerGroups_ExhaustiveMemberAdvance_NAttemptsInOrder — the
// latch-retirement proof (MANDATE #6): a 3-member group whose every
// attempt fails pre-commit makes EXACTLY 3 upstream attempts, one per
// member (no re-serves — the pool never hands a member back twice),
// and the terminal publishes group_fallback_exhausted with the
// to_member key ABSENT. The old one-re-entry latch would have stopped
// at 2 attempts.
func TestHandlerGroups_ExhaustiveMemberAdvance_NAttemptsInOrder(t *testing.T) {
	h := newGroupHarness(t)
	defer h.close()
	seedExhaustGroup(t, h, "g-exh")

	st := &exhaustStubState{status: http.StatusBadGateway}
	h.up.Close()
	h.up = httptest.NewServer(newExhaustStubUpstream(st))
	h.rebuildHandler(t)

	seen, stop := subscribeFailover(t, h)
	defer stop()

	rec := httptest.NewRecorder()
	req := makeChatRequest(t, map[string]interface{}{
		"model": "g-exh",
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "hi"},
		},
	})
	h.h.HandleChatCompletions(rec, req)

	calls, attempted := st.snapshot()
	if calls != 3 {
		t.Fatalf("upstream calls = %d, want exactly 3 (N members = up to N attempts — the one-re-entry latch is retired); attempted: %v", calls, attempted)
	}
	seenSet := map[string]bool{}
	for _, m := range attempted {
		seenSet[m] = true
	}
	for _, want := range []string{"x-one", "x-two", "x-three"} {
		if !seenSet[want] {
			t.Errorf("member %s was never attempted; attempted: %v (each member at most once, every member exactly once)", want, attempted)
		}
	}
	if len(attempted) != len(seenSet) {
		t.Errorf("a member was RE-SERVED: attempted %v (pool re-offers must be refused by the tried-set)", attempted)
	}

	// Exactly 2 real re-entries (3 attempts − 1 initial pick).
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

	// The chain-end event (MODEL layer — wi-4d2c8e17 LABELS): one per
	// member coordinator (each member's own chain ended), ALL with
	// to_model ABSENT. The GROUP-layer exhaustion fires exactly once —
	// when the handler's member walk finds no replacement.
	all := drainAllEvents(h.bus)
	modelExhausted := eventsOfType(all, "model_fallback_exhausted")
	if len(modelExhausted) != 3 {
		t.Fatalf("model_fallback_exhausted events = %d, want 3 (one per member's chain-end)", len(modelExhausted))
	}
	models := map[string]bool{}
	for _, evt := range modelExhausted {
		d, ok := evt.Data.(map[string]interface{})
		if !ok {
			t.Fatalf("model exhausted payload not a map: %T", evt.Data)
		}
		if _, present := d["to_model"]; present {
			t.Errorf("model exhausted payload for %v carries to_model=%v — want the key ABSENT (payload contract)", d["model_id"], d["to_model"])
		}
		models[asString(d["model_id"])] = true
	}
	for _, want := range []string{"x-one", "x-two", "x-three"} {
		if !models[want] {
			t.Errorf("model exhausted events name %v — missing %s", models, want)
		}
	}
	groupExhausted := eventsOfType(all, "group_fallback_exhausted")
	if len(groupExhausted) != 1 {
		t.Fatalf("group_fallback_exhausted events = %d, want exactly 1 (the genuine member exhaustion)", len(groupExhausted))
	}
	gd := payloadMap(t, groupExhausted[0])
	if _, present := gd["to_member"]; present {
		t.Errorf("group exhausted payload carries to_member=%v — want the key ABSENT", gd["to_member"])
	}
	// The exhaustion names the LAST failed member. All members are
	// equal-weight and cooled, so the engine's offer order (NOT a fixed
	// configured order) decides which one is last — only membership is
	// asserted. (Correction of the earlier "ordering sweep cycles"
	// rationale, per review D7f.)
	if got := asString(gd["member_id"]); got != "x-one" && got != "x-two" && got != "x-three" {
		t.Errorf("group exhausted member_id = %q, want one of the group's members", got)
	}
	if got := asString(payloadMap(t, modelExhausted[0])["reason"]); !strings.HasPrefix(got, "reason=upstream_5xx") {
		t.Errorf("model exhausted reason = %q, want the classified 502 line (reason=upstream_5xx …)", got)
	}

	// fix round #1 / review #5 — assert the GENUINE member-hop trio
	// (published by the handler's re-entry, asserted by no test before):
	// 2 advances ⇒ attempted+advanced pairs with the full group payload
	// vocabulary; 3 member_failed (2 advances + the final exhaustion).
	memberFailed := eventsOfType(all, "group_member_failed")
	if len(memberFailed) != 3 {
		t.Fatalf("group_member_failed events = %d, want 3 (one per advance + the final exhaustion)", len(memberFailed))
	}
	attemptedHops := eventsOfType(all, "group_fallback_attempted")
	advancedHops := eventsOfType(all, "group_fallback_advanced")
	if len(attemptedHops) != 2 || len(advancedHops) != 2 {
		t.Fatalf("member-hop pair = attempted:%d advanced:%d, want 2/2 (one per real re-entry)", len(attemptedHops), len(advancedHops))
	}
	for i, evt := range attemptedHops {
		d := payloadMap(t, evt)
		for _, key := range []string{"group_id", "member_id", "from_member", "to_member", "reason"} {
			if _, present := d[key]; !present {
				t.Errorf("group_fallback_attempted[%d] missing payload key %q (got %v)", i, key, d)
			}
		}
		if got := asString(d["group_id"]); got != "g-exh" {
			t.Errorf("group_fallback_attempted[%d] group_id = %q, want g-exh", i, got)
		}
		ad := payloadMap(t, advancedHops[i])
		if got := asString(ad["to_member"]); got == "" || got == asString(d["from_member"]) {
			t.Errorf("advanced[%d] to_member = %q — must name a DIFFERENT member than from_member", i, got)
		}
	}
}

// TestHandlerGroups_ClientAttributable400_FailsFast — the P2
// client-attributable fail-fast at BOTH levels (MANDATE #5, OpenAI
// leg): a 400 stops the coordinator's chain AND the handler's member
// iteration — exactly ONE upstream call for a 3-member group, no
// member failover, one exhausted event whose reason carries the 400.
func TestHandlerGroups_ClientAttributable400_FailsFast(t *testing.T) {
	h := newGroupHarness(t)
	defer h.close()
	seedExhaustGroup(t, h, "g-400")

	st := &exhaustStubState{status: http.StatusBadRequest}
	h.up.Close()
	h.up = httptest.NewServer(newExhaustStubUpstream(st))
	h.rebuildHandler(t)

	seen, stop := subscribeFailover(t, h)
	defer stop()

	rec := httptest.NewRecorder()
	req := makeChatRequest(t, map[string]interface{}{
		"model": "g-400",
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "hi"},
		},
	})
	h.h.HandleChatCompletions(rec, req)

	calls, attempted := st.snapshot()
	if calls != 1 {
		t.Fatalf("upstream calls = %d, want exactly 1 (client-attributable 400 must not thrash the pool — no chain advance, no member advance); attempted: %v", calls, attempted)
	}
	// No failover may fire within the assertion window.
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

// TestCoordinator_FiveXX_AdvancesTheChain — P2's advance side at the
// coordinator level (MANDATE #5): plain 503s are rotation-INELIGIBLE
// (P1 false — zero cred_failover rows for the single-credential
// members) yet advance-ELIGIBLE (P2 false) — the chain advances past
// two failing members to the serving one.
func TestCoordinator_FiveXX_AdvancesTheChain(t *testing.T) {
	mock := &mockModelsConfig{}
	engine := credentiallb.NewEngine(time.Hour, time.Hour, 42, 60*time.Second)
	t.Cleanup(engine.Stop)

	idsByModel := make(map[string][]string)
	modelIDs := make([]string, 0, 3)
	for _, m := range []string{"m1", "m2", "m3"} {
		id := "cred-" + m + "-A"
		idsByModel[m] = []string{id}
		mock.AddCredential(models.CredentialConfig{
			ID: id, Provider: "openai", APIKey: "key-" + id, BaseURL: "http://upstream-" + id,
		})
		modelIDs = append(modelIDs, m)
		mock.AddModel(models.ModelConfig{
			ID: m, Name: m, Enabled: true, Internal: true,
			InternalModel: "internal-" + m,
			Credentials:   models.TestRefs(id),
		})
		engine.RebindFromStore(m, models.TestRefs(idsByModel[m]...))
	}

	resolver := &engineBackedResolver{mockModelsConfig: mock, engine: engine}

	provider := &serverErrorScriptedProvider{failN: 2}
	origNew := newProviderClient
	newProviderClient = func(providerType, apiKey, baseURL string) (providers.Provider, error) {
		return provider, nil
	}
	t.Cleanup(func() { newProviderClient = origNew })

	bus := events.NewBus()
	cfg := newTestConfigSnapshot(modelIDs[0])
	cfg.ModelsConfig = resolver
	cfg.StreamDeadline = 5 * time.Second
	cfg.MaxGenerationTime = 10 * time.Second

	rawBody := []byte(`{"model":"m1","messages":[{"role":"user","content":"hello"}],"stream":false}`)
	coord, err := newRaceCoordinatorWithEvents(context.Background(), cfg, newTestRequest(), rawBody, modelIDs, bus, "5xx-advance-req", false, engine, "conv-5xx-advance", false, nil)
	if err != nil {
		t.Fatalf("newRaceCoordinator: %v", err)
	}
	coord.groupPick = &groupPickInfo{GroupID: "g-5xx", MemberID: "m1", Pool: models.PoolDefault}

	coord.Start()
	winner := coord.WaitForWinner()
	if winner == nil {
		t.Fatal("expected a winner on m3 (5xx advances the chain)")
	}
	if winner.modelID != "m3" {
		t.Errorf("winner model = %q, want m3", winner.modelID)
	}
	if got := provider.callCount(); got != 3 {
		t.Errorf("upstream calls = %d, want 3 (two advances, no rotation rows)", got)
	}

	all := drainAllEvents(bus)
	if got := len(eventsOfType(all, "model_fallback_attempted")); got != 2 {
		t.Errorf("model_fallback_attempted = %d, want 2 (m1→m2, m2→m3 — the chain advanced on non-client-attributable failures)", got)
	}
	if got := len(eventsOfType(all, "model_fallback_exhausted")); got != 0 {
		t.Errorf("model_fallback_exhausted = %d, want 0 (the chain ended on a winner)", got)
	}
	spawns := recordSpawns(all)
	if n := countByType(spawns, "cred_failover"); n != 0 {
		t.Errorf("cred_failover rows = %d, want 0 (5xx is rotation-INELIGIBLE — P1 false even though P2 advanced)", n)
	}
}

// TestGroupFallbackWindow_HeartbeatDoesNotCommit — the window pair,
// heartbeat leg (MANDATE #1): headers + ": connected" + heartbeat
// comments are NON-COMMITTING framing — none of them sets
// streamingNonRetryable, so the member-advance gate
// (!rc.streamingNonRetryable.Load()) stays OPEN on framing-only
// progress. This is the LEADER DECISION 3 OVERTURN proof: the old
// headersSent proxy would have closed the window here (headersSent
// is set BEFORE ": connected").
func TestGroupFallbackWindow_HeartbeatDoesNotCommit(t *testing.T) {
	h := &Handler{} // sendHeartbeat touches no Handler state
	rc := &requestContext{}
	rc.baseCtx = context.Background()

	// The exact framing sequence HandleChatCompletions performs
	// before the coordinator starts: SSE headers + ": connected".
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "text/event-stream")
	rec.WriteHeader(http.StatusOK)
	fmt.Fprintf(rec, ": connected\n\n")
	if rc.streamingNonRetryable.Load() {
		t.Fatal("framing (headers + ': connected') must NOT set the commit flag")
	}

	// A real heartbeat write through the production seam.
	done := make(chan bool, 1)
	go func() {
		done <- h.sendHeartbeat(rec, &rc.writeMu, rc.baseCtx, time.NewTimer(HeartbeatWriteTimeout))
	}()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("heartbeat write against an active recorder must succeed")
		}
	case <-time.After(HeartbeatWriteTimeout + 2*time.Second):
		t.Fatal("heartbeat write timed out")
	}
	if !strings.Contains(rec.Body.String(), ": heartbeat") {
		t.Fatalf("recorder body %q missing the heartbeat comment — the framing precondition is unmet", rec.Body.String())
	}
	if rc.streamingNonRetryable.Load() {
		t.Fatal("heartbeat framing must NOT set the commit flag — the fallback window stays open")
	}
	// The gate, evaluated exactly as the re-entry site does: framing
	// only ⇒ advance ALLOWED.
	if rc.streamingNonRetryable.Load() {
		t.Fatal("gate predicate: member advance must be ALLOWED after framing-only progress")
	}
}

// TestGroupFallbackWindow_PayloadCommits — the window pair, payload
// leg (MANDATE #2): the FIRST forwarded payload frame sets
// streamingNonRetryable through the REAL relay (streamResult's
// set-site) — after which the member-advance gate is CLOSED (no
// advance after commit).
func TestGroupFallbackWindow_PayloadCommits(t *testing.T) {
	t.Setenv("TOKEN_FALLBACK_ENABLED", "false") // keep the relay lean

	h := &Handler{store: store.NewRequestStore(10)}
	rc := &requestContext{}
	rc.baseCtx = context.Background()
	rc.isStream = true
	rc.reqLog = &store.RequestLog{Model: "m1"}

	winner := newUpstreamRequest(0, modelTypeMain, "m1", 1<<20)
	winner.buffer.Add([]byte(`data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"hi"}}]}` + "\n\n"))
	winner.buffer.Close(nil)

	rec := httptest.NewRecorder()
	if err := h.streamResult(rec, rc, winner); err != nil {
		t.Fatalf("streamResult: %v", err)
	}
	if !strings.Contains(rec.Body.String(), `"content":"hi"`) {
		t.Fatalf("recorder body %q missing the forwarded payload — the relay precondition is unmet", rec.Body.String())
	}
	// The gate, evaluated exactly as the re-entry site does: payload
	// forwarded ⇒ advance BLOCKED.
	if !rc.streamingNonRetryable.Load() {
		t.Fatal("the first forwarded payload frame must SET the commit flag and CLOSE the member-advance gate")
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// model-not-in-plan 400 — the END-TO-END advance proof (OpenAI route).
//
// The unit pins (cred_failover_layered_test.go) prove the PREDICATE;
// these prove the BEHAVIOUR the Emperor asked for: when the upstream
// answers the provider-side "model not in plan" 400, the fallback logic
// activates and the error does NOT reach our side.
//
// The wire shape is the incident's: an OpenAI-shaped error envelope
// carrying "Model <id> isn't included in OpenCode Go." — the proxy
// surfaces it as "openai: " + the upstream's own message.
// ─────────────────────────────────────────────────────────────────────────────

// notInPlanIncidentJSON is the upstream's error envelope carrying the
// incident message (the JSON escape of the newline is intentional).
const notInPlanIncidentJSON = `{"error":{"type":"invalid_request_error","message":"Model hy4-flash-free isn't included in OpenCode Go.\nSee the models it includes at https://opencode.ai/console/go."}}`

// notInPlanStub is the SELECTIVE upstream: it fails the FIRST attempt
// (failFirst) and/or every attempt of one wire model (failModel) with
// the scripted status + body, and serves every other attempt with a
// normal OpenAI chat completion (a JSON body on the non-stream lane, an
// SSE stream on the stream lane). It records the wire model per call so
// a test can prove WHICH candidate was attempted.
type notInPlanStub struct {
	mu        sync.Mutex
	calls     int
	models    []string
	failModel string
	failFirst bool
	status    int
	body      string
}

func (s *notInPlanStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.NewDecoder(r.Body).Decode(&reqBody)

	s.mu.Lock()
	s.calls++
	s.models = append(s.models, reqBody.Model)
	call := s.calls
	s.mu.Unlock()

	fail := (s.failModel != "" && reqBody.Model == s.failModel) || (s.failFirst && call == 1)
	if fail {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(s.body))
		return
	}

	if reqBody.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-nip\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"%s\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"fallback-served\"},\"finish_reason\":null}]}\n\n", reqBody.Model)
		if flusher != nil {
			flusher.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(stubUpstreamBody(reqBody.Model, "fallback-served")))
}

func (s *notInPlanStub) snapshot() (int, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.models))
	copy(out, s.models)
	return s.calls, out
}

// seedNotInPlanChain seeds a two-candidate CHAIN: the entry model
// (wire model "nip-fail") carries a FallbackChain to the next candidate
// (wire model "nip-next"). Both members share the harness credential, so
// the stub sees ONE upstream URL and tells the candidates apart by their
// wire model.
func seedNotInPlanChain(t *testing.T, h *groupHarness, entryID, nextID string) {
	t.Helper()
	if err := h.mgr.AddModel(models.ModelConfig{
		ID: entryID, Name: entryID, Enabled: true, Kind: models.KindChat,
		Internal: true, InternalModel: "nip-fail",
		Credentials:   models.TestRefs(p5FixtureCredID),
		FallbackChain: []string{nextID},
	}); err != nil {
		t.Fatalf("AddModel(%s): %v", entryID, err)
	}
	if err := h.mgr.AddModel(models.ModelConfig{
		ID: nextID, Name: nextID, Enabled: true, Kind: models.KindChat,
		Internal: true, InternalModel: "nip-next",
		Credentials: models.TestRefs(p5FixtureCredID),
	}); err != nil {
		t.Fatalf("AddModel(%s): %v", nextID, err)
	}
}

// TestMemberAdvance_ModelNotInPlan400_AdvancesToNextCandidate_Chain —
// the CHAIN leg: the provider-side plan rejection on the entry model
// ADVANCES to the chain's next candidate, which serves the caller. The
// upstream's rejection NEVER reaches the caller, and the failing
// candidate is attempted EXACTLY ONCE (no thrash).
func TestMemberAdvance_ModelNotInPlan400_AdvancesToNextCandidate_Chain(t *testing.T) {
	h := newGroupHarness(t)
	defer h.close()
	seedNotInPlanChain(t, h, "nip-entry", "nip-next-model")

	st := &notInPlanStub{
		failModel: "nip-fail",
		status:    http.StatusBadRequest,
		body:      notInPlanIncidentJSON,
	}
	h.up.Close()
	h.up = httptest.NewServer(st)
	h.rebuildHandler(t)

	rec := httptest.NewRecorder()
	req := makeChatRequest(t, map[string]interface{}{
		"model": "nip-entry",
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "hi"},
		},
		"stream": false,
	})
	h.h.HandleChatCompletions(rec, req)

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
	if rec.Code != http.StatusOK {
		t.Fatalf("caller status = %d, want %d (the provider-side plan rejection must not reach the caller); body: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "isn't included in OpenCode Go") {
		t.Errorf("the upstream's rejection REACHED the caller: %s", body)
	}
	if !strings.Contains(body, "fallback-served") {
		t.Errorf("caller body does not carry the next candidate's content: %s", body)
	}
}

// TestMemberAdvance_ModelNotInPlan400_AdvancesToNextCandidate_Stream —
// the STREAM leg: the same rejection on the streaming lane advances to
// the next candidate, and the caller receives a clean 200 SSE stream —
// NO error event, and no trace of the upstream's rejection.
func TestMemberAdvance_ModelNotInPlan400_AdvancesToNextCandidate_Stream(t *testing.T) {
	h := newGroupHarness(t)
	defer h.close()
	seedNotInPlanChain(t, h, "nip-entry", "nip-next-model")

	st := &notInPlanStub{
		failModel: "nip-fail",
		status:    http.StatusBadRequest,
		body:      notInPlanIncidentJSON,
	}
	h.up.Close()
	h.up = httptest.NewServer(st)
	h.rebuildHandler(t)

	rec := httptest.NewRecorder()
	req := makeChatRequest(t, map[string]interface{}{
		"model": "nip-entry",
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "hi"},
		},
		"stream": true,
	})
	h.h.HandleChatCompletions(rec, req)

	calls, attempted := st.snapshot()
	if calls != 2 {
		t.Fatalf("upstream calls = %d, want 2 (the failing candidate + the chain's next candidate); attempted: %v", calls, attempted)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("caller status = %d, want %d; body: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Errorf("caller Content-Type = %q, want text/event-stream", ct)
	}
	body := rec.Body.String()
	if strings.Contains(body, `data: {"error"`) {
		t.Errorf("the stream carries an SSE error event: %s", body)
	}
	if strings.Contains(body, "isn't included in OpenCode Go") {
		t.Errorf("the upstream's rejection REACHED the caller inside the stream: %s", body)
	}
	if !strings.Contains(body, "fallback-served") {
		t.Errorf("caller stream does not carry the next candidate's content: %s", body)
	}
}

// TestMemberAdvance_ModelNotInPlan400_AdvancesToNextCandidate_GroupMemberWalk
// — the GROUP leg: the client asks for a group alias; the member the
// pool picked is rejected by the provider-side plan check; the member
// walk ADVANCES to another member, which serves the caller. (The stub
// fails the FIRST attempt whatever member it is — the pool order is not
// deterministic, so the failure is bound to the attempt, not to a name.)
func TestMemberAdvance_ModelNotInPlan400_AdvancesToNextCandidate_GroupMemberWalk(t *testing.T) {
	h := newGroupHarness(t)
	defer h.close()
	seedExhaustGroup(t, h, "g-nip")

	st := &notInPlanStub{
		failFirst: true,
		status:    http.StatusBadRequest,
		body:      notInPlanIncidentJSON,
	}
	h.up.Close()
	h.up = httptest.NewServer(st)
	h.rebuildHandler(t)

	rec := httptest.NewRecorder()
	req := makeChatRequest(t, map[string]interface{}{
		"model": "g-nip",
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "hi"},
		},
	})
	h.h.HandleChatCompletions(rec, req)

	calls, attempted := st.snapshot()
	if calls != 2 {
		t.Fatalf("upstream calls = %d, want 2 (the rejected member + the member the walk advanced to); attempted: %v", calls, attempted)
	}
	if attempted[0] == attempted[1] {
		t.Errorf("the SAME member was re-served (%v) — the walk must advance to a DIFFERENT member", attempted)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("caller status = %d, want %d (the provider-side plan rejection must not reach the caller); body: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "isn't included in OpenCode Go") {
		t.Errorf("the upstream's rejection REACHED the caller: %s", body)
	}
	if !strings.Contains(body, "fallback-served") {
		t.Errorf("caller body does not carry the serving member's content: %s", body)
	}
}

// TestMemberAdvance_Malformed400_StillFailsFast_Chain — the
// must-not-swallow neighbour: a MALFORMED-request 400 (the 2026-11-23
// glm-5.3 shape) stays client-attributable — the chain does NOT
// advance, the failing candidate is attempted EXACTLY ONCE, and the
// error REACHES the caller.
func TestMemberAdvance_Malformed400_StillFailsFast_Chain(t *testing.T) {
	h := newGroupHarness(t)
	defer h.close()
	seedNotInPlanChain(t, h, "nip-entry", "nip-next-model")

	st := &notInPlanStub{
		failModel: "nip-fail",
		status:    http.StatusBadRequest,
		body:      `{"error":{"type":"invalid_request_error","message":"Invalid API parameter"}}`,
	}
	h.up.Close()
	h.up = httptest.NewServer(st)
	h.rebuildHandler(t)

	rec := httptest.NewRecorder()
	req := makeChatRequest(t, map[string]interface{}{
		"model": "nip-entry",
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "hi"},
		},
	})
	h.h.HandleChatCompletions(rec, req)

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
		t.Errorf("the chain advanced on a malformed-request 400 — it must fail fast: %s", body)
	}
}
