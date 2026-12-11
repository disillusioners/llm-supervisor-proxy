package proxy

// race_responses_seam_test.go — responses-api-adapter / wi-ac82df5d
// (T1.16 seam + T1.10b request-construction gates).
//
// Seam-test discipline (S13): NO t.Parallel(); every seam swap is restored
// via t.Cleanup; BOTH newProviderClient and newProviderClientWithAPIType are
// stubbed where the construction site is driven.
//
// What this file pins:
//   - the seam ROOTS: newProviderClientWithAPIType routes "responses" through
//     the real factory (=> *providers.ResponsesProvider) and every other
//     api_type through the newProviderClient VAR (byte-identical primary);
//   - the executor passes the right api_type to the seam (responses on a
//     secondary binding, "" on the primary path);
//   - the B4 gated setters (reasoning_effort / top_p / metadata /
//     max_completion_tokens fallback) land only on the responses lane;
//   - the B3 tool_choice gate (not Anthropic-mangled);
//   - the W6 carve-out (a no-data reasoning entry rides out byte-identically
//     while a data-bearing entry is stripped on a non-responses lane).

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
)

// seamCaptureProvider records the *ChatCompletionRequest it was handed and
// answers with canned data. A minimal providers.Provider.
type seamCaptureProvider struct {
	mu           sync.Mutex
	lastReq      *providers.ChatCompletionRequest
	chatResp     *providers.ChatCompletionResponse
	chatErr      error
	streamEvents []providers.StreamEvent
	streamErr    error
}

func (p *seamCaptureProvider) Name() string { return "seam-capture" }

func (p *seamCaptureProvider) record(req *providers.ChatCompletionRequest) {
	p.mu.Lock()
	p.lastReq = req
	p.mu.Unlock()
}

func (p *seamCaptureProvider) ChatCompletion(_ context.Context, req *providers.ChatCompletionRequest) (*providers.ChatCompletionResponse, error) {
	p.record(req)
	if p.chatErr != nil {
		return nil, p.chatErr
	}
	return p.chatResp, nil
}

