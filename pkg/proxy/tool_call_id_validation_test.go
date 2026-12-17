package proxy

// toolcall-buffer-integrity — the request-side tests.
//
// The proxy must not forward a conversation whose tool-call ids cannot
// be paired: the upstream answers `tool call result does not follow tool
// call (2013)` / `duplicate tool_call id:  (2013)` and the client's turn
// dies. The proxy knows the conversation is broken BEFORE any upstream is
// contacted, so it rejects it locally with a 400 (the existing
// invalid_request_error envelope).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

// ── the validator ────────────────────────────────────────────────────────

func TestValidateToolCallIDs(t *testing.T) {
	cases := []struct {
		name     string
		messages []interface{}
		wantErr  bool
	}{
		{
			name: "well-formed conversation",
			messages: []interface{}{
				map[string]interface{}{"role": "user", "content": "hi"},
				map[string]interface{}{"role": "assistant", "tool_calls": []interface{}{
					map[string]interface{}{"id": "call_1", "type": "function"},
				}},
				map[string]interface{}{"role": "tool", "tool_call_id": "call_1", "content": "ok"},
			},
			wantErr: false,
		},
		{
			name: "tool result with an EMPTY tool_call_id",
			messages: []interface{}{
				map[string]interface{}{"role": "tool", "tool_call_id": "", "content": "ok"},
			},
			wantErr: true,
		},
		{
			name: "tool result with NO tool_call_id",
			messages: []interface{}{
				map[string]interface{}{"role": "tool", "content": "ok"},
			},
			wantErr: true,
		},
		{
			name: "tool result with a non-string tool_call_id",
			messages: []interface{}{
				map[string]interface{}{"role": "tool", "tool_call_id": 42, "content": "ok"},
			},
			wantErr: true,
		},
		{
			name: "declared tool call with an EMPTY id (the phantom fingerprint)",
			messages: []interface{}{
				map[string]interface{}{"role": "assistant", "tool_calls": []interface{}{
					map[string]interface{}{"id": "", "type": "function"},
					map[string]interface{}{"id": "call_1", "type": "function"},
				}},
			},
			wantErr: true,
		},
		{
			// Review fix O-5: a non-string id must NOT fail open — the
			// hydration type-asserts it to a string, so it reaches the
			// upstream as "id":"" (providers.ToolCall.ID has no omitempty).
			name: "declared tool call with a NON-STRING id (42)",
			messages: []interface{}{
				map[string]interface{}{"role": "assistant", "tool_calls": []interface{}{
					map[string]interface{}{"id": 42, "type": "function"},
				}},
			},
			wantErr: true,
		},
		{
			name: "declared tool call with a NULL id",
			messages: []interface{}{
				map[string]interface{}{"role": "assistant", "tool_calls": []interface{}{
					map[string]interface{}{"id": nil, "type": "function"},
				}},
			},
			wantErr: true,
		},
		{
			name: "declared tool call with an OBJECT id",
			messages: []interface{}{
				map[string]interface{}{"role": "assistant", "tool_calls": []interface{}{
					map[string]interface{}{"id": map[string]interface{}{"k": "v"}, "type": "function"},
				}},
			},
			wantErr: true,
		},
		{
			name: "declared tool call with a BOOLEAN id",
			messages: []interface{}{
				map[string]interface{}{"role": "assistant", "tool_calls": []interface{}{
					map[string]interface{}{"id": true, "type": "function"},
				}},
			},
			wantErr: true,
		},
		{
			name: "declared tool call with NO id key is left alone",
			messages: []interface{}{
				map[string]interface{}{"role": "assistant", "tool_calls": []interface{}{
					map[string]interface{}{"type": "function"},
				}},
			},
			wantErr: false,
		},
		{
			name: "a non-tool message with an empty tool_call_id is left alone",
			messages: []interface{}{
				map[string]interface{}{"role": "user", "content": "hi", "tool_call_id": ""},
			},
			wantErr: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateToolCallIDs(tc.messages)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected a validation error, got nil")
				}
				if !errors.Is(err, ErrInvalidToolCallID) {
					t.Errorf("expected the ErrInvalidToolCallID sentinel, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected no validation error, got %v", err)
			}
		})
	}
}

