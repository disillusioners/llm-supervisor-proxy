package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// =============================================================================
// Usage (T1.14 / T1.14a, ruling R1, Issue 4).
//
// Decision recorded here as pins:
//
//   - STREAMING CARRIER: usage rides the terminal (done) event only — the
//     done StreamEvent's Response carries Usage (the three ints the executor
//     already reads) AND UsageDetails (the typed breakdowns the executor's
//     terminal usage chunk reads on the responses lane).
//   - NON-STREAM CARRIER: the same ChatCompletionResponse.UsageDetails, put
//     on the wire inside the usage object by ChatCompletionResponse.MarshalJSON
//     — because the race executor marshals the typed response with
//     json.Marshal(resp) and writes those bytes verbatim, a json:"-" field
//     plus a nil-gated marshaler is the only carrier that does not touch the
//     shared Usage struct.
//
// The zero-leakage fixtures at the bottom run through the REAL OpenAI
// provider (the shared chat-completions decode/re-marshal path) with CC
// bodies that already carry *_tokens_details, and compare against bytes
// captured on the base commit BEFORE this widening existed.
// =============================================================================

// ccLaneNonStreamPreChangeWire is json.Marshal(resp) for the OpenAI provider
// decoding r4NonStreamBody, captured at f852ca8 (before UsageDetails and
// MarshalJSON existed). r4NonStreamBody carries prompt_tokens_details and
// completion_tokens_details; today's bytes drop them.
const ccLaneNonStreamPreChangeWire = `{"id":"021792228916816e0fa5d59a7b50e9f748f37815b909e28fc8f09","object":"chat.completion","created":1792228917,"model":"deepseek-v4.1-flash","choices":[{"index":0,"message":{"role":"assistant","content":"R4-OK","reasoning_content":"The user wants me to reply with exactly \"R4-OK\". Simple."},"finish_reason":"stop"}],"usage":{"prompt_tokens":38,"completion_tokens":21,"total_tokens":59}}`

// ccLaneStreamDonePreChangeWire is the same capture for the done event of
// the r4SSEChunks stream (chunks 15/16 carry the detail objects on-stream).
const ccLaneStreamDonePreChangeWire = `{"id":"021792228926870f0a583d75381f7c0a662383f3247915e52a469","object":"chat.completion.chunk","created":1792228927,"model":"deepseek-v4.1-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"\u003c/system\u003e"},"finish_reason":"stop"}],"usage":{"prompt_tokens":38,"completion_tokens":28,"total_tokens":66}}`

