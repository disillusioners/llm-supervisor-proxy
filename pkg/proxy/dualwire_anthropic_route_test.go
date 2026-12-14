package proxy

// dualwire_anthropic_route_test.go — Phase 5 / T6b + T7 (dual-wire-upstream,
// wi-2ff031d4).
//
// The /v1/messages (Anthropic) route.
//
// T6b — the tool-output string on the CHAT wire: an inbound tool_result
//   carrying a NON-TEXT block must reach the upstream as a STRING (the
//   route's own converter — internal_handler.go convertRequest — flattens
//   the content; the content switch maps a string through, an array of
//   parts to its text, and ANYTHING ELSE to ""). One AC per inbound route
//   per wire.
//
// T7 — the SHIP GATE: a responses row on /v1/messages must speak the
//   Responses wire to its upstream (the D4 seam), in BOTH delivery modes
//   (buffered AND live-translator), and the tool output must be a STRING
//   function_call_output.output. The upstream is a hermetic httptest
//   server speaking the Responses SSE wire — no paid upstream is ever
//   contacted.
//
// Both tests drive the REAL handler (HandleAnthropicMessages) so the
// whole inbound→translate→internal→upstream→Anthropic-shaped-output
// path is exercised.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/config"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/events"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store"
)

// dwAnthropicHandler builds the REAL handler for the /v1/messages route
// over a models config carrying one row (with its credential pointing at
// upstreamURL).
func dwAnthropicHandler(t *testing.T, upstreamURL string, row dwRow, provider string) *Handler {
	t.Helper()
	t.Setenv("APPLY_ENV_OVERRIDES", "true")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	mgr, err := config.NewManager()
	if err != nil {
		t.Fatalf("config.NewManager: %v", err)
	}
	modelsCfg := models.NewModelsConfig()
	modelsCfg.Models = []models.ModelConfig{{
		ID:                     row.ID,
		Name:                   row.ID,
		Enabled:                true,
		Internal:               true,
		Credentials:            models.TestRefs(row.Creds...),
		InternalModel:          row.InternalModel,
		SecondaryUpstreamModel: row.Secondary,
		APIType:                row.APIType,
	}}
	modelsCfg.Credentials = models.NewCredentialsConfig()
	for _, id := range row.Creds {
		if err := modelsCfg.Credentials.AddCredential(models.CredentialConfig{
			ID: id, Provider: provider, APIKey: "test-key", BaseURL: upstreamURL + "/v1",
		}); err != nil {
			t.Fatalf("AddCredential(%s): %v", id, err)
		}
	}
	cfg := &Config{ConfigMgr: mgr, ModelsConfig: modelsCfg}
	return NewHandler(cfg, events.NewBus(), store.NewRequestStore(100), nil, nil, nil, nil, nil, nil)
}

// dwAnthropicRequest builds an inbound /v1/messages request. buffered
// selects the delivery mode (the X-LLMProxy-Buffer-Response header).
func dwAnthropicRequest(t *testing.T, body map[string]interface{}, buffered bool) *http.Request {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "test-key")
	req.Header.Set("anthropic-version", "2023-06-01")
	if buffered {
		req.Header.Set("X-LLMProxy-Buffer-Response", "true")
	}
	return req
}

// dwToolResultBody builds an inbound Anthropic body carrying ONE tool
// turn: the assistant's tool_use and the user's tool_result, whose
// content is the given raw JSON literal (the non-text-block case passes
// an array with an image block).
func dwToolResultBody(model, toolResultContent string) map[string]interface{} {
	return map[string]interface{}{
		"model":      model,
		"max_tokens": 1024,
		"stream":     false,
		"messages": []map[string]interface{}{
			{"role": "user", "content": "run the tool"},
			{"role": "assistant", "content": []map[string]interface{}{
				{"type": "tool_use", "id": "toolu_1", "name": "f", "input": map[string]interface{}{}},
			}},
			{"role": "user", "content": []map[string]interface{}{
				{"type": "tool_result", "tool_use_id": "toolu_1", "content": json.RawMessage(toolResultContent)},
			}},
		},
	}
}

// dwUpstreamToolContent returns the tool-role message's content VALUE
// (decoded) from a chat-completions upstream body.
func dwUpstreamToolContent(t *testing.T, body []byte) (interface{}, bool) {
	t.Helper()
	var wire struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("decode chat body %q: %v", string(body), err)
	}
	for _, m := range wire.Messages {
		if m.Role != "tool" {
			continue
		}
		var decoded interface{}
		if err := json.Unmarshal(m.Content, &decoded); err != nil {
			t.Fatalf("decode tool content %q: %v", string(m.Content), err)
		}
		return decoded, true
	}
	return nil, false
}

