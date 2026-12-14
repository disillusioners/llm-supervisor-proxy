package proxy

// dualwire_marker_test.go — Phase 5 / T8 (dual-wire-upstream, wi-2ff031d4).
//
// The [API-TYPE] marker is the operational signal of the whole
// commission: one line per attempt that REACHES provider construction,
// reporting the wire ACTUALLY used.
//
// T8 asserts:
//   1. CARDINALITY — exactly ONE marker per attempt that reaches provider
//      construction; ZERO markers when provider construction FAILS (the
//      error path IS the signal). The doomed-attempt zero-lookup
//      contract is pinned by race_api_type_doomed_attempt_test.go (P1);
//      this file pins the marker half of the same contract.
//   2. FIELDS — client_model / internal_model / leg / wire / provider /
//      norm / source are correct for the main, secondary, fallback and
//      cred-failover legs.
//   3. wire = models.NormalizeAPIType(seamAPIType) — "" ⇒ chat_completions.
//   4. source = the RAW row flag (row_flag when the stored api_type is
//      non-empty, default otherwise).
//   5. norm = the normalisation ACTUALLY applied (wire_stringify on the
//      responses lane, chat_stringify when the D5 site will normalise,
//      none otherwise).
//   6. cred-failover on a responses row reports wire=responses.
//   7. HOT FLIP — flipping api_type on an EXISTING row through the same
//      write-through seam the admin PUT uses (pkg/ui/server.go:2137 →
//      modelscache.UpdateModel) changes the NEXT request's marker wire —
//      same server, NO restart.
//
// The HOT FLIP runs against the REAL pkg/modelscache decorator over an
// in-memory strict source: the production write-through path, hermetic.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/config"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/events"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/modelscache"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store"
)

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// dwCaptureLog redirects the server log into a buffer for the duration of
// the test (restored via t.Cleanup).
func dwCaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf := &bytes.Buffer{}
	orig := log.Writer()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(orig) })
	return buf
}

// dwMarkers extracts every [API-TYPE] marker body from the captured log.
func dwMarkers(buf *bytes.Buffer) []string {
	var out []string
	for _, ln := range strings.Split(buf.String(), "\n") {
		if i := strings.Index(ln, "[API-TYPE] "); i >= 0 {
			out = append(out, ln[i+len("[API-TYPE] "):])
		}
	}
	return out
}

// dwMarkerField reads one key=value field off a marker body. All marker
// values are space-free (model ids, provider ids, enum words), so
// whitespace-splitting is exact.
func dwMarkerField(t *testing.T, marker, key string) string {
	t.Helper()
	for _, kv := range strings.Fields(marker) {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v
		}
	}
	t.Fatalf("marker %q lacks the %q field", marker, key)
	return ""
}

// ---------------------------------------------------------------------------
// T8 (1)+(2) — the per-leg field table
// ---------------------------------------------------------------------------