// TestValidateToolCallIDs_MessageWording pins the DEFECT DESCRIPTION: the
// client-visible message is what the sibling ensemble lane repairs
// poisoned histories from, so a NON-STRING id must never be reported as
// "empty" (and the location must name the role/index/field).
func TestValidateToolCallIDs_MessageWording(t *testing.T) {
	t.Run("tool role, non-string id", func(t *testing.T) {
		err := validateToolCallIDs([]interface{}{map[string]interface{}{"role": "tool", "tool_call_id": 42}})
		if err == nil {
			t.Fatal("expected an error")
		}
		if strings.Contains(err.Error(), "EMPTY tool_call_id") {
			t.Errorf("a NON-STRING tool_call_id must not be reported as EMPTY: %s", err)
		}
		// The type is named as the CALLER'S value type — the wire path
		// (JSON) yields float64, a Go-built map yields int; the
		// coordinator-level test pins the wire types.
		if want := fmt.Sprintf("got %T", 42); !strings.Contains(err.Error(), want) {
			t.Errorf("the message must name the actual value type (%q), got: %s", want, err)
		}
		if !strings.Contains(err.Error(), "messages[0]") || !strings.Contains(err.Error(), "role='tool'") {
			t.Errorf("the message must pinpoint the role and the message index, got: %s", err)
		}
		t.Logf("CLIENT-VISIBLE 400 MESSAGE (tool-role arm, non-string id): %s", err)
	})

	t.Run("tool role, missing id", func(t *testing.T) {
		err := validateToolCallIDs([]interface{}{map[string]interface{}{"role": "tool", "content": "ok"}})
		if err == nil {
			t.Fatal("expected an error")
		}
		if !strings.Contains(err.Error(), "NO tool_call_id") || !strings.Contains(err.Error(), "messages[0]") {
			t.Errorf("the message must distinguish a MISSING id and pinpoint the index, got: %s", err)
		}
	})
}

// ── the converter (the detection point) ──────────────────────────────────