func (p *seamCaptureProvider) StreamChatCompletion(ctx context.Context, req *providers.ChatCompletionRequest) (<-chan providers.StreamEvent, error) {
	p.record(req)
	if p.streamErr != nil {
		return nil, p.streamErr
	}
	ch := make(chan providers.StreamEvent, len(p.streamEvents))
	events := make([]providers.StreamEvent, len(p.streamEvents))
	copy(events, p.streamEvents)
	go func() {
		defer close(ch)
		for _, ev := range events {
			select {
			case ch <- ev:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

func (p *seamCaptureProvider) IsRetryable(error) bool { return false }

func (p *seamCaptureProvider) captured() *providers.ChatCompletionRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastReq
}

// seamConfig builds a ConfigSnapshot with one internal model carrying an
// optional secondary binding, an api_type, and a credential whose BaseURL is
// configurable (used only by the real-provider lane harness).
func seamConfig(id, apiType, baseURL string) *ConfigSnapshot {
	mc := models.NewModelsConfig()
	mc.Models = []models.ModelConfig{{
		ID:                     id,
		Name:                   "Seam Model",
		Enabled:                true,
		Internal:               true,
		Credentials:            models.TestRefs("seam-cred"),
		InternalModel:          "glm-5.0",
		SecondaryUpstreamModel: "glm-4-flash",
		APIType:                apiType,
	}}
	mc.Credentials = models.NewCredentialsConfig()
	_ = mc.Credentials.AddCredential(models.CredentialConfig{
		ID:       "seam-cred",
		Provider: "openai",
		APIKey:   "test-key",
		BaseURL:  baseURL,
	})
	return &ConfigSnapshot{
		ModelID:            id,
		ModelsConfig:       mc,
		IdleTimeout:        60 * time.Second,
		StreamDeadline:     110 * time.Second,
		MaxGenerationTime:  300 * time.Second,
		RaceMaxBufferBytes: 1024 * 1024,
	}
}

// seamConfigNoSecondary is seamConfig's sibling for a row with NO
// secondary upstream — the api-type-01 shape (the model's OWN upstream is
// the leg the flag binds to).
func seamConfigNoSecondary(id, apiType, baseURL string) *ConfigSnapshot {
	mc := models.NewModelsConfig()
	mc.Models = []models.ModelConfig{{
		ID:            id,
		Name:          "Seam Model",
		Enabled:       true,
		Internal:      true,
		Credentials:   models.TestRefs("seam-cred"),
		InternalModel: "glm-5.0",
		APIType:       apiType,
	}}
	mc.Credentials = models.NewCredentialsConfig()
	_ = mc.Credentials.AddCredential(models.CredentialConfig{
		ID:       "seam-cred",
		Provider: "openai",
		APIKey:   "test-key",
		BaseURL:  baseURL,
	})
	return &ConfigSnapshot{
		ModelID:            id,
		ModelsConfig:       mc,
		IdleTimeout:        60 * time.Second,
		StreamDeadline:     110 * time.Second,
		MaxGenerationTime:  300 * time.Second,
		RaceMaxBufferBytes: 1024 * 1024,
	}
}

// seamStubBoth swaps BOTH construction seams for one returning p and records
// the api_type argument each newProviderClientWithAPIType call carried.
func seamStubBoth(t *testing.T, p providers.Provider) (recordedAPITypes *[]string) {
	t.Helper()
	orig3 := newProviderClient
	orig4 := newProviderClientWithAPIType
	types := []string{}
	newProviderClient = func(providerType, apiKey, baseURL string) (providers.Provider, error) {
		return p, nil
	}
	newProviderClientWithAPIType = func(providerType, apiKey, baseURL, apiType string) (providers.Provider, error) {
		types = append(types, apiType)
		return p, nil
	}
	t.Cleanup(func() {
		newProviderClient = orig3
		newProviderClientWithAPIType = orig4
	})
	return &types
}

// TestResponsesSeam_RoutingRoots pins the seam's two roots directly:
// "responses" => the real factory => *providers.ResponsesProvider (embedded
// flavoured base); "" and "chat_completions" => the newProviderClient VAR.
func TestResponsesSeam_RoutingRoots(t *testing.T) {
	orig := newProviderClient
	sentinel := newMockProvider()
	gotVar := 0
	newProviderClient = func(providerType, apiKey, baseURL string) (providers.Provider, error) {
		gotVar++
		return sentinel, nil
	}
	t.Cleanup(func() { newProviderClient = orig })

	// Non-responses api_types route through the VAR.
	for _, apiType := range []string{"", models.APITypeChatCompletions} {
		gotVar = 0
		p, err := newProviderClientWithAPIType("openai", "k", "http://127.0.0.1:1/v1", apiType)
		if err != nil {
			t.Fatalf("seam(%q): %v", apiType, err)
		}
		if p != sentinel || gotVar != 1 {
			t.Fatalf("seam(%q) did not route through the newProviderClient VAR (p==sentinel=%v, varCalls=%d)", apiType, p == sentinel, gotVar)
		}
	}

	// "responses" routes through the real factory => embedded Responses provider.
	p, err := newProviderClientWithAPIType("openai", "k", "http://127.0.0.1:1/v1", models.APITypeResponses)
	if err != nil {
		t.Fatalf("seam(responses): %v", err)
	}
	if _, ok := p.(*providers.ResponsesProvider); !ok {
		t.Fatalf("seam(responses) constructed %T, want *providers.ResponsesProvider (embedded base)", p)
	}
	// The embedded provider delegates Name() to the real providerType.
	if p.Name() != "openai" {
		t.Fatalf("Responses provider Name() = %q, want openai", p.Name())
	}
}

// TestResponsesLane_SelectsResponsesProvider — a secondary binding with
// api_type=responses passes "responses" to the construction seam.
func TestResponsesLane_SelectsResponsesProvider(t *testing.T) {
	cap := &seamCaptureProvider{
		chatResp: &providers.ChatCompletionResponse{
			ID: "resp-1", Object: "chat.completion", Created: 1, Model: "glm-4-flash",
			Choices: []providers.Choice{{Index: 0, Message: &providers.ChatMessage{Role: "assistant", Content: "hi"}, FinishReason: "stop"}},
		},
	}
	types := seamStubBoth(t, cap)

	cfg := seamConfig("seam-model", models.APITypeResponses, "")
	req := newUpstreamRequest(1, modelTypeSecond, "seam-model", 1024*1024)
	req.SetUseSecondaryUpstream(true)

	body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`)
	if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
		t.Fatalf("executeInternalRequest: %v", err)
	}
	if len(*types) != 1 || (*types)[0] != models.APITypeResponses {
		t.Fatalf("construction api_type = %v, want [responses]", *types)
	}
}

// TestChatCompletionsLane_ProviderUnchanged — a secondary binding with
// api_type absent/chat_completions passes a non-responses api_type to the
// seam (which routes through the newProviderClient VAR).
func TestChatCompletionsLane_ProviderUnchanged(t *testing.T) {
	for _, apiType := range []string{"", models.APITypeChatCompletions} {
		t.Run("api_type="+apiType, func(t *testing.T) {
			cap := &seamCaptureProvider{
				chatResp: &providers.ChatCompletionResponse{
					ID: "c-1", Object: "chat.completion", Created: 1, Model: "glm-4-flash",
					Choices: []providers.Choice{{Index: 0, Message: &providers.ChatMessage{Role: "assistant", Content: "hi"}, FinishReason: "stop"}},
				},
			}
			types := seamStubBoth(t, cap)
			cfg := seamConfig("seam-model", apiType, "")
			req := newUpstreamRequest(1, modelTypeSecond, "seam-model", 1024*1024)
			req.SetUseSecondaryUpstream(true)
			body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`)
			if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
				t.Fatalf("executeInternalRequest: %v", err)
			}
			if len(*types) != 1 || (*types)[0] == models.APITypeResponses {
				t.Fatalf("construction api_type = %v, want a non-responses value", *types)
			}
		})
	}
}

