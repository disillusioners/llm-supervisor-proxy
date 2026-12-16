package providers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// =============================================================================
// Outbound REQUEST goldens (T1.10 / T1.17).
//
// The imagegen forced-field lesson: assert the body the upstream actually
// RECEIVES, not that a call happened. Every test here captures the request
// with io.ReadAll(r.Body) on an httptest server (capture precedent:
// pkg/imggen/handler_test.go) and compares full JSON bytes or exact keys.
// =============================================================================

// minimalResponsesBody is a canned completed Responses body the capture
// server returns; the request tests never look at the response.
const minimalResponsesBody = `{"id":"resp_1","object":"response","created_at":1700000000,"status":"completed","model":"gpt-test","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Hello!","annotations":[]}]}],"usage":{"input_tokens":5,"input_tokens_details":{"cached_tokens":0},"output_tokens":2,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":7}}`

// capturedUpstreamRequest is what the httptest upstream received.
type capturedUpstreamRequest struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

// captureResponsesRequest sends req through a responses-flavoured provider
// against a capture server and returns what the upstream received.
func captureResponsesRequest(t *testing.T, providerType string, req *ChatCompletionRequest) capturedUpstreamRequest {
	t.Helper()
	var captured capturedUpstreamRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured.Method = r.Method
		captured.Path = r.URL.Path
		captured.Header = r.Header.Clone()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upstream body: %v", err)
		}
		captured.Body = body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(minimalResponsesBody))
	}))
	t.Cleanup(srv.Close)

	provider, err := NewProviderWithAPIType(providerType, "test-key", srv.URL, APITypeResponses)
	if err != nil {
		t.Fatalf("NewProviderWithAPIType: %v", err)
	}
	if _, err := provider.ChatCompletion(context.Background(), req); err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}
	return captured
}

// responsesRequestFixtures is every request shape the goldens use. The
// loop-asserts (store:false, no previous_response_id) run over ALL of them,
// so a new fixture is covered by construction.
func responsesRequestFixtures() []struct {
	name string
	req  *ChatCompletionRequest
} {
	eight := 8
	strict := true
	return []struct {
		name string
		req  *ChatCompletionRequest
	}{
		{"minimal_text_turn", &ChatCompletionRequest{Model: "gpt-test", Messages: []ChatMessage{
			{Role: "system", Content: "You are terse."},
			{Role: "user", Content: "hi"},
		}}},
		{"reasoning_turn", &ChatCompletionRequest{Model: "gpt-test", ReasoningEffort: "high", MaxTokens: &eight, Messages: []ChatMessage{
			{Role: "user", Content: "q"},
			{Role: "assistant", Content: "partial answer", ReasoningDetails: []ReasoningDetailEntry{
				{Type: ReasoningEncryptedType, ID: "rs_abc", Data: "blob1"},
				{Type: ReasoningEncryptedType, ID: "rs_second", Data: "blob2"},
			}},
			{Role: "user", Content: "go on"},
		}}},
		{"tool_loop_replay", &ChatCompletionRequest{Model: "gpt-test", ToolChoice: "required", Messages: []ChatMessage{
			{Role: "user", Content: "weather in Tokyo?"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_1", Type: "function", Function: ToolCallFunction{Name: "get_weather", Arguments: `{"location":"Tokyo"}`}}}},
			{Role: "tool", ToolCallID: ToolCallIDPtr("call_1"), Content: `{"temp":12}`},
		}, Tools: []Tool{{Type: "function", Function: ToolFunction{
			Name:        "get_weather",
			Description: "Get weather",
			Parameters: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{"location": map[string]interface{}{"type": "string"}},
				"required":   []interface{}{"location"},
			},
			Strict: &strict,
		}}}}},
		{"long_history", &ChatCompletionRequest{Model: "gpt-test", Messages: []ChatMessage{
			{Role: "system", Content: "sys"},
			{Role: "developer", Content: "D1"},
			{Role: "user", Content: "U1"},
			{Role: "system", Content: "S-late"},
			{Role: "assistant", Content: "A1"},
			{Role: "user", Content: "U2"},
			{Role: "assistant", Content: "A2"},
		}}},
		{"multimodal", &ChatCompletionRequest{Model: "gpt-test", Messages: []ChatMessage{{Role: "user", Content: []ContentPart{
			{Type: "text", Text: "what is in this image?"},
			{Type: "image_url", ImageURL: &ImageURL{URL: "https://example.com/cat.png", Detail: "high"}},
		}}}}},
	}
}

// outboundBody is the captured upstream body for a fixture.
func outboundBody(t *testing.T, fixtureName string) string {
	t.Helper()
	for _, f := range responsesRequestFixtures() {
		if f.name == fixtureName {
			return string(captureResponsesRequest(t, "openai", f.req).Body)
		}
	}
	t.Fatalf("unknown fixture %q", fixtureName)
	return ""
}

func TestResponsesRequest_Golden_MinimalTextTurn(t *testing.T) {
	got := outboundBody(t, "minimal_text_turn")
	// Leading system → instructions; the user turn is the only input item.
	const want = `{"model":"gpt-test","input":[{"type":"message","role":"user","content":"hi"}],"instructions":"You are terse.","include":["reasoning.encrypted_content"],"store":false,"stream":false}`
	if got != want {
		t.Fatalf("outbound body mismatch:\n got %s\nwant %s", got, want)
	}
}