func TestConvertToProviderRequest_RejectsUnpairableToolCallID(t *testing.T) {
	cases := []struct {
		name string
		body map[string]interface{}
	}{
		{
			name: "tool result with an empty tool_call_id",
			body: map[string]interface{}{
				"model": "glm-5",
				"messages": []interface{}{
					map[string]interface{}{"role": "user", "content": "hi"},
					map[string]interface{}{"role": "tool", "tool_call_id": "", "content": "ok"},
				},
			},
		},
		{
			name: "declared tool call with an empty id",
			body: map[string]interface{}{
				"model": "glm-5",
				"messages": []interface{}{
					map[string]interface{}{"role": "assistant", "tool_calls": []interface{}{
						map[string]interface{}{"id": "", "type": "function"},
					}},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := convertToProviderRequest(tc.body, "glm-5")
			if err == nil {
				t.Fatalf("expected the converter to reject the request, got a request: %+v", req)
			}
			if !errors.Is(err, ErrInvalidToolCallID) {
				t.Errorf("expected the ErrInvalidToolCallID sentinel, got %v", err)
			}
			if req != nil {
				t.Errorf("expected a nil request on rejection, got %+v", req)
			}
		})
	}
}

// TestConvertToProviderRequest_EmptyToolCallIDIsExplicitNotDropped pins
// the wire shape: an id the client sent as "" must reach the outbound
// body EXPLICITLY (never silently dropped), while an absent key stays
// absent.
//
// The RACE lane's converter REJECTS the empty id (hard validation), so
// the hydration guarantee is proven on the sibling converter (the
// internal lane), which hydrates the same providers.ChatMessage field.
func TestConvertToProviderRequest_EmptyToolCallIDIsExplicitNotDropped(t *testing.T) {
	body := map[string]interface{}{
		"model": "glm-5",
		"messages": []interface{}{
			map[string]interface{}{"role": "tool", "tool_call_id": "", "content": "ok"},
		},
	}
	// The converter REJECTS the empty id (hard validation) — the
	// explicit-wire guarantee is proven on the hydration layer below,
	// which is what the validator sits in front of.
	if _, err := convertToProviderRequest(body, "glm-5"); err == nil {
		t.Fatal("expected the converter to reject the empty tool_call_id")
	}

	// The hydration keeps the empty id EXPLICIT (present, not dropped)
	// and keeps an absent key absent.
	h := &InternalHandler{}
	hydrated, err := h.convertRequest(body)
	if err != nil {
		t.Fatalf("convertRequest: %v", err)
	}
	if len(hydrated.Messages) != 1 {
		t.Fatalf("expected 1 hydrated message, got %d", len(hydrated.Messages))
	}
	if hydrated.Messages[0].ToolCallID == nil {
		t.Fatal("an explicitly empty tool_call_id must stay present, not be dropped")
	}
	if *hydrated.Messages[0].ToolCallID != "" {
		t.Errorf("expected an explicitly empty tool_call_id, got %q", *hydrated.Messages[0].ToolCallID)
	}

	absentBody := map[string]interface{}{
		"model": "glm-5",
		"messages": []interface{}{
			map[string]interface{}{"role": "tool", "content": "ok"},
		},
	}
	absent, err := h.convertRequest(absentBody)
	if err != nil {
		t.Fatalf("convertRequest: %v", err)
	}
	if absent.Messages[0].ToolCallID != nil {
		t.Errorf("an absent tool_call_id must stay absent, got %q", *absent.Messages[0].ToolCallID)
	}
}

// ── the end-to-end 400 ───────────────────────────────────────────────────

// TestRaceCoordinator_UnpairableToolCallID_Returns400 proves the whole
// request-side chain: the race coordinator runs the attempt, the request
// is rejected locally with a 400 + invalid_request_error (the proxy's
// existing client-attributable envelope), and NO upstream is contacted
// (no tokens burned on a request that cannot succeed).
func TestRaceCoordinator_UnpairableToolCallID_Returns400(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	t.Cleanup(srv.Close)

	cfg := newTestConfigSnapshot("glm-agentic")
	cfg.ModelsConfig = &mockModelsConfig{
		models: []models.ModelConfig{{
			ID:            "glm-agentic",
			Name:          "glm-agentic",
			Enabled:       true,
			Internal:      true,
			Credentials:   models.TestRefs("openai-cred"),
			InternalModel: "glm-5",
		}},
		credentials: []models.CredentialConfig{{
			ID:       "openai-cred",
			Provider: "openai",
			APIKey:   "test-key",
			BaseURL:  srv.URL,
		}},
	}
	cfg.StreamDeadline = 5 * time.Second
	cfg.MaxGenerationTime = 10 * time.Second
	cfg.RaceParallelOnIdle = true

	// The incident shape: the assistant declared a tool call and the
	// tool result carries an EMPTY tool_call_id (the id the proxy used
	// to drop silently).
	body := []byte(`{"model":"glm-agentic","stream":false,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"","content":"ok"}]}`)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)

	coord, err := newRaceCoordinatorWithEvents(
		ctx, cfg, newTestRequest(), body,
		[]string{"glm-agentic"},
		nil, // bus
		"req-test-toolcall-id-400",
		false, // interleaved
		nil,   // engine
		"conv-key-toolcall-id-400",
		true, // liveFirstByteGate
		nil,
	)
	if err != nil {
		t.Fatalf("newRaceCoordinatorWithEvents: %v", err)
	}
	coord.Start()

	if winner := coord.WaitForWinner(); winner != nil {
		t.Fatalf("expected NO winner (the request must be rejected locally), got model=%s", winner.modelID)
	}
	// Wait for the all-failed resolution so GetFinalErrorInfo sees the
	// finished attempt.
	select {
	case <-coord.done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the race coordinator to finish")
	}

	errInfo := coord.GetFinalErrorInfo()
	if errInfo.HTTPStatus != http.StatusBadRequest {
		t.Errorf("HTTP status = %d, want %d (the unpairable tool id is client-attributable)", errInfo.HTTPStatus, http.StatusBadRequest)
	}
	if errInfo.ErrorType != models.ErrorTypeInvalidRequest {
		t.Errorf("error type = %q, want %q", errInfo.ErrorType, models.ErrorTypeInvalidRequest)
	}
	if !strings.Contains(errInfo.Message, "tool_call_id") {
		t.Errorf("the error message must name the offending field, got: %s", errInfo.Message)
	}
	// The client-visible string verbatim — the sibling ensemble lane
	// repairs poisoned histories from it, so the location must survive
	// intact (no truncation cuts the messages[N] pointer).
	t.Logf("CLIENT-VISIBLE 400 MESSAGE (tool-role arm): %s", errInfo.Message)
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Errorf("upstream hit count = %d, want 0 (a locally-rejected request must not reach an upstream)", got)
	}
}

