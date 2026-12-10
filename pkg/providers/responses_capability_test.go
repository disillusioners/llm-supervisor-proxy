package providers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/toolrepair"
)

// =============================================================================
// Capability widening (T1.15b / B2) and construction identity (T1.15 / B1).
//
// The proxy attaches attribution / debug / repair state through capability
// interfaces (capabilities.go). An embedding provider must satisfy them by
// delegating to its embedded base — proven here BEHAVIOURALLY: the headers
// reach the upstream, the debug artifact is written, the repairer repairs.
// =============================================================================

// Compile-time proof that the responses provider carries every capability.
var (
	_ Provider                    = (*ResponsesProvider)(nil)
	_ SessionAttributionSetter    = (*ResponsesProvider)(nil)
	_ DebugContextSetter          = (*ResponsesProvider)(nil)
	_ RepairerSetter              = (*ResponsesProvider)(nil)
	_ openCodeAttributionAttacher = (*ResponsesProvider)(nil)
)

// stubProvider is a Provider that implements none of the capabilities.
type stubProvider struct{}

func (stubProvider) Name() string { return "stub" }
func (stubProvider) ChatCompletion(ctx context.Context, req *ChatCompletionRequest) (*ChatCompletionResponse, error) {
	return &ChatCompletionResponse{}, nil
}
func (stubProvider) StreamChatCompletion(ctx context.Context, req *ChatCompletionRequest) (<-chan StreamEvent, error) {
	ch := make(chan StreamEvent)
	close(ch)
	return ch, nil
}
func (stubProvider) IsRetryable(err error) bool { return false }

// captureHeadersServer records the headers of the first request and answers
// with a minimal completed Responses body.
func captureHeadersServer(t *testing.T) (*httptest.Server, *http.Header) {
	t.Helper()
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(minimalResponsesBody))
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

// TestResponsesCapability_NameIsRealProviderType: Name() is the provider
// identity NewProvider was called with — for every OpenAI-compatible
// identity that can carry the responses api_type.
func TestResponsesCapability_NameIsRealProviderType(t *testing.T) {
	for _, providerType := range []string{"openai", "zhipu", "zai", "grok", "deepseek", "azure", "opencode", "opencode-go", "lightllm", "openrouter"} {
		provider, err := NewProviderWithAPIType(providerType, "k", "http://example.invalid/v1", APITypeResponses)
		if err != nil {
			t.Fatalf("%s: NewProviderWithAPIType: %v", providerType, err)
		}
		rp, ok := provider.(*ResponsesProvider)
		if !ok {
			t.Fatalf("%s: got %T, want *ResponsesProvider", providerType, provider)
		}
		if rp.Name() != providerType {
			t.Errorf("Name() = %q, want the real provider type %q", rp.Name(), providerType)
		}
		if rp.OpenAIProvider == nil || rp.OpenAIProvider.Name() != "openai" {
			t.Errorf("%s: the embedded base must be the shared OpenAI provider", providerType)
		}
	}
}

// TestResponsesCapability_OpenCodeGoAttributionSurvives is the B2 headline:
// the flagship opencode-go secondary keeps x-opencode-session + User-Agent
// on the RESPONSES wire. AttachOpenCodeGoAttribution reaches the embedded
// base through the capability interface; the session id is the documented
// opencode shape and stable for a conversation.
func TestResponsesCapability_OpenCodeGoAttributionSurvives(t *testing.T) {
	srv, headers := captureHeadersServer(t)
	provider, err := NewProviderWithAPIType(string(ProviderOpencodeGo), "k", srv.URL, APITypeResponses)
	if err != nil {
		t.Fatalf("NewProviderWithAPIType: %v", err)
	}
	AttachOpenCodeGoAttribution(provider, "conversation-key", "model-id", "cred-1")
	if _, err := provider.ChatCompletion(context.Background(), &ChatCompletionRequest{Model: "m"}); err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}

	session := headers.Get("x-opencode-session")
	if !openCodeGoSessionShape.MatchString(session) {
		t.Errorf("x-opencode-session = %q, want the opencode shape ses_ + 12 hex + 14 base62", session)
	}
	if want := DeriveOpenCodeGoSessionID(OpenCodeGoSessionSeed("conversation-key", "model-id", "cred-1")); session != want {
		t.Errorf("session = %q, want the deterministic derivation %q", session, want)
	}
	if ua := headers.Get("User-Agent"); ua != ResolveOpenCodeGoUserAgent() {
		t.Errorf("User-Agent = %q, want %q", ua, ResolveOpenCodeGoUserAgent())
	}
	if headers.Get("Authorization") != "Bearer k" {
		t.Errorf("Authorization = %q", headers.Get("Authorization"))
	}
}

// TestResponsesCapability_OpenCodeZenAttributionSurvives: the Zen flavour
// is UA-only — no session header — on the responses wire.
func TestResponsesCapability_OpenCodeZenAttributionSurvives(t *testing.T) {
	srv, headers := captureHeadersServer(t)
	provider, err := NewProviderWithAPIType(string(ProviderOpencode), "k", srv.URL, APITypeResponses)
	if err != nil {
		t.Fatalf("NewProviderWithAPIType: %v", err)
	}
	AttachOpenCodeGoAttribution(provider, "conversation-key", "model-id", "cred-1")
	if _, err := provider.ChatCompletion(context.Background(), &ChatCompletionRequest{Model: "m"}); err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}
	if session := headers.Get("x-opencode-session"); session != "" {
		t.Errorf("Zen must not emit a session header, got %q", session)
	}
	if ua := headers.Get("User-Agent"); ua != ResolveOpenCodeUserAgent() {
		t.Errorf("User-Agent = %q, want %q", ua, ResolveOpenCodeUserAgent())
	}
}

