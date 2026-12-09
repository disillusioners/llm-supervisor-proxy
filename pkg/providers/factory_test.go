package providers

import (
	"strings"
	"testing"
)

func TestNewProvider(t *testing.T) {
	tests := []struct {
		name        string
		provider    string
		expectError bool
	}{
		{"openai", "openai", false},
		{"zhipu", "zhipu", false},
		{"azure", "azure", false},
		{"zai", "zai", false},
		{"minimax", "minimax", false},
		{"grok", "grok", false},
		{"deepseek", "deepseek", false},
		{"opencode", "opencode", false},
		{"opencode-go", "opencode-go", false},
		{"lightllm", "lightllm", false},
		{"openrouter", "openrouter", false},
		{"unknown", "unknown", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider, err := NewProvider(tt.provider, "test-key", "")
			if tt.expectError {
				if err == nil {
					t.Error("expected error, got nil")
				}
			} else {
				if err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				if provider == nil {
					t.Error("expected provider, got nil")
				}
			}
		})
	}
}

func TestIsProviderSupported(t *testing.T) {
	supported := []string{"openai", "anthropic", "gemini", "zhipu", "azure", "zai", "minimax", "grok", "deepseek", "opencode", "opencode-go", "lightllm", "openrouter"}
	for _, p := range supported {
		if !IsProviderSupported(p) {
			t.Errorf("expected %s to be supported", p)
		}
	}

	if IsProviderSupported("unknown") {
		t.Error("expected unknown provider to not be supported")
	}
}

func TestGetProviderTypes(t *testing.T) {
	types := GetProviderTypes()
	// 14 types post-openrouter commission — OpenRouter becomes a
	// REGULAR OpenAI-compatible chat provider (multi-vendor model
	// router), default base URL https://openrouter.ai/api/v1; see
	// factory.go:ProviderOpenRouter. Prior lineage: 13 post-lightllm
	// commission (remove-external-upstream
	// phase 2 — LightLLM becomes a REGULAR OpenAI-compatible chat
	// provider, default base URL http://localhost:4001 inherited
	// from the retired external-upstream config default; see
	// factory.go:ProviderLightLLM), 12 post-opencode-go
	// commission (OpenCode Go is a DISTINCT provider from OpenCode
	// Zen — subscription realm, default base URL
	// https://opencode.ai/inference/go/openai/v1, provider-native
	// session/UA attribution; see factory.go:ProviderOpencodeGo and
	// opencodego.go), 11 post-opencode. Decision Models / §5.2
	// adds ProviderTypesafe for /v1/decisions — the chat layer
	// doesn't speak System One, so typesafe returns "not yet
	// implemented" from NewProvider, but the id is registered so
	// /fe/api/providers and the FE DecisionModelForm provider
	// dropdown can see it.
	if len(types) != 15 {
		t.Errorf("expected 15 provider types, got %d", len(types))
	}
	// Spot-check the typesafe addition.
	foundTypesafe := false
	for _, t := range types {
		if t == ProviderTypesafe {
			foundTypesafe = true
			break
		}
	}
	if !foundTypesafe {
		t.Errorf("ProviderTypesafe missing from GetProviderTypes()")
	}
	// Spot-check the opencode-go addition (DISTINCT from opencode).
	foundOpencodeGo := false
	for _, t := range types {
		if t == ProviderOpencodeGo {
			foundOpencodeGo = true
			break
		}
	}
	if !foundOpencodeGo {
		t.Errorf("ProviderOpencodeGo missing from GetProviderTypes()")
	}
	// Spot-check the lightllm addition (regular OpenAI-compatible chat provider).
	foundLightLLM := false
	for _, t := range types {
		if t == ProviderLightLLM {
			foundLightLLM = true
			break
		}
	}
	if !foundLightLLM {
		t.Errorf("ProviderLightLLM missing from GetProviderTypes()")
	}
	// Spot-check the openrouter addition (regular OpenAI-compatible chat provider).
	foundOpenRouter := false
	for _, t := range types {
		if t == ProviderOpenRouter {
			foundOpenRouter = true
			break
		}
	}
	if !foundOpenRouter {
		t.Errorf("ProviderOpenRouter missing from GetProviderTypes()")
	}
	// Spot-check the 9router addition (image-generation only).
	foundNineRouter := false
	for _, t := range types {
		if t == ProviderNineRouter {
			foundNineRouter = true
			break
		}
	}
	if !foundNineRouter {
		t.Errorf("ProviderNineRouter missing from GetProviderTypes()")
	}
}

func TestProviderError(t *testing.T) {
	err := &ProviderError{
		Provider:   "openai",
		StatusCode: 429,
		Message:    "rate limit exceeded",
		Retryable:  true,
	}

	expected := "openai: rate limit exceeded"
	if err.Error() != expected {
		t.Errorf("expected %q, got %q", expected, err.Error())
	}

	if !err.IsRetryable() {
		t.Error("expected error to be retryable")
	}
}

// =============================================================================
// NewProviderWithAPIType (T1.15 / E1, commission wi-ac82df5d)
// =============================================================================

