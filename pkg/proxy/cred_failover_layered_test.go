package proxy

// ─────────────────────────────────────────────────────────────────────────────
// Layered credential fallback (Fix 1 + Fix 2) — coordinator + handler-level
// acceptance tests.
//
// Spec order (the acceptance example, generalized):
//
//	models[0]/cred₁ → models[0]/cred₂ → … (Layer 1, per-model rotation)
//	→ models[1]/cred₁ → models[1]/cred₂ → … (Layer 2 advance, then Layer 1 again)
//	→ … → terminate at the attempt cap.
//
// Coverage rule honored: every cred-failover test here uses a MULTI-model
// chain with BOTH models internal + multi-credential (the m-chain terminal
// model that never failovers is the exception the rule permits — it is the
// advance target, not a failover subject).
// ─────────────────────────────────────────────────────────────────────────────

import (
	"context"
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
)

// quotaScriptedProvider fails its first failN ChatCompletion calls with a
// QUOTA-class error in the observed live shape (HTTP 402 + code 2067 +
// "Token Plan usage limit"), then succeeds. Mirrors scriptedProvider
// (race_coordinator_credfailover_test.go) with the class swapped.
//
// Wire fidelity: ErrorCode is deliberately LEFT EMPTY. On the live wire
// the quota code arrives as a NUMBER (2067) that cannot unmarshal into
// the string-typed ProviderError.ErrorCode field (openai.go handleError)
// — the literal "quota_exceeded" string this mock used to carry is
// wire-impossible. Every assertion below therefore proves quota
// classification from the 402 status + message text ALONE (the same
// shape the parse pin in pkg/providers/interface_quota_test.go pins at
// the handleError seam). The "quota_exceeded" strings asserted in these
// tests are the CLASSIFIER's vocabulary (credFailoverClass.String()),
// never a pass-through of this field.
type quotaScriptedProvider struct {
	mu    sync.Mutex
	failN int
	calls int
	keys  []string
}

func (p *quotaScriptedProvider) Name() string { return "quota-scripted" }

func (p *quotaScriptedProvider) ChatCompletion(ctx context.Context, req *providers.ChatCompletionRequest) (*providers.ChatCompletionResponse, error) {
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.mu.Unlock()
	if n <= p.failN {
		return nil, &providers.ProviderError{
			Provider:   "quota-scripted",
			StatusCode: 402,
			Message:    "Token Plan usage limit",
			ErrorCode:  "",
			Retryable:  false,
		}
	}
	return &providers.ChatCompletionResponse{
		ID:      "chatcmpl-quota-scripted",
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   req.Model,
		Choices: []providers.Choice{
			{Index: 0, Message: &providers.ChatMessage{Role: "assistant", Content: "ok"}, FinishReason: "stop"},
		},
		Usage: providers.Usage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5},
	}, nil
}

func (p *quotaScriptedProvider) StreamChatCompletion(ctx context.Context, req *providers.ChatCompletionRequest) (<-chan providers.StreamEvent, error) {
	return nil, &providers.ProviderError{StatusCode: 402, Message: "Token Plan usage limit", ErrorCode: ""}
}

func (p *quotaScriptedProvider) IsRetryable(err error) bool { return true }

func (p *quotaScriptedProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// layeredChainModel is one model in the test chain: a pool of credCount
// credentials (auto-named cred-<m>-<i>), all internal.
type layeredChainModel struct {
	id        string
	credCount int
}

// newLayeredChainEnv builds a coordinator wired for layered-failover
// tests: N internal models in a linear chain (models[0] → … →
// models[N-1]), each with its own multi-credential pool, one shared
// quota-scripted provider, a real engine (quota cooldown at the package
// default 15m), and an event bus.
func newLayeredChainEnv(t *testing.T, chain []layeredChainModel, failN int, conversationKey string) (*raceCoordinator, *quotaScriptedProvider, *events.Bus, *credentiallb.Engine) {
	t.Helper()

	mock := &mockModelsConfig{}
	engine := credentiallb.NewEngine(time.Hour, time.Hour, 42, 60*time.Second)
	t.Cleanup(engine.Stop)

	idsByModel := make(map[string][]string, len(chain))
	modelIDs := make([]string, 0, len(chain))
	for _, m := range chain {
		ids := make([]string, 0, m.credCount)
		for i := 0; i < m.credCount; i++ {
			id := "cred-" + m.id + "-" + string(rune('A'+i))
			ids = append(ids, id)
			mock.AddCredential(models.CredentialConfig{
				ID: id, Provider: "openai", APIKey: "key-" + id, BaseURL: "http://upstream-" + id,
			})
		}
		idsByModel[m.id] = ids
		modelIDs = append(modelIDs, m.id)
		mock.AddModel(models.ModelConfig{
			ID: m.id, Name: m.id, Enabled: true, Internal: true,
			InternalModel: "internal-" + m.id,
			Credentials:   models.TestRefs(ids...),
		})
		engine.RebindFromStore(m.id, models.TestRefs(idsByModel[m.id]...))
	}

	resolver := &engineBackedResolver{mockModelsConfig: mock, engine: engine}

	provider := &quotaScriptedProvider{failN: failN}
	origNew := newProviderClient
	newProviderClient = func(providerType, apiKey, baseURL string) (providers.Provider, error) {
		provider.mu.Lock()
		provider.keys = append(provider.keys, apiKey)
		provider.mu.Unlock()
		return provider, nil
	}
	t.Cleanup(func() { newProviderClient = origNew })

	bus := events.NewBus()
	cfg := newTestConfigSnapshot(modelIDs[0])
	cfg.ModelsConfig = resolver
	cfg.StreamDeadline = 5 * time.Second
	cfg.MaxGenerationTime = 10 * time.Second

	rawBody := []byte(`{"model":"` + modelIDs[0] + `","messages":[{"role":"user","content":"hello"}],"stream":false}`)
	coord, err := newRaceCoordinatorWithEvents(context.Background(), cfg, newTestRequest(), rawBody, modelIDs, bus, "layered-test-req", false, engine, conversationKey, false, nil)
	if err != nil {
		t.Fatalf("newRaceCoordinator: %v", err)
	}
	return coord, provider, bus, engine
}

// spawnOrderSnapshot flattens the coordinator's request rows into
// "type:model" pairs for exact order assertions.
func spawnOrderSnapshot(coord *raceCoordinator) []string {
	out := make([]string, 0, len(coord.requests))
	for _, r := range coord.requests {
		out = append(out, string(r.modelType)+":"+r.modelID)
	}
	return out
}

func assertSpawnOrder(t *testing.T, got []string, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("spawn order = %v, want %v (length mismatch)", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("spawn order = %v, want %v (first divergence at %d: %q vs %q)", got, want, i, got[i], want[i])
		}
	}
}