// TestResponsesCapability_PlainOpenAINoAttribution: kind-checked — a plain
// OpenAI responses provider ignores the attach call (no session header, Go's
// default transport User-Agent).
func TestResponsesCapability_PlainOpenAINoAttribution(t *testing.T) {
	srv, headers := captureHeadersServer(t)
	provider, err := NewProviderWithAPIType("openai", "k", srv.URL, APITypeResponses)
	if err != nil {
		t.Fatalf("NewProviderWithAPIType: %v", err)
	}
	AttachOpenCodeGoAttribution(provider, "conversation-key", "model-id", "cred-1")
	if _, err := provider.ChatCompletion(context.Background(), &ChatCompletionRequest{Model: "m"}); err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}
	if session := headers.Get("x-opencode-session"); session != "" {
		t.Errorf("plain OpenAI must not emit a session header, got %q", session)
	}
	if ua := headers.Get("User-Agent"); strings.HasPrefix(ua, "opencode/") {
		t.Errorf("plain OpenAI must keep the transport User-Agent, got %q", ua)
	}
}

// TestResponsesCapability_AttachIsNoOpForForeignProvider: a provider with no
// attribution capability is untouched (and never panics).
func TestResponsesCapability_AttachIsNoOpForForeignProvider(t *testing.T) {
	AttachOpenCodeGoAttribution(stubProvider{}, "conv", "model", "cred")
}

// TestResponsesCapability_SetRepairerDelegates: the repairer attached through
// the capability reaches the responses provider's non-stream assembly — the
// same tool repair the chat-completions lane gets.
func TestResponsesCapability_SetRepairerDelegates(t *testing.T) {
	body := `{"id":"resp_r","object":"response","created_at":1,"status":"completed","model":"m","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"get_weather","arguments":"Here is the data: {\"location\":\"Tokyo\",\"unit\":\"fahrenheit\"} end.","status":"completed"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	var provider Provider = responsesProviderAt(t, responsesServer(t, 200, body))
	setter, ok := provider.(RepairerSetter)
	if !ok {
		t.Fatal("*ResponsesProvider must satisfy RepairerSetter")
	}
	setter.SetRepairer(toolrepair.NewRepairer(toolrepair.DefaultConfig()), nil)

	resp, err := provider.ChatCompletion(context.Background(), &ChatCompletionRequest{Model: "m"})
	if err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}
	args := resp.Choices[0].Message.ToolCalls[0].Function.Arguments
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(args), &parsed); err != nil {
		t.Fatalf("repaired arguments should be valid JSON, got %q: %v", args, err)
	}
	if parsed["location"] != "Tokyo" {
		t.Errorf("repair lost the values: %s", args)
	}
}

// TestResponsesCapability_SetDebugContextDelegates: the debug context
// attached through the capability lands on the embedded base (the artifact
// write itself is pinned by TestResponsesError_HTTPErrorSavesWireBody).
func TestResponsesCapability_SetDebugContextDelegates(t *testing.T) {
	var provider Provider = responsesProviderAt(t, responsesServer(t, 200, minimalResponsesBody))
	setter, ok := provider.(DebugContextSetter)
	if !ok {
		t.Fatal("*ResponsesProvider must satisfy RepairerSetter/DebugContextSetter")
	}
	store := newTestBufferStore(t)
	setter.SetDebugContext(store, "req-7")
	rp := provider.(*ResponsesProvider)
	if rp.bufferStore != store || rp.requestID != "req-7" {
		t.Errorf("debug context did not reach the embedded base: %+v", rp.OpenAIProvider)
	}
	if _, ok := provider.(SessionAttributionSetter); !ok {
		t.Error("*ResponsesProvider must satisfy SessionAttributionSetter")
	}
}

// TestResponsesCapability_StreamRepairerDelegates: the same repairer also
// repairs the assembled tool calls of a stream's done response.
func TestResponsesCapability_StreamRepairerDelegates(t *testing.T) {
	var provider Provider = responsesProviderAt(t, responsesStreamServer(t, sseBody(
		frame(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"get_weather","arguments":""},"sequence_number":1}`),
		frame(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":0,"delta":"Here is the data: {\"location\":\"Paris\"} end.","sequence_number":2}`),
		frame(`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[]},"sequence_number":3}`),
	)))
	provider.(RepairerSetter).SetRepairer(toolrepair.NewRepairer(toolrepair.DefaultConfig()), nil)
	events, err := provider.StreamChatCompletion(context.Background(), &ChatCompletionRequest{Model: "m"})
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
	if done == nil || done.Response == nil || len(done.Response.Choices[0].Message.ToolCalls) != 1 {
		t.Fatalf("no assembled tool call: %+v", done)
	}
	args := done.Response.Choices[0].Message.ToolCalls[0].Function.Arguments
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(args), &parsed); err != nil {
		t.Fatalf("stream-assembled arguments should have been repaired to valid JSON, got %q: %v", args, err)
	}
}
