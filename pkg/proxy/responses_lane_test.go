package proxy

// responses_lane_test.go — responses-api-adapter / wi-ac82df5d
// (T1.18a / W2 — the client-visible lane harness, AC-LANE-1).
//
// These tests drive the REAL providers.ResponsesProvider through the api_type
// construction seam (newProviderClientWithAPIType) against httptest Responses
// fixtures, exercising the client-visible /v1/chat/completions contract:
//   - the CC shape the client sees for non-stream and stream responses;
//   - two-turn tool loops (stream + non-stream);
//   - clean error surfacing (429) and 5xx advance semantics;
//   - the B3 tool_choice gate end-to-end;
//   - the GAP-1 role-first rendering on reasoning-first / tool-first streams;
//   - the terminal usage-details carrier and its CC zero-leakage twin;
//   - the typed in-stream error preservation (touch #4);
//   - the structural four-touch budget (AC-TOUCH-1).
//
// Seam-test discipline (S13): NO t.Parallel(); cleanup restores; the CC-lane
// twins pin pre-change bytes for a chat_completions model.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
)

// ---------------------------------------------------------------------------
// httptest fixtures
// ---------------------------------------------------------------------------

// laneCapture records the last outbound /responses request body.
type laneCapture struct {
	body []byte
}

// laneServer starts an httptest server that answers the Responses wire from
// the supplied handler, and returns the server plus a body capture.
func laneServer(t *testing.T, handler func(w http.ResponseWriter, body []byte)) (*httptest.Server, *laneCapture) {
	t.Helper()
	cap := &laneCapture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := make([]byte, 0, 4096)
		buf := make([]byte, 4096)
		for {
			n, err := r.Body.Read(buf)
			if n > 0 {
				raw = append(raw, buf[:n]...)
			}
			if err != nil {
				break
			}
		}
		cap.body = raw
		handler(w, raw)
	}))
	t.Cleanup(srv.Close)
	return srv, cap
}

// writeSSE writes a sequence of data: frames and flushes.
func writeSSE(w http.ResponseWriter, frames ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)
	for _, f := range frames {
		fmt.Fprintf(w, "data: %s\n\n", f)
		if fl != nil {
			fl.Flush()
		}
	}
}

// responsesTextJSON is a completed Responses body carrying one output_text.
func responsesTextJSON(text string) string {
	return fmt.Sprintf(`{"id":"resp_1","object":"response","created_at":1700000000,"model":"glm-4-flash","status":"completed",`+
		`"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}],`+
		`"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`, text)
}

// runLane drives executeInternalRequest against a lane server.
func runLane(t *testing.T, srv *httptest.Server, apiType string, stream bool, body []byte) (*upstreamRequest, error) {
	t.Helper()
	cfg := seamConfig("lane-model", apiType, srv.URL+"/v1")
	req := newUpstreamRequest(1, modelTypeSecond, "lane-model", 8*1024*1024)
	req.SetUseSecondaryUpstream(true)
	return req, executeInternalRequest(context.Background(), cfg, body, req, false)
}

// sseObjects parses the buffered CC SSE into JSON objects (skipping [DONE]).
func sseObjects(raw []byte) []map[string]interface{} {
	var out []map[string]interface{}
	for _, line := range strings.Split(string(raw), "\n") {
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var m map[string]interface{}
		if json.Unmarshal([]byte(payload), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

// firstChunkDeltaRole returns the delta.role of the FIRST buffered CC chunk
// ("" when the first chunk carries no role key).
func firstChunkDeltaRole(raw []byte) (string, bool) {
	objs := sseObjects(raw)
	if len(objs) == 0 {
		return "", false
	}
	choices, _ := objs[0]["choices"].([]interface{})
	if len(choices) == 0 {
		return "", false
	}
	ch, _ := choices[0].(map[string]interface{})
	delta, _ := ch["delta"].(map[string]interface{})
	role, _ := delta["role"].(string)
	return role, true
}

// ---------------------------------------------------------------------------
// Named lane tests
// ---------------------------------------------------------------------------

// TestResponsesLane_NonStream_ClientSeesCCShape — a completed Responses body
// renders to the CC non-stream shape (object chat.completion, one choice, the
// text).
func TestResponsesLane_NonStream_ClientSeesCCShape(t *testing.T) {
	srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, responsesTextJSON("Hello from responses"))
	})
	req, err := runLane(t, srv, models.APITypeResponses, false, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`))
	if err != nil {
		t.Fatalf("executeInternalRequest: %v", err)
	}
	var cc providers.ChatCompletionResponse
	if err := json.Unmarshal(req.buffer.GetAllRawBytes(), &cc); err != nil {
		t.Fatalf("unmarshal CC response: %v\n%s", err, req.buffer.GetAllRawBytes())
	}
	if cc.Object != "chat.completion" {
		t.Errorf("object = %q, want chat.completion", cc.Object)
	}
	if len(cc.Choices) != 1 || cc.Choices[0].Message == nil {
		t.Fatalf("choices = %+v", cc.Choices)
	}
	if got := cc.Choices[0].Message.Content; got != "Hello from responses" {
		t.Errorf("content = %v, want the upstream text", got)
	}
	if cc.Choices[0].FinishReason != "stop" {
		t.Errorf("finish_reason = %q, want stop", cc.Choices[0].FinishReason)
	}
}

// TestResponsesLane_Stream_DONE — a streamed Responses body renders to CC SSE
// chunks terminated by data: [DONE].
func TestResponsesLane_Stream_DONE(t *testing.T) {
	srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
		writeSSE(w,
			`{"type":"response.created","response":{"id":"resp_1","model":"glm-4-flash","created_at":1700000000}}`,
			`{"type":"response.output_text.delta","delta":"Hello"}`,
			`{"type":"response.output_text.delta","delta":" world"}`,
			`{"type":"response.completed","response":{"id":"resp_1","model":"glm-4-flash","created_at":1700000000,"status":"completed","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`,
		)
	})
	req, err := runLane(t, srv, models.APITypeResponses, true, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if err != nil {
		t.Fatalf("executeInternalRequest: %v", err)
	}
	out := string(req.buffer.GetAllRawBytes())
	if !strings.Contains(out, "data: [DONE]") {
		t.Fatalf("stream missing [DONE]:\n%s", out)
	}
	objs := sseObjects(req.buffer.GetAllRawBytes())
	var text strings.Builder
	for _, o := range objs {
		choices, _ := o["choices"].([]interface{})
		if len(choices) == 0 {
			continue
		}
		ch, _ := choices[0].(map[string]interface{})
		delta, _ := ch["delta"].(map[string]interface{})
		if c, ok := delta["content"].(string); ok {
			text.WriteString(c)
		}
		if o["object"] != "chat.completion.chunk" {
			t.Fatalf("chunk object = %v, want chat.completion.chunk", o["object"])
		}
	}
	if text.String() != "Hello world" {
		t.Errorf("streamed text = %q, want 'Hello world'", text.String())
	}
}

// TestResponsesLane_ToolFirstStream_RoleChunkFirst — a tool-first stream
// carries delta.role on the very first buffered chunk (GAP-1).
func TestResponsesLane_ToolFirstStream_RoleChunkFirst(t *testing.T) {
	srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
		writeSSE(w,
			`{"type":"response.created","response":{"id":"resp_1","model":"glm-4-flash","created_at":1700000000}}`,
			`{"type":"response.output_item.added","item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather"},"output_index":0}`,
			`{"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{\"city\":\"Paris\"}"}`,
			`{"type":"response.output_item.done","item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Paris\"}"},"output_index":0}`,
			`{"type":"response.completed","response":{"id":"resp_1","model":"glm-4-flash","created_at":1700000000,"status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Paris\"}"}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`,
		)
	})
	req, err := runLane(t, srv, models.APITypeResponses, true, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true,"tools":[{"type":"function","function":{"name":"get_weather"}}]}`))
	if err != nil {
		t.Fatalf("executeInternalRequest: %v", err)
	}
	if role, _ := firstChunkDeltaRole(req.buffer.GetAllRawBytes()); role != "assistant" {
		t.Fatalf("tool-first stream first chunk role = %q, want assistant (GAP-1)\n%s", role, req.buffer.GetAllRawBytes())
	}
}

// TestResponsesLane_ReasoningFirstStream_RoleChunkFirst — a reasoning-first
// stream carries delta.role on the very first buffered chunk (GAP-1).
func TestResponsesLane_ReasoningFirstStream_RoleChunkFirst(t *testing.T) {
	srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
		writeSSE(w,
			`{"type":"response.created","response":{"id":"resp_1","model":"glm-4-flash","created_at":1700000000}}`,
			`{"type":"response.reasoning_summary_text.delta","delta":"let me think..."}`,
			`{"type":"response.output_text.delta","delta":"answer"}`,
			`{"type":"response.completed","response":{"id":"resp_1","model":"glm-4-flash","created_at":1700000000,"status":"completed","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`,
		)
	})
	req, err := runLane(t, srv, models.APITypeResponses, true, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if err != nil {
		t.Fatalf("executeInternalRequest: %v", err)
	}
	if role, _ := firstChunkDeltaRole(req.buffer.GetAllRawBytes()); role != "assistant" {
		t.Fatalf("reasoning-first stream first chunk role = %q, want assistant (GAP-1)\n%s", role, req.buffer.GetAllRawBytes())
	}
}