// ---------------------------------------------------------------------------
// T6b — /v1/messages tool-output string (B3)
// ---------------------------------------------------------------------------

// TestDualWire_T6b_AnthropicRoute_ToolOutputIsString — T6b.
//
// The /v1/messages route with an opencode-go credential and api_type=""
// (the CHAT wire). The inbound tool_result carries a NON-TEXT block (an
// image) alongside its text — the outbound tool message content must be
// a STRING (the route's converter flattens the content), never an array.
//
// Two shapes:
//   - an array content (text + image) ⇒ the flattened TEXT rides out as
//     a string;
//   - an object content (a shape the translator does not map) ⇒ the
//     converter's default arm ⇒ "" — still a STRING, never an array and
//     never null.
func TestDualWire_T6b_AnthropicRoute_ToolOutputIsString(t *testing.T) {
	cases := []struct {
		name        string
		contentRaw  string
		wantContent string
	}{
		{
			name:        "array content with a non-text block",
			contentRaw:  `[{"type":"text","text":"image follows"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAA"}}]`,
			wantContent: "image follows",
		},
		{
			name:        "object content",
			contentRaw:  `{"unexpected":"shape"}`,
			wantContent: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, dwChatBody)
			})
			h := dwAnthropicHandler(t, srv.URL, dwRow{
				ID:            "dw-msg-chat",
				APIType:       "",
				InternalModel: "glm-5.0",
				Creds:         []string{"dw-cred"},
			}, "opencode-go")

			rr := httptest.NewRecorder()
			h.HandleAnthropicMessages(rr, dwAnthropicRequest(t, dwToolResultBody("dw-msg-chat", tc.contentRaw), false))

			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body=%q)", rr.Code, rr.Body.String())
			}
			call := rec.dwLast(t)
			if call.Path != "/v1/chat/completions" {
				t.Fatalf("upstream path = %q, want /v1/chat/completions (api_type=\"\" ⇒ the chat wire)", call.Path)
			}
			got, ok := dwUpstreamToolContent(t, call.Body)
			if !ok {
				t.Fatalf("no tool-role message in the outbound body:\n%s", string(call.Body))
			}
			s, isString := got.(string)
			if !isString {
				t.Fatalf("tool message content = %#v, want a STRING on the /v1/messages route", got)
			}
			if s != tc.wantContent {
				t.Fatalf("tool message content = %q, want %q", s, tc.wantContent)
			}
			// The exact marshalled fragment — a string on the wire.
			wantFragment := fmt.Sprintf("%q", tc.wantContent)
			if !strings.Contains(string(call.Body), `"content":`+wantFragment) {
				t.Fatalf("outbound body does not carry the stringified tool content:\n%s", string(call.Body))
			}
		})
	}
}

// ---------------------------------------------------------------------------
// T7 — the /v1/messages SHIP GATE
// ---------------------------------------------------------------------------