// TestCCLane_UsageDetails_ZeroLeakage is the Issue-4 pin: a chat-completions
// body carrying *_tokens_details (verbatim R4 shapes) re-marshals to EXACTLY
// the pre-widening bytes through the shared decode/re-marshal path, on both
// the non-stream and the streaming entry point. The shared providers.Usage
// never picks the details up, so they are never re-emitted.
func TestCCLane_UsageDetails_ZeroLeakage(t *testing.T) {
	t.Run("non-stream", func(t *testing.T) {
		if !strings.Contains(r4NonStreamBody, `"prompt_tokens_details":{"cached_tokens":0}`) || !strings.Contains(r4NonStreamBody, `"completion_tokens_details":{"reasoning_tokens":16}`) {
			t.Fatalf("fixture precondition: r4NonStreamBody must carry both detail objects")
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(r4NonStreamBody))
		}))
		t.Cleanup(srv.Close)

		resp, err := NewOpenAIProvider("k", srv.URL).ChatCompletion(context.Background(), &ChatCompletionRequest{Model: "m", Messages: []ChatMessage{{Role: "user", Content: "hi"}}})
		if err != nil {
			t.Fatalf("ChatCompletion: %v", err)
		}
		if resp.Usage != (Usage{PromptTokens: 38, CompletionTokens: 21, TotalTokens: 59}) {
			t.Errorf("usage = %+v, want 38/21/59", resp.Usage)
		}
		if resp.UsageDetails != nil {
			t.Fatalf("the shared chat-completions decode must NEVER hydrate UsageDetails, got %+v", resp.UsageDetails)
		}
		wire, err := json.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if string(wire) != ccLaneNonStreamPreChangeWire {
			t.Fatalf("CC-lane re-marshal changed bytes:\n got %s\nwant %s", wire, ccLaneNonStreamPreChangeWire)
		}
	})

	t.Run("stream", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			var sb strings.Builder
			for _, chunk := range r4SSEChunks {
				sb.WriteString("data: " + chunk + "\n\n")
			}
			sb.WriteString("data: [DONE]\n\n")
			_, _ = w.Write([]byte(sb.String()))
		}))
		t.Cleanup(srv.Close)

		events, err := NewOpenAIProvider("k", srv.URL).StreamChatCompletion(context.Background(), &ChatCompletionRequest{Model: "m", Messages: []ChatMessage{{Role: "user", Content: "hi"}}})
		if err != nil {
			t.Fatalf("StreamChatCompletion: %v", err)
		}
		var done *StreamEvent
		for ev := range events {
			if ev.Type == "done" {
				copied := ev
				done = &copied
			}
		}
		if done == nil || done.Response == nil {
			t.Fatal("no done response")
		}
		if done.Response.Usage != (Usage{PromptTokens: 38, CompletionTokens: 28, TotalTokens: 66}) {
			t.Errorf("usage = %+v, want 38/28/66", done.Response.Usage)
		}
		if done.Response.UsageDetails != nil {
			t.Fatalf("the shared stream decode must NEVER hydrate UsageDetails, got %+v", done.Response.UsageDetails)
		}
		wire, err := json.Marshal(done.Response)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if string(wire) != ccLaneStreamDonePreChangeWire {
			t.Fatalf("CC-lane done re-marshal changed bytes:\n got %s\nwant %s", wire, ccLaneStreamDonePreChangeWire)
		}
	})
}

// TestSharedUsageStructIsNotWidened is the structural half of Issue 4: the
// shared Usage is exactly the three counters. The breakdowns live ONLY on
// ChatCompletionResponse.UsageDetails.
func TestSharedUsageStructIsNotWidened(t *testing.T) {
	usageType := reflect.TypeOf(Usage{})
	var names []string
	for i := 0; i < usageType.NumField(); i++ {
		field := usageType.Field(i)
		names = append(names, field.Name)
		if tag := field.Tag.Get("json"); tag != "prompt_tokens" && tag != "completion_tokens" && tag != "total_tokens" {
			t.Errorf("Usage.%s has json tag %q — a detail field must never live on the shared struct", field.Name, tag)
		}
	}
	if len(names) != 3 {
		t.Errorf("Usage fields = %v, want exactly the three counters", names)
	}
}

// TestResponsesUsage_TripleMapping: input/output/total map onto the CC-keyed
// triple on both paths.
func TestResponsesUsage_TripleMapping(t *testing.T) {
	unit := &responsesUsage{InputTokens: 11, OutputTokens: 3, TotalTokens: 14}
	if got := unit.toUsage(); got != (Usage{PromptTokens: 11, CompletionTokens: 3, TotalTokens: 14}) {
		t.Errorf("toUsage = %+v", got)
	}
	var nilUsage *responsesUsage
	if got := nilUsage.toUsage(); got != (Usage{}) {
		t.Errorf("nil usage = %+v, want zero", got)
	}
	if got := nilUsage.toDetails(); got != nil {
		t.Errorf("nil usage details = %+v, want nil", got)
	}

	// non-stream + stream end to end
	body := `{"id":"resp_t","object":"response","created_at":1,"status":"completed","model":"m","output":[],` + responsesUsageOnly + `}`
	resp, wire := nonStreamCall(t, responsesProviderAt(t, responsesServer(t, 200, body)))
	if resp.Usage != (Usage{PromptTokens: 9, CompletionTokens: 4, TotalTokens: 13}) {
		t.Errorf("non-stream usage = %+v", resp.Usage)
	}
	if !strings.Contains(wire, `"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13`) {
		t.Errorf("non-stream usage wire: %s", wire)
	}

	done := mustDone(t, collectStream(t, responsesStreamServer(t, sseBody(frame(`{"type":"response.completed","response":{`+respIDFields+`,"status":"completed","output":[],`+usageFull+`},"sequence_number":1}`)))))
	if done.Response.Usage != (Usage{PromptTokens: 9, CompletionTokens: 4, TotalTokens: 13}) {
		t.Errorf("stream usage = %+v", done.Response.Usage)
	}
	doneWire, _ := json.Marshal(done.Response)
	if !strings.Contains(string(doneWire), `"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13`) {
		t.Errorf("stream usage wire: %s", doneWire)
	}
}

