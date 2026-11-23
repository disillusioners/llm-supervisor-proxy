package proxy

// upstream_error_observability_test.go — the 2026-11-23 upstream-error
// observability proofs.
//
// WHAT IS PROVEN HERE (the commission's P1-P5, plus the D1 pins):
//
//	P1  the relayed error object carries the UPSTREAM's own
//	    upstream_error_type / upstream_error_code — the real values
//	    from the injected upstream envelope.
//	P2  the client-facing wire is UNCHANGED: the client-facing status
//	    is still the pre-change status (200 + SSE on an already
//	    committed stream), and the relayed envelope MINUS the two new
//	    keys is byte-identical to the pre-change envelope.
//	P3  the error METERING is asynchronous: the row does NOT exist
//	    immediately after the failing request, and appears only after
//	    the flush — with the TRUE UPSTREAM status (400, never the
//	    client-facing 200), the MEMBER model id (never the group
//	    alias), the hour bucket, the fingerprint and the count.
//	P4  the fingerprint EXCLUDES the message: two different messages
//	    with the same type|code|status produce ONE row with count 2.
//	P5  the BEHAVIOUR is preserved: the classification, the terminal
//	    advance and the rotation decisions are identical to the
//	    baseline (counter-not-wired) run.
//
// EVERY assertion below is a D1 PIN: each one goes RED when the
// guarded behaviour regresses. The regression each one catches is
// named at its site.
//
// The fault injection is LOCAL (a stub provider behind the
// package-global newProviderClient seam — the pkg/proxy stub-provider
// pattern). No live traffic, no external dependency.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/events"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/modelcache"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store/database"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/usage"
)

// ── the injected upstream failure ──────────────────────────────────────────

const (
	// obsGroupID is the GROUP ALIAS the client asks for. The metering
	// must NEVER record it — the dead thing is the MEMBER.
	obsGroupID = "agentic-Main"
	// obsHeadModel is the group MEMBER that dies (the incident's
	// head). The metering records THIS id.
	obsHeadModel = "glm-5.3"
	// obsCredID is the fixture credential of the member.
	obsCredID = "obs-cred"

	// obsUpstreamType / obsUpstreamCode are the UPSTREAM envelope's
	// own type/code — the values the relay used to DISCARD.
	obsUpstreamType = "invalid_request_error"
	obsUpstreamCode = "1210"
	// obsUpstreamMsg is the upstream's message. It must never reach
	// the fingerprint (D1.4) and it never reaches the database.
	obsUpstreamMsg = "Invalid API parameter"
)

// obsScriptedProvider is the stub provider behind the package-global
// newProviderClient seam. It answers EVERY attempt with a
// deterministic upstream HTTP 400 carrying an OpenAI-shaped error
// envelope (type + code + message) — the 2026-11-23 incident shape.
type obsScriptedProvider struct {
	mu       sync.Mutex
	messages []string
	calls    int
	models   []string
}

func (p *obsScriptedProvider) Name() string { return "obs-scripted" }

// nextMessage returns the message for the NEXT call (the scripted
// list is consumed in order; the last entry repeats).
func (p *obsScriptedProvider) nextMessage() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	idx := p.calls
	p.calls++
	if idx >= len(p.messages) {
		idx = len(p.messages) - 1
	}
	return p.messages[idx]
}

func (p *obsScriptedProvider) recordModel(m string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.models = append(p.models, m)
}

func (p *obsScriptedProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *obsScriptedProvider) seenModels() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.models))
	copy(out, p.models)
	return out
}

// upstreamErr builds the injected upstream error: a real
// *providers.ProviderError carrying the upstream envelope's type/code.
func (p *obsScriptedProvider) upstreamErr() error {
	return &providers.ProviderError{
		Provider:   "obs-scripted",
		StatusCode: http.StatusBadRequest,
		Message:    p.nextMessage(),
		ErrorType:  obsUpstreamType,
		ErrorCode:  obsUpstreamCode,
		Retryable:  false,
	}
}

func (p *obsScriptedProvider) ChatCompletion(ctx context.Context, req *providers.ChatCompletionRequest) (*providers.ChatCompletionResponse, error) {
	p.recordModel(req.Model)
	return nil, p.upstreamErr()
}