// TestDualWire_T7_AnthropicRoute_ResponsesRow_ResponsesWire — T7 (SHIP
// GATE).
//
// A responses row served through /v1/messages must:
//  1. reach its upstream on the RESPONSES wire (/v1/responses) — the D4
//     seam, not a silent chat-completions fallback;
//  2. carry the tool output as a STRING function_call_output.output;
//  3. return an ANTHROPIC-SHAPED response to the client — in BOTH
//     delivery modes: buffered (the X-LLMProxy-Buffer-Response header)
//     and live-translator (the default).
//
// If either mode cannot be made to pass the assertions are NOT weakened —
// the test fails and the gap is reported.
func TestDualWire_T7_AnthropicRoute_ResponsesRow_ResponsesWire(t *testing.T) {
	modes := []struct {
		name     string
		buffered bool
	}{
		{name: "buffered", buffered: true},
		{name: "live-translator", buffered: false},
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
				writeSSE(w,
					`{"type":"response.created","response":{"id":"r","model":"glm-5.0","created_at":1}}`,
					`{"type":"response.output_text.delta","delta":"hello"}`,
					`{"type":"response.completed","response":{"id":"r","model":"glm-5.0","created_at":1,"status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
				)
			})
			h := dwAnthropicHandler(t, srv.URL, dwRow{
				ID:            "dw-msg-responses",
				APIType:       models.APITypeResponses,
				InternalModel: "glm-5.0",
				Creds:         []string{"dw-cred"},
			}, "opencode-go")

			body := dwToolResultBody("dw-msg-responses", `"tool result text"`)
			body["stream"] = true
			rr := httptest.NewRecorder()
			h.HandleAnthropicMessages(rr, dwAnthropicRequest(t, body, mode.buffered))

			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body=%q)", rr.Code, rr.Body.String())
			}

			// 1. The upstream was hit on the RESPONSES wire.
			call := rec.dwLast(t)
			if call.Path != "/v1/responses" {
				t.Fatalf("upstream path = %q, want /v1/responses (a responses row must speak the responses wire on /v1/messages)", call.Path)
			}

			// 2. The tool output is a STRING function_call_output.output.
			outputs := dwResponsesToolOutput(t, call.Body)
			if len(outputs) != 1 {
				t.Fatalf("function_call_output items = %d, want 1:\n%s", len(outputs), string(call.Body))
			}
			s, ok := outputs[0].(string)
			if !ok {
				t.Fatalf("function_call_output.output = %#v, want a STRING", outputs[0])
			}
			if s != "tool result text" {
				t.Fatalf("function_call_output.output = %q, want %q", s, "tool result text")
			}

			// 3. The client got an ANTHROPIC-SHAPED response.
			out := rr.Body.String()
			for _, want := range []string{"event: message_start", "event: message_stop", "hello"} {
				if !strings.Contains(out, want) {
					t.Fatalf("client response is not Anthropic-shaped (missing %q):\n%s", want, out)
				}
			}
			if strings.Contains(out, "chat.completion.chunk") {
				t.Fatalf("client response leaked the chat-completions shape:\n%s", out)
			}
		})
	}
}

// TestDualWire_T7_AnthropicRoute_ChatRow_StaysOnChatWire — T7 (control).
//
// The control half of the ship gate: a chat row on /v1/messages keeps
// the chat-completions wire (the D4 seam must not flip a chat row). The
// same tool turn rides as a chat tool message with a STRING content.
func TestDualWire_T7_AnthropicRoute_ChatRow_StaysOnChatWire(t *testing.T) {
	srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, dwChatBody)
	})
	h := dwAnthropicHandler(t, srv.URL, dwRow{
		ID:            "dw-msg-chat-ctl",
		APIType:       models.APITypeChatCompletions,
		InternalModel: "glm-5.0",
		Creds:         []string{"dw-cred"},
	}, "opencode-go")

	rr := httptest.NewRecorder()
	h.HandleAnthropicMessages(rr, dwAnthropicRequest(t, dwToolResultBody("dw-msg-chat-ctl", `"tool result text"`), false))

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%q)", rr.Code, rr.Body.String())
	}
	call := rec.dwLast(t)
	if call.Path != "/v1/chat/completions" {
		t.Fatalf("upstream path = %q, want /v1/chat/completions (a chat row must not flip on /v1/messages)", call.Path)
	}
	got, ok := dwUpstreamToolContent(t, call.Body)
	if !ok {
		t.Fatalf("no tool-role message in the outbound body:\n%s", string(call.Body))
	}
	s, isString := got.(string)
	if !isString {
		t.Fatalf("tool message content = %#v, want a STRING", got)
	}
	if s != "tool result text" {
		t.Fatalf("tool message content = %q, want %q", s, "tool result text")
	}
}

// ---------------------------------------------------------------------------
// F3 — /v1/messages construction refusal (Phase 2 Task 4 acceptance)
// ---------------------------------------------------------------------------

// TestDualWire_F3_AnthropicRoute_MinimaxResponses_ConstructionRefusal —
// review finding F3.
//
// Phase 2 Task 4's acceptance, pinned on the /v1/messages route: a
// responses row on a minimax credential FAILS the request at provider
// construction. The factory (providers.NewProviderWithAPIType →
// wrapResponsesProvider) refuses the minimax family for the Responses
// wire, internal_handler.go returns the wrapped factory error BEFORE any
// upstream write, and the route surfaces it to the client as an
// Anthropic error envelope whose message carries the FACTORY's own
// wording (TranslateError passes the plain-text construction error
// through verbatim).
//
//  1. the request fails with the route's actual 502 status and an
//     Anthropic error envelope;
//  2. the envelope's message contains the factory's own refusal —
//     derived IN THE TEST by calling the factory, so the assertion
//     cannot drift from the production wording;
//  3. ZERO upstream calls (the load-bearing "no silent chat-wire
//     fallback" claim);
//  4. ZERO [API-TYPE] markers (the construction failure returns before
//     the marker — the plan's D6 cardinality rule);
//  5. a CONTROL: the same route with an opencode-go credential +
//     api_type=responses IS served — upstream hit on /v1/responses,
//     exactly one marker — so the refusal assertions above cannot pass
//     vacuously on a broken harness.
func TestDualWire_F3_AnthropicRoute_MinimaxResponses_ConstructionRefusal(t *testing.T) {
	// Derive the refusal wording from the factory itself: if the
	// factory's message ever changes, this assertion follows it.
	_, factoryErr := providers.NewProviderWithAPIType("minimax", "", "", models.APITypeResponses)
	if factoryErr == nil {
		t.Fatal("factory accepted minimax + responses; want the construction refusal")
	}
	wantWording := factoryErr.Error()

	t.Run("minimax refused", func(t *testing.T) {
		srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, dwResponsesBody)
		})
		logBuf := dwCaptureLog(t)
		h := dwAnthropicHandler(t, srv.URL, dwRow{
			ID:            "dw-msg-refusal",
			APIType:       models.APITypeResponses,
			InternalModel: "glm-5.0",
			Creds:         []string{"dw-cred"},
		}, "minimax")

		rr := httptest.NewRecorder()
		h.HandleAnthropicMessages(rr, dwAnthropicRequest(t, dwToolResultBody("dw-msg-refusal", `"tool result text"`), true))

		// 1. The request FAILS with the route's actual status: the
		// construction error is a plain wrapped error (no
		// *providers.ProviderError), so anthropicStoreUpstreamFailure
		// stores 502 and TranslateError emits an Anthropic envelope.
		if rr.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502 (body=%q)", rr.Code, rr.Body.String())
		}
		var envelope struct {
			Type  string `json:"type"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("client body is not an Anthropic error envelope: %q (%v)", rr.Body.String(), err)
		}
		if envelope.Type != "error" || envelope.Error.Type != "api_error" {
			t.Fatalf("envelope = %q, want type=error / error.type=api_error", rr.Body.String())
		}

		// 2. The failure text carries the FACTORY's own wording — the
		// %w wrap must preserve it verbatim through the route.
		if !strings.Contains(envelope.Error.Message, wantWording) {
			t.Fatalf("client error message = %q, want it to contain the factory refusal %q (status=%d)", envelope.Error.Message, wantWording, rr.Code)
		}

		// 3. ZERO upstream calls — no silent chat-wire fallback.
		if calls := rec.snapshot(); len(calls) != 0 {
			t.Fatalf("upstream calls = %d, want 0 (the attempt must die before any upstream write): %+v", len(calls), calls)
		}

		// 4. ZERO [API-TYPE] markers — the construction failure returns
		// before the marker (D6 cardinality rule).
		if markers := dwMarkers(logBuf); len(markers) != 0 {
			t.Fatalf("[API-TYPE] markers = %d, want 0 on a construction failure:\n%s", len(markers), logBuf.String())
		}
	})

	t.Run("opencode-go control", func(t *testing.T) {
		srv, rec := dwUpstream(t, func(w http.ResponseWriter, path string, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(path, "/responses") {
				fmt.Fprint(w, dwResponsesBody)
				return
			}
			fmt.Fprint(w, dwChatBody)
		})
		logBuf := dwCaptureLog(t)
		h := dwAnthropicHandler(t, srv.URL, dwRow{
			ID:            "dw-msg-ctl",
			APIType:       models.APITypeResponses,
			InternalModel: "glm-5.0",
			Creds:         []string{"dw-cred"},
		}, "opencode-go")

		rr := httptest.NewRecorder()
		h.HandleAnthropicMessages(rr, dwAnthropicRequest(t, dwToolResultBody("dw-msg-ctl", `"tool result text"`), true))

		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rr.Code, rr.Body.String())
		}
		calls := rec.snapshot()
		if len(calls) != 1 {
			t.Fatalf("upstream calls = %d, want exactly 1 (control harness sanity): %+v", len(calls), calls)
		}
		if calls[0].Path != "/v1/responses" {
			t.Fatalf("upstream path = %q, want /v1/responses", calls[0].Path)
		}
		if markers := dwMarkers(logBuf); len(markers) != 1 {
			t.Fatalf("[API-TYPE] markers = %d, want exactly 1 on a served attempt:\n%s", len(markers), logBuf.String())
		}
	})
}
