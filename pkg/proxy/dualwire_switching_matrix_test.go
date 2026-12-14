package proxy

// dualwire_switching_matrix_test.go — Phase 5 / T4 + T5 (dual-wire-upstream,
// wi-2ff031d4).
//
// The matrix proves the ONE rule the whole commission rests on: the row
// BEING ATTEMPTED decides the upstream wire.
//
//   T4 (a) chat → chat
//   T4 (b) chat → fallback → responses: the HOP's outbound body is a
//         Responses body AND its function_call_output.output is a STRING
//         (not a parts array)
//   T4 (c) responses → fallback → chat
//   T4 (d) main leg of a responses row WITH a secondary → /v1/responses
//   T4 (e) that row's secondary leg → /v1/responses
//   T4 (f) reverse: chat_completions + secondary must NOT flip
//   T4 cred-failover: a responses row's cred-failover leg rides the
//         responses wire (marker wire=responses)
//   T5  hermetic coding-free2 repro: main leg WITH a secondary +
//         api_type=responses → upstream receives /v1/responses and a
//         STRING function_call_output.output
//
// Harness discipline (S13, inherited from P1):
//   - NO t.Parallel(); every seam swap is restored via t.Cleanup.
//   - The REAL providers are driven against an httptest upstream, so the
//     assertions are about the WIRE the upstream actually received
//     (path + marshalled body), not about a mock's call log.
//   - Every upstream is a local httptest server: no paid upstream is
//     ever contacted.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

// ---------------------------------------------------------------------------
// harness
// ---------------------------------------------------------------------------

// dwCall is one recorded upstream call (path + the exact bytes sent).
type dwCall struct {
	Path string
	Body []byte
}

// dwRecorder records every upstream call made by the proxy under test.
type dwRecorder struct {
	mu    sync.Mutex
	calls []dwCall
}

func (r *dwRecorder) add(path string, body []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, dwCall{Path: path, Body: append([]byte(nil), body...)})
}

func (r *dwRecorder) snapshot() []dwCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]dwCall, len(r.calls))
	copy(out, r.calls)
	return out
}

// dwLast returns the LAST recorded call (the call under test) and fails
// the test when nothing reached the upstream.
func (r *dwRecorder) dwLast(t *testing.T) dwCall {
	t.Helper()
	calls := r.snapshot()
	if len(calls) == 0 {
		t.Fatalf("no upstream call was recorded (the request never reached the upstream)")
	}
	return calls[len(calls)-1]
}

