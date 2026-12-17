package toolcall

// toolcall-buffer-integrity — regression tests for the phantom-tool_call
// class behind MiniMax's `tool call result does not follow tool call
// (2013)` / `duplicate tool_call id:  (2013)`.
//
// THE CAPTURED SHAPE (2026-12-16 incident, message #150 of 155): the
// assistant message carried TWO tool_calls — a phantom with
// {"id":"", "name":"", "arguments":"475075"} and one real call. The
// phantom's arguments were an instance UUID split after 6 chars across
// two delta entries ("475075" + "-abc-123"): the first fragment is ITSELF
// valid JSON (a bare number), so the buffer declared the tool call
// COMPLETE on the fragment and emitted a truncated, id-less call. The
// client then declared 2 calls but paired only 1 result (its falsy-id
// pairing blind spot) and MiniMax rejected the follow-up turn with 2013.
//
// The captured payload of that specific turn was NOT available on disk
// (the prior diagnosis was read-only and left no artifact), so the
// fixtures below are a FAITHFUL REPLICA built from the described shape:
// same id-less phantom, same split UUID fragment, same 2-declared /
// 1-paired arity, same upstream rule set. The mock upstream below is
// LOCAL (httptest) — no provider is ever contacted.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ── verbatim upstream error texts (MiniMax) ─────────────────────────────

const (
	// miniMaxErrResultDoesNotFollow is MiniMax's verbatim 2013 text when
	// a tool result does not follow the tool call it belongs to.
	miniMaxErrResultDoesNotFollow = "tool call result does not follow tool call (2013)"

	// miniMaxErrDuplicateIDPrefix is MiniMax's verbatim 2013 text family
	// for a repeated tool_call id (the incident saw it with an EMPTY id:
	// "duplicate tool_call id:  (2013)").
	miniMaxErrDuplicateIDPrefix = "duplicate tool_call id: "
)

// ── helpers ──────────────────────────────────────────────────────────────

// emittedToolCall is one tool call as the client receives it on the wire.
type emittedToolCall struct {
	Index     int
	ID        string
	Name      string
	Arguments string
}

// collectEmittedToolCalls parses the buffer's emitted SSE chunks into the
// tool calls they carry.
func collectEmittedToolCalls(t *testing.T, chunks [][]byte) []emittedToolCall {
	t.Helper()
	var out []emittedToolCall
	for _, c := range chunks {
		s := strings.TrimSpace(string(c))
		s = strings.TrimPrefix(s, "data: ")
		if s == "" {
			continue
		}
		var obj map[string]interface{}
		if err := json.Unmarshal([]byte(s), &obj); err != nil {
			t.Fatalf("emitted chunk is not valid JSON: %v (%s)", err, s)
		}
		choices, _ := obj["choices"].([]interface{})
		for _, ch := range choices {
			chMap, _ := ch.(map[string]interface{})
			delta, _ := chMap["delta"].(map[string]interface{})
			tcs, _ := delta["tool_calls"].([]interface{})
			for _, tc := range tcs {
				tcMap, _ := tc.(map[string]interface{})
				e := emittedToolCall{}
				if v, ok := tcMap["index"].(float64); ok {
					e.Index = int(v)
				}
				if v, ok := tcMap["id"].(string); ok {
					e.ID = v
				}
				if fn, ok := tcMap["function"].(map[string]interface{}); ok {
					if v, ok := fn["name"].(string); ok {
						e.Name = v
					}
					if v, ok := fn["arguments"].(string); ok {
						e.Arguments = v
					}
				}
				out = append(out, e)
			}
		}
	}
	return out
}

// assertNoEmptyID fails when any emitted tool call carries an empty id.
func assertNoEmptyID(t *testing.T, calls []emittedToolCall, when string) {
	t.Helper()
	for _, c := range calls {
		if c.ID == "" {
			t.Errorf("%s: emitted a tool call with an EMPTY id (index=%d name=%q args=%q) — an unpairable call is the phantom-tool_call class behind MiniMax 2013", when, c.Index, c.Name, c.Arguments)
		}
	}
}