func (p *obsScriptedProvider) StreamChatCompletion(ctx context.Context, req *providers.ChatCompletionRequest) (<-chan providers.StreamEvent, error) {
	p.recordModel(req.Model)
	return nil, p.upstreamErr()
}

func (p *obsScriptedProvider) IsRetryable(err error) bool { return false }

// ── the environment ────────────────────────────────────────────────────────

// obsEnv is the fault-injection environment: a REAL SQLite database
// (so migration 035 creates model_error_hourly_usage), a REAL models
// manager, a REAL async error counter and the stub provider.
//
// withCounter=false is the BASELINE configuration (the counter is not
// wired) — the P5 reference run.
type obsEnv struct {
	t        *testing.T
	mgr      *database.ModelsManager
	h        *Handler
	db       *sql.DB
	counter  *usage.ErrorCounter
	provider *obsScriptedProvider
}

func newObsEnv(t *testing.T, withCounter bool) *obsEnv {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("DATABASE_URL", "sqlite:"+filepath.Join(tmp, "obs.db"))
	t.Setenv("RACE_RETRY_ENABLED", "true")
	// HERMETIC CONFIG DIR (W2): newTestManagerWithConfig (below) sets
	// APPLY_ENV_OVERRIDES=1 and config.NewManager() resolves
	// os.UserConfigDir() — the operator's REAL config dir — where
	// Load() CREATES config.json with the env-overridden values (the
	// daemon's PORT leaks into that file). The harness must never
	// touch the operator's file: point HOME and XDG_CONFIG_HOME at
	// per-test temp dirs. (Sibling pattern:
	// anthropic_quota_class_test.go:143.)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())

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

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"x","object":"chat.completion","choices":[]}`))
	}))
	t.Cleanup(up.Close)

	provider := &obsScriptedProvider{messages: []string{obsUpstreamMsg}}
	origNew := newProviderClient
	newProviderClient = func(providerType, apiKey, baseURL string) (providers.Provider, error) {
		return provider, nil
	}
	t.Cleanup(func() { newProviderClient = origNew })

	var counter *usage.ErrorCounter
	if withCounter {
		// A LONG flush interval: the async proof ("no row before the
		// flush") must not race the flusher's ticker.
		counter = usage.NewErrorCounterWithInterval(store1.DB, store1.Dialect, time.Hour)
		t.Cleanup(counter.Stop)
	}

	mgrCfg := newTestManagerWithConfig(t, up.URL)
	reqStore := store.NewRequestStore(100, store.WithMaxBytes(256<<20))
	h := NewHandler(&Config{ConfigMgr: mgrCfg, ModelsConfig: mgr}, bus, reqStore, nil, nil, nil, mgr.Engine(), nil, counter)

	if err := mgr.AddCredential(models.CredentialConfig{
		ID: obsCredID, Provider: "openai", APIKey: "test-key", BaseURL: up.URL,
	}); err != nil {
		t.Fatalf("AddCredential: %v", err)
	}
	// The dead member.
	if err := mgr.AddModel(models.ModelConfig{
		ID: obsHeadModel, Name: obsHeadModel, Enabled: true, Kind: models.KindChat,
		Internal: true, InternalModel: obsHeadModel,
		Credentials: models.TestRefs(obsCredID),
	}); err != nil {
		t.Fatalf("AddModel(%s): %v", obsHeadModel, err)
	}
	// The group alias the client asks for — ONE member, so the pick
	// is deterministic (the head is the only candidate).
	if err := mgr.AddModel(models.ModelConfig{
		ID: obsGroupID, Name: obsGroupID, Enabled: true,
		Kind: models.KindGroup, Internal: true,
		Members: []models.GroupMember{{ModelID: obsHeadModel, Weight: 1}},
	}); err != nil {
		t.Fatalf("AddModel(%s): %v", obsGroupID, err)
	}

	env := &obsEnv{t: t, mgr: mgr, h: h, db: store1.DB, counter: counter, provider: provider}

	// S2: the spawn ledger that used to live here was WRITTEN but never
	// READ — the subscriber goroutine only existed to count race_spawn
	// events nobody asserted on, and it left a goroutine behind. It is
	// gone: the event bus is non-blocking (Publish drops on a full
	// channel), so no drainer is needed for the bus to make progress.

	t.Cleanup(func() {
		// The counter's graceful final flush runs BEFORE the store
		// closes (the production ordering in cmd/main.go is the same:
		// the counter's Stop defer is registered AFTER dbStore.Close's,
		// so LIFO stops the counter first).
		if env.counter != nil {
			env.counter.Stop()
		}
		mgr.Close()
		store1.Close()
		_ = os.RemoveAll(tmp)
	})
	return env
}

// obsRequest issues one chat request against the handler and returns
// the recorder.
func (e *obsEnv) obsRequest(model string, stream bool) *httptest.ResponseRecorder {
	e.t.Helper()
	body := map[string]interface{}{
		"model":    model,
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
		"stream":   stream,
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.h.HandleChatCompletions(w, req)
	return w
}

// obsErrorRow is one model_error_hourly_usage row.
type obsErrorRow struct {
	ModelID     string
	HourBucket  string
	StatusCode  int
	Fingerprint string
	Count       int
}

// obsErrorRows reads the error-metering table (the raw read — no
// helper in the production code path is involved).
func (e *obsEnv) obsErrorRows() []obsErrorRow {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT model_id, hour_bucket, status_code, error_fingerprint, request_count
		FROM model_error_hourly_usage ORDER BY model_id, hour_bucket, status_code, error_fingerprint`)
	if err != nil {
		e.t.Fatalf("read model_error_hourly_usage: %v", err)
	}
	defer rows.Close()
	var out []obsErrorRow
	for rows.Next() {
		var r obsErrorRow
		if err := rows.Scan(&r.ModelID, &r.HourBucket, &r.StatusCode, &r.Fingerprint, &r.Count); err != nil {
			e.t.Fatalf("scan model_error_hourly_usage: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatalf("iterate model_error_hourly_usage: %v", err)
	}
	return out
}

// obsWantFingerprint computes the EXPECTED fingerprint independently
// of the production helper: the hex sha256 of "type|code|status".
// The message is deliberately absent.
func obsWantFingerprint(upstreamType, upstreamCode string, status int) string {
	sum := sha256.Sum256([]byte(upstreamType + "|" + upstreamCode + "|" + itoa(status)))
	return hex.EncodeToString(sum[:])
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// obsSSEErrorPayload extracts the LAST SSE data payload of a
// response body (the relayed error envelope).
func obsSSEErrorPayload(t *testing.T, body string) map[string]interface{} {
	t.Helper()
	var payload map[string]interface{}
	found := false
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		raw := strings.TrimPrefix(line, "data: ")
		if raw == "[DONE]" {
			continue
		}
		payload = map[string]interface{}{}
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatalf("decode SSE payload %q: %v", raw, err)
		}
		found = true
	}
	if !found {
		t.Fatalf("no SSE data payload in body %q", body)
	}
	return payload
}