// TestDualWire_T8_Marker_FieldsPerLeg — T8 (1)+(2).
//
// One marker per attempt, with the correct field values, on every leg.
func TestDualWire_T8_Marker_FieldsPerLeg(t *testing.T) {
	cases := []struct {
		name string
		// row APIType / provider / secondary for the row under test.
		apiType   string
		provider  string
		secondary string
		// leg under test.
		mType upstreamModelType
		// useSecondary is set for the secondary leg.
		useSecondary bool
		// credFailoverCredential is the reselected credential for a
		// cred-failover attempt ("" ⇒ none).
		credFailoverCredential string
		// expectations.
		wantLeg           string
		wantWire          string
		wantNorm          string
		wantSource        string
		wantInternalModel string
	}{
		{
			name: "main leg, unflagged row", apiType: "", provider: "openai",
			mType: modelTypeMain, wantLeg: "main", wantWire: models.APITypeChatCompletions,
			wantNorm: "none", wantSource: "default", wantInternalModel: "glm-5.0",
		},
		{
			name: "main leg, chat_completions row", apiType: models.APITypeChatCompletions, provider: "openai",
			mType: modelTypeMain, wantLeg: "main", wantWire: models.APITypeChatCompletions,
			wantNorm: "none", wantSource: "row_flag", wantInternalModel: "glm-5.0",
		},
		{
			name: "main leg, responses row", apiType: models.APITypeResponses, provider: "opencode-go",
			mType: modelTypeMain, wantLeg: "main", wantWire: models.APITypeResponses,
			wantNorm: "wire_stringify", wantSource: "row_flag", wantInternalModel: "glm-5.0",
		},
		{
			name: "main leg, converter provider", apiType: "", provider: "opencode-go",
			mType: modelTypeMain, wantLeg: "main", wantWire: models.APITypeChatCompletions,
			wantNorm: "chat_stringify", wantSource: "default", wantInternalModel: "glm-5.0",
		},
		{
			name: "secondary leg, unflagged row", apiType: "", provider: "openai", secondary: "glm-4-flash",
			mType: modelTypeSecond, useSecondary: true, wantLeg: "secondary", wantWire: models.APITypeChatCompletions,
			wantNorm: "none", wantSource: "default", wantInternalModel: "glm-4-flash",
		},
		{
			name: "secondary leg, responses row", apiType: models.APITypeResponses, provider: "opencode-go", secondary: "glm-4-flash",
			mType: modelTypeSecond, useSecondary: true, wantLeg: "secondary", wantWire: models.APITypeResponses,
			wantNorm: "wire_stringify", wantSource: "row_flag", wantInternalModel: "glm-4-flash",
		},
		{
			name: "fallback leg, unflagged row", apiType: "", provider: "openai",
			mType: modelTypeFallback, wantLeg: "fallback", wantWire: models.APITypeChatCompletions,
			wantNorm: "none", wantSource: "default", wantInternalModel: "glm-5.0",
		},
		{
			name: "fallback leg, responses row", apiType: models.APITypeResponses, provider: "opencode-go",
			mType: modelTypeFallback, wantLeg: "fallback", wantWire: models.APITypeResponses,
			wantNorm: "wire_stringify", wantSource: "row_flag", wantInternalModel: "glm-5.0",
		},
		{
			name: "cred-failover leg, responses row", apiType: models.APITypeResponses, provider: "opencode-go",
			mType: modelTypeCredFailover, credFailoverCredential: "dw-cred-b",
			wantLeg: "cred-failover", wantWire: models.APITypeResponses,
			wantNorm: "wire_stringify", wantSource: "row_flag", wantInternalModel: "glm-5.0",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
				w.Header().Set("Content-Type", "application/json")
				if tc.apiType == models.APITypeResponses {
					fmt.Fprint(w, dwResponsesBody)
					return
				}
				fmt.Fprint(w, dwChatBody)
			})
			logBuf := dwCaptureLog(t)

			creds := []string{"dw-cred"}
			if tc.credFailoverCredential != "" {
				creds = append(creds, tc.credFailoverCredential)
			}
			cfg := dwConfig(
				[]dwRow{{
					ID:            "dw-marker",
					APIType:       tc.apiType,
					Secondary:     tc.secondary,
					InternalModel: "glm-5.0",
					Creds:         creds,
				}},
				[]models.CredentialConfig{
					dwCred("dw-cred", tc.provider, srv.URL+"/v1"),
					dwCred("dw-cred-b", tc.provider, srv.URL+"/v1"),
				},
			)

			dwExecute(t, cfg, "dw-marker", tc.mType, `{"messages":[{"role":"user","content":"hi"}],"stream":false}`, func(r *upstreamRequest) {
				if tc.useSecondary {
					r.SetUseSecondaryUpstream(true)
				}
				if tc.credFailoverCredential != "" {
					r.reselectedCredentialID = tc.credFailoverCredential
				}
			})

			markers := dwMarkers(logBuf)
			if len(markers) != 1 {
				t.Fatalf("[API-TYPE] markers = %d, want exactly 1:\n%s", len(markers), logBuf.String())
			}
			m := markers[0]
			if got := dwMarkerField(t, m, "leg"); got != tc.wantLeg {
				t.Errorf("marker leg = %q, want %q (marker=%q)", got, tc.wantLeg, m)
			}
			if got := dwMarkerField(t, m, "wire"); got != tc.wantWire {
				t.Errorf("marker wire = %q, want %q (marker=%q)", got, tc.wantWire, m)
			}
			if got := dwMarkerField(t, m, "norm"); got != tc.wantNorm {
				t.Errorf("marker norm = %q, want %q (marker=%q)", got, tc.wantNorm, m)
			}
			if got := dwMarkerField(t, m, "source"); got != tc.wantSource {
				t.Errorf("marker source = %q, want %q (marker=%q)", got, tc.wantSource, m)
			}
			if got := dwMarkerField(t, m, "client_model"); got != "dw-marker" {
				t.Errorf("marker client_model = %q, want dw-marker", got)
			}
			if got := dwMarkerField(t, m, "internal_model"); got != tc.wantInternalModel {
				t.Errorf("marker internal_model = %q, want %q", got, tc.wantInternalModel)
			}
			if got := dwMarkerField(t, m, "provider"); got != tc.provider {
				t.Errorf("marker provider = %q, want %q", got, tc.provider)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// T8 (1) — ZERO markers on a provider-construction failure
// ---------------------------------------------------------------------------

// TestDualWire_T8_Marker_ZeroOnConstructionFailure — T8 (1).
//
// The marker is emitted AFTER provider construction, so a construction
// failure emits NO marker at all — the error path IS the signal.
//
// The construction failure is the factory's own refusal: a minimax
// credential cannot carry the Responses wire (providers.
// ResponsesWireSupported refuses the minimax family), so the attempt
// dies at construction — before any upstream call.
func TestDualWire_T8_Marker_ZeroOnConstructionFailure(t *testing.T) {
	srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, dwResponsesBody)
	})
	logBuf := dwCaptureLog(t)

	cfg := dwConfig(
		[]dwRow{{ID: "dw-doomed", APIType: models.APITypeResponses, InternalModel: "glm-5.0", Creds: []string{"dw-cred"}}},
		[]models.CredentialConfig{dwCred("dw-cred", "minimax", srv.URL+"/v1")},
	)

	req := newUpstreamRequest(1, modelTypeMain, "dw-doomed", 1024*1024)
	err := executeInternalRequest(context.Background(), cfg, []byte(`{"messages":[{"role":"user","content":"hi"}],"stream":false}`), req, false)
	if err == nil {
		t.Fatalf("executeInternalRequest succeeded; a minimax credential cannot carry the responses wire (want a construction failure)")
	}
	if !strings.Contains(err.Error(), "failed to create provider") {
		t.Fatalf("error = %v, want a provider-construction failure", err)
	}
	if markers := dwMarkers(logBuf); len(markers) != 0 {
		t.Fatalf("[API-TYPE] markers = %d, want 0 on a construction failure:\n%s", len(markers), logBuf.String())
	}
	if calls := rec.snapshot(); len(calls) != 0 {
		t.Fatalf("upstream calls = %d, want 0 (the attempt must die before the upstream call)", len(calls))
	}
}

