package proxy

// ─────────────────────────────────────────────────────────────────────────────
// model_not_in_plan_repro_test.go — REPRO for the 2026-11-30 incident.
//
// THE INCIDENT
//
//	2026-11-30 ~18:35Z, ensemble worker d7837ea4 died with:
//
//	  openai: Model hy4-flash-free isn't included in OpenCode Go.
//	  See the models it includes at https://opencode.ai/console/go.
//
//	The revive died identically. The upstream (OpenCode Go) answered a
//	real HTTP 400 whose body carried that message. The proxy's
//	classification treated EVERY 400 as client-attributable, so the
//	fallback logic never fired and the error reached the ensemble.
//
//	Emperor's acceptance criterion: "when error like this happen the
//	proxy fallback logic active and the error shouldn't reach our side."
//
// WHAT THIS FILE PROVES
//
//	PART A (RED — the repro): with a viable second candidate, the
//	provider-side "model not in plan" 400 MUST advance to the fallback
//	and MUST NOT reach the caller. These tests FAIL on today's code.
//
//	PART B (GREEN — the baseline matrix): the must-not-swallow
//	neighbours are pinned on today's behaviour so the fix can be proven
//	to leave them unchanged:
//	  - a MALFORMED-request 400 ("Invalid API parameter", the
//	    2026-11-23 glm-5.3 shape) stays client-attributable → NO
//	    advance, the error reaches the caller;
//	  - a 401 / 402 / 429 are NOT client-attributable → the chain
//	    DOES advance today (documented, unchanged);
//	  - with NO second candidate the error MUST reach the caller
//	    (nothing to fall back to — the fix must not swallow it).
//
//	PART C (the classification site): the exact predicate that decides
//	"advance" vs "terminal", pinned at the unit level.
//
// THE MECHANISM (verified in the source, this file reproduces it)
//
//	1. pkg/providers/openai.go handleError (:310) decodes the upstream
//	   400 into a *providers.ProviderError{Provider:"openai",
//	   StatusCode:400, Message:<the upstream's own text>}. The
//	   "openai: " prefix the ensemble saw is OUR adapter-family label
//	   (providers.ProviderError.Error() = Provider + ": " + Message) —
//	   the opencode-go flavour still reports "openai".
//	2. pkg/proxy/race_reason.go classifyAttemptFailure (:176) →
//	   {Class: reasonClassUpstream4xx, Status: 400}.
//	3. pkg/proxy/cred_failover_class.go memberAdvanceBlocked (:190) →
//	   clientAttributableStatuses[400] == true → TRUE → the advance is
//	   BLOCKED at BOTH levels:
//	     - pkg/proxy/race_coordinator.go:891 (the MODEL chain:
//	       `hasAdvance && !memberAdvanceBlocked(failReason)`), and
//	     - pkg/proxy/handler.go:1367 (the GROUP member walk), and
//	     - pkg/proxy/handler_anthropic.go:808 (the Anthropic lane).
//	4. pkg/proxy/race_coordinator.go GetFinalErrorInfo (:1638) sets
//	   Message = lastError.Error() → the caller receives the upstream's
//	   message verbatim (HTTP 400 on the non-stream lane; a 200 + SSE
//	   stream carrying the error on the streaming lane).
//
// HOME QUARANTINE (the documented trap): every harness below points
// HOME and XDG_CONFIG_HOME at a per-test temp dir BEFORE the config
// manager is built, so config.NewManager()'s create-if-absent
// Load() cannot rewrite the operator's ~/.config/llm-supervisor-proxy/
// config.json with the ambient PORT / upstream values.
// ─────────────────────────────────────────────────────────────────────────────

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/events"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store/database"
)

// ── the incident vocabulary ────────────────────────────────────────────────

const (
	// mnpFailModelID is the model the upstream rejected.
	mnpFailModelID = "hy4-flash-free"
	// mnpFallbackModelID is the viable second candidate (chain).
	mnpFallbackModelID = "hy4-fallback"
	// mnpGroupID is the group alias whose DEFAULT member is the
	// rejected model.
	mnpGroupID = "hy4-group"
	// mnpBackupMemberID is the group's backup_only member.
	mnpBackupMemberID = "hy4-backup-member"
	// mnpCredGo is the failing credential (provider type opencode-go).
	mnpCredGo = "mnp-cred-go"
	// mnpCredOK is the healthy credential.
	mnpCredOK = "mnp-cred-ok"

	// mnpUpstreamMessage is the UPSTREAM's own message. The
	// "openai: " prefix is added by providers.ProviderError.Error()
	// (the adapter-family label — the opencode-go flavour still
	// reports "openai").
	mnpUpstreamMessage = "Model hy4-flash-free isn't included in OpenCode Go.\n" +
		"See the models it includes at https://opencode.ai/console/go."

	// mnpCallerMessage is the string the ENSEMBLE received.
	mnpCallerMessage = "openai: " + mnpUpstreamMessage

	// mnpCallerMessageJSON is the JSON-escaped form of the caller's
	// message (the relayed envelope escapes the newline as \n).
	mnpCallerMessageJSON = "openai: Model hy4-flash-free isn't included in OpenCode Go.\\n" +
		"See the models it includes at https://opencode.ai/console/go."

	// mnpMalformedMessage is the 2026-11-23 glm-5.3 incident's
	// malformed-request body — the must-not-swallow neighbour.
	mnpMalformedMessage = "Invalid API parameter"
)