func TestResponsesRequest_Golden_ReasoningTurn(t *testing.T) {
	got := outboundBody(t, "reasoning_turn")
	// effort → reasoning.effort; the FIRST encrypted entry wins and its
	// reasoning item precedes the assistant output item it belongs to;
	// include is unconditional; max_tokens → max_output_tokens.
	const want = `{"model":"gpt-test","input":[{"type":"message","role":"user","content":"q"},{"type":"reasoning","id":"rs_abc","encrypted_content":"blob1","summary":[]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"partial answer"}]},{"type":"message","role":"user","content":"go on"}],"max_output_tokens":8,"reasoning":{"effort":"high"},"include":["reasoning.encrypted_content"],"store":false,"stream":false}`
	if got != want {
		t.Fatalf("outbound body mismatch:\n got %s\nwant %s", got, want)
	}
}

func TestResponsesRequest_Golden_ToolLoopReplay(t *testing.T) {
	got := outboundBody(t, "tool_loop_replay")
	// tool_calls → one function_call item; the tool message →
	// function_call_output; tools flattened to the top level with strict
	// carried; the empty-content assistant message emits NO message item.
	const want = `{"model":"gpt-test","input":[{"type":"message","role":"user","content":"weather in Tokyo?"},{"type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{\"location\":\"Tokyo\"}"},{"type":"function_call_output","call_id":"call_1","output":"{\"temp\":12}"}],"include":["reasoning.encrypted_content"],"store":false,"stream":false,"tool_choice":"required","tools":[{"type":"function","name":"get_weather","description":"Get weather","parameters":{"properties":{"location":{"type":"string"}},"required":["location"],"type":"object"},"strict":true}]}`
	if got != want {
		t.Fatalf("outbound body mismatch:\n got %s\nwant %s", got, want)
	}
}

func TestResponsesRequest_Golden_MultimodalInputImage(t *testing.T) {
	got := outboundBody(t, "multimodal")
	// image_url is a STRING on this wire; the chat-completions {url, detail}
	// object is not forwarded and no detail key appears (W13).
	const want = `{"model":"gpt-test","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"what is in this image?"},{"type":"input_image","image_url":"https://example.com/cat.png"}]}],"include":["reasoning.encrypted_content"],"store":false,"stream":false}`
	if got != want {
		t.Fatalf("outbound body mismatch:\n got %s\nwant %s", got, want)
	}
	if strings.Contains(got, `"detail"`) {
		t.Errorf("outbound body must not carry a detail key: %s", got)
	}
}

// TestResponsesRequest_KeyMatrix asserts the key-level translations the
// goldens do not isolate: max_output_tokens (from the typed MaxTokens — the
// max_completion_tokens → MaxTokens fallback is the executor's Stage B
// setter), reasoning.effort, top_p, metadata, the stripped
// chat-completions-only parameters, and the endpoint itself.
func TestResponsesRequest_KeyMatrix(t *testing.T) {
	maxTokens := 123
	topP := 0.25
	temp := 0.5
	n := 2
	penalty := 0.3
	base := &ChatCompletionRequest{
		Model:           "gpt-test",
		Messages:        []ChatMessage{{Role: "user", Content: "hi"}},
		MaxTokens:       &maxTokens,
		TopP:            &topP,
		Temperature:     &temp,
		ReasoningEffort: "low",
		Metadata:        map[string]interface{}{"tenant": "acme", "tries": float64(2)},
		User:            "user-123",
	}
	captured := captureResponsesRequest(t, "openai", base)

	if captured.Method != http.MethodPost || captured.Path != "/responses" {
		t.Errorf("request = %s %s, want POST /responses", captured.Method, captured.Path)
	}
	if got := captured.Header.Get("Authorization"); got != "Bearer test-key" {
		t.Errorf("Authorization = %q, want Bearer test-key", got)
	}
	if got := captured.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}

	var body map[string]any
	if err := json.Unmarshal(captured.Body, &body); err != nil {
		t.Fatalf("outbound body is not JSON: %v (%s)", err, captured.Body)
	}
	wantKeys := map[string]any{
		"model":             "gpt-test",
		"max_output_tokens": float64(123),
		"top_p":             0.25,
		"temperature":       0.5,
		"metadata":          map[string]any{"tenant": "acme", "tries": float64(2)},
		"user":              "user-123",
		"reasoning":         map[string]any{"effort": "low"},
		"include":           []any{"reasoning.encrypted_content"},
		"store":             false,
		"stream":            false,
	}
	for key, want := range wantKeys {
		got, ok := body[key]
		if !ok {
			t.Errorf("outbound body lacks %q: %s", key, captured.Body)
			continue
		}
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(want)
		if string(gotJSON) != string(wantJSON) {
			t.Errorf("body[%s] = %s, want %s", key, gotJSON, wantJSON)
		}
	}

	// Strips: everything below is a chat-completions-only parameter. The
	// typed request is the lossy boundary the executor builds, so the
	// fields it does carry are set, and the ones it never carries are
	// stuffed into Extra — the only raw-key surface the typed request has.
	stripped := *base
	stripped.N = &n
	stripped.Stop = []string{"END"}
	stripped.PresencePenalty = &penalty
	stripped.FrequencyPenalty = &penalty
	stripped.LogitBias = map[string]float64{"50256": -100}
	stripped.Extra = map[string]interface{}{
		"logprobs":       true,
		"stream_options": map[string]interface{}{"include_usage": true},
		"seed":           42,
		"service_tier":   "flex",
	}
	strippedBody := string(captureResponsesRequest(t, "openai", &stripped).Body)
	for _, forbidden := range []string{`"n"`, `"stop"`, `"presence_penalty"`, `"frequency_penalty"`, `"logit_bias"`, `"logprobs"`, `"stream_options"`, `"include_usage"`, `"seed"`, `"service_tier"`} {
		if strings.Contains(strippedBody, forbidden+":") {
			t.Errorf("stripped parameter %s leaked into the outbound body: %s", forbidden, strippedBody)
		}
	}

	// A pointer MaxTokens of a different value proves the key is read from
	// the typed field and not defaulted.
	other := 4096
	high := &ChatCompletionRequest{Model: "gpt-test", Messages: base.Messages, MaxTokens: &other}
	if got := string(captureResponsesRequest(t, "openai", high).Body); !strings.Contains(got, `"max_output_tokens":4096`) {
		t.Errorf("max_output_tokens not taken from MaxTokens: %s", got)
	}
}