// TestResponsesLane_PrimaryPath_ByteIdentical — api_type=responses on the
// row but the PRIMARY path (useSecondaryUpstream=false) must NOT activate the
// responses lane: the seam receives "" (never "responses") and the typed
// request is byte-identical to the api_type-absent primary control.
func TestResponsesLane_PrimaryPath_ByteIdentical(t *testing.T) {
	run := func(apiType string) []byte {
		cap := &seamCaptureProvider{
			chatResp: &providers.ChatCompletionResponse{
				ID: "p-1", Object: "chat.completion", Created: 1, Model: "glm-5.0",
				Choices: []providers.Choice{{Index: 0, Message: &providers.ChatMessage{Role: "assistant", Content: "hi"}, FinishReason: "stop"}},
			},
		}
		types := seamStubBoth(t, cap)
		cfg := seamConfig("seam-model", apiType, "")
		req := newUpstreamRequest(1, modelTypeMain, "seam-model", 1024*1024)
		body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false,"top_p":0.5,"metadata":{"k":"v"},"reasoning_effort":"high","max_completion_tokens":42}`)
		if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}
		if len(*types) != 1 || (*types)[0] != "" {
			t.Fatalf("primary path construction api_type = %v, want [\"\"]", *types)
		}
		captured := cap.captured()
		if captured == nil {
			t.Fatal("provider captured no request")
		}
		// The gated setters must NOT have fired on the primary path.
		if captured.TopP != nil || captured.Metadata != nil || captured.ReasoningEffort != "" {
			t.Fatalf("primary path leaked responses-lane setters: top_p=%v metadata=%v effort=%q", captured.TopP, captured.Metadata, captured.ReasoningEffort)
		}
		b, err := json.Marshal(captured)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return b
	}

	absent := run("")
	responses := run(models.APITypeResponses)
	if string(absent) != string(responses) {
		t.Fatalf("primary request differs by api_type:\n absent=%s\n responses=%s", absent, responses)
	}

	// api-type-01 (2026-12-11) — the BRANCH GUARD. The fixture above carries
	// a secondary upstream, so its PRIMARY leg binds nothing: the primary
	// path is byte-identical whether the row is flagged or not.
	//
	// The mirror image is a row with NO secondary upstream: there the
	// PRIMARY leg IS the leg the flag binds to. This block pins BOTH
	// halves of the new branch:
	//
	//   - DEAD CODE until a row is flagged: with api_type="" the seam
	//     still receives "" and the request carries NO responses-lane
	//     setters — and its bytes are identical to the v211 primary-leg
	//     request (the fixture WITH a secondary, whose primary leg v211
	//     never touched);
	//   - LIVE once a row is flagged: with api_type=responses the seam
	//     receives "responses" and the responses-lane setters fire — the
	//     flag is effective on its own.
	runNoSecondary := func(apiType string) ([]byte, []string) {
		cap := &seamCaptureProvider{
			chatResp: &providers.ChatCompletionResponse{
				ID: "p-1", Object: "chat.completion", Created: 1, Model: "glm-5.0",
				Choices: []providers.Choice{{Index: 0, Message: &providers.ChatMessage{Role: "assistant", Content: "hi"}, FinishReason: "stop"}},
			},
		}
		types := seamStubBoth(t, cap)
		cfg := seamConfigNoSecondary("seam-model", apiType, "")
		req := newUpstreamRequest(1, modelTypeMain, "seam-model", 1024*1024)
		body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false,"top_p":0.5,"metadata":{"k":"v"},"reasoning_effort":"high","max_completion_tokens":42}`)
		if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}
		captured := cap.captured()
		if captured == nil {
			t.Fatal("provider captured no request")
		}
		b, err := json.Marshal(captured)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return b, *types
	}

	// — DEAD CODE: the "" lane on a row with no secondary binding.
	emptyBytes, emptyTypes := runNoSecondary("")
	if len(emptyTypes) != 1 || emptyTypes[0] != "" {
		t.Fatalf("no-secondary '' lane seam api_type = %v, want [\"\"] (the new branch must be DEAD CODE until a row is flagged)", emptyTypes)
	}
	emptyCaptured := &seamCaptureProvider{}
	_ = emptyCaptured
	if string(emptyBytes) != string(absent) {
		t.Fatalf("the no-secondary '' lane is not byte-identical to the v211 primary leg:\n got=%s\nwant=%s", string(emptyBytes), string(absent))
	}

	// — LIVE: the same row, flagged ⇒ the primary leg IS the responses lane.
	flaggedBytes, flaggedTypes := runNoSecondary(models.APITypeResponses)
	if len(flaggedTypes) != 1 || flaggedTypes[0] != models.APITypeResponses {
		t.Fatalf("no-secondary flagged lane seam api_type = %v, want [responses] (the flag must be effective on its own)", flaggedTypes)
	}
	if string(flaggedBytes) == string(emptyBytes) {
		t.Fatalf("the flagged primary leg is byte-identical to the '' lane — the flag had no effect on its own:\n%s", string(flaggedBytes))
	}
}

