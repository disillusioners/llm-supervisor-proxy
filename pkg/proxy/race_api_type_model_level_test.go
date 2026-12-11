package proxy

// race_api_type_model_level_test.go — api-type-01 (2026-12-11):
// api_type is a MODEL-LEVEL property that is EFFECTIVE ON ITS OWN.
//
// The product contract under test:
//
//   - a row WITH a secondary upstream + api_type=responses ⇒ the SECONDARY
//     leg rides the Responses wire (v211) and the PRIMARY leg does NOT
//     (byte-identical to v211);
//   - a row with NO secondary upstream + api_type=responses ⇒ the PRIMARY
//     leg — the model's OWN upstream calls — rides the Responses wire;
//   - api_type absent / "" / "chat_completions" ⇒ byte-identical to v211 on
//     every leg. The "" lane is DEAD CODE until a row is flagged: the
//     primary-leg branch is only entered when the normalized stored value
//     is "responses".
//
// Seam-test discipline (S13): NO t.Parallel(); every seam swap is restored
// via t.Cleanup. The real providers.ResponsesProvider is driven against an
// httptest upstream, so the assertions are about the WIRE the upstream
// actually received (path + body), not about a mock's call log.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
)

// ---------------------------------------------------------------------------
// fixtures
// ---------------------------------------------------------------------------

// apiTypeUpstream records the path and the body of the LAST upstream call.
type apiTypeUpstream struct {
	mu    sync.Mutex
	path  string
	body  []byte
	calls int
}

func (u *apiTypeUpstream) snapshot() (string, []byte, int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.path, append([]byte(nil), u.body...), u.calls
}

// apiTypeUpstreamServer starts an httptest server that records every call's
// path + body and answers with the supplied handler.
func apiTypeUpstreamServer(t *testing.T, handler func(w http.ResponseWriter, body []byte)) (*httptest.Server, *apiTypeUpstream) {
	t.Helper()
	cap := &apiTypeUpstream{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		cap.mu.Lock()
		cap.path = r.URL.Path
		cap.body = raw
		cap.calls++
		cap.mu.Unlock()
		handler(w, raw)
	}))
	t.Cleanup(srv.Close)
	return srv, cap
}