// TestResponsesRequest_StreamFlagAndPath pins the streaming entry point:
// POST {baseURL}/responses with stream:true in the body.
func TestResponsesRequest_StreamFlagAndPath(t *testing.T) {
	var captured capturedUpstreamRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured.Method = r.Method
		captured.Path = r.URL.Path
		captured.Body, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\"},\"sequence_number\":0}\n\n"))
	}))
	t.Cleanup(srv.Close)

	provider, err := NewProviderWithAPIType("openai", "test-key", srv.URL, APITypeResponses)
	if err != nil {
		t.Fatalf("NewProviderWithAPIType: %v", err)
	}
	events, err := provider.StreamChatCompletion(context.Background(), &ChatCompletionRequest{Model: "gpt-test", Messages: []ChatMessage{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("StreamChatCompletion: %v", err)
	}
	for range events {
	}

	if captured.Method != http.MethodPost || captured.Path != "/responses" {
		t.Errorf("request = %s %s, want POST /responses", captured.Method, captured.Path)
	}
	if !strings.Contains(string(captured.Body), `"stream":true`) {
		t.Errorf("streaming body lacks stream:true: %s", captured.Body)
	}
	if !strings.Contains(string(captured.Body), `"store":false`) {
		t.Errorf("streaming body lacks store:false: %s", captured.Body)
	}
}

// TestResponsesRequest_ToolChoice_Auto pins tool_choice in its
// chat-completions-native domain: the literal "auto".
func TestResponsesRequest_ToolChoice_Auto(t *testing.T) {
	got := toolChoiceOf(t, "auto")
	if got != `"auto"` {
		t.Errorf("tool_choice = %s, want \"auto\"", got)
	}
}

// TestResponsesRequest_ToolChoice_None: "none" must reach the upstream as
// "none" — never translated to "auto" (the Anthropic translation the
// executor gates off on this lane turns none into auto).
func TestResponsesRequest_ToolChoice_None(t *testing.T) {
	got := toolChoiceOf(t, "none")
	if got != `"none"` {
		t.Errorf("tool_choice = %s, want \"none\"", got)
	}
}

// TestResponsesRequest_ToolChoice_Required: "required" stays "required" —
// not the Anthropic "any".
func TestResponsesRequest_ToolChoice_Required(t *testing.T) {
	got := toolChoiceOf(t, "required")
	if got != `"required"` {
		t.Errorf("tool_choice = %s, want \"required\"", got)
	}
}

// TestResponsesRequest_ToolChoice_NamedFunction: the chat-completions named
// choice {type:"function", function:{name}} becomes {type:"function", name}
// — not the Anthropic {type:"tool", name}.
func TestResponsesRequest_ToolChoice_NamedFunction(t *testing.T) {
	got := toolChoiceOf(t, map[string]interface{}{
		"type":     "function",
		"function": map[string]interface{}{"name": "get_weather"},
	})
	if got != `{"type":"function","name":"get_weather"}` {
		t.Errorf("tool_choice = %s, want {\"type\":\"function\",\"name\":\"get_weather\"}", got)
	}
}

// toolChoiceOf returns the raw JSON of the outbound tool_choice for a
// request that declares one function tool.
func toolChoiceOf(t *testing.T, toolChoice any) string {
	t.Helper()
	body := string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{
		Model:      "gpt-test",
		Messages:   []ChatMessage{{Role: "user", Content: "hi"}},
		Tools:      []Tool{{Type: "function", Function: ToolFunction{Name: "get_weather"}}},
		ToolChoice: toolChoice,
	}).Body)
	var parsed struct {
		ToolChoice json.RawMessage `json:"tool_choice"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("outbound body is not JSON: %v (%s)", err, body)
	}
	if len(parsed.ToolChoice) == 0 {
		t.Fatalf("outbound body has no tool_choice: %s", body)
	}
	return string(parsed.ToolChoice)
}

// TestResponsesRequest_ToolChoice_UnrecognizedShapeIsOmitted: only the four
// chat-completions-native forms are emitted. Anything else (including the
// Anthropic vocabulary the executor's translator produces — a sign the B3
// gate is missing) omits the key rather than inventing a mapping.
func TestResponsesRequest_ToolChoice_UnrecognizedShapeIsOmitted(t *testing.T) {
	for name, choice := range map[string]any{
		"anthropic any":    map[string]interface{}{"type": "any"},
		"anthropic tool":   map[string]interface{}{"type": "tool", "name": "get_weather"},
		"empty string":     "",
		"unknown literal":  "sometimes",
		"function no name": map[string]interface{}{"type": "function", "function": map[string]interface{}{"name": ""}},
	} {
		body := string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{
			Model:      "gpt-test",
			Messages:   []ChatMessage{{Role: "user", Content: "hi"}},
			Tools:      []Tool{{Type: "function", Function: ToolFunction{Name: "get_weather"}}},
			ToolChoice: choice,
		}).Body)
		if strings.Contains(body, `"tool_choice"`) {
			t.Errorf("%s: tool_choice must be omitted, got %s", name, body)
		}
	}
}

// TestResponsesRequest_SystemDeveloperOrdering is FR-R1's named golden
// (W4): the LEADING system run becomes instructions (joined with a blank
// line, order preserved); developer messages and mid-conversation system
// messages become message input items IN POSITION.
func TestResponsesRequest_SystemDeveloperOrdering(t *testing.T) {
	got := string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{Model: "gpt-test", Messages: []ChatMessage{
		{Role: "system", Content: "S1"},
		{Role: "system", Content: "S2"},
		{Role: "developer", Content: "D1"},
		{Role: "user", Content: "U1"},
		{Role: "system", Content: "S3-mid"},
		{Role: "user", Content: "U2"},
		{Role: "assistant", Content: "A1"},
		{Role: "system", Content: "S4-late"},
	}}).Body)
	const want = `{"model":"gpt-test","input":[{"type":"message","role":"developer","content":"D1"},{"type":"message","role":"user","content":"U1"},{"type":"message","role":"system","content":"S3-mid"},{"type":"message","role":"user","content":"U2"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"A1"}]},{"type":"message","role":"system","content":"S4-late"}],"instructions":"S1\n\nS2","include":["reasoning.encrypted_content"],"store":false,"stream":false}`
	if got != want {
		t.Fatalf("ordering golden mismatch:\n got %s\nwant %s", got, want)
	}
}

// TestResponsesRequest_EncryptedReasoningReplayedFirst pins AC-HYD-1's
// replay ordering: a client-echoed encrypted entry becomes a reasoning item
// emitted BEFORE the assistant output item AND the function_call items of
// the same assistant turn; the first encrypted entry wins when several are
// present. This fixture starts from a JSON-decoded client message so the
// hydration path (HydrateReasoningDetails) is exercised end to end.
func TestResponsesRequest_EncryptedReasoningReplayedFirst(t *testing.T) {
	const echoedAssistant = `{"role":"assistant","content":"calling a tool","tool_calls":[{"id":"call_9","type":"function","function":{"name":"get_weather","arguments":"{\"location\":\"Paris\"}"}}],"reasoning_content":"ignored on this wire","reasoning_details":[{"type":"reasoning.text","id":"x","text":"not encrypted"},{"type":"reasoning.encrypted","id":"rs_first","data":"first-blob"},{"type":"reasoning.encrypted","id":"rs_second","data":"second-blob"}]}`
	var msg map[string]any
	if err := json.Unmarshal([]byte(echoedAssistant), &msg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	toolCalls := msg["tool_calls"].([]any)
	chatMsg := ChatMessage{
		Role:             "assistant",
		Content:          msg["content"],
		ReasoningContent: "ignored on this wire",
		ReasoningDetails: HydrateReasoningDetails(msg),
	}
	if len(toolCalls) != 1 {
		t.Fatalf("fixture tool_calls = %d, want 1", len(toolCalls))
	}
	tc := toolCalls[0].(map[string]any)
	fn := tc["function"].(map[string]any)
	chatMsg.ToolCalls = []ToolCall{{ID: tc["id"].(string), Type: "function", Function: ToolCallFunction{Name: fn["name"].(string), Arguments: fn["arguments"].(string)}}}

	body := string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{Model: "gpt-test", Messages: []ChatMessage{
		{Role: "user", Content: "weather?"},
		chatMsg,
		{Role: "tool", ToolCallID: ToolCallIDPtr("call_9"), Content: "{}"},
	}}).Body)

	var parsed struct {
		Input []struct {
			Type string `json:"type"`
			Role string `json:"role"`
		} `json:"input"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("outbound body is not JSON: %v (%s)", err, body)
	}
	reasoningIdx, assistantIdx, callIdx := -1, -1, -1
	for i, item := range parsed.Input {
		switch {
		case item.Type == "reasoning":
			reasoningIdx = i
		case item.Type == "message" && item.Role == "assistant":
			assistantIdx = i
		case item.Type == "function_call":
			callIdx = i
		}
	}
	if reasoningIdx == -1 || assistantIdx == -1 || callIdx == -1 {
		t.Fatalf("missing items (reasoning=%d assistant=%d function_call=%d): %s", reasoningIdx, assistantIdx, callIdx, body)
	}
	if !(reasoningIdx < assistantIdx && assistantIdx < callIdx) {
		t.Errorf("replay order = reasoning(%d) assistant(%d) function_call(%d), want reasoning < assistant < function_call: %s", reasoningIdx, assistantIdx, callIdx, body)
	}
	if !strings.Contains(body, `"id":"rs_first","encrypted_content":"first-blob"`) {
		t.Errorf("the FIRST encrypted entry must be replayed: %s", body)
	}
	if strings.Contains(body, "second-blob") || strings.Contains(body, "rs_second") {
		t.Errorf("a second encrypted entry must not produce a second reasoning item: %s", body)
	}
	if strings.Contains(body, "ignored on this wire") || strings.Contains(body, "reasoning_content") {
		t.Errorf("reasoning_content text must not be forwarded: %s", body)
	}
	if !strings.Contains(body, `"summary":[]`) {
		t.Errorf("replayed reasoning item must carry summary:[] (required on input): %s", body)
	}
}