// TestResponsesLane_Stream_TwoTurnToolLoop — turn 1 returns a tool call; turn
// 2 (with the tool result) returns text. The client sees tool_calls then stop.
func TestResponsesLane_Stream_TwoTurnToolLoop(t *testing.T) {
	srv, cap := laneServer(t, func(w http.ResponseWriter, body []byte) {
		if strings.Contains(string(body), `"function_call_output"`) {
			writeSSE(w,
				`{"type":"response.created","response":{"id":"resp_2","model":"glm-4-flash","created_at":1700000001}}`,
				`{"type":"response.output_text.delta","delta":"It is sunny in Paris."}`,
				`{"type":"response.completed","response":{"id":"resp_2","model":"glm-4-flash","created_at":1700000001,"status":"completed","usage":{"input_tokens":12,"output_tokens":6,"total_tokens":18}}}`,
			)
			return
		}
		writeSSE(w,
			`{"type":"response.created","response":{"id":"resp_1","model":"glm-4-flash","created_at":1700000000}}`,
			`{"type":"response.output_item.added","item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather"},"output_index":0}`,
			`{"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{\"city\":\"Paris\"}"}`,
			`{"type":"response.output_item.done","item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Paris\"}"},"output_index":0}`,
			`{"type":"response.completed","response":{"id":"resp_1","model":"glm-4-flash","created_at":1700000000,"status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Paris\"}"}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`,
		)
	})

	// Turn 1.
	req1, err := runLane(t, srv, models.APITypeResponses, true, []byte(`{"messages":[{"role":"user","content":"weather in Paris?"}],"stream":true,"tools":[{"type":"function","function":{"name":"get_weather"}}]}`))
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	out1 := string(req1.buffer.GetAllRawBytes())
	if !strings.Contains(out1, `"tool_calls"`) || !strings.Contains(out1, `"tool_calls"`) {
		t.Fatalf("turn 1 missing tool_calls:\n%s", out1)
	}
	if !strings.Contains(out1, `"finish_reason":"tool_calls"`) {
		t.Fatalf("turn 1 finish_reason != tool_calls:\n%s", out1)
	}
	if len(cap.body) == 0 {
		t.Fatal("turn 1 outbound body not captured")
	}

	// Turn 2 — client echoes the assistant tool call + a tool result.
	turn2 := []byte(`{"messages":[` +
		`{"role":"user","content":"weather in Paris?"},` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"sunny"}],"stream":true,"tools":[{"type":"function","function":{"name":"get_weather"}}]}`)
	req2, err := runLane(t, srv, models.APITypeResponses, true, turn2)
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	out2 := string(req2.buffer.GetAllRawBytes())
	if !strings.Contains(out2, "It is sunny in Paris.") {
		t.Fatalf("turn 2 missing final text:\n%s", out2)
	}
	if !strings.Contains(out2, `"finish_reason":"stop"`) {
		t.Fatalf("turn 2 finish_reason != stop:\n%s", out2)
	}
	// Statelessness: turn 2's outbound body must not carry previous_response_id.
	if strings.Contains(string(cap.body), "previous_response_id") {
		t.Fatalf("turn 2 outbound body carries previous_response_id: %s", cap.body)
	}
}

// TestResponsesLane_NonStream_TwoTurnToolLoop — the non-stream twin.
func TestResponsesLane_NonStream_TwoTurnToolLoop(t *testing.T) {
	srv, _ := laneServer(t, func(w http.ResponseWriter, body []byte) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), `"function_call_output"`) {
			fmt.Fprint(w, responsesTextJSON("It is sunny in Paris."))
			return
		}
		fmt.Fprint(w, `{"id":"resp_1","object":"response","created_at":1700000000,"model":"glm-4-flash","status":"completed",`+
			`"output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Paris\"}"}],`+
			`"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`)
	})
	req1, err := runLane(t, srv, models.APITypeResponses, false, []byte(`{"messages":[{"role":"user","content":"weather?"}],"stream":false,"tools":[{"type":"function","function":{"name":"get_weather"}}]}`))
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	var cc1 providers.ChatCompletionResponse
	if err := json.Unmarshal(req1.buffer.GetAllRawBytes(), &cc1); err != nil {
		t.Fatalf("unmarshal turn 1: %v", err)
	}
	if cc1.Choices[0].FinishReason != "tool_calls" {
		t.Fatalf("turn 1 finish_reason = %q, want tool_calls", cc1.Choices[0].FinishReason)
	}
	if len(cc1.Choices[0].Message.ToolCalls) != 1 || cc1.Choices[0].Message.ToolCalls[0].ID != "call_1" {
		t.Fatalf("turn 1 tool_calls = %+v", cc1.Choices[0].Message.ToolCalls)
	}

	turn2 := []byte(`{"messages":[` +
		`{"role":"user","content":"weather?"},` +
		`{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"sunny"}],"stream":false,"tools":[{"type":"function","function":{"name":"get_weather"}}]}`)
	req2, err := runLane(t, srv, models.APITypeResponses, false, turn2)
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	var cc2 providers.ChatCompletionResponse
	if err := json.Unmarshal(req2.buffer.GetAllRawBytes(), &cc2); err != nil {
		t.Fatalf("unmarshal turn 2: %v", err)
	}
	if cc2.Choices[0].Message.Content != "It is sunny in Paris." {
		t.Fatalf("turn 2 content = %v", cc2.Choices[0].Message.Content)
	}
}

// TestResponsesLane_429_ClientSeesCCError — an upstream 429 surfaces as a
// typed ProviderError with StatusCode 429 and the message intact.
func TestResponsesLane_429_ClientSeesCCError(t *testing.T) {
	srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"rate limited","type":"rate_limit_error","code":"rate_limit_exceeded"}}`)
	})
	_, err := runLane(t, srv, models.APITypeResponses, false, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`))
	if err == nil {
		t.Fatal("expected an error from a 429 upstream")
	}
	var pe *providers.ProviderError
	if !errors.As(err, &pe) {
		t.Fatalf("error is not a *ProviderError: %T %v", err, err)
	}
	if pe.StatusCode != http.StatusTooManyRequests {
		t.Errorf("StatusCode = %d, want 429", pe.StatusCode)
	}
}