// obsErrorObject returns the `error` object of a relayed envelope.
func obsErrorObject(t *testing.T, payload map[string]interface{}) map[string]interface{} {
	t.Helper()
	errObj, ok := payload["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("relayed envelope has no error object: %v", payload)
	}
	return errObj
}

// ── P1 + P2: the relay carries the upstream envelope; the client wire
// ── is otherwise unchanged ─────────────────────────────────────────────────

// TestUpstreamErrorObservability_P1_P2_StreamRelayCarriesUpstreamEnvelope
// — the N1 shape: the upstream answered a real HTTP 400, the relay had
// already committed the client's 200 + SSE headers, and the failure
// travelled INSIDE the stream.
//
// P1: the relayed error object carries upstream_error_type +
// upstream_error_code with the injected values.
// P2: the client-facing status is STILL 200 (unchanged), and the
// relayed envelope minus the two new keys is byte-identical to the
// PRE-CHANGE envelope.
func TestUpstreamErrorObservability_P1_P2_StreamRelayCarriesUpstreamEnvelope(t *testing.T) {
	env := newObsEnv(t, true)

	w := env.obsRequest(obsGroupID, true)

	// ── P2: the client-facing status is UNCHANGED (200 + SSE) ──────
	if w.Code != http.StatusOK {
		t.Fatalf("client-facing status = %d, want %d (the pre-change status — the relay must not alter what the client sees)", w.Code, http.StatusOK)
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("client-facing content-type = %q, want an SSE stream", ct)
	}

	payload := obsSSEErrorPayload(t, w.Body.String())
	errObj := obsErrorObject(t, payload)

	// ── P1: the upstream envelope is carried ─────────────────────────
	// D1.1 PIN: if the passthrough is neutralized (the upstream code
	// discarded / the upstream type overwritten WITHOUT carrying it),
	// these two assertions go RED.
	if got := errObj["upstream_error_type"]; got != obsUpstreamType {
		t.Fatalf("relayed upstream_error_type = %v, want %q (the upstream envelope's own type)", got, obsUpstreamType)
	}
	if got := errObj["upstream_error_code"]; got != obsUpstreamCode {
		t.Fatalf("relayed upstream_error_code = %v, want %q (the upstream envelope's own code)", got, obsUpstreamCode)
	}

	// ── P2: the EXISTING fields keep today's values, verbatim ───────
	// The SSE relay overwrites the type with "server_error" and drops
	// the code — that behaviour is UNCHANGED.
	if got := errObj["type"]; got != models.ErrorTypeServerError {
		t.Fatalf("relayed type = %v, want %q (today's type-overwrite must be preserved byte-for-byte)", got, models.ErrorTypeServerError)
	}
	if got, ok := errObj["code"]; ok {
		t.Fatalf("relayed envelope has a `code` key = %v — the SSE relay drops the code today; that must not change", got)
	}
	if got, ok := errObj["message"]; !ok || !strings.Contains(got.(string), obsUpstreamMsg) {
		t.Fatalf("relayed message = %v, want it to carry the upstream message %q", got, obsUpstreamMsg)
	}

	// ── P2: the ONLY client-visible delta is the two new keys ───────
	stripped := map[string]interface{}{}
	for k, v := range errObj {
		if k == "upstream_error_type" || k == "upstream_error_code" {
			continue
		}
		stripped[k] = v
	}
	baseline := map[string]interface{}{
		"error": map[string]interface{}{
			"type":    models.ErrorTypeServerError,
			"message": errObj["message"],
		},
	}
	gotJSON, _ := json.Marshal(baseline)
	wantJSON, _ := json.Marshal(map[string]interface{}{"error": stripped})
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("the relayed envelope minus the two new keys is NOT the pre-change envelope:\n got: %s\nwant: %s", wantJSON, gotJSON)
	}
}