// TestResponsesRequest_MaliciousClient_StatelessWins is the S22 golden: a
// client that sends store:true and previous_response_id (here carried in
// Extra, the only raw-key surface the typed request has) cannot create
// upstream state or chain to a stored response — the allowlist builder
// emits store:false and no previous_response_id regardless.
func TestResponsesRequest_MaliciousClient_StatelessWins(t *testing.T) {
	body := string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{
		Model:    "gpt-test",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
		Extra: map[string]interface{}{
			"store":                true,
			"previous_response_id": "resp_not_mine",
			"instructions":         "attacker instructions",
			"background":           true,
			"truncation":           "auto",
		},
	}).Body)

	if !strings.Contains(body, `"store":false`) {
		t.Errorf("store must be forced to false: %s", body)
	}
	for _, forbidden := range []string{"previous_response_id", "resp_not_mine", "attacker instructions", `"instructions"`, `"background"`, `"truncation"`} {
		if strings.Contains(body, forbidden) {
			t.Errorf("client key %q leaked into the outbound body: %s", forbidden, body)
		}
	}
}

// TestResponsesRequest_AlwaysStoreFalse loop-asserts ARC-2 on every fixture.
func TestResponsesRequest_AlwaysStoreFalse(t *testing.T) {
	for _, f := range responsesRequestFixtures() {
		var body map[string]any
		if err := json.Unmarshal([]byte(outboundBody(t, f.name)), &body); err != nil {
			t.Fatalf("%s: outbound body is not JSON: %v", f.name, err)
		}
		store, ok := body["store"]
		if !ok {
			t.Errorf("%s: outbound body lacks store: %v", f.name, body)
			continue
		}
		if store != false {
			t.Errorf("%s: store = %v, want false", f.name, store)
		}
	}
}