// TestResponsesLane_5xx_Advances — a 5xx surfaces as a retryable upstream_5xx
// error that is NOT advance-blocked (so the coordinator advances).
func TestResponsesLane_5xx_Advances(t *testing.T) {
	srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":{"message":"boom","type":"server_error"}}`)
	})
	_, err := runLane(t, srv, models.APITypeResponses, false, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`))
	if err == nil {
		t.Fatal("expected an error from a 500 upstream")
	}
	fr := classifyAttemptFailure(err, 0)
	if fr.Class != reasonClassUpstream5xx {
		t.Errorf("class = %v, want upstream_5xx", fr.Class)
	}
	if memberAdvanceBlocked(fr) {
		t.Error("a 5xx must NOT be advance-blocked (the coordinator must advance)")
	}
}

// ---------------------------------------------------------------------------
// CC-lane twins + usage twins + typed in-stream error tests
// ---------------------------------------------------------------------------

// TestCCLane_RoleChunkByteIdentical — a masked (id/created normalized)
// full-byte golden of the CC renderer for a thinking-first stream: the
// reasoning_content chunk carries NO role, the content arm keeps its normal
// role+content chunk, then the finish chunk, then [DONE]. The GAP-1 guard
// must not change a single byte on the CC lane.
func TestCCLane_RoleChunkByteIdentical(t *testing.T) {
	events := []providers.StreamEvent{
		{Type: "thinking", ReasoningContent: "hmm"},
		{Type: "content", Content: "answer"},
		{Type: "done", FinishReason: "stop"},
	}
	req, err := runResponsesStream(t, events, false)
	if err != nil {
		t.Fatalf("handleInternalStream: %v", err)
	}
	got := maskStreamIDs(string(req.buffer.GetAllRawBytes()))
	// Full-byte golden (id/created masked): the thinking-first CC stream
	// emits the reasoning_content chunk with NO role, then the content arm's
	// normal role+content chunk, then the finish chunk, then [DONE]. The
	// GAP-1 guard must not add a role to the thinking arm on this lane.
	const want = "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"hmm\"},\"index\":0}],\"created\":0,\"id\":\"chatcmpl-X\",\"model\":\"internal-model\",\"object\":\"chat.completion.chunk\"}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"answer\",\"role\":\"assistant\"},\"index\":0}],\"created\":0,\"id\":\"chatcmpl-X\",\"model\":\"internal-model\",\"object\":\"chat.completion.chunk\"}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\",\"index\":0}],\"created\":0,\"id\":\"chatcmpl-X\",\"model\":\"internal-model\",\"object\":\"chat.completion.chunk\"}\n\n" +
		"data: [DONE]\n\n"
	if got != want {
		t.Fatalf("CC lane role-chunk golden drift:\nGOT=%q\nWANT=%q", got, want)
	}
}

// TestCCLane_Touch1_ByteIdentical — a done with ReasoningDetails on the CC
// lane must NOT emit a reasoning_details chunk.
func TestCCLane_Touch1_ByteIdentical(t *testing.T) {
	events := []providers.StreamEvent{{
		Type:         "done",
		FinishReason: "stop",
		Response: &providers.ChatCompletionResponse{
			Choices: []providers.Choice{{
				Index: 0,
				Message: &providers.ChatMessage{Role: "assistant", Content: "x",
					ReasoningDetails: []providers.ReasoningDetailEntry{{Type: providers.ReasoningEncryptedType, ID: "rs", Data: "b"}}},
				FinishReason: "stop",
			}},
		},
	}}
	req, err := runResponsesStream(t, events, false)
	if err != nil {
		t.Fatalf("handleInternalStream: %v", err)
	}
	if strings.Contains(string(req.buffer.GetAllRawBytes()), "reasoning_details") {
		t.Fatalf("CC lane leaked a reasoning_details chunk:\n%s", req.buffer.GetAllRawBytes())
	}
}

// TestCCLane_Touch2_RoleChunkUnchanged — the CC lane's content arm keeps its
// inline role on the first content chunk (unchanged shape).
func TestCCLane_Touch2_RoleChunkUnchanged(t *testing.T) {
	events := []providers.StreamEvent{
		{Type: "content", Content: "hi"},
		{Type: "done", FinishReason: "stop"},
	}
	req, err := runResponsesStream(t, events, false)
	if err != nil {
		t.Fatalf("handleInternalStream: %v", err)
	}
	objs := sseObjects(req.buffer.GetAllRawBytes())
	if len(objs) == 0 {
		t.Fatal("no chunks")
	}
	choices, _ := objs[0]["choices"].([]interface{})
	delta, _ := choices[0].(map[string]interface{})["delta"].(map[string]interface{})
	if delta["role"] != "assistant" || delta["content"] != "hi" {
		t.Fatalf("first CC chunk delta = %v, want {role:assistant, content:hi}", delta)
	}
}

// TestCCLane_Touch3_UsageMapShapeUnchanged — the CC lane emits the flat
// map[string]int usage (three keys, no breakdown) even when the done carries
// UsageDetails.
func TestCCLane_Touch3_UsageMapShapeUnchanged(t *testing.T) {
	events := []providers.StreamEvent{{
		Type:         "done",
		FinishReason: "stop",
		Response: &providers.ChatCompletionResponse{
			Usage:        providers.Usage{PromptTokens: 4, CompletionTokens: 2, TotalTokens: 6},
			UsageDetails: &providers.UsageDetails{PromptTokensDetails: &providers.PromptTokensDetails{CachedTokens: 3}},
			Choices:      []providers.Choice{{Index: 0, Message: &providers.ChatMessage{Role: "assistant", Content: "x"}, FinishReason: "stop"}},
		},
	}}
	req, err := runResponsesStream(t, events, false)
	if err != nil {
		t.Fatalf("handleInternalStream: %v", err)
	}
	var usageChunk map[string]interface{}
	for _, o := range sseObjects(req.buffer.GetAllRawBytes()) {
		if u, ok := o["usage"]; ok {
			usageChunk, _ = u.(map[string]interface{})
		}
	}
	if usageChunk == nil {
		t.Fatal("no usage chunk emitted")
	}
	if len(usageChunk) != 3 {
		t.Fatalf("CC usage chunk has %d keys %v, want exactly the 3 flat keys (no breakdowns)", len(usageChunk), usageChunk)
	}
	if _, ok := usageChunk["prompt_tokens_details"]; ok {
		t.Fatal("CC lane leaked prompt_tokens_details")
	}
}

// TestResponsesLane_TerminalUsageDetails_OnResponsesLane — touch #3: the
// terminal usage chunk carries the nested breakdowns on the responses lane.
func TestResponsesLane_TerminalUsageDetails_OnResponsesLane(t *testing.T) {
	events := []providers.StreamEvent{{
		Type:         "done",
		FinishReason: "stop",
		Response: &providers.ChatCompletionResponse{
			Usage: providers.Usage{PromptTokens: 4, CompletionTokens: 2, TotalTokens: 6},
			UsageDetails: &providers.UsageDetails{
				PromptTokensDetails:     &providers.PromptTokensDetails{CachedTokens: 3},
				CompletionTokensDetails: &providers.CompletionTokensDetails{ReasoningTokens: 1},
			},
			Choices: []providers.Choice{{Index: 0, Message: &providers.ChatMessage{Role: "assistant", Content: "x"}, FinishReason: "stop"}},
		},
	}}
	req, err := runResponsesStream(t, events, true)
	if err != nil {
		t.Fatalf("handleInternalStream: %v", err)
	}
	out := string(req.buffer.GetAllRawBytes())
	if !strings.Contains(out, `"prompt_tokens_details":{"cached_tokens":3}`) {
		t.Fatalf("responses usage chunk missing prompt_tokens_details.cached_tokens:\n%s", out)
	}
	if !strings.Contains(out, `"completion_tokens_details":{"reasoning_tokens":1}`) {
		t.Fatalf("responses usage chunk missing completion_tokens_details.reasoning_tokens:\n%s", out)
	}
}

// TestCCLane_Touch4_ErrorPathUnchanged — the CC lane keeps the %s wording and
// does NOT wrap the typed error (errors.As on *ProviderError fails).
func TestCCLane_Touch4_ErrorPathUnchanged(t *testing.T) {
	events := []providers.StreamEvent{{
		Type:  "error",
		Error: &providers.ProviderError{StatusCode: 429, Message: "slow down"},
	}}
	_, err := runResponsesStream(t, events, false)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.HasPrefix(err.Error(), "provider stream error: ") {
		t.Fatalf("CC error wording changed: %q", err.Error())
	}
	var pe *providers.ProviderError
	if errors.As(err, &pe) {
		t.Fatal("CC lane wrapped the typed *ProviderError; it must stay a flat printf-string")
	}
}

// TestResponsesLane_InStream400_IsAdvanceBlocked — touch #4: a typed 400
// in-stream error preserves *ProviderError so memberAdvanceBlocked sees it.
func TestResponsesLane_InStream400_IsAdvanceBlocked(t *testing.T) {
	events := []providers.StreamEvent{{
		Type:  "error",
		Error: &providers.ProviderError{StatusCode: http.StatusBadRequest, Message: "bad params", ErrorType: "invalid_request_error", ErrorCode: "invalid_value"},
	}}
	_, err := runResponsesStream(t, events, true)
	if err == nil {
		t.Fatal("expected an error")
	}
	var pe *providers.ProviderError
	if !errors.As(err, &pe) {
		t.Fatalf("responses lane did not preserve the typed *ProviderError: %T %v", err, err)
	}
	if pe.StatusCode != http.StatusBadRequest {
		t.Fatalf("StatusCode = %d, want 400", pe.StatusCode)
	}
	fr := classifyAttemptFailure(err, 0)
	if !memberAdvanceBlocked(fr) {
		t.Fatalf("a typed in-stream 400 must be advance-blocked (class=%v status=%d)", fr.Class, fr.Status)
	}
}

// TestResponsesLane_InStream5xx_IsRotationEligible — touch #4: a real
// provider in-stream failure keeps 5xx semantics through the typed path.
func TestResponsesLane_InStream5xx_IsRotationEligible(t *testing.T) {
	srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
		writeSSE(w,
			`{"type":"response.created","response":{"id":"resp_1","model":"glm-4-flash","created_at":1700000000}}`,
			`{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"server_is_overloaded","message":"overloaded"}}}`,
		)
	})
	_, err := runLane(t, srv, models.APITypeResponses, true, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if err == nil {
		t.Fatal("expected an in-stream error from response.failed")
	}
	var pe *providers.ProviderError
	if !errors.As(err, &pe) {
		t.Fatalf("typed *ProviderError not preserved: %T %v", err, err)
	}
	if pe.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("StatusCode = %d, want 503 (server_is_overloaded)", pe.StatusCode)
	}
	fr := classifyAttemptFailure(err, 0)
	if fr.Class != reasonClassUpstream5xx {
		t.Errorf("class = %v, want upstream_5xx", fr.Class)
	}
	if memberAdvanceBlocked(fr) {
		t.Error("a 5xx must not be advance-blocked")
	}
}

// TestResponsesLane_InStream_ErrorTypeCarried — a real provider slow_down
// in-stream failure carries the code + 429 status end to end.
func TestResponsesLane_InStream_ErrorTypeCarried(t *testing.T) {
	srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
		writeSSE(w,
			`{"type":"response.created","response":{"id":"resp_1","model":"glm-4-flash","created_at":1700000000}}`,
			`{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"slow_down","type":"rate_limit_error","message":"slow down"}}}`,
		)
	})
	_, err := runLane(t, srv, models.APITypeResponses, true, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if err == nil {
		t.Fatal("expected an in-stream error")
	}
	var pe *providers.ProviderError
	if !errors.As(err, &pe) {
		t.Fatalf("typed *ProviderError not preserved: %T %v", err, err)
	}
	if pe.StatusCode != http.StatusTooManyRequests {
		t.Errorf("StatusCode = %d, want 429", pe.StatusCode)
	}
	if pe.ErrorCode != "slow_down" {
		t.Errorf("ErrorCode = %q, want slow_down", pe.ErrorCode)
	}
	fr := classifyAttemptFailure(err, 0)
	if fr.Class != reasonClassRateLimit {
		t.Errorf("class = %v, want rate_limit", fr.Class)
	}
}

// TestResponsesLane_ClientContractUnchanged — the streamed client bytes are
// CC-shaped: every chunk is object chat.completion.chunk and ends in [DONE].
func TestResponsesLane_ClientContractUnchanged(t *testing.T) {
	srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
		writeSSE(w,
			`{"type":"response.created","response":{"id":"resp_1","model":"glm-4-flash","created_at":1700000000}}`,
			`{"type":"response.output_text.delta","delta":"ok"}`,
			`{"type":"response.completed","response":{"id":"resp_1","model":"glm-4-flash","created_at":1700000000,"status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
		)
	})
	req, err := runLane(t, srv, models.APITypeResponses, true, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if err != nil {
		t.Fatalf("executeInternalRequest: %v", err)
	}
	objs := sseObjects(req.buffer.GetAllRawBytes())
	if len(objs) == 0 {
		t.Fatal("no CC chunks")
	}
	for _, o := range objs {
		if o["object"] != "chat.completion.chunk" {
			t.Fatalf("non-CC chunk object: %v", o["object"])
		}
	}
	if !strings.Contains(string(req.buffer.GetAllRawBytes()), "data: [DONE]") {
		t.Fatal("stream does not end with [DONE]")
	}
}