// apiTypeModelLevelConfig builds a ConfigSnapshot with ONE internal model
// carrying the given api_type and an OPTIONAL secondary binding, whose
// credential's BaseURL points at the httptest upstream.
func apiTypeModelLevelConfig(id, apiType, secondary, baseURL string) *ConfigSnapshot {
	mc := models.NewModelsConfig()
	mc.Models = []models.ModelConfig{{
		ID:                     id,
		Name:                   "Model Level Model",
		Enabled:                true,
		Internal:               true,
		Credentials:            models.TestRefs("ml-cred"),
		InternalModel:          "glm-5.0",
		SecondaryUpstreamModel: secondary,
		APIType:                apiType,
	}}
	mc.Credentials = models.NewCredentialsConfig()
	_ = mc.Credentials.AddCredential(models.CredentialConfig{
		ID: "ml-cred", Provider: "openai", APIKey: "test-key", BaseURL: baseURL,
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

// apiTypeRecordSeam records the api_type argument every construction-seam
// call carried, while DELEGATING to the real factory — so the real
// ResponsesProvider is built and the real upstream is hit.
func apiTypeRecordSeam(t *testing.T, recorded *[]string) {
	t.Helper()
	orig := newProviderClientWithAPIType
	newProviderClientWithAPIType = func(providerType, apiKey, baseURL, apiType string) (providers.Provider, error) {
		*recorded = append(*recorded, apiType)
		return orig(providerType, apiKey, baseURL, apiType)
	}
	t.Cleanup(func() { newProviderClientWithAPIType = orig })
}

// ---------------------------------------------------------------------------
// T1 — the flag is effective on its own: no secondary upstream ⇒ the PRIMARY
//      leg rides the Responses wire (non-stream, SSE, tool-call).
// ---------------------------------------------------------------------------

// TestPrimaryLeg_ResponsesAPIType_NoSecondary_RoutesThroughAdapter — T1.
//
// A model row with api_type=responses and NO secondary_upstream_model must
// route its OWN (primary) upstream calls through the Responses adapter: the
// upstream receives a /responses request (the Responses wire shape), and the
// client still sees the ordinary chat-completions contract.
//
// Three cases: NON-STREAM, SSE (stream=true) and a TOOL-CALL.
func TestPrimaryLeg_ResponsesAPIType_NoSecondary_RoutesThroughAdapter(t *testing.T) {
	t.Run("non-stream", func(t *testing.T) {
		srv, up := apiTypeUpstreamServer(t, func(w http.ResponseWriter, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"resp_1","object":"response","created_at":1,"model":"glm-5.0","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`)
		})
		var seamArgs []string
		apiTypeRecordSeam(t, &seamArgs)

		cfg := apiTypeModelLevelConfig("ml-model", models.APITypeResponses, "", srv.URL+"/v1")
		req := newUpstreamRequest(1, modelTypeMain, "ml-model", 1024*1024)
		body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`)
		if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}

		path, sent, calls := up.snapshot()
		if path != "/v1/responses" {
			t.Fatalf("upstream path = %q, want /v1/responses (the primary leg must ride the Responses wire)", path)
		}
		if calls != 1 {
			t.Fatalf("upstream calls = %d, want 1", calls)
		}
		if len(seamArgs) != 1 || seamArgs[0] != models.APITypeResponses {
			t.Fatalf("seam api_type args = %v, want [responses] (the primary leg must build the Responses provider)", seamArgs)
		}
		// The Responses wire shape: input items, NOT chat messages.
		if !strings.Contains(string(sent), `"input"`) || strings.Contains(string(sent), `"messages"`) {
			t.Fatalf("upstream body is not the Responses wire shape:\n%s", string(sent))
		}
		// The client still sees the chat-completions contract.
		var cc map[string]interface{}
		if err := json.Unmarshal(req.buffer.GetAllRawBytes(), &cc); err != nil {
			t.Fatalf("decode client body %q: %v", string(req.buffer.GetAllRawBytes()), err)
		}
		if cc["object"] != "chat.completion" {
			t.Fatalf("client object = %v, want chat.completion", cc["object"])
		}
	})

	t.Run("sse", func(t *testing.T) {
		srv, up := apiTypeUpstreamServer(t, func(w http.ResponseWriter, _ []byte) {
			writeSSE(w,
				`{"type":"response.created","response":{"id":"r","model":"glm-5.0","created_at":1}}`,
				`{"type":"response.output_text.delta","delta":"ok"}`,
				`{"type":"response.completed","response":{"id":"r","model":"glm-5.0","created_at":1,"status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
		})
		var seamArgs []string
		apiTypeRecordSeam(t, &seamArgs)

		cfg := apiTypeModelLevelConfig("ml-model", models.APITypeResponses, "", srv.URL+"/v1")
		req := newUpstreamRequest(1, modelTypeMain, "ml-model", 1024*1024)
		body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":true}`)
		if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}

		path, sent, _ := up.snapshot()
		if path != "/v1/responses" {
			t.Fatalf("upstream path = %q, want /v1/responses (the primary leg must ride the Responses wire)", path)
		}
		if !strings.Contains(string(sent), `"stream":true`) {
			t.Fatalf("upstream body lacks the streaming flag:\n%s", string(sent))
		}
		if len(seamArgs) != 1 || seamArgs[0] != models.APITypeResponses {
			t.Fatalf("seam api_type args = %v, want [responses]", seamArgs)
		}
		out := string(req.buffer.GetAllRawBytes())
		if !strings.Contains(out, "data: [DONE]") {
			t.Fatalf("client stream does not end with [DONE]:\n%s", out)
		}
		if !strings.Contains(out, `"chat.completion.chunk"`) {
			t.Fatalf("client stream is not CC-shaped:\n%s", out)
		}
	})

	t.Run("tool-call", func(t *testing.T) {
		srv, up := apiTypeUpstreamServer(t, func(w http.ResponseWriter, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"r","object":"response","created_at":1,"model":"glm-5.0","status":"completed","output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"f","arguments":"{}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
		})
		var seamArgs []string
		apiTypeRecordSeam(t, &seamArgs)

		cfg := apiTypeModelLevelConfig("ml-model", models.APITypeResponses, "", srv.URL+"/v1")
		req := newUpstreamRequest(1, modelTypeMain, "ml-model", 1024*1024)
		body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false,"tools":[{"type":"function","function":{"name":"f"}}]}`)
		if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}

		path, sent, _ := up.snapshot()
		if path != "/v1/responses" {
			t.Fatalf("upstream path = %q, want /v1/responses", path)
		}
		if !strings.Contains(string(sent), `"tools"`) {
			t.Fatalf("upstream body lacks the flattened tools:\n%s", string(sent))
		}
		if len(seamArgs) != 1 || seamArgs[0] != models.APITypeResponses {
			t.Fatalf("seam api_type args = %v, want [responses]", seamArgs)
		}
		var cc map[string]interface{}
		if err := json.Unmarshal(req.buffer.GetAllRawBytes(), &cc); err != nil {
			t.Fatalf("decode client body %q: %v", string(req.buffer.GetAllRawBytes()), err)
		}
		choices, _ := cc["choices"].([]interface{})
		if len(choices) != 1 {
			t.Fatalf("client choices = %v, want 1", cc["choices"])
		}
		choice, _ := choices[0].(map[string]interface{})
		if choice["finish_reason"] != "tool_calls" {
			t.Fatalf("client finish_reason = %v, want tool_calls", choice["finish_reason"])
		}
	})
}

// ---------------------------------------------------------------------------
// T2 — the "" lane twin: byte-identical to the pre-change behaviour.
// ---------------------------------------------------------------------------

// TestPrimaryLeg_EmptyAPIType_ByteIdenticalToV211 — T2.
//
// The api_type="" twin of T1 (same row, no secondary upstream) must be
// byte-identical to the PRE-CHANGE behaviour: the upstream receives the
// chat-completions wire (NOT /responses) and the exact same request bytes
// the v211 build sent (the golden below was captured from the base commit
// 00430bcc — the "" lane is DEAD CODE until a row is flagged).
//
// The seam argument is pinned too: the primary leg keeps passing "" (never
// "chat_completions" and never "responses") — the v211 seam semantics.
func TestPrimaryLeg_EmptyAPIType_ByteIdenticalToV211(t *testing.T) {
	// The v211 golden — the exact bytes the base build sent upstream for
	// this request on the "" lane (captured from base 00430bcc).
	const v211Golden = `{"model":"glm-5.0","messages":[{"role":"user","content":"hi"}],"stream":false}`

	t.Run("upstream wire + bytes", func(t *testing.T) {
		srv, up := apiTypeUpstreamServer(t, func(w http.ResponseWriter, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"c","object":"chat.completion","created":1,"model":"glm-5.0","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`)
		})
		cfg := apiTypeModelLevelConfig("ml-model", "", "", srv.URL+"/v1")
		req := newUpstreamRequest(1, modelTypeMain, "ml-model", 1024*1024)
		body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`)
		if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}
		path, sent, calls := up.snapshot()
		if path != "/v1/chat/completions" {
			t.Fatalf("upstream path = %q, want /v1/chat/completions (the '' lane must stay on the chat wire)", path)
		}
		if calls != 1 {
			t.Fatalf("upstream calls = %d, want 1", calls)
		}
		if string(sent) != v211Golden {
			t.Fatalf("'' lane upstream bytes drifted from v211:\n got=%s\nwant=%s", string(sent), v211Golden)
		}
	})

	t.Run("seam argument stays empty", func(t *testing.T) {
		var seamArgs []string
		apiTypeRecordSeam(t, &seamArgs)
		srv, _ := apiTypeUpstreamServer(t, func(w http.ResponseWriter, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"c","object":"chat.completion","created":1,"model":"glm-5.0","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`)
		})
		cfg := apiTypeModelLevelConfig("ml-model", "", "", srv.URL+"/v1")
		req := newUpstreamRequest(1, modelTypeMain, "ml-model", 1024*1024)
		body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`)
		if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}
		if len(seamArgs) != 1 || seamArgs[0] != "" {
			t.Fatalf("seam api_type args = %v, want [\"\"] (the '' lane keeps the v211 seam argument)", seamArgs)
		}
	})
}

// TestPrimaryLeg_ChatCompletionsAPIType_KeepsV211SeamArgument — the
// "chat_completions" sibling of the "" lane.
//
// The primary leg keeps the v211 seam semantics: it passes "" to the
// construction seam — NEVER "chat_completions" (v211 passed "" on the
// primary path) — and it rides the plain chat-completions wire, byte-for-byte
// identical to the "" lane. Only "responses" opens the responses branch.
func TestPrimaryLeg_ChatCompletionsAPIType_KeepsV211SeamArgument(t *testing.T) {
	const v211Golden = `{"model":"glm-5.0","messages":[{"role":"user","content":"hi"}],"stream":false}`

	var seamArgs []string
	apiTypeRecordSeam(t, &seamArgs)
	srv, up := apiTypeUpstreamServer(t, func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"c","object":"chat.completion","created":1,"model":"glm-5.0","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`)
	})

	cfg := apiTypeModelLevelConfig("ml-model", models.APITypeChatCompletions, "", srv.URL+"/v1")
	req := newUpstreamRequest(1, modelTypeMain, "ml-model", 1024*1024)
	body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`)
	if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
		t.Fatalf("executeInternalRequest: %v", err)
	}

	path, sent, _ := up.snapshot()
	if path != "/v1/chat/completions" {
		t.Fatalf("upstream path = %q, want /v1/chat/completions (chat_completions must never open the responses branch)", path)
	}
	if len(seamArgs) != 1 || seamArgs[0] != "" {
		t.Fatalf("seam api_type args = %v, want [\"\"] (the primary leg keeps the v211 seam argument — never \"chat_completions\")", seamArgs)
	}
	if string(sent) != v211Golden {
		t.Fatalf("chat_completions primary-leg bytes drifted from the v211 primary leg:\n got=%s\nwant=%s", string(sent), v211Golden)
	}
}

// ---------------------------------------------------------------------------
// T3 — precedence: the row HAS a secondary upstream ⇒ the PRIMARY leg is
//      NOT the adapter (byte-identical to v211) and the SECONDARY leg keeps
//      v211's adapter behaviour.
// ---------------------------------------------------------------------------

// TestPrimaryLeg_SecondaryBinding_PrimaryLegNotAdapter — T3.
//
// A row with a secondary upstream + api_type=responses keeps EXACTLY v211's
// behaviour: the PRIMARY leg (the model's own upstream) stays on the
// chat-completions wire, byte-identical to the "" lane; the SECONDARY leg
// rides the Responses wire (v211's adapter).
func TestPrimaryLeg_SecondaryBinding_PrimaryLegNotAdapter(t *testing.T) {
	const v211Golden = `{"model":"glm-5.0","messages":[{"role":"user","content":"hi"}],"stream":false}`

	t.Run("primary leg is NOT the adapter", func(t *testing.T) {
		srv, up := apiTypeUpstreamServer(t, func(w http.ResponseWriter, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"c","object":"chat.completion","created":1,"model":"glm-5.0","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`)
		})
		var seamArgs []string
		apiTypeRecordSeam(t, &seamArgs)

		cfg := apiTypeModelLevelConfig("ml-model", models.APITypeResponses, "glm-4-flash", srv.URL+"/v1")
		req := newUpstreamRequest(1, modelTypeMain, "ml-model", 1024*1024)
		body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`)
		if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}
		path, sent, _ := up.snapshot()
		if path != "/v1/chat/completions" {
			t.Fatalf("upstream path = %q, want /v1/chat/completions (the PRIMARY leg of a row WITH a secondary upstream is NOT the adapter — v211)", path)
		}
		if string(sent) != v211Golden {
			t.Fatalf("primary-leg bytes drifted from v211:\n got=%s\nwant=%s", string(sent), v211Golden)
		}
		if len(seamArgs) != 1 || seamArgs[0] != "" {
			t.Fatalf("seam api_type args = %v, want [\"\"] (the primary leg of a row WITH a secondary upstream keeps the v211 seam argument)", seamArgs)
		}
	})

	t.Run("secondary leg keeps the v211 adapter", func(t *testing.T) {
		srv, up := apiTypeUpstreamServer(t, func(w http.ResponseWriter, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"r","object":"response","created_at":1,"model":"glm-4-flash","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`)
		})
		var seamArgs []string
		apiTypeRecordSeam(t, &seamArgs)

		cfg := apiTypeModelLevelConfig("ml-model", models.APITypeResponses, "glm-4-flash", srv.URL+"/v1")
		req := newUpstreamRequest(1, modelTypeSecond, "ml-model", 1024*1024)
		req.SetUseSecondaryUpstream(true)
		body := []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`)
		if err := executeInternalRequest(context.Background(), cfg, body, req, false); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}
		path, sent, _ := up.snapshot()
		if path != "/v1/responses" {
			t.Fatalf("upstream path = %q, want /v1/responses (the SECONDARY leg keeps v211's adapter)", path)
		}
		if !strings.Contains(string(sent), `"model":"glm-4-flash"`) {
			t.Fatalf("the secondary leg must call the SECONDARY upstream model:\n%s", string(sent))
		}
		if len(seamArgs) != 1 || seamArgs[0] != models.APITypeResponses {
			t.Fatalf("seam api_type args = %v, want [responses]", seamArgs)
		}
	})
}