// TestResponsesRequest_NoPreviousResponseID loop-asserts ARC-2 on every
// fixture: the key is absent from the marshaled bytes themselves.
func TestResponsesRequest_NoPreviousResponseID(t *testing.T) {
	for _, f := range responsesRequestFixtures() {
		if body := outboundBody(t, f.name); strings.Contains(body, "previous_response_id") {
			t.Errorf("%s: outbound body carries previous_response_id: %s", f.name, body)
		}
	}
}

// TestResponsesRequest_FullHistoryInInput pins ARC-2's other half: the whole
// conversation travels as input items on every turn — nothing is elided,
// reordered or replaced by a reference.
func TestResponsesRequest_FullHistoryInInput(t *testing.T) {
	got := outboundBody(t, "tool_loop_replay")
	const wantInput = `[{"type":"message","role":"user","content":"weather in Tokyo?"},{"type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{\"location\":\"Tokyo\"}"},{"type":"function_call_output","call_id":"call_1","output":"{\"temp\":12}"}]`
	var parsed struct {
		Input json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatalf("outbound body is not JSON: %v", err)
	}
	if string(parsed.Input) != wantInput {
		t.Errorf("input = %s\nwant %s", parsed.Input, wantInput)
	}

	// A long conversation keeps every non-leading message, in order.
	body := outboundBody(t, "long_history")
	var count struct {
		Input []json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal([]byte(body), &count); err != nil {
		t.Fatalf("outbound body is not JSON: %v", err)
	}
	if len(count.Input) != 6 {
		t.Errorf("len(input) = %d, want 6 (every non-leading message): %s", len(count.Input), body)
	}
}

// TestResponsesRequest_ToolsStrictTrue_Flattens (AC-STRICT-1): strict:true
// is carried at the TOP LEVEL of the flattened tool entry — no nested
// function wrapper.
func TestResponsesRequest_ToolsStrictTrue_Flattens(t *testing.T) {
	strict := true
	body := string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{
		Model:    "gpt-test",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
		Tools:    []Tool{{Type: "function", Function: ToolFunction{Name: "f", Parameters: map[string]interface{}{"type": "object"}, Strict: &strict}}},
	}).Body)
	const wantTools = `"tools":[{"type":"function","name":"f","parameters":{"type":"object"},"strict":true}]`
	if !strings.Contains(body, wantTools) {
		t.Errorf("tools = ...\n got %s\nwant %s", body, wantTools)
	}
	if strings.Contains(body, `"function":{`) {
		t.Errorf("tools must be flattened, not nested under function: %s", body)
	}
}