// TestResponsesLane_SeamCleanup — the seam vars are restored after a stub's
// t.Cleanup runs (S13 discipline: a stale stub would poison later tests).
//
// It installs the stubs through the real seamStubBoth helper, which registers
// its restore on the SUBTEST's *testing.T. It then PROVES the stub is in effect
// by driving each seam and checking the stub sentinel comes back, and after
// t.Run returns (the subtest's cleanups have run) asserts both seam vars hold
// the exact originals again (compared via reflect code pointer — the only way
// to compare func values in Go).
//
// NOTE: it deliberately does NOT assert the captured baseline equals the
// PRODUCTION function pointers. Other tests in this package are known to leak
// stubs, so "baseline == production" would be order-dependent (it would fail
// after any leaking test ran first); "restored == baseline" is order-safe.
func TestResponsesLane_SeamCleanup(t *testing.T) {
	origPtr := reflect.ValueOf(newProviderClient).Pointer()
	origTypePtr := reflect.ValueOf(newProviderClientWithAPIType).Pointer()

	sentinel := newMockProvider()

	t.Run("stub-in-effect-then-restored", func(t *testing.T) {
		seamStubBoth(t, sentinel) // registers t.Cleanup on the SUBTEST's t

		// Prove the stub is in effect by driving BOTH seams.
		gotVar, err := newProviderClient("openai", "k", "http://127.0.0.1:1/v1")
		if err != nil || gotVar != sentinel {
			t.Fatalf("newProviderClient stub not in effect (err=%v, got==sentinel=%v)", err, gotVar == sentinel)
		}
		gotType, err := newProviderClientWithAPIType("openai", "k", "http://127.0.0.1:1/v1", models.APITypeResponses)
		if err != nil || gotType != sentinel {
			t.Fatalf("newProviderClientWithAPIType stub not in effect (err=%v, got==sentinel=%v)", err, gotType == sentinel)
		}
	})

	// The subtest's t.Cleanup ran when t.Run returned; both seam vars must be
	// the exact captured originals again.
	if got := reflect.ValueOf(newProviderClient).Pointer(); got != origPtr {
		t.Fatalf("newProviderClient not restored after subtest cleanup (got %#x want %#x)", got, origPtr)
	}
	if got := reflect.ValueOf(newProviderClientWithAPIType).Pointer(); got != origTypePtr {
		t.Fatalf("newProviderClientWithAPIType not restored after subtest cleanup (got %#x want %#x)", got, origTypePtr)
	}
}

// ---------------------------------------------------------------------------
// TestExecutorTouchBudget (AC-TOUCH-1)
// ---------------------------------------------------------------------------

