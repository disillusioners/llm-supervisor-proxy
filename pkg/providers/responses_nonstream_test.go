package providers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// =============================================================================
// Non-stream translation (T1.11 / D4): canned Responses JSON → the assembled
// chat-completions response, captured both as typed fields and as the exact
// bytes json.Marshal(resp) produces (the race executor marshals the typed
// response and writes it verbatim).
// =============================================================================

const responsesBodyText = `{"id":"resp_1","object":"response","created_at":1700000000,"status":"completed","model":"gpt-test","error":null,"incomplete_details":null,"output":[{"id":"msg_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Hello!","annotations":[]}]}],"usage":{"input_tokens":5,"input_tokens_details":{"cached_tokens":0},"output_tokens":2,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":7}}`

// responsesBodyToolCalls carries a reasoning item (summary + encrypted
// blob) followed by two function calls.
const responsesBodyToolCalls = `{"id":"resp_2","object":"response","created_at":1700000001,"status":"completed","model":"gpt-test","output":[{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"Thinking "},{"type":"summary_text","text":"hard"}],"encrypted_content":"enc-blob-1"},{"id":"fc_1","type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{\"location\":\"Tokyo\"}","status":"completed"},{"id":"fc_2","type":"function_call","call_id":"call_2","name":"get_time","arguments":"{\"tz\":\"JST\"}","status":"completed"}],"usage":{"input_tokens":9,"input_tokens_details":{"cached_tokens":3},"output_tokens":4,"output_tokens_details":{"reasoning_tokens":1},"total_tokens":13}}`

// responsesUsageOnly carries usage and nothing else — the base for the
// finish-reason precedence fixtures.
const responsesUsageOnly = `"usage":{"input_tokens":9,"input_tokens_details":{"cached_tokens":3},"output_tokens":4,"output_tokens_details":{"reasoning_tokens":1},"total_tokens":13}`

// responsesServer serves one canned body on every request.
func responsesServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// responsesProviderAt builds a responses-flavoured provider against srv.
func responsesProviderAt(t *testing.T, srv *httptest.Server) *ResponsesProvider {
	t.Helper()
	provider, err := NewProviderWithAPIType("openai", "test-key", srv.URL, APITypeResponses)
	if err != nil {
		t.Fatalf("NewProviderWithAPIType: %v", err)
	}
	rp, ok := provider.(*ResponsesProvider)
	if !ok {
		t.Fatalf("NewProviderWithAPIType returned %T, want *ResponsesProvider", provider)
	}
	return rp
}