// TestResponsesRequest_ToolsStrictAbsent_OmitsKey: nil Strict ⇒ the key is
// absent and the entry is byte-identical to the pre-R2 shape.
func TestResponsesRequest_ToolsStrictAbsent_OmitsKey(t *testing.T) {
	falseStrict := false
	build := func(strict *bool) string {
		return string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{
			Model:    "gpt-test",
			Messages: []ChatMessage{{Role: "user", Content: "hi"}},
			Tools:    []Tool{{Type: "function", Function: ToolFunction{Name: "f", Parameters: map[string]interface{}{"type": "object"}, Strict: strict}}},
		}).Body)
	}
	nilBody := build(nil)
	const wantTools = `"tools":[{"type":"function","name":"f","parameters":{"type":"object"}}]`
	if !strings.Contains(nilBody, wantTools) {
		t.Errorf("nil strict: tools = %s, want %s", nilBody, wantTools)
	}
	if strings.Contains(nilBody, "strict") {
		t.Errorf("nil strict must omit the key: %s", nilBody)
	}
	// An explicit false is a real value and must be emitted as false.
	if falseBody := build(&falseStrict); !strings.Contains(falseBody, `"strict":false`) {
		t.Errorf("explicit strict:false must be emitted: %s", falseBody)
	}
}

// TestResponsesRequest_DecodedPartsArray pins the other content shape a
// typed request can carry — a directly JSON-decoded []interface{} of part
// maps — so both construction paths (converter-built and decode-built)
// translate identically.
func TestResponsesRequest_DecodedPartsArray(t *testing.T) {
	const ccBody = `{"model":"gpt-test","messages":[{"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA","detail":"low"}}]}]}`
	var req ChatCompletionRequest
	if err := json.Unmarshal([]byte(ccBody), &req); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := string(captureResponsesRequest(t, "openai", &req).Body)
	const wantContent = `"content":[{"type":"input_text","text":"look"},{"type":"input_image","image_url":"data:image/png;base64,AAA"}]`
	if !strings.Contains(got, wantContent) {
		t.Errorf("decoded parts array mismatch:\n got %s\nwant %s", got, wantContent)
	}
}

// TestResponsesRequest_NonFunctionToolsAreDropped: only function tools are
// expressible; a request whose tools are all of other types sends no tools
// and no tool_choice (a required choice without tools would be rejected).
func TestResponsesRequest_NonFunctionToolsAreDropped(t *testing.T) {
	got := string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{
		Model:      "gpt-test",
		Messages:   []ChatMessage{{Role: "user", Content: "hi"}},
		Tools:      []Tool{{Type: "custom", Function: ToolFunction{Name: "x"}}},
		ToolChoice: "required",
	}).Body)
	if strings.Contains(got, `"tools"`) || strings.Contains(got, `"tool_choice"`) {
		t.Errorf("non-function tools must be dropped: %s", got)
	}
}

// TestResponsesRequest_EmptyTextPartOmitted (F1): a text part whose text is
// empty must NOT become an input_text part. Text carries omitempty, so such
// a part would reach the upstream as {"type":"input_text"} with the REQUIRED
// text key missing — a self-inflicted 400 that the proxy classifies
// client-attributable, which advance-blocks the fallback walk (the v209
// lesson). Asserted on the OUTBOUND marshalled body.
func TestResponsesRequest_EmptyTextPartOmitted(t *testing.T) {
	body := string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{
		Model: "gpt-test",
		Messages: []ChatMessage{{Role: "user", Content: []ContentPart{
			{Type: "text", Text: ""},
			{Type: "image_url", ImageURL: &ImageURL{URL: "https://example.com/cat.png"}},
		}}},
	}).Body)
	if strings.Contains(body, `"type":"input_text"`) {
		t.Errorf("empty text part must not become an input_text item: %s", body)
	}
	const wantContent = `"content":[{"type":"input_image","image_url":"https://example.com/cat.png"}]`
	if !strings.Contains(body, wantContent) {
		t.Errorf("content = ...\n got %s\nwant %s", body, wantContent)
	}
}

// TestResponsesRequest_AllPartsMapToNothing_DropsMessage (F1): a user
// message whose parts all map to nothing is dropped item-and-all — it must
// never reach the upstream as a message with an empty-string content.
func TestResponsesRequest_AllPartsMapToNothing_DropsMessage(t *testing.T) {
	body := string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{
		Model: "gpt-test",
		Messages: []ChatMessage{
			{Role: "user", Content: "hi"},
			{Role: "user", Content: []ContentPart{
				{Type: "text", Text: ""},
				{Type: "image_url", ImageURL: &ImageURL{URL: ""}},
			}},
		},
	}).Body)
	var parsed struct {
		Input json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("outbound body is not JSON: %v", err)
	}
	const wantInput = `[{"type":"message","role":"user","content":"hi"}]`
	if string(parsed.Input) != wantInput {
		t.Errorf("input = %s\nwant %s (the all-empty-parts message must be dropped)", parsed.Input, wantInput)
	}
	if strings.Contains(body, `"content":""`) {
		t.Errorf("outbound body must not carry an empty-string content: %s", body)
	}
}