// TestResponsesUsage_CCKeyedOnly: the Responses counter names never appear
// on the client-facing body.
func TestResponsesUsage_CCKeyedOnly(t *testing.T) {
	body := `{"id":"resp_k","object":"response","created_at":1,"status":"completed","model":"m","output":[],` + responsesUsageOnly + `}`
	_, wire := nonStreamCall(t, responsesProviderAt(t, responsesServer(t, 200, body)))
	for _, forbidden := range []string{"input_tokens", "output_tokens", "total_tokens_details"} {
		if strings.Contains(wire, forbidden) {
			t.Errorf("responses-keyed usage %s leaked: %s", forbidden, wire)
		}
	}
}

// TestResponsesUsage_Breakdowns_MappedWhenPresent: each detail sub-object is
// mapped independently, only when the upstream carried it.
func TestResponsesUsage_Breakdowns_MappedWhenPresent(t *testing.T) {
	details := func(in *int, out *int) *UsageDetails {
		u := &responsesUsage{InputTokens: 1, OutputTokens: 1, TotalTokens: 2}
		if in != nil {
			u.InputTokensDetails = &struct {
				CachedTokens int `json:"cached_tokens"`
			}{CachedTokens: *in}
		}
		if out != nil {
			u.OutputTokensDetails = &struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			}{ReasoningTokens: *out}
		}
		return u.toDetails()
	}
	three, one := 3, 1
	if got := details(&three, &one); got == nil || got.PromptTokensDetails.CachedTokens != 3 || got.CompletionTokensDetails.ReasoningTokens != 1 {
		t.Errorf("both = %+v", got)
	}
	if got := details(&three, nil); got == nil || got.PromptTokensDetails.CachedTokens != 3 || got.CompletionTokensDetails != nil {
		t.Errorf("input only = %+v", got)
	}
	if got := details(nil, &one); got == nil || got.PromptTokensDetails != nil || got.CompletionTokensDetails.ReasoningTokens != 1 {
		t.Errorf("output only = %+v", got)
	}
	if got := details(nil, nil); got != nil {
		t.Errorf("neither = %+v, want nil (absent ⇒ byte-identical)", got)
	}
	// Present-but-zero is still PRESENT: OpenAI's own Responses usage always
	// carries both detail objects, often with zero counts.
	zero := 0
	if got := details(&zero, &zero); got == nil || got.PromptTokensDetails.CachedTokens != 0 || got.CompletionTokensDetails.ReasoningTokens != 0 {
		t.Errorf("zero-valued details = %+v, want both present", got)
	}
}

// TestResponsesUsage_Breakdowns_AbsentByteIdentical: with the breakdowns
// absent, the response type's marshal is the default struct encoding.
func TestResponsesUsage_Breakdowns_AbsentByteIdentical(t *testing.T) {
	base := ChatCompletionResponse{
		ID: "resp_a", Object: "chat.completion", Created: 7, Model: "m",
		Choices: []Choice{{Index: 0, Message: &ChatMessage{Role: "assistant", Content: "x"}, FinishReason: "stop"}},
		Usage:   Usage{PromptTokens: 1, CompletionTokens: 2, TotalTokens: 3},
	}
	got, err := json.Marshal(base)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const want = `{"id":"resp_a","object":"chat.completion","created":7,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`
	if string(got) != want {
		t.Fatalf("absent breakdowns wire:\n got %s\nwant %s", got, want)
	}
	if strings.Contains(string(got), "tokens_details") {
		t.Errorf("absent breakdowns must emit no detail keys: %s", got)
	}
}