// (a) Quota-class failure on a multi-credential model spawns cred-failover
// on the SAME model BEFORE any model switch.
//
// Chain: m1 (2 creds) → m2 (2 creds). The provider quota-fails the first
// TWO calls then succeeds. Expected flow:
//
//	main(m1/credA) → 402 → cred_failover(m1/credB) [SAME model — Layer 1]
//	→ 402 → m1 budget (2−1) exhausted → fallback(m2) → 200 (winner).
func TestCoordinator_QuotaFailover_SameModelBeforeModelSwitch(t *testing.T) {
	coord, _, bus, _ := newLayeredChainEnv(
		t,
		[]layeredChainModel{{id: "m1", credCount: 2}, {id: "m2", credCount: 2}},
		2, // first two calls quota-fail
		"conv-quota-layered",
	)

	coord.Start()
	winner := coord.WaitForWinner()

	if winner == nil {
		t.Fatal("expected a winner (m2 serves after m1's quota pool exhausted)")
	}
	if winner.modelID != "m2" {
		t.Errorf("winner model = %q, want m2 (the advance target)", winner.modelID)
	}

	// THE ORDER IS THE SPEC: credential rotation on m1 completes BEFORE
	// the model switch, and the switch lands on the NEXT model (m2, not
	// a re-roll of models[0]).
	assertSpawnOrder(t, spawnOrderSnapshot(coord), []string{
		"main:m1",
		"cred_failover:m1", // Layer 1 — same model, second credential
		"fallback:m2",      // Layer 2 — only after m1's pool exhausted
	})

	// The credFailover row's credential must come from m1's OWN pool.
	m1Pool := map[string]bool{"cred-m1-A": true, "cred-m1-B": true}
	for _, r := range coord.requests {
		if r.modelType == modelTypeCredFailover && !m1Pool[r.resolved.CredentialID] {
			t.Errorf("credFailover on m1 resolved credential %q — not in m1's pool (wrong-account billing shape)", r.resolved.CredentialID)
		}
	}

	// Zero-value fallback: no fallback row may exist before m1's
	// rotations are spent (precedence — asserted by the exact order
	// above; the modelAttemptCount cross-check keeps B1 accounting).
	if got := coord.modelAttemptCountLocked(); got != 2 {
		t.Errorf("modelAttempts = %d, want 2 (main + 1 advance; credFailover rows are B1-exempt)", got)
	}

	// Fix 1 observability — the quota vocabulary end-to-end:
	//   race_spawn trigger == "quota_exceeded"
	//   model_credential_failover.reason == "quota_exceeded"
	//   cooldown_ms == the 15m DEFAULT quota cooldown (no Retry-After on 402).
	for _, evt := range drainEvents(bus, "race_spawn") {
		data, ok := evt.Data.(map[string]interface{})
		if !ok {
			t.Fatalf("race_spawn payload not a map: %T", evt.Data)
		}
		if asString(data["type"]) != "cred_failover" {
			continue
		}
		if got := asString(data["trigger"]); got != "quota_exceeded" {
			t.Errorf("cred_failover race_spawn trigger = %q, want quota_exceeded", got)
		}
	}
	failovers := drainEvents(bus, credentiallb.EventCredentialFailover)
	if len(failovers) != 1 {
		t.Fatalf("model_credential_failover events = %d, want 1", len(failovers))
	}
	data, ok := failovers[0].Data.(map[string]interface{})
	if !ok {
		t.Fatalf("model_credential_failover payload not a map: %T", failovers[0].Data)
	}
	if got := asString(data["reason"]); got != "quota_exceeded" {
		t.Errorf("failover reason = %q, want quota_exceeded", got)
	}
	if got := asString(data["model_id"]); got != "m1" {
		t.Errorf("failover model_id = %q, want m1", got)
	}
	if got, want := asInt64(data["cooldown_ms"]), (15 * time.Minute).Milliseconds(); got != want {
		t.Errorf("failover cooldown_ms = %d, want %d (configured quota cooldown default 15m)", got, want)
	}
	if got, want := asInt64(data["retry_after_ms"]), int64(0); got != want {
		t.Errorf("failover retry_after_ms = %d, want 0 (402 carries no Retry-After)", got)
	}
}

// (b) 3-model chain where the first two models fail: credentials are
// exhausted PER MODEL and the race reaches models[2] — previously
// impossible (the fallback arm was hard-coded to c.models[1]).
//
// All three models have 2 credentials; the provider quota-fails the
// first FIVE calls, the sixth succeeds (m3's second credential).
func TestCoordinator_LayeredChain_ThreeModels_ReachesThirdModel(t *testing.T) {
	coord, _, bus, _ := newLayeredChainEnv(
		t,
		[]layeredChainModel{{id: "m1", credCount: 2}, {id: "m2", credCount: 2}, {id: "m3", credCount: 2}},
		5, // m1×2 + m2×2 + m3's first attempt all fail; m3's second serves
		"conv-three-models",
	)

	coord.Start()
	winner := coord.WaitForWinner()

	if winner == nil {
		t.Fatal("expected a winner (models[2] reachable)")
	}
	if winner.modelID != "m3" {
		t.Errorf("winner model = %q, want m3 (models[2])", winner.modelID)
	}

	// The full layered order: every model gets its Layer-1 rotation
	// before the chain advances past it.
	assertSpawnOrder(t, spawnOrderSnapshot(coord), []string{
		"main:m1",
		"cred_failover:m1",
		"fallback:m2", // advance past m1 only after m1's pool exhausted
		"cred_failover:m2",
		"fallback:m3", // advance past m2 — the previously-impossible step
		"cred_failover:m3",
	})

	// Per-model rotation budget: exactly one credFailover row per model
	// (len(creds)−1 = 1 each), each drawn from its own model's pool.
	pools := map[string]map[string]bool{
		"m1": {"cred-m1-A": true, "cred-m1-B": true},
		"m2": {"cred-m2-A": true, "cred-m2-B": true},
		"m3": {"cred-m3-A": true, "cred-m3-B": true},
	}
	perModel := map[string]int{}
	for _, r := range coord.requests {
		if r.modelType != modelTypeCredFailover {
			continue
		}
		perModel[r.modelID]++
		if !pools[r.modelID][r.resolved.CredentialID] {
			t.Errorf("credFailover on %s resolved credential %q — cross-model pool leak", r.modelID, r.resolved.CredentialID)
		}
	}
	for _, m := range []string{"m1", "m2", "m3"} {
		if perModel[m] != 1 {
			t.Errorf("credFailover rows on %s = %d, want 1 (per-model budget len(creds)−1)", m, perModel[m])
		}
	}
	if got := coord.failoverAttempts; got != 3 {
		t.Errorf("global failoverAttempts = %d, want 3 (one per model; kept for attempt_index)", got)
	}

	// All failover events carry the quota vocabulary (the whole chain
	// is quota-driven).
	for i, evt := range drainEvents(bus, credentiallb.EventCredentialFailover) {
		data, ok := evt.Data.(map[string]interface{})
		if !ok {
			t.Fatalf("failover[%d] payload not a map: %T", i, evt.Data)
		}
		if got := asString(data["reason"]); got != "quota_exceeded" {
			t.Errorf("failover[%d] reason = %q, want quota_exceeded", i, got)
		}
	}
}