// TestExecutorTouchBudget pins the four lane-guarded stream-renderer touches
// structurally (AC-TOUCH-1).
//
// Rules enforced:
//   - useResponses appears inside handleInternalStream ONLY as the function
//     parameter and on the five documented guard lines (touch #2 owns two
//     regions). Comments are stripped before counting so a comment mentioning
//     useResponses cannot flip the result.
//   - every guard sits inside a region opened by a `// responses-lane touch #N`
//     marker; exactly four DISTINCT marker numbers exist ({1,2,3,4}); each
//     region owns exactly one useResponses occurrence; the prologue is empty.
//   - no inline lane-guard conjunction (models.APITypeResponses / useSecondary
//     / apiType) exists inside the function — that shape would evade the count.
//
// Non-vacuity: a fifth numbered marker ⇒ RED; an inline conjunction guard ⇒
// RED; an extra comment mentioning useResponses inside a region ⇒ still GREEN.
//
// api-type-01 (2026-12-11): the primary-leg responses branch lives in
// executeInternalRequest and adds NO occurrence inside handleInternalStream
// — the budget stays at 6 (it is NOT relaxed) and the renderer carries
// none of the branch's identifiers.
//
// api-type-01 guard-site pin (review round 1): the branch's `!secondaryLeg`
// guard lives at TWO sites in executeInternalRequest — the
// `primaryResponses := …` assignment and the `if` opening the primary-leg
// binding read. Each site is bound to its OWN AST node (the assignment's
// RHS / the if's condition), so a guard dropped from EITHER site ⇒ RED.
// A whole-function substring check cannot tell the sites apart: it stays
// GREEN while the literal survives at the other site.
func TestExecutorTouchBudget(t *testing.T) {
	const srcFile = "race_executor.go"
	src, err := os.ReadFile(srcFile)
	if err != nil {
		t.Fatalf("read %s: %v", srcFile, err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, srcFile, src, parser.ParseComments)
	if err != nil {
		t.Fatalf("parse %s: %v", srcFile, err)
	}
	var fn *ast.FuncDecl
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Name.Name == "handleInternalStream" {
			fn = f
			break
		}
	}
	if fn == nil {
		t.Fatal("handleInternalStream not found in race_executor.go")
	}

	// (b) useResponses must be a function parameter, exactly once.
	paramFound := 0
	for _, field := range fn.Type.Params.List {
		for _, name := range field.Names {
			if name.Name == "useResponses" {
				paramFound++
			}
		}
	}
	if paramFound != 1 {
		t.Fatalf("handleInternalStream exposes useResponses as a parameter %d times, want exactly 1", paramFound)
	}

	// Slice the function by line. The signature line is skipped in the region
	// scan (it holds the parameter, not a guard).
	start := fset.Position(fn.Pos()).Line // 1-based line of `func`
	end := fset.Position(fn.End()).Line
	origLines := strings.Split(string(src), "\n")
	codeLines := strings.Split(stripGoComments(string(src)), "\n")

	// Whole-function occurrence budget: 1 parameter + 5 guards = 6.
	if got := strings.Count(strings.Join(codeLines[start-1:end], "\n"), "useResponses"); got != 6 {
		t.Fatalf("useResponses appears %d times in handleInternalStream, want 6 (1 parameter + 5 guard lines)", got)
	}

	// Markers are comments (detect on the ORIGINAL lines); guard occurrences
	// are counted on the COMMENT-STRIPPED lines.
	markerRe := regexp.MustCompile(`//\s*responses-lane touch #(\d+)`)
	type region struct {
		num int // -1 for the prologue
		occ int
	}
	regions := []*region{{num: -1}}
	cur := regions[0]
	for line := start; line <= end; line++ {
		if line == start {
			continue // skip the signature line
		}
		if line-1 >= len(origLines) || line-1 >= len(codeLines) {
			break
		}
		if m := markerRe.FindStringSubmatch(origLines[line-1]); m != nil {
			n, _ := strconv.Atoi(m[1])
			cur = &region{num: n}
			regions = append(regions, cur)
		}
		if strings.Contains(codeLines[line-1], "useResponses") {
			cur.occ++
		}
	}

	// Prologue must carry no useResponses occurrence.
	if regions[0].occ != 0 {
		t.Fatalf("unmarked useResponses occurrence before the first touch marker (prologue occ=%d)", regions[0].occ)
	}

	distinct := map[int]bool{}
	totalGuards := 0
	for _, r := range regions[1:] {
		distinct[r.num] = true
		totalGuards += r.occ
		if r.occ != 1 {
			t.Fatalf("responses-lane touch #%d region owns %d useResponses occurrences, want exactly 1 (a stray or unmarked guard)", r.num, r.occ)
		}
	}
	want := map[int]bool{1: true, 2: true, 3: true, 4: true}
	if len(distinct) != 4 {
		t.Fatalf("distinct touch markers = %v, want exactly {1,2,3,4}", distinct)
	}
	for n := range distinct {
		if !want[n] {
			t.Fatalf("unexpected responses-lane touch #%d (markers=%v); a fifth touch is out of budget", n, distinct)
		}
	}
	if totalGuards != 5 {
		t.Fatalf("total guard occurrences = %d, want 5 (touch #2 owns the thinking AND tool arms)", totalGuards)
	}

	// (b2) Ground truth for the encrypted-only role fix: the touch #1 region
	// must contain a BARE `if firstChunk { ... writeRoleChunk() ... }` — the
	// role chunk prepended before the reasoning_details chunk when no content/
	// thinking/tool delta preceded the done. This does not add a useResponses
	// occurrence (the guard uses firstChunk), so the count above is unchanged.
	markerOneLine, markerAfterOne := -1, -1
	for line := start; line <= end; line++ {
		if line-1 >= len(origLines) {
			break
		}
		if m := markerRe.FindStringSubmatch(origLines[line-1]); m != nil {
			n, _ := strconv.Atoi(m[1])
			if n == 1 && markerOneLine == -1 {
				markerOneLine = line
			} else if markerOneLine != -1 && markerAfterOne == -1 {
				markerAfterOne = line
			}
		}
	}
	if markerOneLine == -1 || markerAfterOne == -1 {
		t.Fatalf("could not locate the touch #1 region bounds (markerOneLine=%d markerAfterOne=%d)", markerOneLine, markerAfterOne)
	}
	roleGuarded := false
	firstChunkCleared := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		ifStmt, ok := n.(*ast.IfStmt)
		if !ok {
			return true
		}
		// A BARE firstChunk condition (not `useResponses && firstChunk`, which
		// is the touch #2 shape and lives in another region).
		cond, ok := ifStmt.Cond.(*ast.Ident)
		if !ok || cond.Name != "firstChunk" {
			return true
		}
		ln := fset.Position(ifStmt.Pos()).Line
		if ln < markerOneLine || ln >= markerAfterOne {
			return true
		}
		ast.Inspect(ifStmt.Body, func(m ast.Node) bool {
			if call, ok := m.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "writeRoleChunk" {
					roleGuarded = true
				}
			}
			if as, ok := m.(*ast.AssignStmt); ok && as.Tok == token.ASSIGN {
				if len(as.Lhs) == 1 && len(as.Rhs) == 1 {
					if id, ok := as.Lhs[0].(*ast.Ident); ok && id.Name == "firstChunk" {
						if rid, ok := as.Rhs[0].(*ast.Ident); ok && rid.Name == "false" {
							firstChunkCleared = true
						}
					}
				}
			}
			return true
		})
		return true
	})
	if !roleGuarded {
		t.Fatal("touch #1 region must contain a bare `if firstChunk { … writeRoleChunk() … }` (encrypted-only role-first fix)")
	}
	if !firstChunkCleared {
		t.Fatal("touch #1 region's bare `if firstChunk { … }` must also assign `firstChunk = false` after writeRoleChunk()")
	}

	// (c) No inline lane-guard conjunction may evade the count.
	codeBody := strings.Join(codeLines[start:end], "\n") // lines after the signature
	for _, forbidden := range []string{"APITypeResponses", "useSecondary", "apiType"} {
		if strings.Contains(codeBody, forbidden) {
			t.Fatalf("handleInternalStream body contains %q — an inline lane-guard conjunction would evade the touch count (use the useResponses parameter + marker regions)", forbidden)
		}
	}

	// ------------------------------------------------------------------
	// api-type-01 (2026-12-11) — the NEW BRANCH (the primary-leg
	// responses lane) does NOT touch the renderer, so the touch budget
	// above is NOT RELAXED. It stays at 1 parameter + 5 guards = 6, and
	// the renderer still carries none of the branch's identifiers: the
	// branch lives entirely in executeInternalRequest, which computes the
	// lane flag and hands it to the renderer as the SAME useResponses
	// parameter it has always taken.
	// ------------------------------------------------------------------
	for _, forbidden := range []string{"secondaryLeg", "primaryAPIType", "primaryResponses", "seamAPIType"} {
		if strings.Contains(codeBody, forbidden) {
			t.Fatalf("handleInternalStream body contains %q — the api-type-01 branch must stay in executeInternalRequest (the touch budget is NOT relaxed: it stays at 6)", forbidden)
		}
	}

	// The branch itself: executeInternalRequest owns the primary-leg
	// binding, the leg guard and the seam argument.
	var execFn *ast.FuncDecl
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Name.Name == "executeInternalRequest" {
			execFn = f
			break
		}
	}
	if execFn == nil {
		t.Fatal("executeInternalRequest not found in race_executor.go")
	}
	execStart := fset.Position(execFn.Pos()).Line
	execEnd := fset.Position(execFn.End()).Line
	execCode := strings.Join(codeLines[execStart-1:execEnd], "\n")
	for _, want := range []string{"secondaryLeg", "primaryAPIType", "primaryResponses", "seamAPIType", "models.APITypeResponses"} {
		if !strings.Contains(execCode, want) {
			t.Fatalf("executeInternalRequest lacks %q — the api-type-01 primary-leg branch is missing (the flag must be effective on its own)", want)
		}
	}
	// The branch is GUARDED at TWO DISTINCT SITES, and each site is pinned
	// to its OWN AST node. A whole-function substring check on
	// "!secondaryLeg" cannot tell the sites apart: dropping the guard at
	// ONE site leaves the literal present at the other and stays GREEN.
	//
	//   - ASSIGNMENT site — the single `primaryResponses := …` statement:
	//     its right-hand side must carry the guard.
	//   - READ-BLOCK site — the `if` opening the primary-leg binding read
	//     (the OUTERMOST `if` enclosing the assignment to primaryAPIType):
	//     its condition must carry the guard.
	//
	// The guard lost at EITHER site ⇒ RED, and the failure names the site.
	//
	// guardedConjunct reports whether expr is a `&&` with the literal
	// negation `!secondaryLeg` as one of its two operands — the guard
	// bound to THIS node, whatever else the node carries.
	guardedConjunct := func(expr ast.Expr) bool {
		bin, ok := expr.(*ast.BinaryExpr)
		if !ok || bin.Op != token.LAND {
			return false
		}
		for _, operand := range []ast.Expr{bin.X, bin.Y} {
			if unary, ok := operand.(*ast.UnaryExpr); ok && unary.Op == token.NOT {
				if id, ok := unary.X.(*ast.Ident); ok && id.Name == "secondaryLeg" {
					return true
				}
			}
		}
		return false
	}
	// assignsTo reports whether st is a single-target assignment to name.
	assignsTo := func(st *ast.AssignStmt, name string) bool {
		if len(st.Lhs) != 1 || len(st.Rhs) != 1 {
			return false
		}
		id, ok := st.Lhs[0].(*ast.Ident)
		return ok && id.Name == name
	}
	var flagAssigns []*ast.AssignStmt // every assignment to primaryResponses
	var readBlock *ast.IfStmt         // the outermost `if` enclosing the primaryAPIType assignment
	ast.Inspect(execFn.Body, func(n ast.Node) bool {
		switch st := n.(type) {
		case *ast.AssignStmt:
			if assignsTo(st, "primaryResponses") {
				flagAssigns = append(flagAssigns, st)
			}
		case *ast.IfStmt:
			enclosesBinding := false
			ast.Inspect(st.Body, func(m ast.Node) bool {
				if as, ok := m.(*ast.AssignStmt); ok && assignsTo(as, "primaryAPIType") {
					enclosesBinding = true
					return false
				}
				return true
			})
			if enclosesBinding && (readBlock == nil || st.Pos() < readBlock.Pos()) {
				readBlock = st
			}
		}
		return true
	})
	if len(flagAssigns) != 1 {
		t.Fatalf("executeInternalRequest assigns primaryResponses at %d sites, want exactly 1 (the assignment is a guard site)", len(flagAssigns))
	}
	if !guardedConjunct(flagAssigns[0].Rhs[0]) {
		t.Errorf("executeInternalRequest:%d — the primaryResponses ASSIGNMENT lost its !secondaryLeg guard (the primary-leg responses lane must never open on the secondary leg)", fset.Position(flagAssigns[0].Pos()).Line)
	}
	if readBlock == nil {
		t.Fatal("executeInternalRequest never assigns primaryAPIType — the primary-leg binding READ BLOCK is missing")
	}
	if !guardedConjunct(readBlock.Cond) {
		t.Errorf("executeInternalRequest:%d — the primary-leg binding READ BLOCK lost its !secondaryLeg guard (the binding must never be read on the secondary leg)", fset.Position(readBlock.Pos()).Line)
	}
}