// nonStreamCall performs one non-stream call and returns the typed response
// and its marshaled bytes.
func nonStreamCall(t *testing.T, rp *ResponsesProvider) (*ChatCompletionResponse, string) {
	t.Helper()
	resp, err := rp.ChatCompletion(context.Background(), &ChatCompletionRequest{
		Model:    "gpt-test",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}
	wire, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return resp, string(wire)
}

func TestResponsesNonStream_TextContent(t *testing.T) {
	resp, wire := nonStreamCall(t, responsesProviderAt(t, responsesServer(t, 200, responsesBodyText)))
	if len(resp.Choices) != 1 {
		t.Fatalf("len(Choices) = %d, want 1", len(resp.Choices))
	}
	msg := resp.Choices[0].Message
	if msg == nil || msg.Role != "assistant" || msg.Content != "Hello!" {
		t.Errorf("message = %+v, want assistant / Hello!", msg)
	}
	if resp.Choices[0].FinishReason != "stop" {
		t.Errorf("finish_reason = %q, want stop", resp.Choices[0].FinishReason)
	}
	if msg.ReasoningContent != "" || msg.ReasoningDetails != nil {
		t.Errorf("a text-only response must carry no reasoning fields: %+v", msg)
	}
	if !strings.Contains(wire, `"content":"Hello!"`) || strings.Contains(wire, `"reasoning_content"`) || strings.Contains(wire, `"reasoning_details"`) {
		t.Errorf("wire mismatch: %s", wire)
	}
}

// TestResponsesNonStream_SurfaceFields pins id / model / created / object:
// the upstream's own id and model are echoed (the group masker handles
// model masking downstream), created is the unix seconds value, and the
// object is the chat-completions discriminator.
func TestResponsesNonStream_SurfaceFields(t *testing.T) {
	resp, wire := nonStreamCall(t, responsesProviderAt(t, responsesServer(t, 200, responsesBodyText)))
	if resp.ID != "resp_1" || resp.Model != "gpt-test" || resp.Created != 1700000000 || resp.Object != "chat.completion" {
		t.Errorf("surface = %q %q %d %q, want resp_1 gpt-test 1700000000 chat.completion", resp.ID, resp.Model, resp.Created, resp.Object)
	}
	for _, forbidden := range []string{`"object":"response"`, `"created_at"`, `"input_tokens"`} {
		if strings.Contains(wire, forbidden) {
			t.Errorf("responses-shaped key %s leaked into the CC body: %s", forbidden, wire)
		}
	}
}

// TestResponsesNonStream_ToolCallsAndReasoning is the rich body golden: two
// function calls keep their order and carry NO per-call index key on the
// non-stream wire; summary parts become reasoning_content; the encrypted
// payload survives as a reasoning.encrypted entry in ReasoningDetails (the
// provider builds the message itself and never calls
// populateReasoningFromDetails, which would nil the details); finish_reason
// is tool_calls; usage is re-keyed to the chat-completions names.
func TestResponsesNonStream_ToolCallsAndReasoning(t *testing.T) {
	resp, wire := nonStreamCall(t, responsesProviderAt(t, responsesServer(t, 200, responsesBodyToolCalls)))
	if len(resp.Choices) != 1 || resp.Choices[0].Message == nil {
		t.Fatalf("malformed response: %+v", resp)
	}
	msg := resp.Choices[0].Message
	if len(msg.ToolCalls) != 2 {
		t.Fatalf("len(ToolCalls) = %d, want 2", len(msg.ToolCalls))
	}
	if msg.ToolCalls[0].ID != "call_1" || msg.ToolCalls[0].Type != "function" || msg.ToolCalls[0].Function.Name != "get_weather" || msg.ToolCalls[0].Function.Arguments != `{"location":"Tokyo"}` {
		t.Errorf("tool_calls[0] = %+v", msg.ToolCalls[0])
	}
	if msg.ToolCalls[1].ID != "call_2" || msg.ToolCalls[1].Function.Name != "get_time" {
		t.Errorf("tool_calls[1] = %+v", msg.ToolCalls[1])
	}
	if msg.ReasoningContent != "Thinking hard" {
		t.Errorf("reasoning_content = %q, want %q", msg.ReasoningContent, "Thinking hard")
	}
	if len(msg.ReasoningDetails) != 1 || msg.ReasoningDetails[0] != (ReasoningDetailEntry{Type: ReasoningEncryptedType, ID: "rs_1", Data: "enc-blob-1"}) {
		t.Errorf("reasoning_details = %+v, want one reasoning.encrypted entry", msg.ReasoningDetails)
	}
	if resp.Choices[0].FinishReason != "tool_calls" {
		t.Errorf("finish_reason = %q, want tool_calls", resp.Choices[0].FinishReason)
	}

	const want = `{"id":"resp_2","object":"chat.completion","created":1700000001,"model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"location\":\"Tokyo\"}"}},{"id":"call_2","type":"function","function":{"name":"get_time","arguments":"{\"tz\":\"JST\"}"}}],"reasoning_content":"Thinking hard","reasoning_details":[{"type":"reasoning.encrypted","id":"rs_1","data":"enc-blob-1"}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13,"prompt_tokens_details":{"cached_tokens":3},"completion_tokens_details":{"reasoning_tokens":1}}}`
	if wire != want {
		t.Fatalf("marshaled response mismatch:\n got %s\nwant %s", wire, want)
	}
}

// TestResponsesNonStream_FinishReasonPrecedence pins the binding precedence
// tool_calls > length > stop on non-stream bodies.
func TestResponsesNonStream_FinishReasonPrecedence(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "incomplete for max_output_tokens WITH a function call ⇒ tool_calls wins",
			body: `{"id":"resp_a","object":"response","created_at":1,"status":"incomplete","model":"m","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"f","arguments":"{}"}],` + responsesUsageOnly + `}`,
			want: "tool_calls",
		},
		{
			name: "incomplete for max_output_tokens, no calls ⇒ length",
			body: `{"id":"resp_b","object":"response","created_at":1,"status":"incomplete","model":"m","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"message","id":"msg_1","role":"assistant","status":"incomplete","content":[{"type":"output_text","text":"trunca","annotations":[]}]}],` + responsesUsageOnly + `}`,
			want: "length",
		},
		{
			name: "completed ⇒ stop",
			body: `{"id":"resp_c","object":"response","created_at":1,"status":"completed","model":"m","output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"done","annotations":[]}]}],` + responsesUsageOnly + `}`,
			want: "stop",
		},
		{
			name: "completed with a function call ⇒ tool_calls",
			body: `{"id":"resp_d","object":"response","created_at":1,"status":"completed","model":"m","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"f","arguments":"{}"}],` + responsesUsageOnly + `}`,
			want: "tool_calls",
		},
		{
			name: "reasoning-only output ⇒ stop (no text, no calls)",
			body: `{"id":"resp_e","object":"response","created_at":1,"status":"completed","model":"m","output":[{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"enc"}],` + responsesUsageOnly + `}`,
			want: "stop",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, _ := nonStreamCall(t, responsesProviderAt(t, responsesServer(t, 200, tc.body)))
			if resp.Choices[0].FinishReason != tc.want {
				t.Errorf("finish_reason = %q, want %q", resp.Choices[0].FinishReason, tc.want)
			}
		})
	}
}