// ---------------------------------------------------------------------------
// T8 (7) — the HOT flip through the request path
// ---------------------------------------------------------------------------

// dwStrictSource is a minimal modelscache strict source over the
// in-memory models store: it lets the REAL pkg/modelscache decorator (and
// therefore the REAL write-through seam the admin PUT uses) run
// hermetically — no DB, no live store.
type dwStrictSource struct {
	*models.ModelsConfig
}

func (s *dwStrictSource) GetModelStrict(_ context.Context, id string) (*models.ModelConfig, error) {
	return s.ModelsConfig.GetModel(id), nil
}

func (s *dwStrictSource) GetModelByNameStrict(_ context.Context, name string) (*models.ModelConfig, error) {
	return s.ModelsConfig.GetModelByName(name), nil
}

func (s *dwStrictSource) GetCredentialStrict(_ context.Context, id string) (*models.CredentialConfig, error) {
	return s.ModelsConfig.GetCredential(id), nil
}

func (s *dwStrictSource) GetCredentialGroupStrict(_ context.Context, id string) (*models.CredentialGroupConfig, error) {
	return s.ModelsConfig.GetCredentialGroup(id), nil
}

func (s *dwStrictSource) GetCredentialGroupsStrict(_ context.Context) ([]models.CredentialGroupConfig, error) {
	return s.ModelsConfig.GetCredentialGroups(), nil
}