// TestNewProviderWithAPIType_ChatCompletionsReturnsBaseIdentity: every
// non-responses api_type yields exactly what NewProvider returns — the
// shared OpenAI provider, never the Responses wrapper.
func TestNewProviderWithAPIType_ChatCompletionsReturnsBaseIdentity(t *testing.T) {
	for _, providerType := range []string{"openai", "opencode-go", "zhipu", "deepseek", "openrouter"} {
		for _, apiType := range []string{"", "chat_completions", "bogus"} {
			provider, err := NewProviderWithAPIType(providerType, "k", "", apiType)
			if err != nil {
				t.Fatalf("%s/%q: unexpected error: %v", providerType, apiType, err)
			}
			if _, isResponses := provider.(*ResponsesProvider); isResponses {
				t.Errorf("%s/%q: got a ResponsesProvider, want the base provider unchanged", providerType, apiType)
			}
			base, ok := provider.(*OpenAIProvider)
			if !ok || base == nil {
				t.Errorf("%s/%q: got %T, want *OpenAIProvider", providerType, apiType, provider)
				continue
			}
			if base.Name() != "openai" {
				t.Errorf("%s/%q: base Name() = %q", providerType, apiType, base.Name())
			}
		}
	}
}

// TestNewProviderWithAPIType_ResponsesWrapsFlavouredBase: the responses
// api_type wraps the provider NewProvider built for that identity — the
// embedded base is the shared OpenAI provider carrying the identity's
// defaults and flavour flags, and Name() is the real provider type.
func TestNewProviderWithAPIType_ResponsesWrapsFlavouredBase(t *testing.T) {
	for _, providerType := range []string{"openai", "opencode", "opencode-go", "lightllm", "openrouter"} {
		provider, err := NewProviderWithAPIType(providerType, "k", "", APITypeResponses)
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", providerType, err)
		}
		rp, ok := provider.(*ResponsesProvider)
		if !ok {
			t.Fatalf("%s: got %T, want *ResponsesProvider", providerType, provider)
		}
		if rp.OpenAIProvider == nil || rp.OpenAIProvider.apiKey != "k" {
			t.Errorf("%s: embedded base not built from the factory arguments: %+v", providerType, rp.OpenAIProvider)
		}
		if rp.Name() != providerType {
			t.Errorf("%s: Name() = %q, want the real provider type", providerType, rp.Name())
		}
	}
	// Defaults are preserved by the base NewProvider call (opencode-go's
	// locked default base URL, for instance).
	provider, err := NewProviderWithAPIType(string(ProviderOpencodeGo), "k", "", APITypeResponses)
	if err != nil {
		t.Fatalf("opencode-go: %v", err)
	}
	if got := provider.(*ResponsesProvider).baseURL; got != OpenCodeGoDefaultBaseURL {
		t.Errorf("baseURL = %q, want the opencode-go default %q", got, OpenCodeGoDefaultBaseURL)
	}
	// An explicit base URL is used verbatim (the /responses path is
	// appended in-provider).
	custom, err := NewProviderWithAPIType("openai", "k", "http://example.invalid/v1", APITypeResponses)
	if err != nil {
		t.Fatalf("custom: %v", err)
	}
	if got := custom.(*ResponsesProvider).baseURL; got != "http://example.invalid/v1" {
		t.Errorf("baseURL = %q, want the explicit URL unchanged", got)
	}
}

// TestNewProviderWithAPIType_MinimaxResponsesIsError: the narrow factory
// backstop (S1) — the MiniMax wire is chat-completions with translator
// mutations and is refused for the responses api_type by name.
func TestNewProviderWithAPIType_MinimaxResponsesIsError(t *testing.T) {
	_, err := NewProviderWithAPIType(string(ProviderMiniMax), "k", "", APITypeResponses)
	if err == nil {
		t.Fatal("minimax + responses must be refused")
	}
	if !strings.Contains(err.Error(), string(ProviderMiniMax)) || !strings.Contains(err.Error(), APITypeResponses) {
		t.Errorf("error = %v, want it to name the provider and the api_type", err)
	}
}

// TestNewProviderWithAPIType_NonOpenAIBaseIsError: a responses binding is
// never served by a chat-completions client for a provider that is not an
// OpenAI-compatible one — the wrapper refuses by name instead of panicking
// or silently falling back.
func TestNewProviderWithAPIType_NonOpenAIBaseIsError(t *testing.T) {
	_, err := wrapResponsesProvider(stubProvider{}, "stub")
	if err == nil {
		t.Fatal("a non-OpenAI base must be refused for responses")
	}
	if !strings.Contains(err.Error(), "stub") || !strings.Contains(err.Error(), APITypeResponses) {
		t.Errorf("error = %v, want it to name the provider and the api_type", err)
	}

	// A nil base is refused the same way (never a nil-deref panic).
	if _, err := wrapResponsesProvider(nil, "nilbase"); err == nil {
		t.Error("a nil base must be refused, not wrapped")
	}
}

// TestNewProviderWithAPIType_UnbuildableProviderIsError: identities
// NewProvider itself refuses stay refused (the base call is the single
// source of identity) — never a Responses client for them either.
func TestNewProviderWithAPIType_UnbuildableProviderIsError(t *testing.T) {
	for _, providerType := range []string{"anthropic", "gemini", "typesafe", string(ProviderNineRouter), "not-a-provider"} {
		if _, err := NewProviderWithAPIType(providerType, "k", "", APITypeResponses); err == nil {
			t.Errorf("%s + responses: want an error", providerType)
		}
	}
}

// TestResponsesAPITypeTokenMatchesModels pins the one literal that exists
// in two packages by design (pkg/providers stays self-contained and does
// not import pkg/models): the api_type token is the same string.
func TestResponsesAPITypeTokenMatchesModels(t *testing.T) {
	if APITypeResponses != "responses" {
		t.Errorf("APITypeResponses = %q, want responses (models.APITypeResponses)", APITypeResponses)
	}
}