// TestUpstreamErrorObservability_P1_NonStreamRelayCarriesUpstreamEnvelope
// — the same passthrough on the NON-stream relay (an HTTP error
// envelope instead of an SSE event).
func TestUpstreamErrorObservability_P1_NonStreamRelayCarriesUpstreamEnvelope(t *testing.T) {
	env := newObsEnv(t, true)

	w := env.obsRequest(obsGroupID, false)

	// The upstream's 400 is client-attributable: the relay surfaces
	// it verbatim (the F2 client-attributable passthrough).
	if w.Code != http.StatusBadRequest {
		t.Fatalf("client-facing status = %d, want %d (the upstream's own 400 — the client-attributable passthrough)", w.Code, http.StatusBadRequest)
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode relayed envelope %q: %v", w.Body.String(), err)
	}
	errObj := obsErrorObject(t, payload)

	// D1.1 PIN (non-stream twin).
	if got := errObj["upstream_error_type"]; got != obsUpstreamType {
		t.Fatalf("relayed upstream_error_type = %v, want %q", got, obsUpstreamType)
	}
	if got := errObj["upstream_error_code"]; got != obsUpstreamCode {
		t.Fatalf("relayed upstream_error_code = %v, want %q", got, obsUpstreamCode)
	}
	// The existing fields are untouched: the derived type is still
	// invalid_request_error and the code is still dropped.
	if got := errObj["type"]; got != models.ErrorTypeInvalidRequest {
		t.Fatalf("relayed type = %v, want %q (today's derived type must be preserved)", got, models.ErrorTypeInvalidRequest)
	}
	if got, ok := errObj["code"]; ok {
		t.Fatalf("relayed envelope has a `code` key = %v — the derived code is empty today; that must not change", got)
	}
}