func (s *dwStrictSource) GetModelsStrict(_ context.Context) ([]models.ModelConfig, error) {
	return s.ModelsConfig.GetModels(), nil
}

func (s *dwStrictSource) GetEnabledModelsStrict(_ context.Context) ([]models.ModelConfig, error) {
	return s.ModelsConfig.GetEnabledModels(), nil
}

func (s *dwStrictSource) GetCredentialsStrict(_ context.Context) ([]models.CredentialConfig, error) {
	return s.ModelsConfig.GetCredentials(), nil
}

// ResolveInternalConfigWithAffinityCached resolves from the CACHED row
// and the decorator's credential lookup — the cache-side resolution the
// decorator delegates to.
func (s *dwStrictSource) ResolveInternalConfigWithAffinityCached(cached *models.ModelConfig, _ string, lookup func(string) (*models.CredentialConfig, bool)) (models.ResolvedCredential, bool) {
	if cached == nil || !cached.Internal {
		return models.ResolvedCredential{}, false
	}
	for _, ref := range cached.Credentials {
		cred, ok := lookup(ref.CredentialID)
		if !ok || cred == nil {
			continue
		}
		baseURL := cached.InternalBaseURL
		if baseURL == "" {
			baseURL = cred.BaseURL
		}
		return models.ResolvedCredential{
			Provider:      cred.Provider,
			APIKey:        cred.APIKey,
			BaseURL:       baseURL,
			InternalModel: cached.InternalModel,
			CredentialID:  cred.ID,
		}, true
	}
	return models.ResolvedCredential{}, false
}

