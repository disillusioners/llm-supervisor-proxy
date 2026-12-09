package proxy

// race_executor_api_type_test.go — responses-api-adapter / wi-ac82df5d
// (phase1-plan.md E3, the hoist row of T1.16): the executor reads the
// secondary binding's api_type INSIDE the useSecondary branch, hoists it
// out of that block's scope, and normalizes it with READ/SERVE
// semantics (models.NormalizeAPIType — an unknown PERSISTED value serves
// chat_completions + a server-log WARN, never a failure).
//
// Observable surface: the `[SECONDARY]` log line and the additive
// `api_type` key on the existing `race_secondary_model_used` event (the
// FE EventLog reads `secondary_model`; the new key changes no consumer's
// contract). Provider construction goes through the api_type-aware seam
// `newProviderClientWithAPIType(provider, apiKey, baseURL, apiType)`; its
// non-responses path routes back through the `newProviderClient` VAR (the
// byte-identical primary path), while a "responses" api_type routes to the
// real factory. Both seam vars are stubbed here (apiTypeStubProvider) so
// every api_type case — including "responses" — reaches the injected mock;
// these assertions are about the hoist / normalize / event, not which
// concrete provider is built.
//
// Seam-test discipline (S13): no t.Parallel(); both seam vars are restored
// via t.Cleanup.

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/events"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
)

// apiTypeSecondaryFixture builds the secondary-hedge fixture of the
// existing E2E tests (TestExecuteInternalRequest_SecondaryModelSwap_E2E_
// NonStream in race_executor_test.go) with api_type set on the row and a
// capturing provider that answers a non-stream request.
func apiTypeSecondaryFixture(bus *events.Bus, apiType string) (*ConfigSnapshot, *mockProviderWithCapture) {
	provider := newMockProviderWithCapture()
	provider.chatCompletionResp = &providers.ChatCompletionResponse{
		ID:      "chatcmpl-api-type",
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   "glm-4-flash",
		Choices: []providers.Choice{{
			Index:        0,
			Message:      &providers.ChatMessage{Role: "assistant", Content: "hello"},
			FinishReason: "stop",
		}},
	}

	modelsConfig := models.NewModelsConfig()
	modelsConfig.Models = []models.ModelConfig{{
		ID:                     "api-type-model",
		Name:                   "API Type Model",
		Enabled:                true,
		Internal:               true,
		Credentials:            models.TestRefs("test-cred"),
		InternalModel:          "glm-5.0",     // primary
		SecondaryUpstreamModel: "glm-4-flash", // secondary binding
		APIType:                apiType,       // the flag under test (secondary binding ONLY)
	}}
	modelsConfig.Credentials = models.NewCredentialsConfig()
	_ = modelsConfig.Credentials.AddCredential(models.CredentialConfig{
		ID: "test-cred", Provider: "openai", APIKey: "test-key",
	})

	cfg := &ConfigSnapshot{
		ModelID:            "api-type-model",
		ModelsConfig:       modelsConfig,
		EventBus:           bus,
		IdleTimeout:        60 * time.Second,
		StreamDeadline:     110 * time.Second,
		MaxGenerationTime:  300 * time.Second,
		RaceMaxBufferBytes: 1024 * 1024,
	}
	return cfg, provider
}

// apiTypeStubProvider swaps the construction seam(s) for one returning p,
// restored via t.Cleanup. Dispatch 2 introduced the api_type-aware seam
// (newProviderClientWithAPIType); it delegates the empty/non-responses path
// to the newProviderClient VAR but routes a "responses" api_type through the
// real factory. Both vars are stubbed here so every api_type case (including
// "responses") reaches the injected mock — the E3 assertions are about the
// hoist/normalize/event, not which concrete provider is built.
func apiTypeStubProvider(t *testing.T, p providers.Provider) {
	t.Helper()
	orig := newProviderClient
	newProviderClient = func(providerType, apiKey, baseURL string) (providers.Provider, error) {
		return p, nil
	}
	origWithType := newProviderClientWithAPIType
	newProviderClientWithAPIType = func(providerType, apiKey, baseURL, apiType string) (providers.Provider, error) {
		return p, nil
	}
	t.Cleanup(func() {
		newProviderClient = orig
		newProviderClientWithAPIType = origWithType
	})
}

// apiTypeDrainEvents reads everything currently queued on ch (the bus
// publish is synchronous, so after executeInternalRequest returns every
// event it published is already queued) and returns the ones of typ.
func apiTypeDrainEvents(ch chan events.Event, typ string) []events.Event {
	var out []events.Event
	for {
		select {
		case evt := <-ch:
			if evt.Type == typ {
				out = append(out, evt)
			}
		default:
			return out
		}
	}
}

// apiTypeEventString reads a string field off an event's data map.
func apiTypeEventString(t *testing.T, evt events.Event, key string) string {
	t.Helper()
	data, ok := evt.Data.(map[string]interface{})
	if !ok {
		t.Fatalf("event %s data is %T, want map[string]interface{}", evt.Type, evt.Data)
	}
	v, ok := data[key].(string)
	if !ok {
		t.Fatalf("event %s data[%q] = %v, want a string", evt.Type, key, data[key])
	}
	return v
}