// ---------------------------------------------------------------------------
// TestResponsesLane_Matrix — the AC-LANE-1 lane matrix (12 rows).
// ---------------------------------------------------------------------------

// TestResponsesLane_Matrix executes the AC-LANE-1 matrix exactly as enumerated
// (12 rows). Every row drives the REAL ResponsesProvider through the api_type
// seam against an httptest upstream, except the ruled stub-driven AC-ERR-1 row,
// which uses the direct stream renderer (a real in-stream 400 cannot be
// produced without inventing a status mapping — see the leader ruling).
func TestResponsesLane_Matrix(t *testing.T) {
	type row struct {
		name string
		run  func(t *testing.T)
	}
	rows := []row{
		{"AC-1a/nonstream-text-shape", func(t *testing.T) {
			srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, responsesTextJSON("matrix-text"))
			})
			req, err := runLane(t, srv, models.APITypeResponses, false, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`))
			if err != nil {
				t.Fatalf("executeInternalRequest: %v", err)
			}
			var cc providers.ChatCompletionResponse
			if err := json.Unmarshal(req.buffer.GetAllRawBytes(), &cc); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if cc.Object != "chat.completion" || len(cc.Choices) == 0 {
				t.Fatalf("non-stream shape = %+v", cc)
			}
		}},
		{"AC-1b/stream-done", func(t *testing.T) {
			srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
				writeSSE(w,
					`{"type":"response.created","response":{"id":"r","model":"glm-4-flash","created_at":1}}`,
					`{"type":"response.output_text.delta","delta":"ok"}`,
					`{"type":"response.completed","response":{"id":"r","model":"glm-4-flash","created_at":1,"status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
			})
			req, err := runLane(t, srv, models.APITypeResponses, true, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`))
			if err != nil {
				t.Fatalf("executeInternalRequest: %v", err)
			}
			if !strings.Contains(string(req.buffer.GetAllRawBytes()), "data: [DONE]") {
				t.Fatal("no [DONE]")
			}
		}},
		{"AC-2a/stream-tool-loop", func(t *testing.T) {
			srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
				writeSSE(w,
					`{"type":"response.created","response":{"id":"r","model":"glm-4-flash","created_at":1}}`,
					`{"type":"response.output_item.added","item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"f"},"output_index":0}`,
					`{"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{}"}`,
					`{"type":"response.output_item.done","item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"f","arguments":"{}"},"output_index":0}`,
					`{"type":"response.completed","response":{"id":"r","model":"glm-4-flash","created_at":1,"status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"f","arguments":"{}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
			})
			req, err := runLane(t, srv, models.APITypeResponses, true, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true,"tools":[{"type":"function","function":{"name":"f"}}]}`))
			if err != nil {
				t.Fatalf("executeInternalRequest: %v", err)
			}
			if !strings.Contains(string(req.buffer.GetAllRawBytes()), `"finish_reason":"tool_calls"`) {
				t.Fatalf("missing tool_calls finish:\n%s", req.buffer.GetAllRawBytes())
			}
		}},
		{"AC-2b/nonstream-tool-call", func(t *testing.T) {
			srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id":"r","object":"response","created_at":1,"model":"glm-4-flash","status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"f","arguments":"{}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
			})
			req, err := runLane(t, srv, models.APITypeResponses, false, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false,"tools":[{"type":"function","function":{"name":"f"}}]}`))
			if err != nil {
				t.Fatalf("executeInternalRequest: %v", err)
			}
			var cc providers.ChatCompletionResponse
			if err := json.Unmarshal(req.buffer.GetAllRawBytes(), &cc); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if len(cc.Choices[0].Message.ToolCalls) != 1 || cc.Choices[0].FinishReason != "tool_calls" {
				t.Fatalf("tool call shape = %+v", cc.Choices[0])
			}
		}},
		{"AC-2c/stream-content-text", func(t *testing.T) {
			srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
				writeSSE(w,
					`{"type":"response.created","response":{"id":"r","model":"glm-4-flash","created_at":1}}`,
					`{"type":"response.output_text.delta","delta":"abc"}`,
					`{"type":"response.completed","response":{"id":"r","model":"glm-4-flash","created_at":1,"status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
			})
			req, err := runLane(t, srv, models.APITypeResponses, true, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`))
			if err != nil {
				t.Fatalf("executeInternalRequest: %v", err)
			}
			if !strings.Contains(string(req.buffer.GetAllRawBytes()), `"content":"abc"`) {
				t.Fatalf("missing content delta:\n%s", req.buffer.GetAllRawBytes())
			}
		}},
		{"AC-4a/429-cc-error", func(t *testing.T) {
			srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"error":{"message":"rl","type":"rate_limit_error"}}`)
			})
			_, err := runLane(t, srv, models.APITypeResponses, false, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`))
			var pe *providers.ProviderError
			if err == nil || !errors.As(err, &pe) || pe.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("429 not surfaced: %v", err)
			}
		}},
		{"AC-4d/5xx-advances", func(t *testing.T) {
			srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"error":{"message":"boom"}}`)
			})
			_, err := runLane(t, srv, models.APITypeResponses, false, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`))
			if err == nil {
				t.Fatal("expected 5xx error")
			}
			if memberAdvanceBlocked(classifyAttemptFailure(err, 0)) {
				t.Fatal("5xx must not advance-block")
			}
		}},
		{"AC-CHK-1/encrypted-chunk", func(t *testing.T) {
			// Real ResponsesProvider: a response.output_item.done reasoning
			// item carrying encrypted_content flows through the seam, and the
			// executor emits the dedicated delta.reasoning_details chunk before
			// the finish chunk, then [DONE]. Masked for the volatile id/created
			// framing fields.
			srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
				writeSSE(w,
					`{"type":"response.created","response":{"id":"r","model":"glm-4-flash","created_at":1}}`,
					`{"type":"response.output_item.done","item":{"type":"reasoning","id":"rs_1","encrypted_content":"ENC-BLOB"},"output_index":0}`,
					`{"type":"response.output_text.delta","delta":"answer"}`,
					`{"type":"response.completed","response":{"id":"r","model":"glm-4-flash","created_at":1,"status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
			})
			req, err := runLane(t, srv, models.APITypeResponses, true, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`))
			if err != nil {
				t.Fatalf("executeInternalRequest: %v", err)
			}
			out := maskStreamIDs(string(req.buffer.GetAllRawBytes()))
			detailsIdx := strings.Index(out, `"reasoning_details"`)
			if detailsIdx < 0 {
				t.Fatalf("no client-visible delta.reasoning_details chunk (real provider):\n%s", out)
			}
			if !strings.Contains(out, `"type":"reasoning.encrypted"`) || !strings.Contains(out, `"data":"ENC-BLOB"`) {
				t.Fatalf("reasoning_details chunk missing the encrypted entry shape:\n%s", out)
			}
			finishIdx := strings.Index(out, `"finish_reason":"stop"`)
			if finishIdx < 0 || detailsIdx > finishIdx {
				t.Fatalf("reasoning_details chunk must precede the finish chunk (detailsIdx=%d finishIdx=%d):\n%s", detailsIdx, finishIdx, out)
			}
			if doneIdx := strings.LastIndex(out, "data: [DONE]"); doneIdx < finishIdx {
				t.Fatalf("[DONE] must follow the finish chunk:\n%s", out)
			}
		}},
		{"AC-SSE-2/role-chunk-first", func(t *testing.T) {
			srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
				writeSSE(w,
					`{"type":"response.created","response":{"id":"r","model":"glm-4-flash","created_at":1}}`,
					`{"type":"response.reasoning_summary_text.delta","delta":"think"}`,
					`{"type":"response.completed","response":{"id":"r","model":"glm-4-flash","created_at":1,"status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
			})
			req, err := runLane(t, srv, models.APITypeResponses, true, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`))
			if err != nil {
				t.Fatalf("executeInternalRequest: %v", err)
			}
			if role, _ := firstChunkDeltaRole(req.buffer.GetAllRawBytes()); role != "assistant" {
				t.Fatalf("first chunk role = %q, want assistant", role)
			}
		}},
		{"AC-ERR-1/in-stream-400-advance-blocked", func(t *testing.T) {
			events := []providers.StreamEvent{{Type: "error", Error: &providers.ProviderError{StatusCode: http.StatusBadRequest, Message: "bad"}}}
			_, err := runResponsesStream(t, events, true)
			var pe *providers.ProviderError
			if err == nil || !errors.As(err, &pe) || pe.StatusCode != http.StatusBadRequest {
				t.Fatalf("typed 400 not preserved: %v", err)
			}
			if !memberAdvanceBlocked(classifyAttemptFailure(err, 0)) {
				t.Fatal("in-stream 400 must advance-block")
			}
		}},
		{"FE-5/selects-responses-provider", func(t *testing.T) {
			var gotPath string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, responsesTextJSON("x"))
			}))
			t.Cleanup(srv.Close)
			if _, err := runLane(t, srv, models.APITypeResponses, false, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`)); err != nil {
				t.Fatalf("executeInternalRequest: %v", err)
			}
			if !strings.HasSuffix(gotPath, "/responses") {
				t.Fatalf("upstream path = %q, want a /responses suffix (Responses provider selected)", gotPath)
			}
		}},
		{"ARC-1/client-contract-unchanged", func(t *testing.T) {
			srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
				writeSSE(w,
					`{"type":"response.created","response":{"id":"r","model":"glm-4-flash","created_at":1}}`,
					`{"type":"response.output_text.delta","delta":"ok"}`,
					`{"type":"response.completed","response":{"id":"r","model":"glm-4-flash","created_at":1,"status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
			})
			req, err := runLane(t, srv, models.APITypeResponses, true, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`))
			if err != nil {
				t.Fatalf("executeInternalRequest: %v", err)
			}
			for _, o := range sseObjects(req.buffer.GetAllRawBytes()) {
				if o["object"] != "chat.completion.chunk" {
					t.Fatalf("non-CC chunk: %v", o["object"])
				}
			}
			if !strings.Contains(string(req.buffer.GetAllRawBytes()), "data: [DONE]") {
				t.Fatal("missing [DONE]")
			}
		}},
	}
	if len(rows) != 12 {
		t.Fatalf("AC-LANE-1 matrix rows = %d, want 12", len(rows))
	}
	for _, r := range rows {
		r := r
		t.Run(r.name, r.run)
	}
}