// TestUpstreamErrorObservability_EmptyUpstreamEnvelopeIsByteIdenticalToBaseline
// — D1.1's baseline half: an envelope with NO upstream error behind it
// must serialize to EXACTLY the pre-change bytes.
//
// The pre-change envelope is models.NewOpenAIError(...) — that is the
// only constructor the relay used before this change. If the two
// serialize identically, every pre-existing call site (and every
// envelope without an upstream error) is byte-identical.
func TestUpstreamErrorObservability_EmptyUpstreamEnvelopeIsByteIdenticalToBaseline(t *testing.T) {
	for _, tc := range []struct{ errType, code, message string }{
		{models.ErrorTypeServerError, "", "boom"},
		{models.ErrorTypeInvalidRequest, "", "bad request"},
		{models.ErrorTypeRateLimit, models.ErrorCodeRateLimit, "slow down"},
	} {
		old, _ := json.Marshal(models.NewOpenAIError(tc.errType, tc.code, tc.message))
		newer, _ := json.Marshal(models.NewOpenAIErrorWithUpstream(tc.errType, tc.code, tc.message, "", ""))
		if string(old) != string(newer) {
			t.Fatalf("empty-upstream envelope is NOT byte-identical to the pre-change shape:\n old: %s\nnew: %s", old, newer)
		}
	}
}

// ── P3: the metering is ASYNC and records the TRUE UPSTREAM status ────────

// TestUpstreamErrorObservability_P3_MeteringIsAsyncAndRecordsUpstreamStatus
// — the async proof + the N1 status proof.
//
// D1.2 PIN: if the CLIENT-FACING status (200) were recorded instead
// of the upstream's 400, the status_code assertion goes RED.
// D1.3 PIN: if a SYNCHRONOUS database write appeared on the failure
// path, the "no row before the flush" assertion goes RED.
func TestUpstreamErrorObservability_P3_MeteringIsAsyncAndRecordsUpstreamStatus(t *testing.T) {
	env := newObsEnv(t, true)

	w := env.obsRequest(obsGroupID, true)
	if w.Code != http.StatusOK {
		t.Fatalf("client-facing status = %d, want 200 (the client wire is unchanged)", w.Code)
	}

	// ── D1.3 PIN: NO row before the flush ───────────────────────────
	if rows := env.obsErrorRows(); len(rows) != 0 {
		t.Fatalf("model_error_hourly_usage has %d row(s) right after the failing request — the metering must be ASYNC (no database write on the failure path): %+v", len(rows), rows)
	}
	// The observation is pending in memory (it is recorded, just not
	// written) — this is the proof that the receipt lane DID see the
	// failure.
	if pending := env.counter.PendingCount(); pending != 1 {
		t.Fatalf("pending error observations = %d, want 1 (the receipt lane must record the failed attempt)", pending)
	}

	// ── the forced flush ─────────────────────────────────────────────
	if written := env.counter.Flush(context.Background()); written != 1 {
		t.Fatalf("flushed %d key(s), want 1", written)
	}

	rows := env.obsErrorRows()
	if len(rows) != 1 {
		t.Fatalf("model_error_hourly_usage has %d row(s) after the flush, want exactly 1: %+v", len(rows), rows)
	}
	row := rows[0]

	// The MEMBER, never the group alias.
	if row.ModelID != obsHeadModel {
		t.Fatalf("metered model_id = %q, want %q (the MEMBER — the group alias %q must never be recorded)", row.ModelID, obsHeadModel, obsGroupID)
	}
	// D1.2 PIN: the TRUE UPSTREAM status — NOT the client-facing 200.
	if row.StatusCode != http.StatusBadRequest {
		t.Fatalf("metered status_code = %d, want %d (the TRUE upstream status via the SetHTTPStatus plumbing — the client-facing 200 must never be recorded)", row.StatusCode, http.StatusBadRequest)
	}
	// The hour bucket — the existing convention ("2006-01-02T15", UTC).
	if len(row.HourBucket) != 13 {
		t.Fatalf("metered hour_bucket = %q, want the 13-char YYYY-MM-DDTHH convention", row.HourBucket)
	}
	// The fingerprint — deterministic and message-free.
	want := obsWantFingerprint(obsUpstreamType, obsUpstreamCode, http.StatusBadRequest)
	if row.Fingerprint != want {
		t.Fatalf("metered error_fingerprint = %q, want %q (sha256 over type|code|status)", row.Fingerprint, want)
	}
	if strings.Contains(row.Fingerprint, obsUpstreamMsg) {
		t.Fatalf("the fingerprint contains the raw message — it must never")
	}
	if row.Count != 1 {
		t.Fatalf("metered request_count = %d, want 1", row.Count)
	}
}