// TestChatCompletionResponse_MarshalJSON_NilDetailsByteIdentical: across
// varied response shapes, a nil UsageDetails marshals exactly like the
// default encoder (the alias type has no MarshalJSON) — on the Marshal path
// and on the Encoder path the internal handler uses.
func TestChatCompletionResponse_MarshalJSON_NilDetailsByteIdentical(t *testing.T) {
	cases := []ChatCompletionResponse{
		{},
		{ID: "id", Object: "chat.completion", Created: 1, Model: "m"},
		{Choices: []Choice{{Index: 0, Delta: &ChatMessage{Role: "assistant", Content: "<>& "}, FinishReason: ""}}},
		{Choices: []Choice{{Index: 0, Message: &ChatMessage{Role: "assistant", Content: nil, ToolCalls: []ToolCall{{ID: "c", Type: "function", Function: ToolCallFunction{Name: "f", Arguments: "{}"}}}, ReasoningContent: "r", ReasoningDetails: []ReasoningDetailEntry{{Type: ReasoningEncryptedType, ID: "rs", Data: "d"}}}, FinishReason: "tool_calls"}}, Usage: Usage{PromptTokens: 1, CompletionTokens: 2, TotalTokens: 3}},
		{Choices: []Choice{}, Usage: Usage{}},
	}
	for i, c := range cases {
		got, err := json.Marshal(c)
		if err != nil {
			t.Fatalf("case %d marshal: %v", i, err)
		}
		def, err := json.Marshal(chatCompletionResponseAlias(c))
		if err != nil {
			t.Fatalf("case %d alias marshal: %v", i, err)
		}
		if !bytes.Equal(got, def) {
			t.Errorf("case %d: MarshalJSON nil path diverged from the default encoder:\n got %s\ndef %s", i, got, def)
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		if err := enc.Encode(c); err != nil {
			t.Fatalf("case %d encode: %v", i, err)
		}
		if buf.String() != string(def)+"\n" {
			t.Errorf("case %d: Encoder path diverged:\n got %s\ndef %s\\n", i, buf.String(), def)
		}
	}
}

// TestChatCompletionResponse_MarshalJSON_DetailsNestedInUsage: with the
// breakdowns present the marshal is the same object with the details nested
// inside usage, after the three counters, in CC key form.
func TestChatCompletionResponse_MarshalJSON_DetailsNestedInUsage(t *testing.T) {
	base := ChatCompletionResponse{
		ID: "id", Object: "chat.completion", Created: 1, Model: "m",
		Choices: []Choice{{Index: 0, Message: &ChatMessage{Role: "assistant", Content: "x"}, FinishReason: "stop"}},
		Usage:   Usage{PromptTokens: 1, CompletionTokens: 2, TotalTokens: 3},
	}
	both := base
	both.UsageDetails = &UsageDetails{PromptTokensDetails: &PromptTokensDetails{CachedTokens: 4}, CompletionTokensDetails: &CompletionTokensDetails{ReasoningTokens: 5}}
	got, _ := json.Marshal(both)
	const wantBoth = `{"id":"id","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3,"prompt_tokens_details":{"cached_tokens":4},"completion_tokens_details":{"reasoning_tokens":5}}}`
	if string(got) != wantBoth {
		t.Errorf("both details:\n got %s\nwant %s", got, wantBoth)
	}

	onlyPrompt := base
	onlyPrompt.UsageDetails = &UsageDetails{PromptTokensDetails: &PromptTokensDetails{CachedTokens: 4}}
	got, _ = json.Marshal(onlyPrompt)
	const wantPrompt = `{"id":"id","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3,"prompt_tokens_details":{"cached_tokens":4}}}`
	if string(got) != wantPrompt {
		t.Errorf("prompt-only details:\n got %s\nwant %s", got, wantPrompt)
	}

	// A non-nil carrier with NO sub-objects adds nothing to the wire.
	empty := base
	empty.UsageDetails = &UsageDetails{}
	got, _ = json.Marshal(empty)
	def, _ := json.Marshal(chatCompletionResponseAlias(base))
	if string(got) != string(def) {
		t.Errorf("empty carrier changed bytes:\n got %s\ndef %s", got, def)
	}
}