// simulateClientTurn models the receiving client on its NEXT turn: it
// echoes the assistant message with the tool calls it received and
// appends one tool result per PAIRED call.
//
// The pairing is the client's documented blind spot: a call whose id is
// FALSY is declared but never paired, so the declared-call count and the
// result count diverge — exactly the shape that produced MiniMax's 2013.
func simulateClientTurn(calls []emittedToolCall) map[string]interface{} {
	toolCalls := []interface{}{}
	for _, c := range calls {
		toolCalls = append(toolCalls, map[string]interface{}{
			"id":   c.ID,
			"type": "function",
			"function": map[string]interface{}{
				"name":      c.Name,
				"arguments": c.Arguments,
			},
		})
	}
	messages := []interface{}{
		map[string]interface{}{"role": "user", "content": "bind the instance"},
		map[string]interface{}{"role": "assistant", "content": nil, "tool_calls": toolCalls},
	}
	for _, c := range calls {
		if c.ID == "" {
			continue // falsy id — NOT paired (the blind spot)
		}
		messages = append(messages, map[string]interface{}{
			"role": "tool", "tool_call_id": c.ID, "content": "ok",
		})
	}
	return map[string]interface{}{"model": "minimax-m2", "messages": messages}
}

// ── the local MiniMax mock upstream ──────────────────────────────────────

// miniMaxMockUpstream is a LOCAL mock upstream that enforces MiniMax's
// tool-call pairing rules against the RAW request body (never a trace —
// a trace is a lossy projection: store.Message has no tool_call_id field
// and tool_calls[].index is dropped).
type miniMaxMockUpstream struct {
	server *httptest.Server
}

func newMiniMaxMockUpstream(t *testing.T) *miniMaxMockUpstream {
	t.Helper()
	m := &miniMaxMockUpstream{}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		code, msg := miniMaxValidateToolCallConversation(body)
		w.Header().Set("Content-Type", "application/json")
		if code != http.StatusOK {
			w.WriteHeader(code)
			fmt.Fprintf(w, `{"error":{"message":%q}}`, msg)
			return
		}
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	t.Cleanup(m.server.Close)
	return m
}