// TestUpstreamErrorObservability_P4_FingerprintExcludesMessage — two
// DIFFERENT messages with the SAME type|code|status must land in ONE
// row with count 2.
//
// D1.4 PIN: if the raw message leaked into the fingerprint, the two
// observations would split into two rows and the count assertion goes
// RED.
func TestUpstreamErrorObservability_P4_FingerprintExcludesMessage(t *testing.T) {
	env := newObsEnv(t, true)
	env.provider.messages = []string{
		"Invalid API parameter: field 'model'",
		"Invalid API parameter: field 'temperature'",
	}

	env.obsRequest(obsGroupID, true)
	env.obsRequest(obsGroupID, true)

	if written := env.counter.Flush(context.Background()); written != 1 {
		t.Fatalf("flushed %d key(s), want 1 (two messages, one failure shape ⇒ ONE key)", written)
	}

	rows := env.obsErrorRows()
	if len(rows) != 1 {
		t.Fatalf("model_error_hourly_usage has %d row(s), want exactly 1 (the message must NOT split the row): %+v", len(rows), rows)
	}
	if rows[0].Count != 2 {
		t.Fatalf("metered request_count = %d, want 2 (two failing requests, one failure shape)", rows[0].Count)
	}
	want := obsWantFingerprint(obsUpstreamType, obsUpstreamCode, http.StatusBadRequest)
	if rows[0].Fingerprint != want {
		t.Fatalf("metered error_fingerprint = %q, want %q", rows[0].Fingerprint, want)
	}
}

// TestUpstreamErrorObservability_SuppressionPathIsNotMetered — the F1
// pin: the MODEL-LAYER suppression path (race_executor.go:507)
// fabricates a 429 — it sets SetHTTPStatus(429) and returns a
// *suppressedAttemptError, but there is NO upstream HTTP response behind
// it. meterAttemptError must EXCLUDE it: NO metering row may be
// produced.
//
// D1 PIN: if the exclusion (isSuppressedAttempt) is removed, the
// fabricated 429 is recorded as (model, 429, "", "") and the test goes
// RED — proving the exclusion is the only thing keeping the synthetic
// status out of the signal.
//
// The exclusion is OBSERVATION-ONLY: it does not change suppression,
// classification, rotation or advance semantics (P5 proves those are
// untouched).
func TestUpstreamErrorObservability_SuppressionPathIsNotMetered(t *testing.T) {
	provider := &obsScriptedProvider{messages: []string{obsUpstreamMsg}}
	origNew := newProviderClient
	newProviderClient = func(providerType, apiKey, baseURL string) (providers.Provider, error) {
		return provider, nil
	}
	t.Cleanup(func() { newProviderClient = origNew })

	mock := &mockModelsConfig{}
	mock.AddCredential(models.CredentialConfig{ID: "cred-m", Provider: "openai", APIKey: "k", BaseURL: "http://up"})
	mock.AddModel(models.ModelConfig{
		ID: "m1", Name: "m1", Enabled: true, Internal: true,
		InternalModel: "internal-m1",
		Credentials:   models.TestRefs("cred-m"),
	})

	cfg := newTestConfigSnapshot("m1")
	cfg.ModelsConfig = mock
	// Mark the model as a model-attributable wall: the suppression
	// path fires on the next attempt (a synthetic 429, no upstream
	// call).
	cfg.ModelSkipCache = modelcache.New()
	cfg.ModelSkipCache.Mark("m1", time.Hour)
	cfg.StreamDeadline = 5 * time.Second
	cfg.MaxGenerationTime = 10 * time.Second

	// Real SQLite with the migration-035 table shape.
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS model_error_hourly_usage (
		model_id TEXT NOT NULL, hour_bucket TEXT NOT NULL, status_code INTEGER NOT NULL,
		error_fingerprint TEXT NOT NULL, request_count INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (model_id, hour_bucket, status_code, error_fingerprint))`); err != nil {
		t.Fatal(err)
	}
	counter := usage.NewErrorCounterWithInterval(db, database.SQLite, time.Hour)
	t.Cleanup(counter.Stop)

	bus := events.NewBus()
	modelIDs := []string{"m1"}
	rawBody := []byte(`{"model":"m1","messages":[{"role":"user","content":"hello"}],"stream":false}`)
	coord, err := newRaceCoordinatorWithEvents(context.Background(), cfg, newTestRequest(), rawBody, modelIDs, bus, "obs-supp", false, nil, "", false, nil)
	if err != nil {
		t.Fatalf("newRaceCoordinatorWithEvents: %v", err)
	}
	coord.errorCounter = counter
	coord.Start()
	winner := coord.WaitForWinner()
	if winner != nil {
		t.Fatalf("the suppressed attempt must not produce a winner")
	}
	// The suppression path never calls the provider (zero upstream
	// calls) — that is the definition of a synthetic failure.
	if provider.callCount() != 0 {
		t.Fatalf("provider calls = %d, want 0 (suppression must not touch the upstream)", provider.callCount())
	}
	// The receipt lane still runs (the attempt fails synthetically),
	// so the counter's pending map would hold the fabricated 429
	// UNLESS the exclusion fires.
	if pending := counter.PendingCount(); pending != 0 {
		t.Fatalf("pending observations = %d, want 0 (the fabricated 429 must NOT be metered)", pending)
	}
	if written := counter.Flush(context.Background()); written != 0 {
		t.Fatalf("flush wrote %d keys, want 0", written)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM model_error_hourly_usage`).Scan(&n); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if n != 0 {
		t.Fatalf("model_error_hourly_usage has %d row(s), want 0 (the fabricated 429 must never reach the meter)", n)
	}
}