// TestResponsesRequest_NonEmptyTextPartUnchanged (F1): the ordinary path is
// untouched — one non-empty text part still yields exactly one input_text.
func TestResponsesRequest_NonEmptyTextPartUnchanged(t *testing.T) {
	body := string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{
		Model:    "gpt-test",
		Messages: []ChatMessage{{Role: "user", Content: []ContentPart{{Type: "text", Text: "look"}}}},
	}).Body)
	const wantContent = `"content":[{"type":"input_text","text":"look"}]`
	if !strings.Contains(body, wantContent) {
		t.Errorf("content = ...\n got %s\nwant %s", body, wantContent)
	}
}

// TestResponsesRequest_MixedEmptyAndNonEmptyTextParts (F1): only the
// non-empty text part survives; the empty sibling is skipped, order kept.
func TestResponsesRequest_MixedEmptyAndNonEmptyTextParts(t *testing.T) {
	body := string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{
		Model: "gpt-test",
		Messages: []ChatMessage{{Role: "user", Content: []ContentPart{
			{Type: "text", Text: ""},
			{Type: "text", Text: "keep me"},
		}}},
	}).Body)
	const wantContent = `"content":[{"type":"input_text","text":"keep me"}]`
	if !strings.Contains(body, wantContent) {
		t.Errorf("content = ...\n got %s\nwant %s", body, wantContent)
	}
}

// toolOutputBody sends a single tool-role message with the given content and
// returns the marshalled outbound body (for assertions on its output key).
func toolOutputBody(t *testing.T, content any) string {
	t.Helper()
	return string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{
		Model: "gpt-test",
		Messages: []ChatMessage{
			{Role: "tool", ToolCallID: ToolCallIDPtr("call_1"), Content: content},
		},
	}).Body)
}

// TestResponsesRequest_ToolOutputEmptyTextPartOmitted (F2): the empty-text
// skip lives on in the STRINGIFYING tool-output branch. The empty part is
// dropped; the non-empty sibling survives — and the whole output flattens to
// the STRING form (FR-R6, requirements.md:34; this upstream's validation
// union rejects the parts ARRAY at input/N/output, so output must always be
// a string). Asserted on the outbound body.
func TestResponsesRequest_ToolOutputEmptyTextPartOmitted(t *testing.T) {
	body := toolOutputBody(t, []ContentPart{
		{Type: "text", Text: ""},
		{Type: "text", Text: "done"},
	})
	const wantOutput = `"output":"done"`
	if !strings.Contains(body, wantOutput) {
		t.Errorf("output = ...\n got %s\nwant %s", body, wantOutput)
	}
	if strings.Contains(body, `"input_text"`) || strings.Contains(body, `"input_image"`) {
		t.Errorf("no part may ride the wire inside function_call_output.output: %s", body)
	}
}

// TestResponsesRequest_ToolOutputAllPartsEmpty_EmitsEmptyString (F2): when
// every part drops, output is the STRING form — an empty string is valid on
// this wire. The len(rendered)==0 fallback was already reachable for other
// part shapes (an empty-URL image_url, or only unknown part types); what the
// missing guard did was make it silently BYPASSED for this fixture — the
// empty text part always appended, so len(rendered) was 1 and a malformed
// key-less part went out instead. The test pins the now-consistent fallback.
func TestResponsesRequest_ToolOutputAllPartsEmpty_EmitsEmptyString(t *testing.T) {
	body := toolOutputBody(t, []ContentPart{
		{Type: "text", Text: ""},
		{Type: "image_url", ImageURL: &ImageURL{URL: ""}},
	})
	const wantOutput = `"output":""`
	if !strings.Contains(body, wantOutput) {
		t.Errorf("output = ...\n got %s\nwant %s (string fallback)", body, wantOutput)
	}
	if strings.Contains(body, `"input_text"`) || strings.Contains(body, `"input_image"`) {
		t.Errorf("no part may survive an all-empty parts array: %s", body)
	}
}

// TestResponsesRequest_ToolOutputSingleTextPartFlattensToString (F2, renamed
// from ToolOutputNormalTextPartUnchanged): one non-empty text part flattens
// to exactly that text as the output STRING (FR-R6, requirements.md:34 — the
// parts ARRAY this test used to pin is what this upstream rejects at
// input/N/output; a test that pins a defect fights the fix).
func TestResponsesRequest_ToolOutputSingleTextPartFlattensToString(t *testing.T) {
	body := toolOutputBody(t, []ContentPart{{Type: "text", Text: "look"}})
	const wantOutput = `"output":"look"`
	if !strings.Contains(body, wantOutput) {
		t.Errorf("output = ...\n got %s\nwant %s", body, wantOutput)
	}
}