// TestRaceCoordinator_NonStringToolCallID_Returns400 — review fix O-5.
//
// A tool_calls[].id that is PRESENT but NOT A STRING (`42`, `null`, `{}`)
// used to fail open: the hydration type-asserts the id to a string, so it
// reached the wire as `"id":""` (providers.ToolCall.ID carries `json:"id"`
// WITHOUT omitempty) — the phantom shape, upstream. It must be rejected
// locally with the same 400 and the same zero upstream contact.
func TestRaceCoordinator_NonStringToolCallID_Returns400(t *testing.T) {
	cases := []struct {
		name  string
		rawID string
	}{
		{name: "numeric id", rawID: "42"},
		{name: "null id", rawID: "null"},
		{name: "object id", rawID: `{"k":"v"}`},
		{name: "boolean id", rawID: "true"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&hits, 1)
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
			}))
			t.Cleanup(srv.Close)

			cfg := newTestConfigSnapshot("glm-agentic")
			cfg.ModelsConfig = &mockModelsConfig{
				models: []models.ModelConfig{{
					ID:            "glm-agentic",
					Name:          "glm-agentic",
					Enabled:       true,
					Internal:      true,
					Credentials:   models.TestRefs("openai-cred"),
					InternalModel: "glm-5",
				}},
				credentials: []models.CredentialConfig{{
					ID:       "openai-cred",
					Provider: "openai",
					APIKey:   "test-key",
					BaseURL:  srv.URL,
				}},
			}
			cfg.StreamDeadline = 5 * time.Second
			cfg.MaxGenerationTime = 10 * time.Second
			cfg.RaceParallelOnIdle = true

			body := fmt.Sprintf(`{"model":"glm-agentic","stream":false,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"","tool_calls":[{"id":%s,"type":"function","function":{"name":"f","arguments":"{}"}}]}]}`, tc.rawID)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			t.Cleanup(cancel)

			coord, err := newRaceCoordinatorWithEvents(
				ctx, cfg, newTestRequest(), []byte(body),
				[]string{"glm-agentic"},
				nil,                                  // bus
				"req-test-toolcall-nonstring", false, // interleaved
				nil, // engine
				"conv-key-toolcall-nonstring",
				true, // liveFirstByteGate
				nil,
			)
			if err != nil {
				t.Fatalf("newRaceCoordinatorWithEvents: %v", err)
			}
			coord.Start()

			if winner := coord.WaitForWinner(); winner != nil {
				t.Fatalf("expected NO winner (a non-string tool id must be rejected locally), got model=%s", winner.modelID)
			}
			select {
			case <-coord.done:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for the race coordinator to finish")
			}

			errInfo := coord.GetFinalErrorInfo()
			if errInfo.HTTPStatus != http.StatusBadRequest {
				t.Errorf("HTTP status = %d, want %d", errInfo.HTTPStatus, http.StatusBadRequest)
			}
			if errInfo.ErrorType != models.ErrorTypeInvalidRequest {
				t.Errorf("error type = %q, want %q", errInfo.ErrorType, models.ErrorTypeInvalidRequest)
			}
			if !strings.Contains(errInfo.Message, "tool call id") {
				t.Errorf("the error message must name the offending field, got: %s", errInfo.Message)
			}
			// The client-visible string verbatim for THIS id shape — the
			// message must describe what was actually sent (42/null/{}/true),
			// never a generic "empty".
			t.Logf("CLIENT-VISIBLE 400 MESSAGE (assistant arm, id=%s): %s", tc.rawID, errInfo.Message)
			// The location pointer is what the sibling ensemble lane
			// repairs poisoned histories from: it must name the ROLE and
			// the FIELD. Pin it here so it cannot silently regress.
			if !strings.Contains(errInfo.Message, "assistant") {
				t.Errorf("the assistant-arm 400 must name the role, got: %s", errInfo.Message)
			}
			if !strings.Contains(errInfo.Message, "tool_calls[") {
				t.Errorf("the assistant-arm 400 must name the indexed field, got: %s", errInfo.Message)
			}
			if got := atomic.LoadInt32(&hits); got != 0 {
				t.Errorf("upstream hit count = %d, want 0", got)
			}
		})
	}
}