// ---------------------------------------------------------------------------
// TestResponsesLane_ToolsStrict_Reachability — AC-STRICT-1 / R2 reachability
// ---------------------------------------------------------------------------

// TestResponsesLane_ToolsStrict_Reachability is the merge-gating reachability
// golden for tools[].function.strict. It drives the REAL path end-to-end
// (executeInternalRequest -> convertToProviderRequest -> the gated B4-style
// strict setter -> ResponsesProvider -> httptest upstream) and asserts the
// flattened top-level `strict` lands on the OUTBOUND /responses body. The
// hand-built provider test (pkg/providers TestResponsesRequest_ToolsStrictTrue_
// Flattens) constructs the typed request directly and cannot see a dead
// converter, so this is the leg that proves the converter now populates it.
// The `user` field rides the same gated read and is asserted here too.
func TestResponsesLane_ToolsStrict_Reachability(t *testing.T) {
	run := func(t *testing.T, rawBody string) string {
		t.Helper()
		srv, cap := laneServer(t, func(w http.ResponseWriter, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, responsesTextJSON("ok"))
		})
		if _, err := runLane(t, srv, models.APITypeResponses, false, []byte(rawBody)); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}
		return string(cap.body)
	}

	// runCC drives the same real path but on an APITypeChatCompletions model,
	// so useResponses is false: the gated strict/user setter must NOT run and
	// neither key may reach the captured outbound chat-completions body.
	runCC := func(t *testing.T, rawBody string) string {
		t.Helper()
		srv, cap := laneServer(t, func(w http.ResponseWriter, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"glm-4-flash","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		})
		if _, err := runLane(t, srv, models.APITypeChatCompletions, false, []byte(rawBody)); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}
		return string(cap.body)
	}

	t.Run("strict-true-on-the-wire", func(t *testing.T) {
		body := run(t, `{"messages":[{"role":"user","content":"hi"}],"stream":false,"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"},"strict":true}}]}`)
		const want = `"tools":[{"type":"function","name":"get_weather","parameters":{"type":"object"},"strict":true}]`
		if !strings.Contains(body, want) {
			t.Fatalf("strict:true not carried to the wire:\n got %s\nwant %s", body, want)
		}
		if strings.Contains(body, `"function":{`) {
			t.Fatalf("tools must stay flattened, not nested under function: %s", body)
		}
	})

	t.Run("strict-false-carried-as-false", func(t *testing.T) {
		body := run(t, `{"messages":[{"role":"user","content":"hi"}],"stream":false,"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"},"strict":false}}]}`)
		if !strings.Contains(body, `"strict":false`) {
			t.Fatalf("strict:false must be carried as false, not dropped:\n%s", body)
		}
	})

	t.Run("strict-absent-omits-key", func(t *testing.T) {
		body := run(t, `{"messages":[{"role":"user","content":"hi"}],"stream":false,"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}]}`)
		if strings.Contains(body, `"strict"`) {
			t.Fatalf("an absent strict key must be omitted on the wire:\n%s", body)
		}
	})

	// (a) A non-function tool interleaved between two function tools must not
	// shift the strict match: the second function tool's strict:true lands on
	// it (and nowhere else). The provider drops the non-function tool later.
	t.Run("interleaved-non-function-shifts-nothing", func(t *testing.T) {
		body := run(t, `{"messages":[{"role":"user","content":"hi"}],"stream":false,"tools":[`+
			`{"type":"function","function":{"name":"f1"}},`+
			`{"type":"web_search"},`+
			`{"type":"function","function":{"name":"f2","strict":true}}]}`)
		if strings.Contains(body, "web_search") {
			t.Fatalf("non-function tool must not reach the responses wire:\n%s", body)
		}
		if !strings.Contains(body, `{"type":"function","name":"f1"}`) {
			t.Fatalf("f1 must be present with NO strict key:\n%s", body)
		}
		if !strings.Contains(body, `{"type":"function","name":"f2","strict":true}`) {
			t.Fatalf("strict:true must land on the second function tool (f2):\n%s", body)
		}
	})

	// (b) Two SAME-NAMED function tools with [strict:true, strict:false] must
	// carry their own values IN ORDER — the from-cursor consumes matches in
	// sequence instead of last-write-wins clobbering the first entry.
	t.Run("duplicate-names-consume-in-order", func(t *testing.T) {
		body := run(t, `{"messages":[{"role":"user","content":"hi"}],"stream":false,"tools":[`+
			`{"type":"function","function":{"name":"f","strict":true}},`+
			`{"type":"function","function":{"name":"f","strict":false}}]}`)
		const want = `"tools":[{"type":"function","name":"f","strict":true},{"type":"function","name":"f","strict":false}]`
		if !strings.Contains(body, want) {
			t.Fatalf("duplicate names must carry strict in order:\n got %s\nwant %s", body, want)
		}
	})

	t.Run("user-carried", func(t *testing.T) {
		body := run(t, `{"messages":[{"role":"user","content":"hi"}],"stream":false,"user":"u-42"}`)
		if !strings.Contains(body, `"user":"u-42"`) {
			t.Fatalf("user not carried to the wire:\n%s", body)
		}
	})

	// CC-lane byte-identity pin (NFR-5): on a chat-completions model the gated
	// strict/user setter must NOT run, so neither key reaches the outbound
	// chat-completions body even when the request carries them.
	t.Run("cc-lane-strict-and-user-absent", func(t *testing.T) {
		body := runCC(t, `{"messages":[{"role":"user","content":"hi"}],"stream":false,"user":"u-42","tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"},"strict":true}}]}`)
		if strings.Contains(body, `"strict"`) {
			t.Fatalf("strict must NOT reach the CC-lane outbound body:\n%s", body)
		}
		if strings.Contains(body, `"user":`) {
			t.Fatalf("user must NOT reach the CC-lane outbound body:\n%s", body)
		}
	})

	// Stronger duplicate/interleave hazard: a non-function tool sandwiched
	// between two same-named function tools with opposite strict values must
	// keep strict:true on the first and strict:false on the second (in order).
	// A naive from-0 matcher would clobber the first with false and drop strict
	// on the second.
	t.Run("interleaved-duplicate-names-consume-in-order", func(t *testing.T) {
		body := run(t, `{"messages":[{"role":"user","content":"hi"}],"stream":false,"tools":[`+
			`{"type":"function","function":{"name":"f","strict":true}},`+
			`{"type":"web_search"},`+
			`{"type":"function","function":{"name":"f","strict":false}}]}`)
		if strings.Contains(body, "web_search") {
			t.Fatalf("non-function tool must not reach the responses wire:\n%s", body)
		}
		const want = `"tools":[{"type":"function","name":"f","strict":true},{"type":"function","name":"f","strict":false}]`
		if !strings.Contains(body, want) {
			t.Fatalf("interleaved duplicate names must carry strict in order:\n got %s\nwant %s", body, want)
		}
	})
}