// ── the scripted upstreams ─────────────────────────────────────────────────

// mnpFailUpstream answers EVERY request with the configured status +
// body. It records the wire model per call so a test can prove which
// candidate was attempted.
type mnpFailUpstream struct {
	mu     sync.Mutex
	calls  int
	models []string
	status int
	body   string
}

func (u *mnpFailUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.NewDecoder(r.Body).Decode(&reqBody)

	u.mu.Lock()
	u.calls++
	u.models = append(u.models, reqBody.Model)
	u.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(u.status)
	_, _ = io.WriteString(w, u.body)
}

func (u *mnpFailUpstream) callCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls
}

func (u *mnpFailUpstream) attemptedModels() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]string, len(u.models))
	copy(out, u.models)
	return out
}

// mnpOKUpstream answers with a valid OpenAI chat completion — a JSON
// body on the non-stream lane, an SSE stream on the stream lane (the
// shape the race coordinator's live-mode first-byte winner gate needs).
type mnpOKUpstream struct {
	mu    sync.Mutex
	calls int
}

func (u *mnpOKUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.NewDecoder(r.Body).Decode(&reqBody)

	u.mu.Lock()
	u.calls++
	u.mu.Unlock()

	if !reqBody.Stream {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"chatcmpl-mnp-ok","object":"chat.completion","created":1700000000,`+
			`"model":"`+reqBody.Model+`","choices":[{"index":0,"message":{"role":"assistant","content":"fallback-served"},`+
			`"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-mnp-ok\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"%s\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"fallback-served\"},\"finish_reason\":null}]}\n\n", reqBody.Model)
	if flusher != nil {
		flusher.Flush()
	}
	fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-mnp-ok\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"%s\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n", reqBody.Model)
	fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func (u *mnpOKUpstream) callCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls
}

// ── the harness ────────────────────────────────────────────────────────────

// mnpEnv is the fault-injection environment: a REAL SQLite database, a
// REAL models manager, a REAL handler and REAL providers (no
// newProviderClient stub) — so the *providers.ProviderError that the
// classification sees is the one production builds.
type mnpEnv struct {
	t    *testing.T
	h    *Handler
	mgr  *database.ModelsManager
	bus  *events.Bus
	db   *sql.DB
	fail *mnpFailUpstream
	ok   *mnpOKUpstream
	logs *bytes.Buffer
}

// newMnpEnv builds the environment. failStatus/failBody script the
// failing upstream; the healthy upstream always answers 200.
func newMnpEnv(t *testing.T, failStatus int, failBody string) *mnpEnv {
	t.Helper()

	// HOME QUARANTINE — before anything can touch os.UserConfigDir().
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	tmp := t.TempDir()
	t.Setenv("DATABASE_URL", "sqlite:"+filepath.Join(tmp, "mnp.db"))
	t.Setenv("RACE_RETRY_ENABLED", "true")

	store1, err := database.Initialize(context.Background())
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	bus := events.NewBus()
	_, mgr, err := database.InitializeManagers(store1, bus)
	if err != nil {
		store1.Close()
		t.Fatalf("InitializeManagers: %v", err)
	}

	fail := &mnpFailUpstream{status: failStatus, body: failBody}
	failSrv := httptest.NewServer(fail)
	t.Cleanup(failSrv.Close)

	ok := &mnpOKUpstream{}
	okSrv := httptest.NewServer(ok)
	t.Cleanup(okSrv.Close)

	mgrCfg := newTestManagerWithConfig(t, okSrv.URL)
	reqStore := store.NewRequestStore(100, store.WithMaxBytes(256<<20))
	h := NewHandler(&Config{ConfigMgr: mgrCfg, ModelsConfig: mgr}, bus, reqStore, nil, nil, nil, mgr.Engine(), nil, nil)

	// The failing credential — provider type opencode-go (the incident's
	// provider). The provider factory maps it onto the OpenAI adapter
	// with the Go realm base URL (overridden here by the fixture URL).
	if err := mgr.AddCredential(models.CredentialConfig{
		ID: mnpCredGo, Provider: "opencode-go", APIKey: "test-go-key", BaseURL: failSrv.URL,
	}); err != nil {
		t.Fatalf("AddCredential(%s): %v", mnpCredGo, err)
	}
	// The healthy credential.
	if err := mgr.AddCredential(models.CredentialConfig{
		ID: mnpCredOK, Provider: "openai", APIKey: "test-ok-key", BaseURL: okSrv.URL,
	}); err != nil {
		t.Fatalf("AddCredential(%s): %v", mnpCredOK, err)
	}

	env := &mnpEnv{t: t, h: h, mgr: mgr, bus: bus, db: store1.DB, fail: fail, ok: ok}

	// Capture the proxy's server log — the classification decisions are
	// logged there ("advance ended — … client-attributable failure;
	// chain end, terminal"), and the log line IS the evidence for
	// WHERE the decision was made.
	logs := &bytes.Buffer{}
	prevOut := log.Writer()
	prevFlags := log.Flags()
	log.SetOutput(logs)
	log.SetFlags(0)
	env.logs = logs
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
		mgr.Close()
		store1.Close()
	})
	return env
}