// TestExecuteInternalRequest_SecondaryBranch_APITypeHoistedAndNormalized
// — E3: on a modelTypeSecond attempt the executor reads the row's
// api_type inside the secondary branch and surfaces the NORMALIZED value
// on the race_secondary_model_used event (the hoisted var's observable
// carrier in this dispatch). Table:
//
//	"responses"        → "responses"
//	"" (absent)        → "chat_completions"
//	"chat_completions" → "chat_completions"
//	"weird" (persisted unknown) → "chat_completions" + WARN naming it
//
// Each case also pins the pre-existing consumer contract (model_id /
// primary_model / secondary_model unchanged) and that the secondary
// model swap itself still reached the provider.
func TestExecuteInternalRequest_SecondaryBranch_APITypeHoistedAndNormalized(t *testing.T) {
	cases := []struct {
		name     string
		stored   string
		want     string
		wantWarn bool
	}{
		{name: "responses", stored: models.APITypeResponses, want: models.APITypeResponses},
		{name: "absent", stored: "", want: models.APITypeChatCompletions},
		{name: "chat_completions", stored: models.APITypeChatCompletions, want: models.APITypeChatCompletions},
		{name: "unknown persisted value", stored: "weird", want: models.APITypeChatCompletions, wantWarn: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Server-log capture (the read-side WARN of the unknown case).
			var logBuf bytes.Buffer
			origWriter := log.Writer()
			log.SetOutput(&logBuf)
			t.Cleanup(func() { log.SetOutput(origWriter) })

			bus := events.NewBus()
			ch, err := bus.Subscribe()
			if err != nil {
				t.Fatalf("Subscribe: %v", err)
			}
			t.Cleanup(func() { bus.Unsubscribe(ch) })

			cfg, provider := apiTypeSecondaryFixture(bus, tc.stored)
			apiTypeStubProvider(t, provider)

			req := newUpstreamRequest(1, modelTypeSecond, "api-type-model", 1024*1024)
			req.SetUseSecondaryUpstream(true)

			rawBody := []byte(`{"messages":[{"role":"user","content":"test"}],"stream":false}`)
			if err := executeInternalRequest(context.Background(), cfg, rawBody, req, false); err != nil {
				t.Fatalf("executeInternalRequest: %v", err)
			}

			// The secondary swap still happened (the construction call
			// went through the 3-arg seam var to the stubbed provider).
			if got := provider.getCapturedModel(); got != "glm-4-flash" {
				t.Fatalf("provider received model %q, want glm-4-flash (secondary swap)", got)
			}

			// The event carries the normalized api_type.
			evts := apiTypeDrainEvents(ch, "race_secondary_model_used")
			if len(evts) != 1 {
				t.Fatalf("race_secondary_model_used events = %d, want 1", len(evts))
			}
			evt := evts[0]
			if got := apiTypeEventString(t, evt, "api_type"); got != tc.want {
				t.Errorf("event api_type = %q, want %q (NormalizeAPIType(%q) on the executor read path)", got, tc.want, tc.stored)
			}

			// Pre-existing consumer contract unchanged (EventLog.tsx reads
			// secondary_model).
			if got := apiTypeEventString(t, evt, "model_id"); got != "api-type-model" {
				t.Errorf("event model_id = %q, want api-type-model", got)
			}
			if got := apiTypeEventString(t, evt, "primary_model"); got != "glm-5.0" {
				t.Errorf("event primary_model = %q, want glm-5.0", got)
			}
			if got := apiTypeEventString(t, evt, "secondary_model"); got != "glm-4-flash" {
				t.Errorf("event secondary_model = %q, want glm-4-flash", got)
			}

			// The [SECONDARY] log line carries the api_type too.
			if !strings.Contains(logBuf.String(), "[SECONDARY]") || !strings.Contains(logBuf.String(), "api_type="+tc.want) {
				t.Errorf("[SECONDARY] log line lacks api_type=%s:\n%s", tc.want, logBuf.String())
			}

			// Read-side WARN: ONLY the unknown persisted value warns.
			loggedUnknown := strings.Contains(logBuf.String(), "unknown api_type")
			if tc.wantWarn && !loggedUnknown {
				t.Errorf("a persisted unknown api_type must WARN on the executor read path:\n%s", logBuf.String())
			}
			if !tc.wantWarn && loggedUnknown {
				t.Errorf("a known api_type must not WARN:\n%s", logBuf.String())
			}
		})
	}
}

// TestExecuteInternalRequest_PrimaryPath_APITypeNotConsulted — the
// PRIMARY path is untouched: with api_type=responses on the row but
// useSecondaryUpstream=false (every modelTypeMain attempt), no
// race_secondary_model_used event fires, the primary model reaches the
// provider, and nothing is logged about api_type. (D-1: the flag is a
// property of the secondary binding only.)
func TestExecuteInternalRequest_PrimaryPath_APITypeNotConsulted(t *testing.T) {
	var logBuf bytes.Buffer
	origWriter := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(origWriter) })

	bus := events.NewBus()
	ch, err := bus.Subscribe()
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	t.Cleanup(func() { bus.Unsubscribe(ch) })

	cfg, provider := apiTypeSecondaryFixture(bus, models.APITypeResponses)
	apiTypeStubProvider(t, provider)

	// Primary attempt — useSecondaryUpstream stays false.
	req := newUpstreamRequest(1, modelTypeMain, "api-type-model", 1024*1024)

	rawBody := []byte(`{"messages":[{"role":"user","content":"test"}],"stream":false}`)
	if err := executeInternalRequest(context.Background(), cfg, rawBody, req, false); err != nil {
		t.Fatalf("executeInternalRequest: %v", err)
	}

	if got := provider.getCapturedModel(); got != "glm-5.0" {
		t.Errorf("provider received model %q, want glm-5.0 (primary model — the row's api_type must not alter the primary path)", got)
	}
	if evts := apiTypeDrainEvents(ch, "race_secondary_model_used"); len(evts) != 0 {
		t.Errorf("race_secondary_model_used fired %d time(s) on a PRIMARY attempt, want 0", len(evts))
	}
	if logged := logBuf.String(); strings.Contains(logged, "api_type") {
		t.Errorf("the primary path touched api_type:\n%s", logged)
	}
}