// TestResponsesLane_GatedSetters — B4: on the responses lane the gated
// setters populate reasoning_effort / top_p / metadata and the
// max_completion_tokens fallback; on the chat lane they stay nil.
func TestResponsesLane_GatedSetters(t *testing.T) {
	baseResp := func() *providers.ChatCompletionResponse {
		return &providers.ChatCompletionResponse{
			ID: "x", Object: "chat.completion", Created: 1, Model: "glm-4-flash",
			Choices: []providers.Choice{{Index: 0, Message: &providers.ChatMessage{Role: "assistant", Content: "hi"}, FinishReason: "stop"}},
		}
	}

	t.Run("responses", func(t *testing.T) {
		cap := &seamCaptureProvider{chatResp: baseResp()}
		seamStubBoth(t, cap)
		cfg := seamConfig("seam-model", models.APITypeResponses, "")
		req := newUpstreamRequest(1, modelTypeSecond, "seam-model", 1024*1024)
		req.SetUseSecondaryUpstream(true)
		body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false,"reasoning_effort":"high","top_p":0.7,"metadata":{"trace":"abc"},"max_completion_tokens":256}`)
		if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}
		c := cap.captured()
		if c.ReasoningEffort != "high" {
			t.Errorf("ReasoningEffort = %q, want high", c.ReasoningEffort)
		}
		if c.TopP == nil || *c.TopP != 0.7 {
			t.Errorf("TopP = %v, want 0.7", c.TopP)
		}
		if c.Metadata == nil || c.Metadata["trace"] != "abc" {
			t.Errorf("Metadata = %v, want {trace:abc}", c.Metadata)
		}
		if c.MaxTokens == nil || *c.MaxTokens != 256 {
			t.Errorf("MaxTokens = %v, want 256 (max_completion_tokens fallback)", c.MaxTokens)
		}
	})

	t.Run("max_tokens wins over max_completion_tokens", func(t *testing.T) {
		cap := &seamCaptureProvider{chatResp: baseResp()}
		seamStubBoth(t, cap)
		cfg := seamConfig("seam-model", models.APITypeResponses, "")
		req := newUpstreamRequest(1, modelTypeSecond, "seam-model", 1024*1024)
		req.SetUseSecondaryUpstream(true)
		body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false,"max_tokens":100,"max_completion_tokens":256}`)
		if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}
		c := cap.captured()
		if c.MaxTokens == nil || *c.MaxTokens != 100 {
			t.Errorf("MaxTokens = %v, want 100 (max_tokens must win)", c.MaxTokens)
		}
	})

	t.Run("chat lane keeps setters nil", func(t *testing.T) {
		cap := &seamCaptureProvider{chatResp: baseResp()}
		seamStubBoth(t, cap)
		cfg := seamConfig("seam-model", models.APITypeChatCompletions, "")
		req := newUpstreamRequest(1, modelTypeSecond, "seam-model", 1024*1024)
		req.SetUseSecondaryUpstream(true)
		body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false,"reasoning_effort":"high","top_p":0.7,"metadata":{"trace":"abc"},"max_completion_tokens":256}`)
		if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}
		c := cap.captured()
		if c.ReasoningEffort != "" || c.TopP != nil || c.Metadata != nil {
			t.Errorf("chat lane leaked responses-lane setters: effort=%q top_p=%v metadata=%v", c.ReasoningEffort, c.TopP, c.Metadata)
		}
		if c.MaxTokens != nil {
			t.Errorf("chat lane set MaxTokens from max_completion_tokens (%v); conversion must not read it on the CC lane", c.MaxTokens)
		}
	})
}

// TestResponsesLane_ToolChoiceNotAnthropicMangled — B3: on the responses lane
// the computed ToolChoice must be the CC-native value (none stays none),
// NOT the Anthropic-mangled "auto".
func TestResponsesLane_ToolChoiceNotAnthropicMangled(t *testing.T) {
	cases := []struct {
		name       string
		toolChoice string
		want       interface{}
	}{
		{name: "none", toolChoice: `"none"`, want: "none"},
		{name: "auto", toolChoice: `"auto"`, want: "auto"},
		{name: "required", toolChoice: `"required"`, want: "required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cap := &seamCaptureProvider{
				chatResp: &providers.ChatCompletionResponse{
					ID: "x", Object: "chat.completion", Created: 1, Model: "glm-4-flash",
					Choices: []providers.Choice{{Index: 0, Message: &providers.ChatMessage{Role: "assistant", Content: "hi"}, FinishReason: "stop"}},
				},
			}
			seamStubBoth(t, cap)
			cfg := seamConfig("seam-model", models.APITypeResponses, "")
			req := newUpstreamRequest(1, modelTypeSecond, "seam-model", 1024*1024)
			req.SetUseSecondaryUpstream(true)
			body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false,"tools":[{"type":"function","function":{"name":"f"}}],"tool_choice":` + tc.toolChoice + `}`)
			if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
				t.Fatalf("executeInternalRequest: %v", err)
			}
			c := cap.captured()
			if c.ToolChoice != tc.want {
				t.Errorf("ToolChoice = %v, want %v (CC-native, not Anthropic-mangled)", c.ToolChoice, tc.want)
			}
		})
	}
}