// TestDualWire_T8_HotFlip_NextRequestChangesWire — T8 (7).
//
// The HOT flip, through the REQUEST path, with NO restart:
//
//  1. an EXISTING row (api_type "") serves a request → the marker says
//     wire=chat_completions;
//  2. the row's api_type is flipped to "responses" through the SAME
//     write-through seam the admin PUT uses (pkg/ui/server.go:2137 →
//     s.modelsConfig.UpdateModel — here: the REAL pkg/modelscache
//     decorator's UpdateModel);
//  3. the NEXT request's marker says wire=responses — same server, same
//     process, no restart.
//
// The upstream path flips with it: /v1/chat/completions → /v1/responses.
func TestDualWire_T8_HotFlip_NextRequestChangesWire(t *testing.T) {
	t.Setenv("APPLY_ENV_OVERRIDES", "true")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	mgr, err := config.NewManager()
	if err != nil {
		t.Fatalf("config.NewManager: %v", err)
	}

	srv, rec := dwUpstream(t, func(w http.ResponseWriter, path string, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		// The upstream answers per WIRE: the chat body for the chat
		// wire, the Responses body for the responses wire (the flip
		// moves the request between them).
		if strings.HasSuffix(path, "/responses") {
			fmt.Fprint(w, dwResponsesBody)
			return
		}
		fmt.Fprint(w, dwChatBody)
	})

	// The row under test — an EXISTING row with no api_type.
	row := models.ModelConfig{
		ID:            "dw-hot",
		Name:          "dw-hot",
		Enabled:       true,
		Internal:      true,
		Credentials:   models.TestRefs("dw-cred"),
		InternalModel: "glm-5.0",
	}
	inner := models.NewModelsConfig()
	inner.Models = []models.ModelConfig{row}
	inner.Credentials = models.NewCredentialsConfig()
	if err := inner.Credentials.AddCredential(models.CredentialConfig{
		ID: "dw-cred", Provider: "openai", APIKey: "test-key", BaseURL: srv.URL + "/v1",
	}); err != nil {
		t.Fatalf("AddCredential: %v", err)
	}

	cache, err := modelscache.NewCachedModelsConfig(&dwStrictSource{inner}, modelscache.Options{})
	if err != nil {
		t.Fatalf("NewCachedModelsConfig: %v", err)
	}
	t.Cleanup(cache.Stop)

	h := NewHandler(&Config{ConfigMgr: mgr, ModelsConfig: cache}, events.NewBus(), store.NewRequestStore(100), nil, nil, nil, nil, nil, nil)

	post := func(t *testing.T) string {
		t.Helper()
		body, _ := json.Marshal(map[string]interface{}{
			"model":    "dw-hot",
			"messages": []map[string]interface{}{{"role": "user", "content": "hi"}},
			"stream":   false,
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		h.HandleChatCompletions(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rr.Code, rr.Body.String())
		}
		return ""
	}

	// 1. Before the flip.
	logBuf := dwCaptureLog(t)
	post(t)
	markers := dwMarkers(logBuf)
	if len(markers) != 1 {
		t.Fatalf("[API-TYPE] markers = %d, want exactly 1:\n%s", len(markers), logBuf.String())
	}
	if got := dwMarkerField(t, markers[0], "wire"); got != models.APITypeChatCompletions {
		t.Fatalf("pre-flip marker wire = %q, want %q", got, models.APITypeChatCompletions)
	}
	if got := dwMarkerField(t, markers[0], "source"); got != "default" {
		t.Fatalf("pre-flip marker source = %q, want default (the row carries no flag yet)", got)
	}
	if path := rec.dwLast(t).Path; path != "/v1/chat/completions" {
		t.Fatalf("pre-flip upstream path = %q, want /v1/chat/completions", path)
	}

	// 2. The flip — the admin PUT's write-through seam (server.go:2137).
	flipped := row
	flipped.APIType = models.APITypeResponses
	if err := cache.UpdateModel("dw-hot", flipped); err != nil {
		t.Fatalf("modelscache.UpdateModel (the admin PUT seam): %v", err)
	}

	// 3. The next request — same server, no restart.
	logBuf2 := dwCaptureLog(t)
	post(t)
	markers2 := dwMarkers(logBuf2)
	if len(markers2) != 1 {
		t.Fatalf("[API-TYPE] markers = %d, want exactly 1:\n%s", len(markers2), logBuf2.String())
	}
	if got := dwMarkerField(t, markers2[0], "wire"); got != models.APITypeResponses {
		t.Fatalf("post-flip marker wire = %q, want %q (the flip must be visible to the next request without a restart)", got, models.APITypeResponses)
	}
	if got := dwMarkerField(t, markers2[0], "source"); got != "row_flag" {
		t.Fatalf("post-flip marker source = %q, want row_flag", got)
	}
	if got := dwMarkerField(t, markers2[0], "norm"); got != "wire_stringify" {
		t.Fatalf("post-flip marker norm = %q, want wire_stringify", got)
	}
	if path := rec.dwLast(t).Path; path != "/v1/responses" {
		t.Fatalf("post-flip upstream path = %q, want /v1/responses (the hot flip must reach the wire)", path)
	}
}