// TestResponsesNonStream_IncompleteNonMaxOutputTokens_MapsToStop records a
// KNOWN LIMITATION as a pin: the ruled precedence names only max_output_tokens
// as the "length" trigger, so every other incomplete reason (the published
// enum also has content_filter, max_messages and steered) is reported as
// stop. Mapping content_filter to the chat-completions finish_reason of the
// same name would be a plan deviation and needs a ruling.
func TestResponsesNonStream_IncompleteNonMaxOutputTokens_MapsToStop(t *testing.T) {
	body := `{"id":"resp_f","object":"response","created_at":1,"status":"incomplete","model":"m","incomplete_details":{"reason":"content_filter"},"output":[],` + responsesUsageOnly + `}`
	resp, _ := nonStreamCall(t, responsesProviderAt(t, responsesServer(t, 200, body)))
	if resp.Choices[0].FinishReason != "stop" {
		t.Errorf("finish_reason = %q, want stop (known limitation: only max_output_tokens maps to length)", resp.Choices[0].FinishReason)
	}
}

// TestResponsesNonStream_RefusalAndMultiPartContent: refusal parts are
// surfaced as content (the CC message has no refusal channel — the stream
// twin does the same), and several output_text parts concatenate in order.
func TestResponsesNonStream_RefusalAndMultiPartContent(t *testing.T) {
	body := `{"id":"resp_r","object":"response","created_at":1,"status":"completed","model":"m","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"I cannot ","annotations":[]},{"type":"refusal","refusal":"help with that."}]}],` + responsesUsageOnly + `}`
	resp, wire := nonStreamCall(t, responsesProviderAt(t, responsesServer(t, 200, body)))
	if got := resp.Choices[0].Message.Content; got != "I cannot help with that." {
		t.Errorf("content = %v, want the concatenated text + refusal", got)
	}
	if strings.Contains(wire, `"refusal"`) {
		t.Errorf("refusal must not leak as a wire key on the CC body: %s", wire)
	}
}