// (d) Attempt cap still terminates the race: the layered order cannot
// run past the cap — same 3-model/2-cred chain with EVERY call failing
// terminates with a bounded, exactly-shaped attempt set and no winner.
func TestCoordinator_LayeredChain_AttemptCapTerminates(t *testing.T) {
	coord, provider, _, _ := newLayeredChainEnv(
		t,
		[]layeredChainModel{{id: "m1", credCount: 2}, {id: "m2", credCount: 2}, {id: "m3", credCount: 2}},
		99, // every call fails
		"conv-attempt-cap",
	)

	coord.Start()
	winner := coord.WaitForWinner()

	if winner != nil {
		t.Fatalf("expected terminal (all-failed), got winner on %s", winner.modelID)
	}

	// The attempt cap = Σ per-model budgets + one row per model:
	// 3 models × (1 main/fallback row + 1 credFailover row) = 6 attempts.
	assertSpawnOrder(t, spawnOrderSnapshot(coord), []string{
		"main:m1",
		"cred_failover:m1",
		"fallback:m2",
		"cred_failover:m2",
		"fallback:m3",
		"cred_failover:m3",
	})
	if got := provider.callCount(); got != 6 {
		t.Errorf("provider calls = %d, want 6 (bounded by the layered cap — no runaway)", got)
	}
	for _, m := range []string{"m1", "m2", "m3"} {
		if got := coord.failoverAttemptsByModel[m]; got != 1 {
			t.Errorf("failoverAttemptsByModel[%s] = %d, want 1 (per-model cap)", m, got)
		}
	}
	// Advance past the last model is refused: no second fallback wave
	// (the chain terminates instead of re-entering models[1]).
	for _, r := range coord.requests {
		if r.modelType == modelTypeFallback && r.modelID == "m1" {
			t.Errorf("fallback row re-entered m1 — the chain wrapped past the cap")
		}
	}
}

// (f) The spec's literal acceptance example, pinned ELEMENT-FOR-ELEMENT:
// a 2/2/1-credential chain under PERSISTENT quota failure must walk
//
//	models[0]/cred1 → models[0]/cred2 → models[1]/cred1 →
//	models[1]/cred2 → models[2]/cred1 → cap termination
//
// — each model's Layer-1 credential rotation (budget len(creds)−1)
// completes BEFORE the chain advances past it, the single-credential
// tail model contributes NO cred-failover row (budget 1−1 = 0), and the
// chain end is terminal (no advance target exists past models[2]).
func TestCoordinator_LayeredChain_AcceptanceOrder_221Creds(t *testing.T) {
	coord, provider, _, _ := newLayeredChainEnv(
		t,
		[]layeredChainModel{{id: "m1", credCount: 2}, {id: "m2", credCount: 2}, {id: "m3", credCount: 1}},
		99, // every call fails — the acceptance example is a FULL walk
		"conv-acceptance-221",
	)

	coord.Start()
	if winner := coord.WaitForWinner(); winner != nil {
		t.Fatalf("expected terminal all-failed (no advance target past models[2]), got winner on %s", winner.modelID)
	}

	// THE EXACT ACCEPTANCE ORDER.
	assertSpawnOrder(t, spawnOrderSnapshot(coord), []string{
		"main:m1",          // models[0]/cred1
		"cred_failover:m1", // models[0]/cred2 — Layer 1 on models[0]
		"fallback:m2",      // models[1]/cred1 — advance only after m1's pool exhausted
		"cred_failover:m2", // models[1]/cred2 — Layer 1 on models[1]
		"fallback:m3",      // models[2]/cred1 — advance only after m2's pool exhausted
		// models[2] holds ONE credential ⇒ budget 1−1 = 0 ⇒ NO
		// cred_failover:m3 row. Chain end ⇒ terminal: no fallback:m1
		// re-entry, no further wave.
	})

	// Per-model rotation budget: exactly one credFailover row per
	// 2-cred model (len(creds)−1 = 1), ZERO for the 1-cred tail, each
	// drawn from its own model's pool.
	pools := map[string]map[string]bool{
		"m1": {"cred-m1-A": true, "cred-m1-B": true},
		"m2": {"cred-m2-A": true, "cred-m2-B": true},
		"m3": {"cred-m3-A": true},
	}
	perModel := map[string]int{}
	for _, r := range coord.requests {
		if r.modelType != modelTypeCredFailover {
			continue
		}
		perModel[r.modelID]++
		if !pools[r.modelID][r.resolved.CredentialID] {
			t.Errorf("credFailover on %s resolved credential %q — cross-model pool leak", r.modelID, r.resolved.CredentialID)
		}
	}
	if perModel["m1"] != 1 || perModel["m2"] != 1 {
		t.Errorf("per-model credFailover rows = %v, want m1:1 m2:1 (len(creds)−1 budgets)", perModel)
	}
	if got := perModel["m3"]; got != 0 {
		t.Errorf("credFailover rows on m3 = %d, want 0 (single credential ⇒ nothing to rotate)", got)
	}

	// The exact chain costs exactly 5 upstream calls: 2 on m1 (main +
	// its rotation), 2 on m2, 1 on m3 — then the cap terminates.
	if got := provider.callCount(); got != 5 {
		t.Errorf("upstream calls = %d, want 5 (2+2+1 — the acceptance chain, exactly)", got)
	}
}

// (b-companion) The advance target skips an exhausted-model re-entry:
// a chain whose MIDDLE model has a single credential (no Layer-1 to
// rotate) still advances 0 → 1 → 2 with no credFailover row on it.
func TestCoordinator_LayeredChain_SingleCredMiddleModel_Advances(t *testing.T) {
	coord, _, _, _ := newLayeredChainEnv(
		t,
		[]layeredChainModel{{id: "m1", credCount: 1}, {id: "m2", credCount: 1}, {id: "m3", credCount: 1}},
		2, // m1 and m2 fail; m3 serves
		"conv-single-cred-middle",
	)

	coord.Start()
	winner := coord.WaitForWinner()

	if winner == nil {
		t.Fatal("expected a winner on m3")
	}
	if winner.modelID != "m3" {
		t.Errorf("winner model = %q, want m3", winner.modelID)
	}
	assertSpawnOrder(t, spawnOrderSnapshot(coord), []string{
		"main:m1",
		"fallback:m2", // single-cred ⇒ no Layer-1 row, straight advance
		"fallback:m3",
	})
}