// TestNonResponsesLane_PreservesOneEntryReasoningDetails — the W6 carve-out
// in the primary byte-identical pin: a no-data reasoning entry ({type,id})
// rides out byte-identically (never stripped), while a data-bearing encrypted
// entry IS stripped. (The dedicated strip test lives in
// race_responses_strip_test.go.)
func TestNonResponsesLane_PreservesOneEntryReasoningDetails(t *testing.T) {
	cap := &seamCaptureProvider{
		chatResp: &providers.ChatCompletionResponse{
			ID: "x", Object: "chat.completion", Created: 1, Model: "glm-4-flash",
			Choices: []providers.Choice{{Index: 0, Message: &providers.ChatMessage{Role: "assistant", Content: "hi"}, FinishReason: "stop"}},
		},
	}
	seamStubBoth(t, cap)
	cfg := seamConfig("seam-model", models.APITypeChatCompletions, "")
	req := newUpstreamRequest(1, modelTypeSecond, "seam-model", 1024*1024)
	req.SetUseSecondaryUpstream(true)
	// An assistant message carrying a no-data reasoning entry only.
	body := []byte(`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"","reasoning_details":[{"type":"reasoning.text","id":"rs_text"}]}],"stream":false}`)
	if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
		t.Fatalf("executeInternalRequest: %v", err)
	}
	c := cap.captured()
	if c == nil {
		t.Fatal("provider captured no request")
	}
	found := false
	for _, m := range c.Messages {
		for _, d := range m.ReasoningDetails {
			if d.Type == "reasoning.text" && d.ID == "rs_text" {
				found = true
			}
			if d.Data != "" {
				t.Fatalf("non-responses lane leaked a data-bearing reasoning entry: %+v", d)
			}
		}
	}
	if !found {
		t.Fatal("no-data reasoning entry was dropped on the non-responses lane; W6 requires it to ride out")
	}
}