// addModel registers an internal chat model with one credential.
func (e *mnpEnv) addModel(id, credID, provider, internalModel string, fallbackChain []string) {
	e.t.Helper()
	if err := e.mgr.AddModel(models.ModelConfig{
		ID: id, Name: id, Enabled: true, Kind: models.KindChat,
		Internal: true, InternalModel: internalModel,
		Credentials:   models.TestRefs(credID),
		FallbackChain: fallbackChain,
	}); err != nil {
		e.t.Fatalf("AddModel(%s): %v", id, err)
	}
}

// addGroup registers a group alias.
func (e *mnpEnv) addGroup(id string, members []models.GroupMember) {
	e.t.Helper()
	if err := e.mgr.AddModel(models.ModelConfig{
		ID: id, Name: id, Enabled: true, Kind: models.KindGroup, Internal: true,
		Members: members,
	}); err != nil {
		e.t.Fatalf("AddModel(group %s): %v", id, err)
	}
}

// chat issues one /v1/chat/completions request.
func (e *mnpEnv) chat(model string, stream bool) *httptest.ResponseRecorder {
	e.t.Helper()
	b, _ := json.Marshal(map[string]interface{}{
		"model":    model,
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
		"stream":   stream,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.h.HandleChatCompletions(w, req)
	return w
}

// messages issues one /v1/messages request (the Anthropic lane).
func (e *mnpEnv) messages(model string) *httptest.ResponseRecorder {
	e.t.Helper()
	b, _ := json.Marshal(map[string]interface{}{
		"model":      model,
		"messages":   []map[string]string{{"role": "user", "content": "hi"}},
		"max_tokens": 64,
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.h.HandleAnthropicMessages(w, req)
	return w
}

// logDump returns the captured server log (the classification evidence).
func (e *mnpEnv) logDump() string { return e.logs.String() }

// ─────────────────────────────────────────────────────────────────────────────
// PART A — THE REPRO (RED on today's code)
// ─────────────────────────────────────────────────────────────────────────────

// TestRepro_ModelNotInPlan400_FallbackChain_NonStream — the primary
// repro. A provider-side "model not in plan" 400 on the entry model,
// with a viable fallback-chain candidate.
//
// ACCEPTANCE (the fix must turn this green):
//   - the fallback candidate IS attempted (the upstream received it),
//   - the caller gets 200 + the fallback's content,
//   - the upstream's rejection NEVER reaches the caller.
func TestRepro_ModelNotInPlan400_FallbackChain_NonStream(t *testing.T) {
	env := newMnpEnv(t, http.StatusBadRequest, mnpUpstreamMessage)
	env.addModel(mnpFailModelID, mnpCredGo, "opencode-go", mnpFailModelID, []string{mnpFallbackModelID})
	env.addModel(mnpFallbackModelID, mnpCredOK, "openai", "hy4-fallback-ok", nil)

	w := env.chat(mnpFailModelID, false)

	if got := env.ok.callCount(); got == 0 {
		t.Errorf("FALLBACK NEVER FIRED: the healthy upstream received 0 calls (the failing upstream received %d). "+
			"The provider-side model rejection was classified client-attributable and the chain was NOT advanced.",
			env.fail.callCount())
	}
	if w.Code != http.StatusOK {
		t.Errorf("caller status = %d, want %d (the upstream rejection must not reach the caller)", w.Code, http.StatusOK)
	}
	if body := w.Body.String(); strings.Contains(body, "isn't included in OpenCode Go") {
		t.Errorf("the upstream's rejection REACHED the caller: %s", body)
	} else if !strings.Contains(body, "fallback-served") {
		t.Errorf("caller body carries neither the fallback content nor an error: %s", body)
	}
	t.Logf("fail-upstream calls=%d ok-upstream calls=%d status=%d body=%s", env.fail.callCount(), env.ok.callCount(), w.Code, truncateForLog(w.Body.String()))
	t.Logf("proxy log:\n%s", env.logDump())
}

// TestRepro_ModelNotInPlan400_FallbackChain_Stream — the same defect
// on the STREAMING lane: the upstream's 400 travels INSIDE a
// HTTP-200 SSE stream (the 2026-11-23 glm-5.3 shape), so the error is
// delivered as an SSE error event — which is exactly how it killed the
// ensemble worker.
func TestRepro_ModelNotInPlan400_FallbackChain_Stream(t *testing.T) {
	env := newMnpEnv(t, http.StatusBadRequest, mnpUpstreamMessage)
	env.addModel(mnpFailModelID, mnpCredGo, "opencode-go", mnpFailModelID, []string{mnpFallbackModelID})
	env.addModel(mnpFallbackModelID, mnpCredOK, "openai", "hy4-fallback-ok", nil)

	w := env.chat(mnpFailModelID, true)

	if got := env.ok.callCount(); got == 0 {
		t.Errorf("FALLBACK NEVER FIRED (stream lane): the healthy upstream received 0 calls (the failing upstream received %d)",
			env.fail.callCount())
	}
	if w.Code != http.StatusOK {
		t.Errorf("caller status = %d, want %d", w.Code, http.StatusOK)
	}
	body := w.Body.String()
	if strings.Contains(body, "isn't included in OpenCode Go") {
		t.Errorf("the upstream's rejection REACHED the caller inside the stream: %s", truncateForLog(body))
	} else if !strings.Contains(body, "fallback-served") {
		t.Errorf("caller stream carries neither the fallback content nor an error: %s", truncateForLog(body))
	}
	t.Logf("fail-upstream calls=%d ok-upstream calls=%d status=%d ct=%q body=%s",
		env.fail.callCount(), env.ok.callCount(), w.Code, w.Header().Get("Content-Type"), truncateForLog(body))
	t.Logf("proxy log:\n%s", env.logDump())
}

// TestRepro_ModelNotInPlan400_GroupMemberFallback — the GROUP
// mechanism: the client asks for a group alias; its DEFAULT member is
// the rejected model; the group carries one backup_only member that
// could serve. The member walk is gated by the SAME predicate
// (pkg/proxy/handler.go:1367), so the group fallback is blocked too.
func TestRepro_ModelNotInPlan400_GroupMemberFallback(t *testing.T) {
	env := newMnpEnv(t, http.StatusBadRequest, mnpUpstreamMessage)
	env.addModel(mnpFailModelID, mnpCredGo, "opencode-go", mnpFailModelID, nil)
	env.addModel(mnpBackupMemberID, mnpCredOK, "openai", "hy4-backup-ok", nil)
	env.addGroup(mnpGroupID, []models.GroupMember{
		{ModelID: mnpFailModelID, Weight: 1},
		{ModelID: mnpBackupMemberID, Weight: 1, BackupOnly: true},
	})

	w := env.chat(mnpGroupID, false)

	if got := env.ok.callCount(); got == 0 {
		t.Errorf("GROUP FALLBACK NEVER FIRED: the healthy member's upstream received 0 calls (the failing upstream received %d)",
			env.fail.callCount())
	}
	if w.Code != http.StatusOK {
		t.Errorf("caller status = %d, want %d (the member rejection must not reach the caller)", w.Code, http.StatusOK)
	}
	if body := w.Body.String(); strings.Contains(body, "isn't included in OpenCode Go") {
		t.Errorf("the upstream's rejection REACHED the caller: %s", truncateForLog(body))
	}
	t.Logf("fail-upstream calls=%d ok-upstream calls=%d attempted=%v status=%d body=%s",
		env.fail.callCount(), env.ok.callCount(), env.fail.attemptedModels(), w.Code, truncateForLog(w.Body.String()))
	t.Logf("proxy log:\n%s", env.logDump())
}

// TestRepro_ModelNotInPlan400_AnthropicLane_FallbackChain — the
// Anthropic lane (/v1/messages). The lane walks the model list
// SEQUENTIALLY and its advance gate is the same predicate
// (pkg/proxy/handler_anthropic.go:808).
func TestRepro_ModelNotInPlan400_AnthropicLane_FallbackChain(t *testing.T) {
	env := newMnpEnv(t, http.StatusBadRequest, mnpUpstreamMessage)
	env.addModel(mnpFailModelID, mnpCredGo, "opencode-go", mnpFailModelID, []string{mnpFallbackModelID})
	env.addModel(mnpFallbackModelID, mnpCredOK, "openai", "hy4-fallback-ok", nil)

	w := env.messages(mnpFailModelID)

	if got := env.ok.callCount(); got == 0 {
		t.Errorf("FALLBACK NEVER FIRED (Anthropic lane): the healthy upstream received 0 calls (the failing upstream received %d)",
			env.fail.callCount())
	}
	if body := w.Body.String(); strings.Contains(body, "isn't included in OpenCode Go") {
		t.Errorf("the upstream's rejection REACHED the caller on the Anthropic lane: %s", truncateForLog(body))
	}
	t.Logf("fail-upstream calls=%d ok-upstream calls=%d status=%d body=%s",
		env.fail.callCount(), env.ok.callCount(), w.Code, truncateForLog(w.Body.String()))
	t.Logf("proxy log:\n%s", env.logDump())
}

// TestControl_GroupBackupMemberIsReachable_OnAdvanceEligibleFailure —
// the ANTI-VACUITY control for the group repro above: the SAME group
// shape (one default member that fails + one backup_only member that
// serves) with an ADVANCE-ELIGIBLE failure (503) MUST reach the backup
// member today. This proves the group fallback path CAN reach the
// backup member — so the RED group repro is satisfiable by a correct
// fix, not a false red caused by an unreachable member.
func TestControl_GroupBackupMemberIsReachable_OnAdvanceEligibleFailure(t *testing.T) {
	env := newMnpEnv(t, http.StatusServiceUnavailable, `{"error":{"message":"upstream 503","type":"server_error"}}`)
	env.addModel(mnpFailModelID, mnpCredGo, "opencode-go", mnpFailModelID, nil)
	env.addModel(mnpBackupMemberID, mnpCredOK, "openai", "hy4-backup-ok", nil)
	env.addGroup(mnpGroupID, []models.GroupMember{
		{ModelID: mnpFailModelID, Weight: 1},
		{ModelID: mnpBackupMemberID, Weight: 1, BackupOnly: true},
	})

	w := env.chat(mnpGroupID, false)

	if got := env.ok.callCount(); got == 0 {
		t.Fatalf("CONTROL FAILED: the backup member was NOT reached on an advance-eligible 503 — the group repro would be a FALSE RED")
	}
	if w.Code != http.StatusOK {
		t.Errorf("caller status = %d, want %d", w.Code, http.StatusOK)
	}
	t.Logf("fail-calls=%d ok-calls=%d status=%d body=%s", env.fail.callCount(), env.ok.callCount(), w.Code, truncateForLog(w.Body.String()))
	t.Logf("proxy log:\n%s", env.logDump())
}

// TestControl_ChainFallbackIsReachable_OnAdvanceEligibleFailure — the
// same anti-vacuity control for the CHAIN repro: with a 503 the chain
// advances and the fallback serves today.
func TestControl_ChainFallbackIsReachable_OnAdvanceEligibleFailure(t *testing.T) {
	env := newMnpEnv(t, http.StatusServiceUnavailable, `{"error":{"message":"upstream 503","type":"server_error"}}`)
	env.addModel(mnpFailModelID, mnpCredGo, "opencode-go", mnpFailModelID, []string{mnpFallbackModelID})
	env.addModel(mnpFallbackModelID, mnpCredOK, "openai", "hy4-fallback-ok", nil)

	w := env.chat(mnpFailModelID, false)

	if got := env.ok.callCount(); got == 0 {
		t.Fatalf("CONTROL FAILED: the chain did NOT advance on a 503 — the chain repro would be a FALSE RED")
	}
	if w.Code != http.StatusOK {
		t.Errorf("caller status = %d, want %d", w.Code, http.StatusOK)
	}
	t.Logf("fail-calls=%d ok-calls=%d status=%d body=%s", env.fail.callCount(), env.ok.callCount(), w.Code, truncateForLog(w.Body.String()))
}

// TestControl_AnthropicLaneFallbackIsReachable_OnAdvanceEligibleFailure
// — the anti-vacuity control for the Anthropic-lane repro: with a 503
// the Anthropic walk advances to the chain's second entry today.
func TestControl_AnthropicLaneFallbackIsReachable_OnAdvanceEligibleFailure(t *testing.T) {
	env := newMnpEnv(t, http.StatusServiceUnavailable, `{"error":{"message":"upstream 503","type":"server_error"}}`)
	env.addModel(mnpFailModelID, mnpCredGo, "opencode-go", mnpFailModelID, []string{mnpFallbackModelID})
	env.addModel(mnpFallbackModelID, mnpCredOK, "openai", "hy4-fallback-ok", nil)

	w := env.messages(mnpFailModelID)

	if got := env.ok.callCount(); got == 0 {
		t.Fatalf("CONTROL FAILED: the Anthropic lane did NOT advance on a 503 — the Anthropic repro would be a FALSE RED")
	}
	t.Logf("fail-calls=%d ok-calls=%d status=%d body=%s", env.fail.callCount(), env.ok.callCount(), w.Code, truncateForLog(w.Body.String()))
}

// TestRepro_ModelNotInPlan400_JSONEnvelopeVariant — the SECOND
// upstream envelope shape: the same rejection delivered as an
// OpenAI-shaped JSON error envelope instead of a plain-text body.
//
// Both shapes must be classified the same way (the fix may key on the
// message OR on a dedicated upstream code — but it must cover both
// bodies, because the OpenCode Go gateway may answer either).
func TestRepro_ModelNotInPlan400_JSONEnvelopeVariant(t *testing.T) {
	env := newMnpEnv(t, http.StatusBadRequest,
		`{"error":{"message":"Model hy4-flash-free isn't included in OpenCode Go.\nSee the models it includes at https://opencode.ai/console/go.","type":"invalid_request_error","code":"model_not_in_plan"}}`)
	env.addModel(mnpFailModelID, mnpCredGo, "opencode-go", mnpFailModelID, []string{mnpFallbackModelID})
	env.addModel(mnpFallbackModelID, mnpCredOK, "openai", "hy4-fallback-ok", nil)

	w := env.chat(mnpFailModelID, false)

	if got := env.ok.callCount(); got == 0 {
		t.Errorf("FALLBACK NEVER FIRED (JSON-envelope variant): the healthy upstream received 0 calls (the failing upstream received %d)",
			env.fail.callCount())
	}
	if w.Code != http.StatusOK {
		t.Errorf("caller status = %d, want %d", w.Code, http.StatusOK)
	}
	if body := w.Body.String(); strings.Contains(body, "isn't included in OpenCode Go") {
		t.Errorf("the upstream's rejection REACHED the caller: %s", truncateForLog(body))
	}
	t.Logf("fail-calls=%d ok-calls=%d status=%d body=%s", env.fail.callCount(), env.ok.callCount(), w.Code, truncateForLog(w.Body.String()))
	t.Logf("proxy log:\n%s", env.logDump())
}

// ─────────────────────────────────────────────────────────────────────────────
// PART B — THE BASELINE MATRIX (the must-not-swallow neighbours)
// ─────────────────────────────────────────────────────────────────────────────

// TestBaseline_ModelNotInPlan400_SingleCandidate_ErrorReachesCaller —
// with NO second candidate there is nothing to fall back to, so the
// error MUST reach the caller. The fix must not swallow it (the
// ensemble still needs to see a genuine dead-end).
func TestBaseline_ModelNotInPlan400_SingleCandidate_ErrorReachesCaller(t *testing.T) {
	env := newMnpEnv(t, http.StatusBadRequest, mnpUpstreamMessage)
	env.addModel(mnpFailModelID, mnpCredGo, "opencode-go", mnpFailModelID, nil)

	w := env.chat(mnpFailModelID, false)

	if w.Code != http.StatusBadRequest {
		t.Errorf("caller status = %d, want %d (a single-candidate request has no fallback — the error must reach the caller)",
			w.Code, http.StatusBadRequest)
	}
	if body := w.Body.String(); !strings.Contains(body, mnpCallerMessageJSON) {
		t.Errorf("caller body does not carry the upstream's rejection verbatim:\n got: %s\nwant it to contain: %q",
			truncateForLog(body), mnpCallerMessageJSON)
	}
	if got := env.fail.callCount(); got != 1 {
		t.Errorf("failing upstream calls = %d, want exactly 1 (no thrash)", got)
	}
	t.Logf("status=%d body=%s", w.Code, truncateForLog(w.Body.String()))
}

// TestBaseline_MalformedRequest400_ClientAttributable_StillFailsFast —
// the 2026-11-23 glm-5.3 shape: a 400 whose body is "Invalid API
// parameter". This one IS the client's fault → the chain must NOT
// advance, the pool must NOT be thrashed, and the error MUST reach
// the caller. This is the neighbour the fix must leave UNCHANGED.
func TestBaseline_MalformedRequest400_ClientAttributable_StillFailsFast(t *testing.T) {
	env := newMnpEnv(t, http.StatusBadRequest, mnpMalformedMessage)
	env.addModel(mnpFailModelID, mnpCredGo, "opencode-go", mnpFailModelID, []string{mnpFallbackModelID})
	env.addModel(mnpFallbackModelID, mnpCredOK, "openai", "hy4-fallback-ok", nil)

	w := env.chat(mnpFailModelID, false)

	if got := env.fail.callCount(); got != 1 {
		t.Errorf("failing upstream calls = %d, want exactly 1 (a client-attributable 400 must not thrash the pool)", got)
	}
	if got := env.ok.callCount(); got != 0 {
		t.Errorf("the fallback candidate WAS attempted (%d calls) — a malformed-request 400 must NOT advance the chain", got)
	}
	if w.Code != http.StatusBadRequest {
		t.Errorf("caller status = %d, want %d (the malformed request's error must reach the caller)", w.Code, http.StatusBadRequest)
	}
	if body := w.Body.String(); !strings.Contains(body, mnpMalformedMessage) {
		t.Errorf("caller body does not carry the upstream message %q: %s", mnpMalformedMessage, truncateForLog(body))
	}
	t.Logf("status=%d body=%s", w.Code, truncateForLog(w.Body.String()))
	t.Logf("proxy log:\n%s", env.logDump())
}

// TestBaseline_MalformedRequest400_Group_FailsFast — the same
// malformed 400 at the GROUP level: exactly one upstream call, no
// member advance.
func TestBaseline_MalformedRequest400_Group_FailsFast(t *testing.T) {
	env := newMnpEnv(t, http.StatusBadRequest, mnpMalformedMessage)
	env.addModel(mnpFailModelID, mnpCredGo, "opencode-go", mnpFailModelID, nil)
	env.addModel(mnpBackupMemberID, mnpCredOK, "openai", "hy4-backup-ok", nil)
	env.addGroup(mnpGroupID, []models.GroupMember{
		{ModelID: mnpFailModelID, Weight: 1},
		{ModelID: mnpBackupMemberID, Weight: 1, BackupOnly: true},
	})

	w := env.chat(mnpGroupID, false)

	if got := env.fail.callCount(); got != 1 {
		t.Errorf("failing upstream calls = %d, want exactly 1 (a client-attributable 400 must not thrash the pool)", got)
	}
	if got := env.ok.callCount(); got != 0 {
		t.Errorf("the backup member WAS attempted (%d calls) — a malformed-request 400 must NOT advance the member walk", got)
	}
	if w.Code != http.StatusBadRequest {
		t.Errorf("caller status = %d, want %d", w.Code, http.StatusBadRequest)
	}
	t.Logf("status=%d body=%s", w.Code, truncateForLog(w.Body.String()))
}

// TestBaseline_NonClientAttributableFailures_AdvanceTheChain — the
// other neighbours: a 401 (upstream auth), a 402 (quota exhausted)
// and a 429 with an insufficient_quota code are NOT
// client-attributable → TODAY they advance the chain. This test
// pins that behaviour so the fix cannot silently change it.
func TestBaseline_NonClientAttributableFailures_AdvanceTheChain(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"auth_401", http.StatusUnauthorized, `{"error":{"message":"invalid api key","type":"authentication_error","code":"invalid_api_key"}}`},
		{"quota_402", http.StatusPaymentRequired, `{"error":{"message":"Token Plan usage limit reached","type":"quota_error","code":"2067"}}`},
		{"quota_429_insufficient_quota", http.StatusTooManyRequests, `{"error":{"message":"You exceeded your current quota","type":"insufficient_quota","code":"insufficient_quota"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newMnpEnv(t, tc.status, tc.body)
			env.addModel(mnpFailModelID, mnpCredGo, "opencode-go", mnpFailModelID, []string{mnpFallbackModelID})
			env.addModel(mnpFallbackModelID, mnpCredOK, "openai", "hy4-fallback-ok", nil)

			w := env.chat(mnpFailModelID, false)

			if got := env.ok.callCount(); got == 0 {
				t.Errorf("the chain did NOT advance on %s — today's behaviour advances (the status is not client-attributable)",
					tc.name)
			}
			if w.Code != http.StatusOK {
				t.Errorf("caller status = %d, want %d (the failure is absorbed by the fallback)", w.Code, http.StatusOK)
			}
			t.Logf("status=%d fail-calls=%d ok-calls=%d body=%s", w.Code, env.fail.callCount(), env.ok.callCount(),
				truncateForLog(w.Body.String()))
		})
	}
}

// TestBaseline_NonClientAttributableFailures_SingleCandidate_ReachCaller
// — the same failures with NO second candidate: the error must reach
// the caller (there is no fallback).
func TestBaseline_NonClientAttributableFailures_SingleCandidate_ReachCaller(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"auth_401", http.StatusUnauthorized, `{"error":{"message":"invalid api key","type":"authentication_error","code":"invalid_api_key"}}`},
		{"quota_402", http.StatusPaymentRequired, `{"error":{"message":"Token Plan usage limit reached","type":"quota_error","code":"2067"}}`},
		{"quota_429_insufficient_quota", http.StatusTooManyRequests, `{"error":{"message":"You exceeded your current quota","type":"insufficient_quota","code":"insufficient_quota"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newMnpEnv(t, tc.status, tc.body)
			env.addModel(mnpFailModelID, mnpCredGo, "opencode-go", mnpFailModelID, nil)

			w := env.chat(mnpFailModelID, false)

			if w.Code == http.StatusOK {
				t.Errorf("caller status = 200 on a single-candidate request — the error must reach the caller: %s",
					truncateForLog(w.Body.String()))
			}
			t.Logf("status=%d body=%s", w.Code, truncateForLog(w.Body.String()))
		})
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// PART C — THE CLASSIFICATION SITE (the predicate that decides)
// ─────────────────────────────────────────────────────────────────────────────

// TestBaseline_ClassificationTable_AdvanceVsTerminal — the decision
// table, pinned at the unit level. This is the "file:line where it is
// decided" evidence: pkg/proxy/cred_failover_class.go
// memberAdvanceBlocked (:190) reads clientAttributableStatuses (:167),
// whose 400 arm is the whole defect.
//
// The table is the CONTRACT the fix has to respect: only the
// "model not in plan" flavour of 400 may become advance-eligible; the
// malformed-request flavour must stay blocked.
func TestBaseline_ClassificationTable_AdvanceVsTerminal(t *testing.T) {
	notInPlan := &providers.ProviderError{
		Provider: "openai", StatusCode: http.StatusBadRequest, Message: mnpUpstreamMessage,
	}
	malformed := &providers.ProviderError{
		Provider: "openai", StatusCode: http.StatusBadRequest, Message: mnpMalformedMessage,
	}
	auth := &providers.ProviderError{
		Provider: "openai", StatusCode: http.StatusUnauthorized, Message: "invalid api key",
	}
	quota := &providers.ProviderError{
		Provider: "openai", StatusCode: http.StatusPaymentRequired, Message: "Token Plan usage limit reached",
	}
	rate := &providers.ProviderError{
		Provider: "openai", StatusCode: http.StatusTooManyRequests, Message: "slow down", ErrorType: "rate_limit_error",
	}

	cases := []struct {
		name             string
		err              error
		wantClass        string
		wantStatus       int
		wantAdvanceBlock bool
		wantRotate       bool
		wantCredClass    credFailoverClass
	}{
		// EXPECTED BASELINE CHANGE (the ONE row that moves post-fix):
		// this row pinned the DEFECT — the "model not in plan" 400 is
		// now its own class (reasonClassModelNotInPlan) and ADVANCES
		// (advanceBlocked true → false). Every other row is
		// byte-identical to the pre-fix matrix.
		{"model_not_in_plan_400", notInPlan, reasonClassModelNotInPlan, 400, false, false, credFailoverNone},
		{"malformed_request_400", malformed, reasonClassUpstream4xx, 400, true, false, credFailoverNone},
		{"auth_401", auth, reasonClassAuth, 401, false, true, credFailoverNone},
		{"quota_402", quota, reasonClassUpstream4xx, 402, false, true, credFailoverQuota},
		{"rate_limit_429", rate, reasonClassRateLimit, 429, false, true, credFailoverRateLimit},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fr := classifyAttemptFailure(tc.err, 0)
			if fr.Class != tc.wantClass {
				t.Errorf("classification class = %q, want %q", fr.Class, tc.wantClass)
			}
			if fr.Status != tc.wantStatus {
				t.Errorf("classification status = %d, want %d", fr.Status, tc.wantStatus)
			}
			if got := memberAdvanceBlocked(fr); got != tc.wantAdvanceBlock {
				t.Errorf("memberAdvanceBlocked = %v, want %v (this is the predicate that decides advance-vs-terminal)",
					got, tc.wantAdvanceBlock)
			}
			if got := rotationEligible(tc.err, 0); got != tc.wantRotate {
				t.Errorf("rotationEligible = %v, want %v", got, tc.wantRotate)
			}
			if got := classifyCredFailure(tc.err); got != tc.wantCredClass {
				t.Errorf("classifyCredFailure = %q, want %q", got, tc.wantCredClass)
			}
			t.Logf("class=%s status=%d advanceBlocked=%v rotateEligible=%v credClass=%q",
				fr.Class, fr.Status, memberAdvanceBlocked(fr), rotationEligible(tc.err, 0), classifyCredFailure(tc.err))
		})
	}
}

// ── helpers ────────────────────────────────────────────────────────────────

// truncateForLog keeps the log output readable.
func truncateForLog(s string) string {
	s = strings.ReplaceAll(s, "\n", "\\n")
	if len(s) > 1200 {
		return s[:1200] + "…"
	}
	return s
}