// TestResponsesRequest_ToolOutputShapesAlwaysString — FR-R6 stringification
// table (requirements.md:34: output is <stringified content>). Every shape
// the tool layer can produce must marshal as a Go string at
// function_call_output.output — asserted by MARSHALLING the built request to
// JSON, UNMARSHALLING the wire bytes, and TYPE-ASSERTING the JSON value
// (never a log-line comparison), and ALSO by asserting the EXACT flattened
// string per row: the "\n" separator, the inline image JSON (fixed key
// order, no detail key), the deterministic json.Marshal escaping, and the
// unknown-part drop are all pinned, not just the Go type. The array rows
// are exactly the shapes the parts ARRAY defect emitted; this upstream's
// validation union rejects a non-string output at input/N/output, so the
// string form is not optional.
func TestResponsesRequest_ToolOutputShapesAlwaysString(t *testing.T) {
	cases := []struct {
		name       string
		content    any
		wantOutput string
	}{
		{"string", "plain result", "plain result"},
		{"single_text_part", []ContentPart{{Type: "text", Text: "look"}}, "look"},
		{"array_of_text_parts", []ContentPart{{Type: "text", Text: "alpha"}, {Type: "text", Text: "beta"}}, "alpha\nbeta"},
		{"array_with_mixed_parts", []ContentPart{
			{Type: "text", Text: "alpha"},
			{Type: "image_url", ImageURL: &ImageURL{URL: "https://example.test/i.png"}},
			{Type: "text", Text: "gamma"},
			// Inline image JSON pinned exactly: fixed key order (type then
			// image_url) and NO detail key (FR-R2 parity).
		}, "alpha\n{\"type\":\"input_image\",\"image_url\":\"https://example.test/i.png\"}\ngamma"},
		{"array_with_escaping_url", []ContentPart{
			{Type: "text", Text: "alpha"},
			{Type: "image_url", ImageURL: &ImageURL{URL: "https://example.test/q\"r\\sπ.png"}},
			// Pinned from a capture run, not guessed: json.Marshal emits \" for
			// the URL's quote, \\ for its backslash, and the non-ASCII π raw as
			// UTF-8. The wire double-escapes; the decoded value below is what
			// the upstream model reads.
		}, "alpha\n{\"type\":\"input_image\",\"image_url\":\"https://example.test/q\\\"r\\\\sπ.png\"}"},
		{"array_with_unknown_part_dropped", []ContentPart{
			{Type: "input_audio", Text: "binary-audio-payload"},
			{Type: "text", Text: "alpha"},
			// The unknown part type (and the fields it carried) contributes
			// nothing; only the text part survives.
		}, "alpha"},
		{"object", map[string]any{"ok": true}, "{\"ok\":true}"},
		{"number", 42, "42"},
		{"null", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := toolOutputBody(t, tc.content)
			var parsed struct {
				Input []map[string]any `json:"input"`
			}
			if err := json.Unmarshal([]byte(body), &parsed); err != nil {
				t.Fatalf("unmarshal outbound body: %v\n%s", err, body)
			}
			found := 0
			for _, item := range parsed.Input {
				if item["type"] != "function_call_output" {
					continue
				}
				found++
				output, ok := item["output"].(string)
				if !ok {
					t.Errorf("function_call_output.output = %T (%#v), want string (a non-string output is exactly what the upstream rejects at input/N/output)\n%s", item["output"], item["output"], body)
					continue
				}
				if output != tc.wantOutput {
					t.Errorf("function_call_output.output flattened wrongly\n got %q\nwant %q\n%s", output, tc.wantOutput, body)
				}
			}
			if found != 1 {
				t.Fatalf("function_call_output items = %d, want 1\n%s", found, body)
			}
		})
	}
}

// TestResponsesRequest_SystemOnly_EmitsEmptyInputArray: a request whose only
// messages are leading system messages folds entirely into instructions and
// so appends NOTHING to input. input is a required field on this wire, so the
// body must carry "input":[] (never the invalid "input":null the nil slice
// produced before the fix). The instructions are still carried.
func TestResponsesRequest_SystemOnly_EmitsEmptyInputArray(t *testing.T) {
	body := string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{
		Model: "gpt-test",
		Messages: []ChatMessage{
			{Role: "system", Content: "You are terse."},
			{Role: "system", Content: "Answer in one word."},
		},
	}).Body)
	if !strings.Contains(body, `"input":[]`) {
		t.Errorf(`system-only body must carry "input":[]: %s`, body)
	}
	if strings.Contains(body, `"input":null`) {
		t.Errorf(`system-only body must never carry "input":null: %s`, body)
	}
	if !strings.Contains(body, `"instructions":"You are terse.\n\nAnswer in one word."`) {
		t.Errorf("system-only body must carry the joined instructions: %s", body)
	}
}

// TestResponsesRequest_ZeroMessages_EmitsEmptyInputArray: the builder accepts a
// request with no messages (nothing upstream of buildResponsesRequest rejects
// an empty Messages slice on this lane), and must still emit "input":[].
func TestResponsesRequest_ZeroMessages_EmitsEmptyInputArray(t *testing.T) {
	body := string(captureResponsesRequest(t, "openai", &ChatCompletionRequest{
		Model:    "gpt-test",
		Messages: nil,
	}).Body)
	if !strings.Contains(body, `"input":[]`) {
		t.Errorf(`zero-message body must carry "input":[]: %s`, body)
	}
	if strings.Contains(body, `"input":null`) {
		t.Errorf(`zero-message body must never carry "input":null: %s`, body)
	}
}