// TestResponsesNonStream_EncryptedOnly keeps the blob when the response has
// no assistant text at all: ReasoningDetails is populated and is NOT nilled
// by populateReasoningFromDetails (the S5 hazard).
func TestResponsesNonStream_EncryptedOnly(t *testing.T) {
	body := `{"id":"resp_x","object":"response","created_at":1,"status":"completed","model":"m","output":[{"id":"rs_9","type":"reasoning","summary":[{"type":"summary_text","text":"quiet thought"}],"encrypted_content":"only-blob"}],` + responsesUsageOnly + `}`
	resp, wire := nonStreamCall(t, responsesProviderAt(t, responsesServer(t, 200, body)))
	msg := resp.Choices[0].Message
	if msg.Content != "" || msg.ReasoningContent != "quiet thought" {
		t.Errorf("message = %+v", msg)
	}
	if len(msg.ReasoningDetails) != 1 || msg.ReasoningDetails[0].Data != "only-blob" {
		t.Fatalf("encrypted entry lost: %+v", msg.ReasoningDetails)
	}
	// Prove the single-winner helper would have destroyed it, i.e. that the
	// provider really builds the message itself.
	twin := *msg
	populateReasoningFromDetails(&twin)
	if twin.ReasoningDetails != nil {
		t.Fatalf("precondition failed: populateReasoningFromDetails no longer nils details")
	}
	if !strings.Contains(wire, `"reasoning_details":[{"type":"reasoning.encrypted","id":"rs_9","data":"only-blob"}]`) {
		t.Errorf("encrypted entry missing from the wire: %s", wire)
	}
}

// TestResponsesNonStream_UsageDetails_Mapped (AC-USG-1): the upstream carries
// both detail objects ⇒ the CC response carries
// prompt_tokens_details.cached_tokens and
// completion_tokens_details.reasoning_tokens, nested inside usage after the
// three flat counters, and the typed carrier exposes them.
func TestResponsesNonStream_UsageDetails_Mapped(t *testing.T) {
	resp, wire := nonStreamCall(t, responsesProviderAt(t, responsesServer(t, 200, responsesBodyToolCalls)))
	if resp.Usage != (Usage{PromptTokens: 9, CompletionTokens: 4, TotalTokens: 13}) {
		t.Errorf("usage = %+v, want 9/4/13", resp.Usage)
	}
	if resp.UsageDetails == nil || resp.UsageDetails.PromptTokensDetails == nil || resp.UsageDetails.PromptTokensDetails.CachedTokens != 3 {
		t.Errorf("prompt_tokens_details not mapped: %+v", resp.UsageDetails)
	}
	if resp.UsageDetails == nil || resp.UsageDetails.CompletionTokensDetails == nil || resp.UsageDetails.CompletionTokensDetails.ReasoningTokens != 1 {
		t.Errorf("completion_tokens_details not mapped: %+v", resp.UsageDetails)
	}
	const wantUsage = `"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13,"prompt_tokens_details":{"cached_tokens":3},"completion_tokens_details":{"reasoning_tokens":1}}`
	if !strings.Contains(wire, wantUsage) {
		t.Errorf("usage = ...\n got %s\nwant %s", wire, wantUsage)
	}
	for _, forbidden := range []string{"input_tokens", "output_tokens"} {
		if strings.Contains(wire, forbidden) {
			t.Errorf("responses-keyed usage %s leaked: %s", forbidden, wire)
		}
	}
}