// asInt64 normalizes the JSON-decoded event payload numbers (encoding/
// json may deliver int or float64 depending on the publish path).
func asInt64(v interface{}) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	default:
		return -1
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// (c) The NON-RACE single-model path rotates credentials on quota errors.
//
// HTTP-level at the InternalHandler seam (mirrors
// TestInternalHandler_RateLimitFailover with the class swapped): the
// upstream 402s ("Token Plan usage limit") the FIRST API key it serves;
// the hook must classify the failure quota-class, ExcludeAndReselect,
// retry ONCE with the reselected credential, and publish the quota
// vocabulary — with the engine's configured quota cooldown as
// cooldown_ms.
// ─────────────────────────────────────────────────────────────────────────────

// quotaOnceUpstream 402s the first distinct API key it serves; any
// other key gets a valid 200 response.
type quotaOnceUpstream struct {
	mu        sync.Mutex
	failedKey string
	calls     int
	keys      []string
}

func (u *quotaOnceUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	u.calls++
	key := r.Header.Get("Authorization")
	if key == "" {
		key = r.Header.Get("x-api-key")
	}
	u.keys = append(u.keys, key)
	first := u.failedKey == ""
	if first {
		u.failedKey = key
	}
	u.mu.Unlock()

	if first {
		w.WriteHeader(http.StatusPaymentRequired)
		// Numeric code 2067: unparseable into the string-typed
		// ErrorCode field — the classifier must key on the 402 status
		// and the message text (the observed live shape).
		fmt.Fprint(w, `{"error":{"message":"Token Plan usage limit","code":2067}}`)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, `{"id":"chatcmpl-quota-test","object":"chat.completion","created":1,"model":"up-im1","choices":[{"index":0,"message":{"role":"assistant","content":"recovered"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
}

func (u *quotaOnceUpstream) callCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls
}

func TestInternalHandler_QuotaFailover_SingleModel(t *testing.T) {
	upstream := &quotaOnceUpstream{}
	srv := httptest.NewServer(upstream)
	defer srv.Close()

	mock, mc := newInternalFailoverModel([]string{"cred-A", "cred-B"}, srv.URL)

	engine := credentiallb.NewEngine(time.Hour, time.Hour, 21, 60*time.Second)
	t.Cleanup(engine.Stop)
	engine.RebindFromStore("im1", models.TestRefs("cred-A", "cred-B"))
	resolver := &engineBackedResolver{mockModelsConfig: mock, engine: engine}

	bus := events.NewBus()

	ih := NewInternalHandler(mc, resolver)
	ih.SetCredentialFailover(engine, bus)

	w := httptest.NewRecorder()
	err := ih.HandleRequest(context.Background(), map[string]interface{}{
		"model":    "im1",
		"messages": []interface{}{map[string]interface{}{"role": "user", "content": "hi"}},
	}, w, false, "v1m-quota-key-1")

	if err != nil {
		t.Fatalf("expected quota failover retry to succeed, got: %v", err)
	}
	if got := upstream.callCount(); got != 2 {
		t.Errorf("upstream calls = %d, want 2 (402 + single retry)", got)
	}
	upstream.mu.Lock()
	keys := append([]string(nil), upstream.keys...)
	upstream.mu.Unlock()
	if len(keys) == 2 && keys[0] == keys[1] {
		t.Errorf("retry reused the same credential: %v", keys)
	}
	if !strings.Contains(w.Body.String(), "recovered") {
		t.Errorf("recorder body missing success payload: %q", w.Body.String())
	}

	// The failover event carries the QUOTA vocabulary and the engine's
	// configured quota cooldown (default 15m = 900000ms).
	failovers := drainEvents(bus, credentiallb.EventCredentialFailover)
	if len(failovers) != 1 {
		t.Fatalf("failover events = %d, want 1", len(failovers))
	}
	data, ok := failovers[0].Data.(map[string]interface{})
	if !ok {
		t.Fatalf("failover payload not a map: %T", failovers[0].Data)
	}
	if got := asString(data["reason"]); got != "quota_exceeded" {
		t.Errorf("failover reason = %q, want quota_exceeded", got)
	}
	if got, want := asInt64(data["cooldown_ms"]), (15 * time.Minute).Milliseconds(); got != want {
		t.Errorf("failover cooldown_ms = %d, want %d (default quota cooldown)", got, want)
	}
	if got, want := asInt64(data["retry_after_ms"]), int64(0); got != want {
		t.Errorf("failover retry_after_ms = %d, want 0", got)
	}
}

// TestInternalHandler_QuotaFailover_ConfiguredCooldown pins the config
// knob end-to-end at the seam: SetQuotaCooldown drives the seeded
// cooldown_ms (here 2h — the deployment's "hours-long exhaustion"
// tuning) instead of the package default.
func TestInternalHandler_QuotaFailover_ConfiguredCooldown(t *testing.T) {
	upstream := &quotaOnceUpstream{}
	srv := httptest.NewServer(upstream)
	defer srv.Close()

	mock, mc := newInternalFailoverModel([]string{"cred-A", "cred-B"}, srv.URL)

	engine := credentiallb.NewEngine(time.Hour, time.Hour, 21, 60*time.Second)
	t.Cleanup(engine.Stop)
	engine.SetQuotaCooldown(2 * time.Hour)
	engine.RebindFromStore("im1", models.TestRefs("cred-A", "cred-B"))
	resolver := &engineBackedResolver{mockModelsConfig: mock, engine: engine}

	ih := NewInternalHandler(mc, resolver)
	bus := events.NewBus()
	ih.SetCredentialFailover(engine, bus)

	w := httptest.NewRecorder()
	if err := ih.HandleRequest(context.Background(), map[string]interface{}{
		"model":    "im1",
		"messages": []interface{}{map[string]interface{}{"role": "user", "content": "hi"}},
	}, w, false, "v1m-quota-key-2"); err != nil {
		t.Fatalf("expected quota failover retry to succeed, got: %v", err)
	}
	if got := upstream.callCount(); got != 2 {
		t.Errorf("upstream calls = %d, want 2", got)
	}

	// M3 — the doc's claim, now actually pinned: the failover event on
	// the bus carries cooldown_ms == the CONFIGURED 2h quota cooldown
	// (not the 15m package default).
	failovers := drainEvents(bus, credentiallb.EventCredentialFailover)
	if len(failovers) != 1 {
		t.Fatalf("model_credential_failover events = %d, want 1", len(failovers))
	}
	data, ok := failovers[0].Data.(map[string]interface{})
	if !ok {
		t.Fatalf("failover payload not a map: %T", failovers[0].Data)
	}
	if got, want := asInt64(data["cooldown_ms"]), (2 * time.Hour).Milliseconds(); got != want {
		t.Errorf("failover cooldown_ms = %d, want %d (SetQuotaCooldown(2h) must drive the event)", got, want)
	}
}

// TestInternalHandler_QuotaFailover_ExhaustsAndPropagates pins the
// non-race hook's single-retry budget against a quota error: BOTH
// credentials 402 → exactly 2 calls, the failure propagates. (The
// 401/auth class's terminal-at-the-proxy-seam behavior is pinned
// separately by TestHandler_NonRateLimitError_401StraightToTerminal
// in handler_lb_phase5_test.go — this test exercises ONLY the quota
// class.)
func TestInternalHandler_QuotaFailover_ExhaustsAndPropagates(t *testing.T) {
	// Always-402 upstream.
	upstream := alwaysQuotaUpstream{}
	srv := httptest.NewServer(&upstream)
	defer srv.Close()

	mock, mc := newInternalFailoverModel([]string{"cred-A", "cred-B"}, srv.URL)

	engine := credentiallb.NewEngine(time.Hour, time.Hour, 21, 60*time.Second)
	t.Cleanup(engine.Stop)
	engine.RebindFromStore("im1", models.TestRefs("cred-A", "cred-B"))
	resolver := &engineBackedResolver{mockModelsConfig: mock, engine: engine}

	ih := NewInternalHandler(mc, resolver)
	ih.SetCredentialFailover(engine, events.NewBus())

	w := httptest.NewRecorder()
	err := ih.HandleRequest(context.Background(), map[string]interface{}{
		"model":    "im1",
		"messages": []interface{}{map[string]interface{}{"role": "user", "content": "hi"}},
	}, w, false, "v1m-quota-key-3")

	if err == nil {
		t.Fatal("expected the quota failure to propagate after the rotation budget")
	}
	if got := upstream.callCount(); got != 2 {
		t.Errorf("upstream calls = %d, want 2 (single retry budget)", got)
	}
}

// alwaysQuotaUpstream 402s every call.
type alwaysQuotaUpstream struct {
	calls int
	mu    sync.Mutex
}

func (u *alwaysQuotaUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	u.calls++
	u.mu.Unlock()
	w.WriteHeader(http.StatusPaymentRequired)
	fmt.Fprint(w, `{"error":{"message":"Token Plan usage limit","code":2067}}`)
}

func (u *alwaysQuotaUpstream) callCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls
}

// (e) Layered fallback review fix — observability pin: quota-class
// credFailover spawn rows must carry credential_id +
// failed_request_index in exactly the same payload shape as
// rate_limit rows (the emit gate covers BOTH classes). Fails against
// the unfixed gate: credential_id is omitted entirely, so the
// non-empty assertions below fire.
//
// Chain: m1 (2 creds) → m2 (2 creds); the provider quota-fails only
// the FIRST call, so the flow is main(m1/cred-A) → 402 →
// cred_failover(m1/cred-B) → 200 (single rotation, winner on m1).
func TestCoordinator_QuotaFailover_SpawnRowCarriesCredentialID(t *testing.T) {
	coord, _, bus, _ := newLayeredChainEnv(
		t,
		[]layeredChainModel{{id: "m1", credCount: 2}, {id: "m2", credCount: 2}},
		1, // only the first call quota-fails
		"conv-quota-spawn-pin",
	)

	coord.Start()
	winner := coord.WaitForWinner()
	if winner == nil {
		t.Fatal("expected a winner (m1's second credential serves)")
	}
	if winner.modelID != "m1" {
		t.Errorf("winner model = %q, want m1 (a single rotation suffices with failN=1)", winner.modelID)
	}

	m1Pool := map[string]bool{"cred-m1-A": true, "cred-m1-B": true}
	spawnRows := 0
	for _, evt := range drainEvents(bus, "race_spawn") {
		data, ok := evt.Data.(map[string]interface{})
		if !ok {
			t.Fatalf("race_spawn payload not a map: %T", evt.Data)
		}
		if asString(data["type"]) != "cred_failover" {
			continue
		}
		spawnRows++
		if got := asString(data["trigger"]); got != "quota_exceeded" {
			t.Errorf("cred_failover race_spawn trigger = %q, want quota_exceeded", got)
		}
		cid := asString(data["credential_id"])
		if cid == "" {
			t.Errorf("quota_exceeded cred_failover race_spawn missing credential_id — emit gate not widened to the quota class")
			continue
		}
		if !m1Pool[cid] {
			t.Errorf("cred_failover race_spawn credential_id = %q — not in m1's pool (wrong-account billing shape)", cid)
		}
		rawIdx, present := data["failed_request_index"]
		if !present {
			t.Fatalf("quota_exceeded cred_failover race_spawn missing failed_request_index — emit gate not widened to the quota class")
		}
		if got := asInt64(rawIdx); got != 0 {
			t.Errorf("cred_failover race_spawn failed_request_index = %d, want 0 (the failed main row)", got)
		}
	}
	if spawnRows != 1 {
		t.Fatalf("cred_failover race_spawn rows = %d, want 1", spawnRows)
	}
}

// W1 (pre-merge review) — classifier boundary pin at the PROXY level:
// a plain 429 whose body uses the bare "usage limit" phrase for
// per-minute throttling classifies rate_limit and seeds the
// 60s/Retry-After cooldown, NOT the quota cooldown. A "token plan"
// body stays quota at ANY status by design; a bare 402 stays quota via
// the status path (unchanged).
func TestClassifyCredFailure_PlainUsageLimit429IsRateLimit(t *testing.T) {
	plain := &providers.ProviderError{
		StatusCode: 429,
		ErrorType:  "rate_limit",
		Message:    "you have reached your usage limit for this minute",
	}
	if providers.IsQuotaError(plain) {
		t.Fatalf("plain usage-limit 429 classified as quota — a throttled credential would be benched for the quota cooldown")
	}
	if got := classifyCredFailure(plain); got != credFailoverRateLimit {
		t.Errorf("classifyCredFailure(plain usage-limit 429) = %v, want rate_limit", got)
	}

	engine := credentiallb.NewEngine(time.Hour, time.Hour, 7, 60*time.Second)
	t.Cleanup(engine.Stop)
	if got := effectiveCooldown(engine, credFailoverRateLimit, 0); got != 60*time.Second {
		t.Errorf("rate-limit cooldown = %v, want 60s (NOT the quota cooldown %v)", got, credentiallb.DefaultQuotaCooldown)
	}
	if got := effectiveCooldown(engine, credFailoverRateLimit, 90*time.Second); got != 90*time.Second {
		t.Errorf("rate-limit cooldown with Retry-After = %v, want 90s (upstream hint honored)", got)
	}

	// Deliberate status-agnostic intent: a TOKEN-PLAN body is quota even
	// on a 429 (the plan is exhausted, not momentarily throttled).
	tokenPlan := &providers.ProviderError{StatusCode: 429, Message: "Token Plan usage limit"}
	if got := classifyCredFailure(tokenPlan); got != credFailoverQuota {
		t.Errorf("classifyCredFailure(429 token-plan body) = %v, want quota (status-agnostic by design)", got)
	}
	if got := effectiveCooldown(engine, credFailoverQuota, 0); got != credentiallb.DefaultQuotaCooldown {
		t.Errorf("quota cooldown = %v, want %v (the 15m quota default, not 60s)", got, credentiallb.DefaultQuotaCooldown)
	}

	// 402 alone (no quota vocabulary) ⇒ quota (status path unchanged).
	if got := classifyCredFailure(&providers.ProviderError{StatusCode: 402}); got != credFailoverQuota {
		t.Errorf("classifyCredFailure(bare 402) = %v, want quota (status path unchanged)", got)
	}
}

// Final review A — the empty advance target is genuinely TERMINAL.
//
// Deterministic construction of the plan-nil-while-eligible corner (the
// only arrangement where the gate is OPEN at a chain-end failure):
//
//	chain [m1(1 cred), m2(1 cred), m3(2 creds A,B)], everything 402s.
//	m3/cred-B is PRE-COOLED with a 24h Retry-After, so when m3/cred-A
//	fails and the plan excludes A (seeded 15m), ALL of m3 is cooling
//	and the soonest-expiry pick is A itself — reselected == fromCred
//	⇒ plan nil — while m3's rotation budget (0 of 1 spent) keeps the
//	Case-1 gate OPEN. Pre-fix, the legacy empty ⇒ c.models[1] mapping
//	then re-spawned the already-exhausted m2 (+1 upstream call — m2 is
//	single-credential, so the wrong-model re-entry costs exactly one
//	attempt — a wrong-model retry in the C1 family). Post-fix the race
//	resolves as failed with NO additional spawn.
func TestCoordinator_ChainEnd_WithNilCredPlan_IsTerminal(t *testing.T) {
	mock := &mockModelsConfig{}
	engine := credentiallb.NewEngine(time.Hour, time.Hour, 42, 60*time.Second)
	t.Cleanup(engine.Stop)

	type chainModel struct {
		id        string
		credCount int
	}
	chain := []chainModel{{id: "m1", credCount: 1}, {id: "m2", credCount: 1}, {id: "m3", credCount: 2}}
	idsByModel := make(map[string][]string, len(chain))
	modelIDs := make([]string, 0, len(chain))
	for _, m := range chain {
		ids := make([]string, 0, m.credCount)
		for i := 0; i < m.credCount; i++ {
			id := "cred-" + m.id + "-" + string(rune('A'+i))
			ids = append(ids, id)
			mock.AddCredential(models.CredentialConfig{
				ID: id, Provider: "openai", APIKey: "key-" + id, BaseURL: "http://upstream-" + id,
			})
		}
		idsByModel[m.id] = ids
		modelIDs = append(modelIDs, m.id)
		mock.AddModel(models.ModelConfig{
			ID: m.id, Name: m.id, Enabled: true, Internal: true,
			InternalModel: "internal-" + m.id,
			Credentials:   models.TestRefs(ids...),
		})
		engine.RebindFromStore(m.id, models.TestRefs(idsByModel[m.id]...))
	}

	// Pre-cool m3/cred-B with a 24h quota cooldown (Retry-After-driven,
	// clamped to the ceiling): A (15m) then expires SOONER than B, so
	// the SoonestExpiry pick on A's failure is A == fromCred ⇒ nil plan.
	if _, mode := engine.ExcludeAndReselectForClass("m3", "conv-pre-cool", "cred-m3-B", credentiallb.FailureClassQuota, 24*time.Hour); mode != credentiallb.ReselectHealthy {
		t.Fatalf("pre-cool setup: mode = %v, want ReselectHealthy (cred-A must remain healthy)", mode)
	}

	provider := &quotaScriptedProvider{failN: 99} // every call quota-fails
	origNew := newProviderClient
	newProviderClient = func(providerType, apiKey, baseURL string) (providers.Provider, error) {
		return provider, nil
	}
	t.Cleanup(func() { newProviderClient = origNew })

	resolver := &engineBackedResolver{mockModelsConfig: mock, engine: engine}
	bus := events.NewBus()
	cfg := newTestConfigSnapshot(modelIDs[0])
	cfg.ModelsConfig = resolver
	cfg.StreamDeadline = 5 * time.Second
	cfg.MaxGenerationTime = 10 * time.Second

	rawBody := []byte(`{"model":"m1","messages":[{"role":"user","content":"hello"}],"stream":false}`)
	coord, err := newRaceCoordinatorWithEvents(context.Background(), cfg, newTestRequest(), rawBody, modelIDs, bus, "terminal-chain-end", false, engine, "conv-terminal-end", false, nil)
	if err != nil {
		t.Fatalf("newRaceCoordinator: %v", err)
	}

	coord.Start()
	if winner := coord.WaitForWinner(); winner != nil {
		t.Fatalf("expected failed resolution (chain end is terminal), got winner on %s", winner.modelID)
	}

	assertSpawnOrder(t, spawnOrderSnapshot(coord), []string{
		"main:m1",
		"fallback:m2", // advance target exists
		"fallback:m3", // advance target exists
		// NO fallback:m2 re-entry — chain end + nil plan is terminal.
	})
	if got := provider.callCount(); got != 3 {
		t.Errorf("upstream calls = %d, want 3 (no re-entry of models[1] after the chain end)", got)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// Idle-timeout legacy mapping pin (Fix 2 deliberately PRESERVED behavior).
//
// fallbackAdvanceTargetLocked's next-model advance serves ERROR-path
// fallback rows only. The IDLE-TIMEOUT path (Case 2) never classifies a
// failure — its triggerInfo legitimately carries NO modelID — and
// spawn()'s modelTypeFallback arm deliberately keeps the LEGACY
// empty ⇒ c.models[1] mapping there ("pre-Fix-2 behavior preserved
// verbatim"). This pins the OBSERVABLE behavior of that seam: on idle,
// BOTH Case-2 rows spawn — second (same-model retry) AND fallback —
// and the fallback row targets models[1].
// ─────────────────────────────────────────────────────────────────────────────

// idleStallProvider stalls every call for one internal model (the
// no-first-byte shape that trips Case 2) and answers every other model
// immediately. Stalled calls unwind on the attempt context (winner
// selection cancels the losers); the release channel is the no-winner
// backstop for assertion-failure paths.
type idleStallProvider struct {
	mu          sync.Mutex
	calls       int
	stallModels []string
	release     chan struct{}
	releaseOnce sync.Once
}

func (p *idleStallProvider) Name() string { return "idle-stall" }

func (p *idleStallProvider) stalls(model string) bool {
	for _, m := range p.stallModels {
		if m == model {
			return true
		}
	}
	return false
}

func (p *idleStallProvider) releaseAll() { p.releaseOnce.Do(func() { close(p.release) }) }

func (p *idleStallProvider) ChatCompletion(ctx context.Context, req *providers.ChatCompletionRequest) (*providers.ChatCompletionResponse, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	if p.stalls(req.Model) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-p.release:
			return nil, fmt.Errorf("idle-stall: released after winner selection")
		}
	}
	return &providers.ChatCompletionResponse{
		ID:      "chatcmpl-idle-stall",
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   req.Model,
		Choices: []providers.Choice{
			{Index: 0, Message: &providers.ChatMessage{Role: "assistant", Content: "ok"}, FinishReason: "stop"},
		},
		Usage: providers.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2},
	}, nil
}

func (p *idleStallProvider) StreamChatCompletion(ctx context.Context, req *providers.ChatCompletionRequest) (<-chan providers.StreamEvent, error) {
	return nil, fmt.Errorf("idle-stall: streaming not exercised by this test")
}

func (p *idleStallProvider) IsRetryable(err error) bool { return false }

// TestCoordinator_LayeredChain_IdleTimeout_PreservesLegacyAdvanceTarget
// pins the idle-timeout seam's LEGACY advance mapping: an EMPTY advance
// target on the idle path still lands the fallback row on models[1]
// (in contrast to the error path, where an empty advance target is
// terminal — TestCoordinator_ChainEnd_WithNilCredPlan_IsTerminal).
func TestCoordinator_LayeredChain_IdleTimeout_PreservesLegacyAdvanceTarget(t *testing.T) {
	mock := &mockModelsConfig{}
	engine := credentiallb.NewEngine(time.Hour, time.Hour, 42, 60*time.Second)
	t.Cleanup(engine.Stop)

	// Two models, one credential each — the idle path never classifies
	// an error, so credential counts are irrelevant; what matters is
	// that the fallback row lands on models[1], not models[0].
	for _, m := range []string{"m1", "m2"} {
		id := "cred-" + m + "-A"
		mock.AddCredential(models.CredentialConfig{
			ID: id, Provider: "openai", APIKey: "key-" + id, BaseURL: "http://upstream-" + id,
		})
		mock.AddModel(models.ModelConfig{
			ID: m, Name: m, Enabled: true, Internal: true,
			InternalModel: "internal-" + m,
			Credentials:   models.TestRefs(id),
		})
		engine.RebindFromStore(m, models.TestRefs(id))
	}

	provider := &idleStallProvider{stallModels: []string{"internal-m1"}, release: make(chan struct{})}
	t.Cleanup(provider.releaseAll) // no-winner backstop
	origNew := newProviderClient
	newProviderClient = func(providerType, apiKey, baseURL string) (providers.Provider, error) {
		return provider, nil
	}
	t.Cleanup(func() { newProviderClient = origNew })

	resolver := &engineBackedResolver{mockModelsConfig: mock, engine: engine}
	bus := events.NewBus()
	cfg := newTestConfigSnapshot("m1")
	cfg.ModelsConfig = resolver
	cfg.IdleTimeout = 100 * time.Millisecond // Case-2 idle spawn fires while main stalls
	cfg.StreamDeadline = 5 * time.Second
	cfg.MaxGenerationTime = 10 * time.Second
	// RaceParallelOnIdle is already true in newTestConfigSnapshot.

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rawBody := []byte(`{"model":"m1","messages":[{"role":"user","content":"hello"}],"stream":false}`)
	coord, err := newRaceCoordinatorWithEvents(ctx, cfg, newTestRequest(), rawBody, []string{"m1", "m2"}, bus, "idle-legacy-advance", false, engine, "conv-idle-legacy", false, nil)
	if err != nil {
		t.Fatalf("newRaceCoordinator: %v", err)
	}

	coord.Start()
	winner := coord.WaitForWinner()
	if winner == nil {
		t.Fatal("expected a winner (fallback:m2 serves while m1 stalls past the idle timeout)")
	}
	if winner.modelID != "m2" {
		t.Errorf("winner model = %q, want m2 (models[1] — the LEGACY idle advance target)", winner.modelID)
	}

	// THE PIN: the idle triggerInfo carries no modelID, and the
	// fallback row STILL targets models[1] — the legacy mapping, alive
	// only on this path.
	assertSpawnOrder(t, spawnOrderSnapshot(coord), []string{
		"main:m1",
		"second:m1",   // Case 2 spawns the same-model retry first…
		"fallback:m2", // …and the fallback row — empty triggerInfo.modelID ⇒ legacy c.models[1]
	})
}

// ─────────────────────────────────────────────────────────────────────────────
// model-not-in-plan 400 — the ADVANCE-ONLY carve-out inside the P2
// client-attributable fail-fast.
//
// THE INCIDENT (2026-11-30): OpenCode Go answered a real HTTP 400 whose
// body carried "Model <id> isn't included in OpenCode Go." — a
// PROVIDER-side entitlement rejection. The P2 fail-fast filed EVERY 400
// as the client's fault, so the fallback never fired and the upstream's
// rejection reached the ensemble (killing the worker twice).
//
// The carve-out is ADVANCE-ONLY (ruling 1): the not-in-plan 400 is
// MEMBER-DEPENDENT (the plan belongs to the credential/provider, not to
// the client's bytes) so it ADVANCES — and it stays ROTATION-INELIGIBLE
// (rotationEligible / classifyCredFailure are untouched).
// ─────────────────────────────────────────────────────────────────────────────

// notInPlanIncidentBody is the incident's upstream text — the exact
// message the OpenCode Go gateway carried on 2026-11-30.
const notInPlanIncidentBody = "Model hy4-flash-free isn't included in OpenCode Go.\n" +
	"See the models it includes at https://opencode.ai/console/go."

// TestMemberAdvance_ModelNotInPlan400_BothContractionsMatch — the
// family's TWO spellings both match, and each one is its OWN class.
//
// The CONTRACTION TRAP is pinned here: "isn't included in" does NOT
// contain "is not included in" (nor the reverse) — a single-marker
// list would silently miss half the family.
func TestMemberAdvance_ModelNotInPlan400_BothContractionsMatch(t *testing.T) {
	const contractionA = "isn't included in"
	const contractionB = "is not included in"

	if strings.Contains(contractionA, contractionB) {
		t.Fatalf("contraction %q contains %q — the two spellings must be listed explicitly (the contraction trap)", contractionA, contractionB)
	}
	if strings.Contains(contractionB, contractionA) {
		t.Fatalf("contraction %q contains %q — the two spellings must be listed explicitly (the contraction trap)", contractionB, contractionA)
	}

	for _, marker := range []string{contractionA, contractionB} {
		t.Run(marker, func(t *testing.T) {
			body := "Model hy4-flash-free " + marker + " OpenCode Go.\nSee the models it includes at https://opencode.ai/console/go."

			if !isModelNotInPlanBody(http.StatusBadRequest, body) {
				t.Fatalf("isModelNotInPlanBody(400, %q) = false, want true (the %q spelling belongs to the family)", body, marker)
			}
			if isModelNotInPlanBody(http.StatusBadRequest, "") {
				t.Errorf("isModelNotInPlanBody(400, \"\") = true, want false (an empty body carries no vocabulary)")
			}

			pe := &providers.ProviderError{Provider: "openai", StatusCode: http.StatusBadRequest, Message: body}

			fr := classifyAttemptFailure(pe, http.StatusBadRequest)
			if fr.Class != reasonClassModelNotInPlan {
				t.Errorf("classifyAttemptFailure class = %q, want %q", fr.Class, reasonClassModelNotInPlan)
			}
			if fr.Status != http.StatusBadRequest {
				t.Errorf("classifyAttemptFailure status = %d, want %d", fr.Status, http.StatusBadRequest)
			}
			if memberAdvanceBlocked(fr) {
				t.Errorf("memberAdvanceBlocked = true, want false (the provider-side plan rejection is member-dependent — it ADVANCES)")
			}

			// RULING 1 — ADVANCE-ONLY: the rotation predicate and the
			// credential-failover classifier are NOT widened.
			if rotationEligible(pe, http.StatusBadRequest) {
				t.Errorf("rotationEligible = true, want false (ruling 1 — the carve-out is ADVANCE-only; rotation is untouched)")
			}
			if got := classifyCredFailure(pe); got != credFailoverNone {
				t.Errorf("classifyCredFailure = %q, want %q (ruling 1 — classifyCredFailure is untouched)", got, credFailoverNone)
			}
		})
	}
}

// TestMemberAdvance_NotInPlanPredicate_NonMatchFamily — the family
// BOUNDARY, pinned row by row.
//
// Every row must be a NON-match of the predicate: the malformed-request
// 400 (the 2026-11-23 glm-5.3 shape), the generic stub body, the
// plan-SALES message (a DIFFERENT family), a missing-parameter body,
// an empty body — and the SAME phrase at a status that is not 400 (the
// AND-gate on 400 keeps it in that status's own family).
func TestMemberAdvance_NotInPlanPredicate_NonMatchFamily(t *testing.T) {
	type notInPlanCase struct {
		name       string
		status     int
		body       string
		wantClass  string
		wantStatus int
		wantBlock  bool
	}
	cases := []notInPlanCase{
		// The 2026-11-23 glm-5.3 malformed-request shape — the
		// neighbour the carve-out must NOT swallow.
		{"malformed_400", http.StatusBadRequest, "Invalid API parameter", reasonClassUpstream4xx, 400, true},
		{"stub_exhaust_400", http.StatusBadRequest, "stub exhaust", reasonClassUpstream4xx, 400, true},
		// A plan-SALES message — "is not available in your plan" is a
		// DIFFERENT family and must NOT match.
		{"plan_unavailable_400", http.StatusBadRequest, "Model X is not available in your plan. Upgrade your plan.", reasonClassUpstream4xx, 400, true},
		{"missing_parameter_400", http.StatusBadRequest, "Missing required parameter: messages", reasonClassUpstream4xx, 400, true},
		{"empty_400", http.StatusBadRequest, "", reasonClassUpstream4xx, 400, true},
		// The SAME phrase at another status belongs to THAT status's
		// own family — the AND-gate on 400 keeps it there.
		{"phrase_at_401", http.StatusUnauthorized, notInPlanIncidentBody, reasonClassAuth, 401, false},
		{"phrase_at_402", http.StatusPaymentRequired, notInPlanIncidentBody, reasonClassUpstream4xx, 402, false},
		{"phrase_at_429", http.StatusTooManyRequests, notInPlanIncidentBody, reasonClassRateLimit, 429, false},
		{"phrase_at_403", http.StatusForbidden, notInPlanIncidentBody, reasonClassAuth, 403, false},
		{"phrase_at_409", http.StatusConflict, notInPlanIncidentBody, reasonClassConflict, 409, false},
		{"phrase_at_503", http.StatusServiceUnavailable, notInPlanIncidentBody, reasonClassUpstream5xx, 503, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if isModelNotInPlanBody(tc.status, tc.body) {
				t.Fatalf("isModelNotInPlanBody(%d, %q) = true, want false (the family boundary)", tc.status, tc.body)
			}
			pe := &providers.ProviderError{Provider: "openai", StatusCode: tc.status, Message: tc.body}
			fr := classifyAttemptFailure(pe, tc.status)
			if fr.Class != tc.wantClass {
				t.Errorf("classifyAttemptFailure class = %q, want %q", fr.Class, tc.wantClass)
			}
			if fr.Status != tc.wantStatus {
				t.Errorf("classifyAttemptFailure status = %d, want %d", fr.Status, tc.wantStatus)
			}
			if got := memberAdvanceBlocked(fr); got != tc.wantBlock {
				t.Errorf("memberAdvanceBlocked = %v, want %v", got, tc.wantBlock)
			}
		})
	}
}

// TestMemberAdvance_NotInPlanBytes_AdapterAgreesWithErrorAdapter —
// the Anthropic lane's byte-shaped adapter and the race lane's
// error-shaped adapter must reach the SAME verdict for the SAME text
// (the Anthropic lane stores []byte, the race lane an error).
func TestMemberAdvance_NotInPlanBytes_AdapterAgreesWithErrorAdapter(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"incident", notInPlanIncidentBody},
		{"malformed", "Invalid API parameter"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pe := &providers.ProviderError{Provider: "openai", StatusCode: http.StatusBadRequest, Message: tc.body}
			want := isModelNotInPlanRejection(pe, http.StatusBadRequest)
			got := isModelNotInPlanBytes(http.StatusBadRequest, []byte(pe.Error()))
			if got != want {
				t.Errorf("isModelNotInPlanBytes(400, pe.Error()) = %v, want %v (the byte adapter and the error adapter must agree)", got, want)
			}
		})
	}
}