// dwUpstream starts an httptest upstream that records every call and
// answers through handler. The handler receives the request PATH so a
// fixture can answer per-wire (a chat body for /v1/chat/completions, a
// Responses body for /v1/responses).
func dwUpstream(t *testing.T, handler func(w http.ResponseWriter, path string, body []byte)) (*httptest.Server, *dwRecorder) {
	t.Helper()
	rec := &dwRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		rec.add(r.URL.Path, raw)
		handler(w, r.URL.Path, raw)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

// dwChatBody is a valid chat-completions answer (the chat wire).
const dwChatBody = `{"id":"c","object":"chat.completion","created":1,"model":"glm-5.0","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`

// dwResponsesBody is a valid Responses answer (the responses wire).
const dwResponsesBody = `{"id":"resp_1","object":"response","created_at":1,"model":"glm-5.0","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`

// dwRow is one internal model row in the fixture.
type dwRow struct {
	ID            string
	APIType       string
	Secondary     string
	InternalModel string
	Creds         []string
}

// dwConfig builds a ConfigSnapshot over the given rows / credentials.
func dwConfig(rows []dwRow, creds []models.CredentialConfig) *ConfigSnapshot {
	mc := models.NewModelsConfig()
	for _, r := range rows {
		mc.Models = append(mc.Models, models.ModelConfig{
			ID:                     r.ID,
			Name:                   r.ID,
			Enabled:                true,
			Internal:               true,
			Credentials:            models.TestRefs(r.Creds...),
			InternalModel:          r.InternalModel,
			SecondaryUpstreamModel: r.Secondary,
			APIType:                r.APIType,
		})
	}
	mc.Credentials = models.NewCredentialsConfig()
	for _, c := range creds {
		_ = mc.Credentials.AddCredential(c)
	}
	return &ConfigSnapshot{
		ModelID:            rows[0].ID,
		ModelsConfig:       mc,
		IdleTimeout:        60 * time.Second,
		StreamDeadline:     110 * time.Second,
		MaxGenerationTime:  300 * time.Second,
		RaceMaxBufferBytes: 1024 * 1024,
	}
}

// dwCred builds a credential fixture row.
func dwCred(id, provider, baseURL string) models.CredentialConfig {
	return models.CredentialConfig{ID: id, Provider: provider, APIKey: "test-key", BaseURL: baseURL}
}

// dwExecute drives ONE executor attempt (the same entry point the race
// coordinator uses for every leg) and returns the upstream recorder.
func dwExecute(t *testing.T, cfg *ConfigSnapshot, modelID string, mType upstreamModelType, body string, mutate func(*upstreamRequest)) {
	t.Helper()
	req := newUpstreamRequest(1, mType, modelID, 1024*1024)
	if mutate != nil {
		mutate(req)
	}
	if err := executeInternalRequest(context.Background(), cfg, []byte(body), req, false); err != nil {
		t.Fatalf("executeInternalRequest(%s, model=%s): %v", mType, modelID, err)
	}
}

// dwToolTurnBody is a chat-shaped body carrying one tool-output turn whose
// tool content is a PARTS ARRAY (the shape the live upstream rejected).
const dwToolTurnBody = `{"messages":[` +
	`{"role":"user","content":"hi"},` +
	`{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{}"}}]},` +
	`{"role":"tool","tool_call_id":"call_1","content":[{"type":"text","text":"done"}]}` +
	`],"stream":false}`

// dwResponsesToolOutput reads the function_call_output items out of a
// Responses-wire body and returns their `output` values (decoded as JSON
// so a STRING output is distinguishable from an ARRAY output).
func dwResponsesToolOutput(t *testing.T, body []byte) []interface{} {
	t.Helper()
	var wire struct {
		Input []struct {
			Type   string          `json:"type"`
			Output json.RawMessage `json:"output"`
		} `json:"input"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("decode responses body %q: %v", string(body), err)
	}
	var out []interface{}
	for _, item := range wire.Input {
		if item.Type != "function_call_output" {
			continue
		}
		var decoded interface{}
		if err := json.Unmarshal(item.Output, &decoded); err != nil {
			t.Fatalf("decode function_call_output.output %q: %v", string(item.Output), err)
		}
		out = append(out, decoded)
	}
	return out
}

// ---------------------------------------------------------------------------
// T4 (a) — chat → chat
// ---------------------------------------------------------------------------

// TestDualWire_T4a_ChatToChat_StaysOnChatWire — T4 (a).
//
// A chat row (api_type "") serves its main leg on the chat-completions
// wire: the upstream path is /v1/chat/completions and the outbound body
// is a chat body ("messages", no "input").
func TestDualWire_T4a_ChatToChat_StaysOnChatWire(t *testing.T) {
	srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, dwChatBody)
	})
	cfg := dwConfig(
		[]dwRow{{ID: "dw-chat", APIType: "", InternalModel: "glm-5.0", Creds: []string{"dw-cred"}}},
		[]models.CredentialConfig{dwCred("dw-cred", "openai", srv.URL+"/v1")},
	)
	dwExecute(t, cfg, "dw-chat", modelTypeMain, `{"messages":[{"role":"user","content":"hi"}],"stream":false}`, nil)

	call := rec.dwLast(t)
	if call.Path != "/v1/chat/completions" {
		t.Fatalf("upstream path = %q, want /v1/chat/completions (a chat row keeps the chat wire)", call.Path)
	}
	if !strings.Contains(string(call.Body), `"messages"`) || strings.Contains(string(call.Body), `"input"`) {
		t.Fatalf("upstream body is not a chat-completions body:\n%s", string(call.Body))
	}
}

// ---------------------------------------------------------------------------
// T4 (b) — chat → fallback → responses
// ---------------------------------------------------------------------------

// TestDualWire_T4b_FallbackHop_ResponsesWire_StringToolOutput — T4 (b).
//
// The walk moved from a chat row to a responses hop. The HOP decides the
// wire: the hop's outbound body is a RESPONSES body (input items, no
// messages) AND the hop's function_call_output.output is a STRING — not
// the parts array the live upstream rejected.
func TestDualWire_T4b_FallbackHop_ResponsesWire_StringToolOutput(t *testing.T) {
	srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, dwResponsesBody)
	})
	cfg := dwConfig(
		[]dwRow{
			{ID: "dw-main-chat", APIType: "", InternalModel: "glm-5.0", Creds: []string{"dw-cred"}},
			{ID: "dw-hop-responses", APIType: models.APITypeResponses, InternalModel: "glm-5.0", Creds: []string{"dw-cred"}},
		},
		[]models.CredentialConfig{dwCred("dw-cred", "opencode-go", srv.URL+"/v1")},
	)

	dwExecute(t, cfg, "dw-hop-responses", modelTypeFallback, dwToolTurnBody, nil)

	call := rec.dwLast(t)
	if call.Path != "/v1/responses" {
		t.Fatalf("upstream path = %q, want /v1/responses (the HOP row decides the wire)", call.Path)
	}
	if !strings.Contains(string(call.Body), `"input"`) || strings.Contains(string(call.Body), `"messages"`) {
		t.Fatalf("hop body is not a Responses body:\n%s", string(call.Body))
	}
	outputs := dwResponsesToolOutput(t, call.Body)
	if len(outputs) != 1 {
		t.Fatalf("function_call_output items = %d, want 1:\n%s", len(outputs), string(call.Body))
	}
	s, ok := outputs[0].(string)
	if !ok {
		t.Fatalf("function_call_output.output = %T (%v), want a STRING (a parts array is what the live upstream rejected)", outputs[0], outputs[0])
	}
	if s != "done" {
		t.Fatalf("function_call_output.output = %q, want %q", s, "done")
	}
}

// ---------------------------------------------------------------------------
// T4 (c) — responses → fallback → chat
// ---------------------------------------------------------------------------

// TestDualWire_T4c_FallbackHop_ChatWire_AfterResponsesRow — T4 (c).
//
// The mirror of (b): the walk moved OFF a responses row onto a chat hop.
// The hop's wire is the chat-completions wire — the responses row that
// failed does not drag the hop onto its wire.
func TestDualWire_T4c_FallbackHop_ChatWire_AfterResponsesRow(t *testing.T) {
	srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, dwChatBody)
	})
	cfg := dwConfig(
		[]dwRow{
			{ID: "dw-main-responses", APIType: models.APITypeResponses, InternalModel: "glm-5.0", Creds: []string{"dw-cred"}},
			{ID: "dw-hop-chat", APIType: "", InternalModel: "glm-5.0", Creds: []string{"dw-cred"}},
		},
		[]models.CredentialConfig{dwCred("dw-cred", "openai", srv.URL+"/v1")},
	)

	dwExecute(t, cfg, "dw-hop-chat", modelTypeFallback, dwToolTurnBody, nil)

	call := rec.dwLast(t)
	if call.Path != "/v1/chat/completions" {
		t.Fatalf("upstream path = %q, want /v1/chat/completions (the HOP row decides the wire)", call.Path)
	}
	if !strings.Contains(string(call.Body), `"messages"`) {
		t.Fatalf("hop body is not a chat-completions body:\n%s", string(call.Body))
	}
}

// ---------------------------------------------------------------------------
// T4 (d) — main leg of a responses row WITH a secondary
// ---------------------------------------------------------------------------

// TestDualWire_T4d_ResponsesRowWithSecondary_MainLegIsResponses — T4 (d).
//
// The dual-wire D1 fix: a responses row WITH a secondary upstream binds
// its PRIMARY (main) leg to its own wire — the old
// `SecondaryUpstreamModel == ""` guard is gone. The main leg must reach
// /v1/responses (and the model it calls is the row's PRIMARY model — the
// secondary name belongs to the secondary leg only).
func TestDualWire_T4d_ResponsesRowWithSecondary_MainLegIsResponses(t *testing.T) {
	srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, dwResponsesBody)
	})
	cfg := dwConfig(
		[]dwRow{{
			ID:            "dw-dual",
			APIType:       models.APITypeResponses,
			Secondary:     "glm-4-flash",
			InternalModel: "glm-5.0",
			Creds:         []string{"dw-cred"},
		}},
		[]models.CredentialConfig{dwCred("dw-cred", "opencode-go", srv.URL+"/v1")},
	)

	dwExecute(t, cfg, "dw-dual", modelTypeMain, `{"messages":[{"role":"user","content":"hi"}],"stream":false}`, nil)

	call := rec.dwLast(t)
	if call.Path != "/v1/responses" {
		t.Fatalf("upstream path = %q, want /v1/responses (a responses row's MAIN leg rides the responses wire)", call.Path)
	}
	if !strings.Contains(string(call.Body), `"glm-5.0"`) {
		t.Fatalf("main leg called the wrong model (want the row's primary model glm-5.0):\n%s", string(call.Body))
	}
	if strings.Contains(string(call.Body), `"glm-4-flash"`) {
		t.Fatalf("main leg must not call the secondary model:\n%s", string(call.Body))
	}
}

// ---------------------------------------------------------------------------
// T4 (e) — that row's secondary leg
// ---------------------------------------------------------------------------

// TestDualWire_T4e_ResponsesRowWithSecondary_SecondaryLegIsResponses — T4 (e).
//
// The SECONDARY leg of the same responses row also rides the responses
// wire (D2, unchanged by the commission) and calls the SECONDARY model
// name — the leg swap and the wire are two different facts.
func TestDualWire_T4e_ResponsesRowWithSecondary_SecondaryLegIsResponses(t *testing.T) {
	srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, dwResponsesBody)
	})
	cfg := dwConfig(
		[]dwRow{{
			ID:            "dw-dual",
			APIType:       models.APITypeResponses,
			Secondary:     "glm-4-flash",
			InternalModel: "glm-5.0",
			Creds:         []string{"dw-cred"},
		}},
		[]models.CredentialConfig{dwCred("dw-cred", "opencode-go", srv.URL+"/v1")},
	)

	dwExecute(t, cfg, "dw-dual", modelTypeSecond, `{"messages":[{"role":"user","content":"hi"}],"stream":false}`, func(r *upstreamRequest) {
		r.SetUseSecondaryUpstream(true)
	})

	call := rec.dwLast(t)
	if call.Path != "/v1/responses" {
		t.Fatalf("upstream path = %q, want /v1/responses (the secondary leg of a responses row rides the responses wire)", call.Path)
	}
	if !strings.Contains(string(call.Body), `"glm-4-flash"`) {
		t.Fatalf("secondary leg must call the SECONDARY model name glm-4-flash:\n%s", string(call.Body))
	}
}

// ---------------------------------------------------------------------------
// T4 (f) — reverse: chat_completions + secondary must NOT flip
// ---------------------------------------------------------------------------

// TestDualWire_T4f_ChatRowWithSecondary_NeverFlips — T4 (f).
//
// The REVERSE direction is the safety half of the commission: a
// chat_completions row keeps the chat-completions wire on BOTH legs —
// the presence of a secondary upstream must never flip a chat row.
func TestDualWire_T4f_ChatRowWithSecondary_NeverFlips(t *testing.T) {
	srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, dwChatBody)
	})
	cfg := dwConfig(
		[]dwRow{{
			ID:            "dw-chat-dual",
			APIType:       models.APITypeChatCompletions,
			Secondary:     "glm-4-flash",
			InternalModel: "glm-5.0",
			Creds:         []string{"dw-cred"},
		}},
		[]models.CredentialConfig{dwCred("dw-cred", "openai", srv.URL+"/v1")},
	)

	// Main leg.
	dwExecute(t, cfg, "dw-chat-dual", modelTypeMain, `{"messages":[{"role":"user","content":"hi"}],"stream":false}`, nil)
	if path := rec.dwLast(t).Path; path != "/v1/chat/completions" {
		t.Fatalf("main leg upstream path = %q, want /v1/chat/completions (a chat row must not flip)", path)
	}

	// Secondary leg.
	dwExecute(t, cfg, "dw-chat-dual", modelTypeSecond, `{"messages":[{"role":"user","content":"hi"}],"stream":false}`, func(r *upstreamRequest) {
		r.SetUseSecondaryUpstream(true)
	})
	call := rec.dwLast(t)
	if call.Path != "/v1/chat/completions" {
		t.Fatalf("secondary leg upstream path = %q, want /v1/chat/completions (a chat row must not flip on the secondary leg either)", call.Path)
	}
	if !strings.Contains(string(call.Body), `"glm-4-flash"`) {
		t.Fatalf("secondary leg must still call the SECONDARY model name glm-4-flash:\n%s", string(call.Body))
	}
}

// ---------------------------------------------------------------------------
// T4 (cred-failover) — the cred-failover leg reads the row's own wire
// ---------------------------------------------------------------------------

// TestDualWire_T4g_CredFailover_ResponsesRow_RidesResponsesWire — T4
// cred-failover.
//
// A credential-failover attempt re-serves the SAME row with a DIFFERENT
// credential. The row's wire is unchanged by the credential swap: a
// responses row's cred-failover leg rides the responses wire (the marker
// says wire=responses) and reaches /v1/responses.
func TestDualWire_T4g_CredFailover_ResponsesRow_RidesResponsesWire(t *testing.T) {
	srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, dwResponsesBody)
	})
	cfg := dwConfig(
		[]dwRow{{ID: "dw-cf", APIType: models.APITypeResponses, InternalModel: "glm-5.0", Creds: []string{"dw-cred-a", "dw-cred-b"}}},
		[]models.CredentialConfig{
			dwCred("dw-cred-a", "opencode-go", srv.URL+"/v1"),
			dwCred("dw-cred-b", "opencode-go", srv.URL+"/v1"),
		},
	)

	dwExecute(t, cfg, "dw-cf", modelTypeCredFailover, `{"messages":[{"role":"user","content":"hi"}],"stream":false}`, func(r *upstreamRequest) {
		r.reselectedCredentialID = "dw-cred-b"
	})

	call := rec.dwLast(t)
	if call.Path != "/v1/responses" {
		t.Fatalf("upstream path = %q, want /v1/responses (the cred-failover leg serves the same row)", call.Path)
	}
}

// ---------------------------------------------------------------------------
// T5 — the hermetic coding-free2 repro
// ---------------------------------------------------------------------------

// TestDualWire_T5_CodingFree2Repro_MainLegWithSecondary_ResponsesWire — T5.
//
// The live incident, reproduced hermetically: a row with
// api_type=responses AND a secondary upstream (the coding-free2 PRIMARY
// shape). Before the fix the MAIN leg spoke the chat-completions wire
// (the old `SecondaryUpstreamModel == ""` guard) and the upstream rejected
// the parts-array tool output.
//
// The repro asserts the POST-fix truth on the REAL wire:
//   - the upstream receives /v1/responses (not /v1/chat/completions);
//   - the tool output rides as a STRING function_call_output.output.
func TestDualWire_T5_CodingFree2Repro_MainLegWithSecondary_ResponsesWire(t *testing.T) {
	srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, dwResponsesBody)
	})
	cfg := dwConfig(
		[]dwRow{{
			ID:            "coding-free2",
			APIType:       models.APITypeResponses,
			Secondary:     "subq-savant-1.4-free",
			InternalModel: "glm-5.0",
			Creds:         []string{"dw-cred"},
		}},
		[]models.CredentialConfig{dwCred("dw-cred", "opencode-go", srv.URL+"/v1")},
	)

	dwExecute(t, cfg, "coding-free2", modelTypeMain, dwToolTurnBody, nil)

	call := rec.dwLast(t)
	if call.Path != "/v1/responses" {
		t.Fatalf("upstream path = %q, want /v1/responses (the coding-free2 main leg must ride the responses wire)", call.Path)
	}
	if strings.Contains(string(call.Body), `"messages"`) {
		t.Fatalf("the main leg sent a chat-completions body (the pre-fix failure shape):\n%s", string(call.Body))
	}
	outputs := dwResponsesToolOutput(t, call.Body)
	if len(outputs) != 1 {
		t.Fatalf("function_call_output items = %d, want 1:\n%s", len(outputs), string(call.Body))
	}
	s, ok := outputs[0].(string)
	if !ok {
		t.Fatalf("function_call_output.output = %T (%v), want a STRING", outputs[0], outputs[0])
	}
	if s != "done" {
		t.Fatalf("function_call_output.output = %q, want %q", s, "done")
	}
}
