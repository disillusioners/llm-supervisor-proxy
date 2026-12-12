package proxy

// race_api_type_doomed_attempt_test.go — api-type-01 review-round-1 item A
// (2026-12-12): a DOOMED attempt performs ZERO model lookups.
//
// The primary-leg api_type read (executeInternalRequest) sits AFTER the
// credential-resolution bail, so an attempt that fails resolution returns
// before the model-row lookup. That lookup is CONFIGURATION-SCOPED: on a
// cache miss — or with the cache layer disabled — it is a store read under
// the store's read lock, and the doomed attempt is the hottest shape during
// an outage. Item A moved the read behind the bail as a pure intra-function
// reorder; this test pins the benefit behaviourally.
//
// The counter rides the EXISTING fake. mockModelsConfig carries no
// GetModelNative, so directGetModel takes its GetModel fallback — the one
// method the wrapper below overrides. Only lookups production code makes
// through the interface are counted (the fake resolves credentials on the
// embedded mock, which is not the overridden method). No production seam:
// no hook, no interface change, no accessor.
//
// Egress fence: the control subtest's credential carries an EXPLICIT
// LOOPBACK BaseURL (an httptest server on 127.0.0.1) and the test refuses
// to run on anything else. The doomed subtest resolves no credential and
// installs a seam tripwire that builds no provider.
//
// Seam-test discipline (S13): NO t.Parallel(); the seam swap is restored
// via t.Cleanup.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
)

// lookupCountingModelsConfig wraps the existing mockModelsConfig fake and
// counts the model-row lookups production code makes through
// models.ModelsConfigInterface.GetModel — directGetModel's fallback for a
// backend without GetModelNative (the fake has none).
type lookupCountingModelsConfig struct {
	*mockModelsConfig
	lookups int
}

// GetModel overrides the embedded fake's accessor: count, then delegate.
func (c *lookupCountingModelsConfig) GetModel(modelID string) *models.ModelConfig {
	c.lookups++
	return c.mockModelsConfig.GetModel(modelID)
}

// TestPrimaryLeg_DoomedAttempt_ZeroModelLookups — item A.
//
//   - doomed:   credential resolution fails ⇒ the attempt returns at the
//     resolution bail with ZERO model lookups;
//   - control:  the SAME row, resolvable ⇒ exactly ONE lookup (the
//     primary-leg api_type read). The control is the non-vacuity witness:
//     the counter demonstrably increments on the live path, so the zero is
//     a measured zero, not a counter that never fires.
func TestPrimaryLeg_DoomedAttempt_ZeroModelLookups(t *testing.T) {
	const modelID = "ml-doomed"
	// The row that WOULD enter the read block: api_type=responses and NO
	// secondary upstream ⇒ the PRIMARY leg is the binding leg. With no
	// credential refs the attempt is doomed (nothing to resolve).
	row := func(credentials []models.CredentialRef) []models.ModelConfig {
		return []models.ModelConfig{{
			ID:            modelID,
			Name:          "Doomed Attempt Model",
			Enabled:       true,
			Internal:      true,
			Credentials:   credentials,
			InternalModel: "glm-5.0",
			APIType:       models.APITypeResponses,
		}}
	}
	const body = `{"messages":[{"role":"user","content":"hi"}],"stream":false}`

	t.Run("doomed: resolution fails, zero lookups", func(t *testing.T) {
		// Fence: if a doomed attempt ever reached the construction seam the
		// tripwire fails the test WITHOUT building a provider, so no
		// request can leave the box.
		origSeam := newProviderClientWithAPIType
		newProviderClientWithAPIType = func(providerType, apiKey, baseURL, apiType string) (providers.Provider, error) {
			t.Errorf("a doomed attempt reached the provider-construction seam")
			return nil, errors.New("doomed attempt must not construct a provider")
		}
		t.Cleanup(func() { newProviderClientWithAPIType = origSeam })

		mc := &lookupCountingModelsConfig{mockModelsConfig: &mockModelsConfig{models: row(nil)}}
		cfg := newTestConfigSnapshot(modelID)
		cfg.ModelsConfig = mc

		req := newUpstreamRequest(1, modelTypeMain, modelID, 1024*1024)
		err := executeInternalRequest(context.Background(), cfg, []byte(body), req, false)
		if err == nil || !strings.Contains(err.Error(), "failed to resolve internal config") {
			t.Fatalf("executeInternalRequest error = %v, want the credential-resolution bail", err)
		}
		if mc.lookups != 0 {
			t.Fatalf("a doomed attempt performed %d model lookups, want 0 (the primary-leg api_type read must sit AFTER the resolution bail)", mc.lookups)
		}
	})

	t.Run("control: same row resolvable, exactly one lookup", func(t *testing.T) {
		srv, up := apiTypeUpstreamServer(t, func(w http.ResponseWriter, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"resp_1","object":"response","created_at":1,"model":"glm-5.0","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`)
		})
		// Egress fence: the credential's BaseURL is the httptest LOOPBACK,
		// never a provider default.
		baseURL := srv.URL + "/v1"
		if !strings.HasPrefix(baseURL, "http://127.0.0.1:") {
			t.Fatalf("upstream BaseURL %q is not loopback — refusing to run", baseURL)
		}
		mock := &mockModelsConfig{models: row(models.TestRefs("ml-cred"))}
		if err := mock.AddCredential(models.CredentialConfig{
			ID: "ml-cred", Provider: "openai", APIKey: "test-key", BaseURL: baseURL,
		}); err != nil {
			t.Fatalf("AddCredential: %v", err)
		}
		mc := &lookupCountingModelsConfig{mockModelsConfig: mock}
		cfg := newTestConfigSnapshot(modelID)
		cfg.ModelsConfig = mc

		req := newUpstreamRequest(1, modelTypeMain, modelID, 1024*1024)
		if err := executeInternalRequest(context.Background(), cfg, []byte(body), req, false); err != nil {
			t.Fatalf("executeInternalRequest: %v", err)
		}
		// The attempt really ran the primary-leg responses lane …
		if path, _, calls := up.snapshot(); path != "/v1/responses" || calls != 1 {
			t.Fatalf("upstream path/calls = %q/%d, want /v1/responses/1 (the primary leg must ride the Responses wire)", path, calls)
		}
		// … and entered the read block exactly ONCE.
		if mc.lookups != 1 {
			t.Fatalf("a resolvable attempt performed %d model lookups, want exactly 1 (the primary-leg api_type read)", mc.lookups)
		}
	})
}