// TestResponsesNonStream_UsageDetails_Absent_ByteIdentical (AC-USG-1): with
// both detail objects absent the marshaled usage is exactly the
// pre-widening three-int shape — no detail keys — and equals the default
// struct encoding of the same response.
func TestResponsesNonStream_UsageDetails_Absent_ByteIdentical(t *testing.T) {
	body := `{"id":"resp_u","object":"response","created_at":1,"status":"completed","model":"m","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}`
	resp, wire := nonStreamCall(t, responsesProviderAt(t, responsesServer(t, 200, body)))
	if resp.UsageDetails != nil {
		t.Fatalf("UsageDetails = %+v, want nil when the upstream omits both details", resp.UsageDetails)
	}
	const want = `{"id":"resp_u","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`
	if wire != want {
		t.Fatalf("absent-details wire mismatch:\n got %s\nwant %s", wire, want)
	}
	// The custom marshaler's nil path must equal the DEFAULT encoder output
	// for the same value (the alias type has no MarshalJSON).
	def, err := json.Marshal(chatCompletionResponseAlias(*resp))
	if err != nil {
		t.Fatalf("marshal alias: %v", err)
	}
	if string(def) != wire {
		t.Errorf("MarshalJSON nil path diverged from the default encoder:\n got %s\ndef %s", wire, def)
	}
}

// TestResponsesNonStream_PartialDetails: each sub-object is independent — an
// upstream that sends only one of them gets only that one.
func TestResponsesNonStream_PartialDetails(t *testing.T) {
	body := `{"id":"resp_p","object":"response","created_at":1,"status":"completed","model":"m","output":[],"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7,"output_tokens_details":{"reasoning_tokens":4}}}`
	resp, wire := nonStreamCall(t, responsesProviderAt(t, responsesServer(t, 200, body)))
	if resp.UsageDetails == nil || resp.UsageDetails.PromptTokensDetails != nil || resp.UsageDetails.CompletionTokensDetails == nil || resp.UsageDetails.CompletionTokensDetails.ReasoningTokens != 4 {
		t.Errorf("partial details = %+v", resp.UsageDetails)
	}
	if !strings.Contains(wire, `"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7,"completion_tokens_details":{"reasoning_tokens":4}}`) || strings.Contains(wire, "prompt_tokens_details") {
		t.Errorf("partial details wire mismatch: %s", wire)
	}
}

// TestResponsesNonStream_Failed200IsTypedError: a failed generation can be
// reported inside an HTTP 200 (status "failed" + response.error). It is a
// typed *ProviderError, never an empty success, and the message is the
// upstream's.
func TestResponsesNonStream_Failed200IsTypedError(t *testing.T) {
	body := `{"id":"resp_fail","object":"response","created_at":1,"status":"failed","model":"m","error":{"code":"server_error","message":"The model failed to generate a response."},"output":[]}`
	_, err := responsesProviderAt(t, responsesServer(t, 200, body)).ChatCompletion(context.Background(), &ChatCompletionRequest{
		Model:    "m",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	})
	var providerErr *ProviderError
	if !errors.As(err, &providerErr) || providerErr == nil {
		t.Fatalf("err = %v (%T), want *ProviderError", err, err)
	}
	if providerErr.Message != "The model failed to generate a response." {
		t.Errorf("Message = %q", providerErr.Message)
	}
	if providerErr.ErrorCode != "server_error" || providerErr.StatusCode != 502 || !providerErr.Retryable {
		t.Errorf("providerErr = %+v, want code server_error / implied 502 / retryable", providerErr)
	}
}

// TestResponsesNonStream_UsageAbsentIsZeroUsage: an upstream that sends no
// usage yields the zero three-int object (the chat-completions wire always
// carries usage), never a Responses-shaped value.
func TestResponsesNonStream_UsageAbsentIsZeroUsage(t *testing.T) {
	body := `{"id":"resp_z","object":"response","created_at":1,"status":"completed","model":"m","output":[],"usage":null}`
	_, wire := nonStreamCall(t, responsesProviderAt(t, responsesServer(t, 200, body)))
	if !strings.HasSuffix(wire, `"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`) {
		t.Errorf("zero usage not emitted: %s", wire)
	}
}