// post sends the conversation to the mock upstream and returns the HTTP
// status and the raw response body.
func (m *miniMaxMockUpstream) post(t *testing.T, body map[string]interface{}) (int, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal request body: %v", err)
	}
	resp, err := http.Post(m.server.URL+"/v1/chat/completions", "application/json", strings.NewReader(string(raw)))
	if err != nil {
		t.Fatalf("post to mock upstream: %v", err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

// miniMaxValidateToolCallConversation enforces MiniMax's tool-call rules
// on the RAW wire body:
//
//  1. PAIRING — every tool result must immediately follow (in order) a
//     declared tool call carrying the SAME id, and every declared call
//     must be satisfied before the next assistant turn
//     → `tool call result does not follow tool call (2013)`
//  2. IDS — every declared call must carry a non-empty id, and no id may
//     be declared twice (the empty id included)
//     → `duplicate tool_call id: <id> (2013)`
//
// A pairing violation is reported FIRST (it is the incident's headline
// error and it is fatal); an id violation is reported when no pairing
// violation fired. A declared call with an EMPTY id still occupies a
// pairing slot — the upstream saw it as a declared call, which is
// exactly why the result that follows it "does not follow" it.
func miniMaxValidateToolCallConversation(body []byte) (int, string) {
	var req struct {
		Messages []struct {
			Role       string `json:"role"`
			ToolCallID string `json:"tool_call_id"`
			ToolCalls  []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return http.StatusBadRequest, "invalid request body"
	}

	declared := map[string]bool{}
	var pending []string
	idViolation := ""

	for _, m := range req.Messages {
		switch m.Role {
		case "assistant":
			// Every declared call must be satisfied before the next turn.
			if len(pending) > 0 {
				return http.StatusBadRequest, miniMaxErrResultDoesNotFollow
			}
			for _, tc := range m.ToolCalls {
				if tc.ID == "" {
					if idViolation == "" {
						idViolation = miniMaxErrDuplicateIDPrefix + "  (2013)"
					}
				} else if declared[tc.ID] {
					if idViolation == "" {
						idViolation = miniMaxErrDuplicateIDPrefix + tc.ID + " (2013)"
					}
				} else {
					declared[tc.ID] = true
				}
				// A declared call occupies a pairing slot even when its
				// id is empty — the upstream declared it.
				pending = append(pending, tc.ID)
			}
		case "tool":
			if m.ToolCallID == "" {
				return http.StatusBadRequest, miniMaxErrResultDoesNotFollow
			}
			if len(pending) == 0 || pending[0] != m.ToolCallID {
				return http.StatusBadRequest, miniMaxErrResultDoesNotFollow
			}
			pending = pending[1:]
		}
	}
	if idViolation != "" {
		return http.StatusBadRequest, idViolation
	}
	if len(pending) > 0 {
		return http.StatusBadRequest, miniMaxErrResultDoesNotFollow
	}
	return http.StatusOK, ""
}

// ── the captured #150 delta stream (faithful replica) ────────────────────

// capturedDeltas is the replica of the captured #150 upstream stream:
//   - slot 0: the phantom — NO id, NO name, arguments split after 6
//     chars of an instance UUID ("475075" + "-abc-123")
//   - slot 1: the real call — id "call_x", name "finalize_house_gate",
//     a complete JSON object
var capturedDeltas = []string{
	`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"475075"}}]},"created":1774350279,"model":"minimax-m2","object":"chat.completion.chunk"}]}`,
	`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"-abc-123"}}]},"created":1774350279,"model":"minimax-m2","object":"chat.completion.chunk"}]}`,
	`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_x","type":"function","function":{"name":"finalize_house_gate","arguments":"{\"gate\":\"open\"}"}}]},"created":1774350279,"model":"minimax-m2","object":"chat.completion.chunk"}]}`,
}

// ── tests ────────────────────────────────────────────────────────────────

// TestToolCallBuffer_ScalarArgsFragmentIsNotComplete asserts that a
// JSON-VALID SCALAR argument fragment never declares a tool call
// complete: "475075" parses as a number, but it is a FRAGMENT of a
// longer value (an instance UUID split across two delta entries).
//
// Fails at base: the fragment is valid JSON, so the buffer declares the
// call complete and emits a TRUNCATED, id-less tool call.
func TestToolCallBuffer_ScalarArgsFragmentIsNotComplete(t *testing.T) {
	buffer := NewToolCallBuffer(1024*1024, "minimax-m2", "req-scalar")

	// Fragment 1 — the bare scalar. It must NOT complete the call.
	chunks := buffer.ProcessChunk([]byte(capturedDeltas[0]))
	if len(chunks) != 0 {
		calls := collectEmittedToolCalls(t, chunks)
		t.Errorf("a bare-scalar argument fragment must not declare the tool call complete; got %d emitted call(s) %+v", len(calls), calls)
	}
	assertNoEmptyID(t, collectEmittedToolCalls(t, chunks), "after the scalar fragment")

	// Fragment 2 — the rest of the UUID. The accumulated arguments
	// ("475075-abc-123") are not valid JSON either, so nothing is
	// emitted yet.
	chunks = buffer.ProcessChunk([]byte(capturedDeltas[1]))
	if len(chunks) != 0 {
		calls := collectEmittedToolCalls(t, chunks)
		t.Errorf("an incomplete argument set must not be emitted; got %d emitted call(s) %+v", len(calls), calls)
	}

	// Fragment 3 — the real call: complete, id'd, and emitted intact.
	chunks = buffer.ProcessChunk([]byte(capturedDeltas[2]))
	calls := collectEmittedToolCalls(t, chunks)
	if len(calls) != 1 {
		t.Fatalf("expected exactly 1 emitted tool call (the real one), got %d: %+v", len(calls), calls)
	}
	if calls[0].ID != "call_x" {
		t.Errorf("expected the real call id %q, got %q", "call_x", calls[0].ID)
	}
	if calls[0].Name != "finalize_house_gate" {
		t.Errorf("expected the real call name %q, got %q", "finalize_house_gate", calls[0].Name)
	}
	if calls[0].Arguments != `{"gate":"open"}` {
		t.Errorf("expected the real call arguments %q, got %q", `{"gate":"open"}`, calls[0].Arguments)
	}
	assertNoEmptyID(t, calls, "after the real call")

	// Flush — the id-less slot must never surface, and the head-truncated
	// fragment ("475075") must never appear as a complete argument set.
	flushed := buffer.Flush()
	flushCalls := collectEmittedToolCalls(t, flushed)
	assertNoEmptyID(t, flushCalls, "after flush")
	for _, c := range flushCalls {
		if c.Arguments == "475075" {
			t.Errorf("flush emitted the HEAD-TRUNCATED fragment %q as a tool call argument", c.Arguments)
		}
	}
}

// TestToolCallBuffer_ScalarFragmentWithID_NeverMarkedEmitted — C1
// (review fix iteration 2): Guard 1 is the ONLY guard that protects a
// scalar argument fragment CARRYING an id. Every other Guard-1 test
// asserts on emitted chunks, which Guard 2 also suppresses, so no test
// could distinguish "not complete" from "complete but dropped" —
// reverting Guard 1 alone left the package GREEN.
//
// This subtest therefore reads the BUFFER STATE (builders[0].hasEmitted
// under the buffer's lock), so it detects the premature completion even
// when the emission itself would be suppressed downstream:
//
//   - Guard 1 in place: the scalar fragment completes nothing → 0 chunks,
//     hasEmitted == false; the full accumulated arguments are emitted
//     exactly once at Flush, under the id.
//   - Guard 1 reverted: the fragment IS complete → 1 chunk emitted
//     immediately with the TRUNCATED arguments ("475075") under a VALID
//     id (call_z) → hasEmitted == true → both assertions go red.
func TestToolCallBuffer_ScalarFragmentWithID_NeverMarkedEmitted(t *testing.T) {
	buffer := NewToolCallBuffer(1024*1024, "minimax-m2", "req-scalar-state")

	// A slot WITH an id and a name whose first argument fragment is a
	// JSON-valid scalar.
	chunks := buffer.ProcessChunk([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_z","type":"function","function":{"name":"n","arguments":"475075"}}]}}]}`))
	if calls := collectEmittedToolCalls(t, chunks); len(calls) != 0 {
		t.Errorf("a JSON-valid scalar fragment must not complete a tool call; got %d emitted call(s) %+v", len(calls), calls)
	}
	buffer.mu.Lock()
	builder, exists := buffer.builders[0]
	hasEmitted := false
	if exists {
		hasEmitted = builder.hasEmitted
	}
	buffer.mu.Unlock()
	if !exists {
		t.Fatal("the slot must still exist after the scalar fragment")
	}
	if hasEmitted {
		t.Errorf("builders[0].hasEmitted = true — the scalar fragment was treated as COMPLETE (Guard 1 reverted): the truncated arguments would be emitted under a valid id")
	}

	// The remaining fragment arrives; still nothing to emit.
	chunks = buffer.ProcessChunk([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"-abc-123"}}]}}]}`))
	if calls := collectEmittedToolCalls(t, chunks); len(calls) != 0 {
		t.Errorf("an incomplete argument set must not be emitted; got %d emitted call(s) %+v", len(calls), calls)
	}

	// Flush: the FULL, un-truncated accumulation is emitted EXACTLY ONCE,
	// under the id — never the head-only "475075".
	flushed := buffer.Flush()
	flushCalls := collectEmittedToolCalls(t, flushed)
	if len(flushCalls) != 1 {
		t.Fatalf("expected exactly 1 emitted tool call at flush, got %d: %+v", len(flushCalls), flushCalls)
	}
	if flushCalls[0].ID != "call_z" {
		t.Errorf("expected the emitted call id %q, got %q", "call_z", flushCalls[0].ID)
	}
	if flushCalls[0].Arguments != "475075-abc-123" {
		t.Errorf("expected the FULL accumulated arguments %q (never the head-truncated %q), got %q", "475075-abc-123", "475075", flushCalls[0].Arguments)
	}
}

// TestToolCallBuffer_ArgsBeforeID_NotLost — O-1 (review fix iteration 2):
// an args-before-id stream used to lose a REAL call. The arguments
// completed first, the emission was dropped by the empty-id guard, and
// the slot was marked hasEmitted — so when the id arrived later it could
// never surface anything. The id-less slot must WAIT for its id and emit
// exactly once AFTER the id arrives.
//
// Mutation-proven: removing the `builder.ID == ""` early-return from
// isCompleteLocked turns the second assertion red (the call is emitted
// and dropped before its id exists, then never emitted again).
func TestToolCallBuffer_ArgsBeforeID_NotLost(t *testing.T) {
	buffer := NewToolCallBuffer(1024*1024, "minimax-m2", "req-args-before-id")

	// Delta 1: COMPLETE arguments, NO id yet.
	chunks := buffer.ProcessChunk([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"type":"function","function":{"name":"bind","arguments":"{}"}}]}}]}`))
	if calls := collectEmittedToolCalls(t, chunks); len(calls) != 0 {
		t.Errorf("an id-less slot must wait for its id, not emit-then-drop; got %d emitted call(s) %+v", len(calls), calls)
	}

	// Delta 2: the id arrives.
	chunks = buffer.ProcessChunk([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_z","type":"function"}]}}]}`))
	calls := collectEmittedToolCalls(t, chunks)
	if len(calls) != 1 {
		t.Fatalf("expected the call to be emitted EXACTLY ONCE after its id arrives, got %d emitted call(s): %+v", len(calls), calls)
	}
	if calls[0].ID != "call_z" {
		t.Errorf("expected the emitted call id %q, got %q", "call_z", calls[0].ID)
	}
	if calls[0].Name != "bind" {
		t.Errorf("expected the emitted call name %q, got %q", "bind", calls[0].Name)
	}
	if calls[0].Arguments != "{}" {
		t.Errorf("expected the emitted call arguments %q, got %q", "{}", calls[0].Arguments)
	}

	// Nothing is left for Flush — the call was already delivered.
	flushed := buffer.Flush()
	flushedCalls := collectEmittedToolCalls(t, flushed)
	if len(flushedCalls) != 0 {
		t.Errorf("the call was already emitted; Flush must not re-emit it: %+v", flushedCalls)
	}
}

// TestToolCallBuffer_NeverEmitsEmptyID asserts the empty-id invariant on
// BOTH emission paths (the streaming path and the flush path): a tool
// call whose id is empty is never emitted.
//
// Fails at base: the slot is emitted with "id":"".
func TestToolCallBuffer_NeverEmitsEmptyID(t *testing.T) {
	t.Run("streaming path", func(t *testing.T) {
		buffer := NewToolCallBuffer(1024*1024, "minimax-m2", "req-empty-id")

		// A complete, dispatchable-looking argument set — but the slot
		// never receives an id, so the call is unpairable.
		chunks := buffer.ProcessChunk([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"type":"function","function":{"name":"bind","arguments":"{\"id\":\"x\"}"}}]}}]}`))
		calls := collectEmittedToolCalls(t, chunks)
		if len(calls) != 0 {
			t.Errorf("expected NO emitted tool call for an id-less slot, got %d: %+v", len(calls), calls)
		}
		assertNoEmptyID(t, calls, "streaming path")
	})

	t.Run("flush path", func(t *testing.T) {
		buffer := NewToolCallBuffer(1024*1024, "minimax-m2", "req-empty-id-flush")

		// An id-less slot whose arguments never complete.
		buffer.ProcessChunk([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"bind","arguments":"{\"id\":"}}]}}]}`))
		flushed := buffer.Flush()
		calls := collectEmittedToolCalls(t, flushed)
		if len(calls) != 0 {
			t.Errorf("expected NO flushed tool call for an id-less slot, got %d: %+v", len(calls), calls)
		}
		assertNoEmptyID(t, calls, "flush path")
	})

	t.Run("explicitly empty id", func(t *testing.T) {
		buffer := NewToolCallBuffer(1024*1024, "minimax-m2", "req-empty-id-explicit")

		chunks := buffer.ProcessChunk([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"","type":"function","function":{"name":"bind","arguments":"{}"}}]}}]}`))
		calls := collectEmittedToolCalls(t, chunks)
		if len(calls) != 0 {
			t.Errorf("expected NO emitted tool call for an explicitly empty id, got %d: %+v", len(calls), calls)
		}
		assertNoEmptyID(t, calls, "explicitly empty id")
	})

	// O-1 keeps an id-less slot from completing during streaming, so the
	// ONE streaming route that still emits an id-less builder is the
	// buffer-overflow reset: it emits the accumulated head REGARDLESS of
	// completeness and then rebuilds the slot (losing the id with it).
	// This subtest keeps Guard 2 mutation-covered on that route — with
	// Guard 2 reverted the overflow emission lands on the wire as
	// "id":"" (and so does the post-reset remainder at Flush).
	t.Run("overflow path", func(t *testing.T) {
		buffer := NewToolCallBuffer(15, "minimax-m2", "req-empty-id-overflow")

		// An id-less slot whose accumulated arguments overflow the limit
		// (9 + 8 = 17 bytes > 15).
		buffer.ProcessChunk([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"type":"function","function":{"name":"get_weather","arguments":"{\"city\":\""}}]}}]}`))
		chunks := buffer.ProcessChunk([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"Paris\"}"}}]}}]}`))
		calls := collectEmittedToolCalls(t, chunks)
		if len(calls) != 0 {
			t.Errorf("expected NO emitted tool call for an id-less slot on the overflow path, got %d: %+v", len(calls), calls)
		}
		assertNoEmptyID(t, calls, "overflow path")

		flushed := buffer.Flush()
		flushCalls := collectEmittedToolCalls(t, flushed)
		if len(flushCalls) != 0 {
			t.Errorf("expected NO flushed tool call for the id-less overflow remainder, got %d: %+v", len(flushCalls), flushCalls)
		}
		assertNoEmptyID(t, flushCalls, "overflow path flush")
	})
}

// TestToolCallBuffer_MiniMax2013Replay is the end-to-end proof: the
// captured #150 delta stream is replayed through the buffer, the client
// turns the emitted calls into its next-turn conversation, and that
// conversation is POSTed to a LOCAL mock upstream enforcing MiniMax's
// tool-call rules on the raw wire body.
//
// At base: the phantom is emitted, the client declares 2 calls but pairs
// 1 result, and the mock upstream rejects the turn with
// `tool call result does not follow tool call (2013)`.
// At the fix: only the real call is emitted, the client declares 1 call
// and pairs 1 result, and the mock upstream accepts the turn.
func TestToolCallBuffer_MiniMax2013Replay(t *testing.T) {
	buffer := NewToolCallBuffer(1024*1024, "minimax-m2", "req-replay")

	var emitted [][]byte
	for _, d := range capturedDeltas {
		emitted = append(emitted, buffer.ProcessChunk([]byte(d))...)
	}
	emitted = append(emitted, buffer.Flush()...)

	calls := collectEmittedToolCalls(t, emitted)
	assertNoEmptyID(t, calls, "replay")

	mock := newMiniMaxMockUpstream(t)
	turn := simulateClientTurn(calls)

	status, body := mock.post(t, turn)
	if status != http.StatusOK {
		t.Fatalf("mock upstream rejected the replayed turn: HTTP %d body=%s", status, body)
	}
}

// TestToolCallBuffer_MiniMax2013DuplicateIDReplay reproduces the second
// verbatim 2013 of the same incident — `duplicate tool_call id:  (2013)`
// with an EMPTY id — by replaying a conversation whose assistant message
// declares the phantom twice.
//
// It pins the mock's duplicate-id rule (the upstream-side half of the
// family) independently of the buffer's own invariant.
func TestToolCallBuffer_MiniMax2013DuplicateIDReplay(t *testing.T) {
	mock := newMiniMaxMockUpstream(t)

	phantom := map[string]interface{}{
		"id":   "",
		"type": "function",
		"function": map[string]interface{}{
			"name":      "",
			"arguments": "475075",
		},
	}
	turn := map[string]interface{}{
		"model": "minimax-m2",
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "bind the instance"},
			map[string]interface{}{"role": "assistant", "content": nil, "tool_calls": []interface{}{phantom, phantom}},
		},
	}

	status, body := mock.post(t, turn)
	if status != http.StatusBadRequest {
		t.Fatalf("expected the mock upstream to reject the duplicate empty id, got HTTP %d body=%s", status, body)
	}
	if !strings.Contains(body, "duplicate tool_call id:") || !strings.Contains(body, "2013") {
		t.Errorf("expected the verbatim MiniMax duplicate-id error, got body=%s", body)
	}
}