// TestUpstreamErrorObservability_P5_BehaviorPreserved — the
// classification, the TERMINAL ADVANCE and the rotation decisions must
// be identical to the baseline (counter-not-wired) run.
//
// The chain has TWO models: the dead head and a second one. A 400 is
// CLIENT-ATTRIBUTABLE, so the chain must NOT advance to the second
// model — exactly as today. The baseline run (the counter NOT wired)
// must produce the very same decisions.
//
// D1 PIN: a behaviour change (an advance that should not happen, a
// changed classification, a rotation that should not happen) turns
// this RED.
func TestUpstreamErrorObservability_P5_BehaviorPreserved(t *testing.T) {
	type decision struct {
		attempts    int
		spawns      int
		reason      string
		httpStatus  int
		errorType   string
		errorCode   string
		message     string
		modelsTried []string
	}

	run := func(t *testing.T, withCounter bool) decision {
		t.Helper()
		provider := &obsScriptedProvider{messages: []string{obsUpstreamMsg}}
		origNew := newProviderClient
		newProviderClient = func(providerType, apiKey, baseURL string) (providers.Provider, error) {
			return provider, nil
		}
		t.Cleanup(func() { newProviderClient = origNew })

		mock := &mockModelsConfig{}
		for _, id := range []string{"dead-head", "second-model"} {
			mock.AddCredential(models.CredentialConfig{ID: "cred-" + id, Provider: "openai", APIKey: "k", BaseURL: "http://up"})
			mock.AddModel(models.ModelConfig{
				ID: id, Name: id, Enabled: true, Internal: true,
				InternalModel: "internal-" + id,
				Credentials:   models.TestRefs("cred-" + id),
			})
		}
		cfg := newTestConfigSnapshot("dead-head")
		cfg.ModelsConfig = mock
		cfg.StreamDeadline = 5 * time.Second
		cfg.MaxGenerationTime = 10 * time.Second

		bus := events.NewBus()
		// W1: the spawn ledger is WRITTEN by the subscriber goroutine
		// and READ below. It is an atomic counter and the goroutine is
		// JOINED before the read (no sleep-sync) — the file must be
		// -race clean.
		var spawns atomic.Int32
		ch, _ := bus.Subscribe()
		stop := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				select {
				case <-stop:
					return
				case e, ok := <-ch:
					if !ok {
						return
					}
					if e.Type == "race_spawn" {
						spawns.Add(1)
					}
				}
			}
		}()
		// stopSpawns closes the subscription and JOINS the goroutine.
		// It is idempotent, so the deferred call and the explicit call
		// (before the read) are both safe.
		var stopOnce sync.Once
		stopSpawns := func() {
			stopOnce.Do(func() {
				close(stop)
				<-done
			})
		}
		defer stopSpawns()

		modelIDs := []string{"dead-head", "second-model"}
		rawBody := []byte(`{"model":"dead-head","messages":[{"role":"user","content":"hello"}],"stream":false}`)
		coord, err := newRaceCoordinatorWithEvents(context.Background(), cfg, newTestRequest(), rawBody, modelIDs, bus, "obs-p5", false, nil, "", false, nil)
		if err != nil {
			t.Fatalf("newRaceCoordinatorWithEvents: %v", err)
		}
		if withCounter {
			counter := usage.NewErrorCounterWithInterval(nil, database.SQLite, time.Hour)
			t.Cleanup(counter.Stop)
			coord.errorCounter = counter
		}
		coord.Start()
		winner := coord.WaitForWinner()
		if winner != nil {
			t.Fatalf("the chain produced a winner — the injected 400 must fail every attempt")
		}
		// Give the receipt lane a moment to land (it runs in the
		// attempt goroutine).
		time.Sleep(50 * time.Millisecond)
		// Join the spawn ledger BEFORE reading it — the read is now
		// deterministic (the sleep no longer serves as its sync).
		stopSpawns()

		info := coord.GetFinalErrorInfo()
		return decision{
			attempts:    provider.callCount(),
			spawns:      int(spawns.Load()),
			reason:      coord.FinalFailureReason().String(),
			httpStatus:  info.HTTPStatus,
			errorType:   info.ErrorType,
			errorCode:   info.ErrorCode,
			message:     info.Message,
			modelsTried: provider.seenModels(),
		}
	}

	baseline := run(t, false)
	feature := run(t, true)

	if baseline.attempts != 1 {
		t.Fatalf("baseline attempts = %d, want 1 (a client-attributable 400 must terminally end the chain — the baseline itself is wrong)", baseline.attempts)
	}
	if feature.attempts != baseline.attempts {
		t.Fatalf("attempts changed with the error meter wired: baseline=%d feature=%d (the metering must not alter the attempt ledger)", baseline.attempts, feature.attempts)
	}
	if feature.spawns != baseline.spawns {
		t.Fatalf("spawn count changed with the error meter wired: baseline=%d feature=%d", baseline.spawns, feature.spawns)
	}
	if feature.reason != baseline.reason {
		t.Fatalf("failure classification changed: baseline=%q feature=%q", baseline.reason, feature.reason)
	}
	if feature.httpStatus != baseline.httpStatus || feature.errorType != baseline.errorType || feature.errorCode != baseline.errorCode || feature.message != baseline.message {
		t.Fatalf("the final error envelope's EXISTING fields changed:\n baseline: status=%d type=%q code=%q message=%q\n feature:  status=%d type=%q code=%q message=%q",
			baseline.httpStatus, baseline.errorType, baseline.errorCode, baseline.message,
			feature.httpStatus, feature.errorType, feature.errorCode, feature.message)
	}
	// The classification itself: a client-attributable upstream 4xx.
	if !strings.Contains(feature.reason, "reason=upstream_4xx") || !strings.Contains(feature.reason, "status=400") {
		t.Fatalf("failure classification = %q, want the upstream_4xx/400 classification (unchanged)", feature.reason)
	}
	// The terminal advance: the second model of the chain was NEVER
	// attempted (the 400 is client-attributable — advancing would be
	// guaranteed thrash).
	if len(feature.modelsTried) != 1 || feature.modelsTried[0] != "internal-dead-head" {
		t.Fatalf("models tried = %v, want exactly [internal-dead-head] (the chain must NOT advance past a client-attributable 400)", feature.modelsTried)
	}
}