// TestResponsesLane_EncryptedOnly_RealProvider_RoleFirst is the lane-level twin
// of the encrypted-only role fix: a REAL ResponsesProvider stream that carries
// only an encrypted reasoning item (no text delta) must render a role-first CC
// stream — first client-visible chunk delta.role="assistant", then the
// reasoning_details chunk, then finish, then [DONE]. The AC-CHK-1 matrix row
// is unaffected (its fixture also carries a text delta, so firstChunk is
// already false by the time the done arm runs).
func TestResponsesLane_EncryptedOnly_RealProvider_RoleFirst(t *testing.T) {
	srv, _ := laneServer(t, func(w http.ResponseWriter, _ []byte) {
		writeSSE(w,
			`{"type":"response.created","response":{"id":"r","model":"glm-4-flash","created_at":1}}`,
			`{"type":"response.output_item.done","item":{"type":"reasoning","id":"rs_only","encrypted_content":"ENC-ONLY"},"output_index":0}`,
			`{"type":"response.completed","response":{"id":"r","model":"glm-4-flash","created_at":1,"status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
	})
	req, err := runLane(t, srv, models.APITypeResponses, true, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if err != nil {
		t.Fatalf("executeInternalRequest: %v", err)
	}
	out := req.buffer.GetAllRawBytes()
	if role, _ := firstChunkDeltaRole(out); role != "assistant" {
		t.Fatalf("first client-visible chunk role = %q, want assistant (encrypted-only real provider):\n%s", role, out)
	}
	if !strings.Contains(string(out), `"reasoning_details"`) {
		t.Fatalf("reasoning_details chunk missing:\n%s", out)
	}
	s := string(out)
	roleIdx := strings.Index(s, `"role":"assistant"`)
	detailsIdx := strings.Index(s, `"reasoning_details"`)
	finishIdx := strings.Index(s, `"finish_reason":"stop"`)
	doneIdx := strings.LastIndex(s, "data: [DONE]")
	if !(roleIdx >= 0 && roleIdx < detailsIdx && detailsIdx < finishIdx && finishIdx < doneIdx) {
		t.Fatalf("bad sequence (role=%d details=%d finish=%d done=%d):\n%s", roleIdx, detailsIdx, finishIdx, doneIdx, s)
	}
}
