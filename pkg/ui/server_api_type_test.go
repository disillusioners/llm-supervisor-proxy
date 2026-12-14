package ui

// server_api_type_test.go — responses-api-adapter / wi-ac82df5d (T1.9):
// the admin model DTO's `api_type` field, pinned over JSON/HTTP.
//
// The commission's wire key is `api_type` (decisions.md D-5 ruling). The
// DTO decode is a plain json.NewDecoder with NO DisallowUnknownFields, so
// a field missing from the `Model` struct is SILENTLY DROPPED (the
// documented credentials deprecation-window contract, server.go Model
// doc). Every test in this file therefore drives the handlers through
// JSON over HTTP and asserts on the WIRE — a Go-side field assertion
// alone could pass while the FE write is dropped at the decoder.
//
// Two harnesses (both defined in this package's existing test files):
//   - modelTestServer (handlers_models_test.go): mock models config —
//     isolates the HANDLER gates (the mock's AddModel/UpdateModel do not
//     validate, so a 400 here can only come from the inline gate).
//   - realPUTTestServer (handlers_models_put_probe_test.go): the real
//     DB-backed ModelsManager on a migrated SQLite temp file — proves the
//     value survives the store round trip, not just the DTO mapping.
//
// Surfaces pinned (phase1-plan.md §C + the Issue-1 ruling, split BY
// SURFACE):
//   - WRITE (POST/PUT) is STRICT: absent/null/empty ⇒ accepted;
//     "chat_completions"/"responses" ⇒ accepted (api-type-01: "responses"
//     is a MODEL-LEVEL property — accepted WITH OR WITHOUT a secondary
//     binding); ANY OTHER value ⇒ 400. Never a silent downgrade.
//   - GET emits the stored value RAW (modelConfigToDTO) and omits the
//     key when empty (omitempty).
//   - PUT is a FULL-ROW REPLACE: an absent api_type on PUT clears a
//     stored "responses" (pre-existing contract for every field).

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

// apiTypeModelPayload builds a POST/PUT body for an internal CHAT model
// bound to the harness's openai credential ("test-cred" in the mock
// harness, "openai-cred" in the real-DB harness — pass the id). The
// api_type key is ALWAYS present; delete it from the map to model an
// absent field.
func apiTypeModelPayload(id, name, credID, apiType, secondary string) map[string]interface{} {
	return map[string]interface{}{
		"id":                       id,
		"name":                     name,
		"enabled":                  true,
		"internal":                 true,
		"credentials":              []map[string]interface{}{{"credential_id": credID, "weight": 1, "position": 0}},
		"internal_model":           "glm-5.0",
		"secondary_upstream_model": secondary,
		"api_type":                 apiType,
	}
}

// apiTypePost POSTs a body map to /fe/api/models and returns
// (statusCode, rawBody).
func apiTypePost(t *testing.T, srv *httptest.Server, body map[string]interface{}) (int, []byte) {
	t.Helper()
	buf, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal POST body: %v", err)
	}
	resp := postModel(t, srv, string(buf))
	defer resp.Body.Close()
	return resp.StatusCode, []byte(readBody(resp))
}

// apiTypePut is the PUT counterpart of apiTypePost.
func apiTypePut(t *testing.T, srv *httptest.Server, id string, body map[string]interface{}) (int, []byte) {
	t.Helper()
	buf, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal PUT body: %v", err)
	}
	resp := putModel(t, srv, id, string(buf))
	defer resp.Body.Close()
	return resp.StatusCode, []byte(readBody(resp))
}

// apiTypeDecodeMap decodes a handler response body into a generic map
// (the wire-level view — no Go DTO field is involved).
func apiTypeDecodeMap(t *testing.T, body []byte) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decode response body %q: %v", string(body), err)
	}
	return m
}

// apiTypeErrorString extracts the {error: "..."} envelope's message
// ("" when the body carries no string error — the caller then fails on
// the missing phrase instead of a panic).
func apiTypeErrorString(t *testing.T, body []byte) string {
	t.Helper()
	if errMsg, ok := apiTypeDecodeMap(t, body)["error"].(string); ok {
		return errMsg
	}
	t.Logf("response body carries no {error} string envelope: %s", string(body))
	return ""
}

// apiTypeGetRaw fetches the model list as raw JSON maps and returns the
// entry for id (nil when absent) — the WIRE view of the stored row,
// including which keys are present/absent.
func apiTypeGetRaw(t *testing.T, srv *httptest.Server, id string) map[string]interface{} {
	t.Helper()
	resp, err := http.Get(srv.URL + "/fe/api/models")
	if err != nil {
		t.Fatalf("GET /fe/api/models: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /fe/api/models status = %d, want 200", resp.StatusCode)
	}
	var list []map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatalf("decode model list: %v", err)
	}
	for _, m := range list {
		if m["id"] == id {
			return m
		}
	}
	return nil
}

// TestServer_ModelDTO_UnknownFieldRegression — the SILENT-DROP
// regression (phase1-plan.md C2; requirements A2-3), authored so it
// COMPILES AGAINST THE BASE TREE and fails there as a true assertion
// failure: it references no Go DTO field, only JSON keys over HTTP.
//
// Pins BOTH halves of the decoder contract at once:
//   - a field that is NOT in the `Model` DTO is silently dropped (the
//     documented decode behaviour — "unknown_field_probe" never comes
//     back and never reaches the stored row);
//   - an `api_type` write SURVIVES that same decoder — on the base tree
//     (no APIType on the DTO) `api_type` is dropped exactly like the
//     probe, so the response carries no "api_type" key ⇒ RED.
func TestServer_ModelDTO_UnknownFieldRegression(t *testing.T) {
	ts := newRealPUTTestServer(t)
	defer ts.cleanup()

	body := apiTypeModelPayload("api-type-regression", "API Type Regression", "openai-cred", "responses", "glm-4-flash")
	// A key the DTO does not define — must be dropped by the decoder.
	body["unknown_field_probe"] = "must-be-dropped"

	status, respBody := apiTypePost(t, ts.server, body)
	if status != http.StatusCreated {
		t.Fatalf("POST with api_type=responses + secondary: status = %d, want 201 (body: %s)", status, string(respBody))
	}

	// The 201 echo is the DTO the handler built — the wire truth.
	echo := apiTypeDecodeMap(t, respBody)
	if _, present := echo["unknown_field_probe"]; present {
		t.Errorf("unknown DTO field was NOT dropped by the decoder — the documented decode contract changed")
	}
	got, present := echo["api_type"]
	if !present {
		t.Fatalf("api_type write was SILENTLY DROPPED at the decoder (no api_type key on the 201 echo) — the Model DTO is missing the APIType field")
	}
	if got != "responses" {
		t.Errorf("POST echo api_type = %v, want \"responses\"", got)
	}

	// The stored row (GET = modelConfigToDTO) carries it too.
	row := apiTypeGetRaw(t, ts.server, "api-type-regression")
	if row == nil {
		t.Fatal("created model not found on GET /fe/api/models")
	}
	if _, present := row["unknown_field_probe"]; present {
		t.Errorf("unknown DTO field reached the stored row — it must be dropped")
	}
	if got := row["api_type"]; got != "responses" {
		t.Errorf("GET api_type = %v, want \"responses\" (the FE write did not survive POST → store → GET)", got)
	}
}

// TestServer_ModelDTO_APIType_WriteGate_UnknownRejectedAtPostAndPut —
// the Issue-1 WRITE surface at the wire: an unknown api_type value is
// rejected with HTTP 400 + {"error"} at BOTH POST and PUT (the FE only
// emits the two tokens, so a typo'd / hand-built payload must fail
// loudly — never a silent downgrade of the wire protocol).
//
// Base-compilable (JSON only): on the base tree the value is dropped
// and both writes succeed ⇒ RED.
func TestServer_ModelDTO_APIType_WriteGate_UnknownRejectedAtPostAndPut(t *testing.T) {
	ts := newModelTestServer()
	srv := ts.serve()
	defer srv.Close()

	const unknown = "weird"

	// --- POST ---
	body := apiTypeModelPayload("api-type-unknown", "API Type Unknown", "test-cred", unknown, "glm-4-flash")
	status, respBody := apiTypePost(t, srv, body)
	if status != http.StatusBadRequest {
		t.Errorf("POST with unknown api_type: status = %d, want 400 (body: %s)", status, string(respBody))
	}
	if errMsg := apiTypeDecodeMap(t, respBody)["error"]; errMsg != nil {
		if !strings.Contains(errMsg.(string), "unknown api_type") || !strings.Contains(errMsg.(string), unknown) {
			t.Errorf("POST error = %q, want it to name the unknown api_type value %q", errMsg, unknown)
		}
	} else if status == http.StatusBadRequest {
		t.Errorf("POST 400 carries no {error} envelope: %s", string(respBody))
	}
	if ts.mockModels.GetModel("api-type-unknown") != nil {
		t.Error("rejected POST reached the store — the unknown api_type must be rejected BEFORE the write")
	}

	// --- PUT (the row exists, so a 400 can only come from the gate) ---
	apiTypeSeedForPUT(t, ts, "api-type-unknown")
	status, respBody = apiTypePut(t, srv, "api-type-unknown", body)
	if status != http.StatusBadRequest {
		t.Errorf("PUT with unknown api_type: status = %d, want 400 (body: %s)", status, string(respBody))
	}
	if errMsg := apiTypeDecodeMap(t, respBody)["error"]; errMsg != nil {
		if !strings.Contains(errMsg.(string), "unknown api_type") {
			t.Errorf("PUT error = %q, want the unknown-api_type rule phrase", errMsg)
		}
	} else if status == http.StatusBadRequest {
		t.Errorf("PUT 400 carries no {error} envelope: %s", string(respBody))
	}
}

// TestServer_ModelDTO_APIType_WriteGate_ResponsesAcceptedWithoutSecondary —
// api-type-01 (2026-12-11): "responses" is a MODEL-LEVEL property and is
// EFFECTIVE ON ITS OWN — the write gate ACCEPTS it at POST and PUT with OR
// without a secondary_upstream_model (the cross-field coupling is gone).
//
// The rest of the write surface is untouched: "chat_completions" with an
// empty secondary is still ACCEPTED (the always-send FE must be able to save
// a plain chat model) and an unknown token is still REJECTED with 400 (see
// TestServer_ModelDTO_APIType_WriteGate_UnknownRejectedAtPostAndPut).
//
// Base-compilable (JSON only): on the base tree the responses-without-
// secondary payload is rejected ⇒ RED.
func TestServer_ModelDTO_APIType_WriteGate_ResponsesAcceptedWithoutSecondary(t *testing.T) {
	ts := newModelTestServer()
	srv := ts.serve()
	defer srv.Close()

	// --- POST: responses WITHOUT a secondary ⇒ 201 (accepted) ---
	body := apiTypeModelPayload("api-type-no-secondary", "API Type No Secondary", "test-cred", "responses", "")
	status, respBody := apiTypePost(t, srv, body)
	if status != http.StatusCreated {
		t.Fatalf("POST api_type=responses without secondary: status = %d, want 201 (api_type is a MODEL-LEVEL property — the write gate must accept it) (body: %s)", status, string(respBody))
	}
	echo := apiTypeDecodeMap(t, respBody)
	if got, ok := echo["api_type"]; !ok || got != "responses" {
		t.Errorf("POST echo api_type = %v, want \"responses\"", got)
	}
	// The stored row carries it (the admin GET is the wire truth).
	row := apiTypeGetRaw(t, srv, "api-type-no-secondary")
	if row == nil {
		t.Fatal("created model not found on GET /fe/api/models")
	}
	if got := row["api_type"]; got != "responses" {
		t.Errorf("GET api_type = %v, want \"responses\" (the write must survive POST → store → GET)", got)
	}

	// --- PUT: responses WITHOUT a secondary ⇒ 200 (accepted) ---
	status, respBody = apiTypePut(t, srv, "api-type-no-secondary", body)
	if status != http.StatusOK {
		t.Errorf("PUT api_type=responses without secondary: status = %d, want 200 (body: %s)", status, string(respBody))
	}

	// --- responses WITH a secondary is still accepted (v211 behaviour) ---
	status, respBody = apiTypePost(t, srv, apiTypeModelPayload("api-type-with-secondary", "API Type With Secondary", "test-cred", "responses", "glm-4-flash"))
	if status != http.StatusCreated {
		t.Errorf("POST api_type=responses with secondary: status = %d, want 201 (body: %s)", status, string(respBody))
	}

	// --- chat_completions WITHOUT a secondary ⇒ 201 (harmless default) ---
	status, respBody = apiTypePost(t, srv, apiTypeModelPayload("api-type-chat-no-secondary", "API Type Chat No Secondary", "test-cred", "chat_completions", ""))
	if status != http.StatusCreated {
		t.Errorf("POST api_type=chat_completions without secondary: status = %d, want 201 (body: %s)", status, string(respBody))
	}
}

// TestServer_ModelDTO_APIType_WriteGate_KindsRejectedAtPostAndPut —
// image-gen / decision / group rows have NO secondary binding, so any
// non-empty api_type is rejected (400) at both POST and PUT — the
// inline twins of the secondary_upstream_model kind rejections. Each
// kind carries a positive control WITHOUT api_type (201) so the 400 is
// attributable to api_type alone.
//
// Base-compilable (JSON only): on the base tree api_type is dropped and
// every payload is accepted ⇒ RED.
func TestServer_ModelDTO_APIType_WriteGate_KindsRejectedAtPostAndPut(t *testing.T) {
	ts := newModelTestServer()
	// The image-gen provider gate needs a minimax credential.
	ts.mockModels.AddCredential(validAPITypeMinimaxCred())
	// Group members must exist (G3) and be chat-kind.
	for _, m := range validAPITypeGroupMembers() {
		if err := ts.mockModels.AddModel(m); err != nil {
			t.Fatalf("seed group member %s: %v", m.ID, err)
		}
	}
	srv := ts.serve()
	defer srv.Close()

	type kindCase struct {
		name     string
		id       string
		withType func() map[string]interface{} // payload carrying api_type
		clean    func() map[string]interface{} // the SAME payload minus api_type
	}
	cases := []kindCase{
		{
			name: "image-gen",
			id:   "api-type-imggen",
			withType: func() map[string]interface{} {
				return map[string]interface{}{
					"id": "api-type-imggen", "name": "API Type ImgGen", "enabled": true, "kind": "image-gen",
					"internal": true, "internal_model": "image-01",
					"credentials": []map[string]interface{}{{"credential_id": "minimax-cred", "weight": 1, "position": 0}},
					"api_type":    "chat_completions",
				}
			},
			clean: func() map[string]interface{} {
				b := map[string]interface{}{
					"id": "api-type-imggen", "name": "API Type ImgGen", "enabled": true, "kind": "image-gen",
					"internal": true, "internal_model": "image-01",
					"credentials": []map[string]interface{}{{"credential_id": "minimax-cred", "weight": 1, "position": 0}},
				}
				return b
			},
		},
		{
			name: "decision",
			id:   "api-type-decision",
			withType: func() map[string]interface{} {
				return map[string]interface{}{
					"id": "api-type-decision", "name": "API Type Decision", "enabled": true, "kind": "decision",
					"internal": true, "internal_model": "gpt-6-luna",
					"credentials": []map[string]interface{}{{"credential_id": "test-cred", "weight": 1, "position": 0}},
					"api_type":    "responses",
				}
			},
			clean: func() map[string]interface{} {
				return map[string]interface{}{
					"id": "api-type-decision", "name": "API Type Decision", "enabled": true, "kind": "decision",
					"internal": true, "internal_model": "gpt-6-luna",
					"credentials": []map[string]interface{}{{"credential_id": "test-cred", "weight": 1, "position": 0}},
				}
			},
		},
		{
			name: "group",
			id:   "api-type-group",
			withType: func() map[string]interface{} {
				return map[string]interface{}{
					"id": "api-type-group", "name": "API Type Group", "enabled": true, "kind": "group",
					"internal": true,
					"members":  []map[string]interface{}{{"model_id": "api-type-member-a", "weight": 1}, {"model_id": "api-type-member-b", "weight": 2}},
					"api_type": "chat_completions",
				}
			},
			clean: func() map[string]interface{} {
				return map[string]interface{}{
					"id": "api-type-group", "name": "API Type Group", "enabled": true, "kind": "group",
					"internal": true,
					"members":  []map[string]interface{}{{"model_id": "api-type-member-a", "weight": 1}, {"model_id": "api-type-member-b", "weight": 2}},
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Positive control first: without api_type the same shape is
			// accepted (otherwise the 400 below would prove nothing).
			status, respBody := apiTypePost(t, srv, tc.clean())
			if status != http.StatusCreated {
				t.Fatalf("positive control: POST without api_type: status = %d, want 201 (body: %s)", status, string(respBody))
			}
			if err := ts.mockModels.RemoveModel(tc.id); err != nil {
				t.Fatalf("remove positive-control row: %v", err)
			}

			// POST with api_type ⇒ 400 + the kind phrase.
			status, respBody = apiTypePost(t, srv, tc.withType())
			if status != http.StatusBadRequest {
				t.Errorf("POST %s + api_type: status = %d, want 400 (body: %s)", tc.name, status, string(respBody))
			}
			if status == http.StatusBadRequest {
				if errMsg := apiTypeErrorString(t, respBody); !strings.Contains(errMsg, "does not support api_type") {
					t.Errorf("POST error = %q, want the kind phrase \"does not support api_type\"", errMsg)
				}
			}
			if ts.mockModels.GetModel(tc.id) != nil {
				t.Error("rejected POST reached the store")
			}

			// PUT: seed the clean row, then PUT the api_type variant ⇒ 400.
			apiTypeSeedForPUT(t, ts, tc.id)
			status, respBody = apiTypePut(t, srv, tc.id, tc.withType())
			if status != http.StatusBadRequest {
				t.Errorf("PUT %s + api_type: status = %d, want 400 (body: %s)", tc.name, status, string(respBody))
			}
			if status == http.StatusBadRequest {
				if errMsg := apiTypeErrorString(t, respBody); !strings.Contains(errMsg, "does not support api_type") {
					t.Errorf("PUT error = %q, want the kind phrase \"does not support api_type\"", errMsg)
				}
			}
		})
	}
}

// ──────────────────────────────────────────────────────────────────────
// Fixtures shared by the api_type handler tests.
// ──────────────────────────────────────────────────────────────────────

// apiTypeSeedForPUT seeds the valid base row for a PUT gate assertion.
// A prior POST leg that WRONGLY succeeded (the failure under test on a
// regressed tree) leaves the row behind — remove it first so the PUT
// leg reports its own verdict instead of a duplicate-id cascade.
func apiTypeSeedForPUT(t *testing.T, ts *modelTestServer, id string) {
	t.Helper()
	_ = ts.mockModels.RemoveModel(id)
	if err := ts.mockModels.AddModel(validAPITypeSeedRow(id)); err != nil {
		t.Fatalf("seed row for PUT: %v", err)
	}
}

// validAPITypeSeedRow returns a VALID internal chat row for the mock
// harness (PUT needs the row to exist so a 400 can only come from the
// gate under test, never from ErrModelNotFound).
func validAPITypeSeedRow(id string) models.ModelConfig {
	return models.ModelConfig{
		ID:            id,
		Name:          "Seed " + id,
		Enabled:       true,
		Internal:      true,
		Credentials:   models.TestRefs("test-cred"),
		InternalModel: "glm-5.0",
	}
}

// validAPITypeMinimaxCred is the image-gen provider-gate credential.
func validAPITypeMinimaxCred() models.CredentialConfig {
	return models.CredentialConfig{ID: "minimax-cred", Provider: "minimax", APIKey: "k"}
}

// validAPITypeGroupMembers seeds the chat-kind member rows the group
// case's G3 member-existence rule resolves against.
func validAPITypeGroupMembers() []models.ModelConfig {
	return []models.ModelConfig{
		{ID: "api-type-member-a", Name: "API Type Member A", Enabled: true, Kind: models.KindChat},
		{ID: "api-type-member-b", Name: "API Type Member B", Enabled: true, Kind: models.KindChat},
	}
}

// ──────────────────────────────────────────────────────────────────────
// Round trips (Go-side assertions — these reference the APIType field
// and were compile-RED on the base tree; the JSON-only tests above are
// the ones that gave the assertion-RED evidence).
// ──────────────────────────────────────────────────────────────────────

// apiTypeCaptureLog routes the standard logger into a buffer for one
// test (restored via t.Cleanup; the capturing test must not run in
// parallel).
func apiTypeCaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(orig) })
	return &buf
}

// TestServer_ModelDTO_APIType_RoundTrip — C1/C4/C6/C8: the FE write of
// api_type survives POST and PUT (201/200 echoes carry it), GET emits
// it RAW, and the value round-trips through the real DB-backed store in
// both directions.
func TestServer_ModelDTO_APIType_RoundTrip(t *testing.T) {
	ts := newRealPUTTestServer(t)
	defer ts.cleanup()

	// POST: responses (+ secondary) → 201 echo + GET carry it.
	status, body := apiTypePost(t, ts.server, apiTypeModelPayload("api-type-rt", "API Type RT", "openai-cred", models.APITypeResponses, "glm-4-flash"))
	if status != http.StatusCreated {
		t.Fatalf("POST: status = %d, want 201 (body: %s)", status, string(body))
	}
	var echo Model
	if err := json.Unmarshal(body, &echo); err != nil {
		t.Fatalf("decode 201 echo: %v", err)
	}
	if echo.APIType != models.APITypeResponses {
		t.Errorf("POST echo APIType = %q, want %q", echo.APIType, models.APITypeResponses)
	}
	if row := apiTypeGetRaw(t, ts.server, "api-type-rt"); row == nil || row["api_type"] != models.APITypeResponses {
		t.Errorf("GET after POST: api_type = %v, want %q", row["api_type"], models.APITypeResponses)
	}
	// The real store (not just the DTO mapping) holds it.
	if m, err := ts.mgr.GetModelStrict(t.Context(), "api-type-rt"); err != nil || m.APIType != models.APITypeResponses {
		t.Errorf("store row after POST: (%v, %v)", m, err)
	}

	// PUT: chat_completions → 200 echo + GET carry the new value.
	status, body = apiTypePut(t, ts.server, "api-type-rt", apiTypeModelPayload("api-type-rt", "API Type RT", "openai-cred", models.APITypeChatCompletions, "glm-4-flash"))
	if status != http.StatusOK {
		t.Fatalf("PUT: status = %d, want 200 (body: %s)", status, string(body))
	}
	if err := json.Unmarshal(body, &echo); err != nil {
		t.Fatalf("decode 200 echo: %v", err)
	}
	if echo.APIType != models.APITypeChatCompletions {
		t.Errorf("PUT echo APIType = %q, want %q", echo.APIType, models.APITypeChatCompletions)
	}
	if row := apiTypeGetRaw(t, ts.server, "api-type-rt"); row == nil || row["api_type"] != models.APITypeChatCompletions {
		t.Errorf("GET after PUT: api_type = %v, want %q", row["api_type"], models.APITypeChatCompletions)
	}
	if m, err := ts.mgr.GetModelStrict(t.Context(), "api-type-rt"); err != nil || m.APIType != models.APITypeChatCompletions {
		t.Errorf("store row after PUT: (%v, %v)", m, err)
	}
}

// TestServer_ModelDTO_APIType_AbsentReadsChatCompletions — A2-2: a POST
// WITHOUT the api_type key stores "" (the key is omitted from the wire
// response — omitempty) and resolves to chat_completions on the serve
// path; an explicit JSON null is the same absent value.
func TestServer_ModelDTO_APIType_AbsentReadsChatCompletions(t *testing.T) {
	variants := map[string]func(map[string]interface{}){
		"key absent":    func(b map[string]interface{}) { delete(b, "api_type") },
		"explicit null": func(b map[string]interface{}) { b["api_type"] = nil },
	}
	for name, nullify := range variants {
		t.Run(name, func(t *testing.T) {
			ts := newModelTestServer()
			srv := ts.serve()
			defer srv.Close()

			body := apiTypeModelPayload("api-type-absent", "API Type Absent", "test-cred", "IGNORED", "glm-4-flash")
			nullify(body)
			status, respBody := apiTypePost(t, srv, body)
			if status != http.StatusCreated {
				t.Fatalf("POST (%s): status = %d, want 201 (body: %s)", name, status, string(respBody))
			}
			echo := apiTypeDecodeMap(t, respBody)
			if _, present := echo["api_type"]; present {
				t.Errorf("an empty api_type must be omitted from the wire (omitempty), got %v", echo["api_type"])
			}
			stored := ts.mockModels.GetModel("api-type-absent")
			if stored == nil {
				t.Fatal("model not stored")
			}
			if stored.APIType != "" {
				t.Errorf("stored APIType = %q, want the empty string for an absent field", stored.APIType)
			}
			if got := models.NormalizeAPIType(stored.APIType); got != models.APITypeChatCompletions {
				t.Errorf("NormalizeAPIType(stored) = %q, want %q", got, models.APITypeChatCompletions)
			}
		})
	}
}

// TestServer_ModelCreate_DefaultAPIType — A2-1: a newly created model
// (no api_type in the payload) defaults to chat_completions on the
// serve path, through the REAL DB-backed store.
func TestServer_ModelCreate_DefaultAPIType(t *testing.T) {
	ts := newRealPUTTestServer(t)
	defer ts.cleanup()

	body := apiTypeModelPayload("api-type-default", "API Type Default", "openai-cred", "IGNORED", "")
	delete(body, "api_type")
	status, respBody := apiTypePost(t, ts.server, body)
	if status != http.StatusCreated {
		t.Fatalf("POST: status = %d, want 201 (body: %s)", status, string(respBody))
	}

	m, err := ts.mgr.GetModelStrict(t.Context(), "api-type-default")
	if err != nil {
		t.Fatalf("GetModelStrict: %v", err)
	}
	if m.APIType != "" {
		t.Errorf("stored APIType = %q, want the empty string (the column default)", m.APIType)
	}
	if got := models.NormalizeAPIType(m.APIType); got != models.APITypeChatCompletions {
		t.Errorf("a newly created model resolves to %q, want %q", got, models.APITypeChatCompletions)
	}
	// GET omits the key for the empty value.
	row := apiTypeGetRaw(t, ts.server, "api-type-default")
	if row == nil {
		t.Fatal("created model missing from GET")
	}
	if _, present := row["api_type"]; present {
		t.Errorf("GET emitted api_type=%v for an empty value, want the key omitted", row["api_type"])
	}
}

// TestServer_ModelDTO_APIType_PersistsPerBinding — A2-3: the flag
// persists PER ROW (per secondary binding), not globally: one model
// carries responses, its sibling stays at the default, and editing one
// never touches the other.
func TestServer_ModelDTO_APIType_PersistsPerBinding(t *testing.T) {
	ts := newRealPUTTestServer(t)
	defer ts.cleanup()

	if status, body := apiTypePost(t, ts.server, apiTypeModelPayload("api-type-binding-a", "API Type Binding A", "openai-cred", models.APITypeResponses, "glm-4-flash")); status != http.StatusCreated {
		t.Fatalf("POST A: status = %d, want 201 (body: %s)", status, string(body))
	}
	if status, body := apiTypePost(t, ts.server, apiTypeModelPayload("api-type-binding-b", "API Type Binding B", "openai-cred", models.APITypeChatCompletions, "glm-4-flash")); status != http.StatusCreated {
		t.Fatalf("POST B: status = %d, want 201 (body: %s)", status, string(body))
	}

	expect := func(id, want string) {
		t.Helper()
		m, err := ts.mgr.GetModelStrict(t.Context(), id)
		if err != nil {
			t.Fatalf("GetModelStrict(%s): %v", id, err)
		}
		if m.APIType != want {
			t.Errorf("%s api_type = %q, want %q", id, m.APIType, want)
		}
	}
	expect("api-type-binding-a", models.APITypeResponses)
	expect("api-type-binding-b", models.APITypeChatCompletions)

	// Edit B to responses-with-another-secondary; A is untouched.
	if status, body := apiTypePut(t, ts.server, "api-type-binding-b", apiTypeModelPayload("api-type-binding-b", "API Type Binding B", "openai-cred", models.APITypeResponses, "glm-4-air")); status != http.StatusOK {
		t.Fatalf("PUT B: status = %d, want 200 (body: %s)", status, string(body))
	}
	expect("api-type-binding-b", models.APITypeResponses)
	expect("api-type-binding-a", models.APITypeResponses)

	// Clear B back to the default; A keeps responses.
	if status, body := apiTypePut(t, ts.server, "api-type-binding-b", apiTypeModelPayload("api-type-binding-b", "API Type Binding B", "openai-cred", "", "glm-4-air")); status != http.StatusOK {
		t.Fatalf("PUT B (clear): status = %d, want 200 (body: %s)", status, string(body))
	}
	expect("api-type-binding-b", "")
	expect("api-type-binding-a", models.APITypeResponses)
}

// TestServer_ModelDTO_APIType_PutAbsentClearsStoredResponses — the
// DOCUMENTED PUT contract: PUT is a full-row replace, not a merge. An
// api_type ABSENT from the PUT payload is the accepted empty value and
// CLEARS a stored "responses" (pre-existing behaviour for every field;
// direct API clients must always send the field — the FE always-send
// covers the UI). Pinned so the contract is a decision, not an
// accident.
func TestServer_ModelDTO_APIType_PutAbsentClearsStoredResponses(t *testing.T) {
	ts := newRealPUTTestServer(t)
	defer ts.cleanup()

	if status, body := apiTypePost(t, ts.server, apiTypeModelPayload("api-type-clear", "API Type Clear", "openai-cred", models.APITypeResponses, "glm-4-flash")); status != http.StatusCreated {
		t.Fatalf("POST: status = %d, want 201 (body: %s)", status, string(body))
	}
	before, err := ts.mgr.GetModelStrict(t.Context(), "api-type-clear")
	if err != nil || before.APIType != models.APITypeResponses {
		t.Fatalf("precondition: stored api_type = (%v, %v), want responses", before, err)
	}

	// Same row, api_type key OMITTED.
	body := apiTypeModelPayload("api-type-clear", "API Type Clear", "openai-cred", "IGNORED", "glm-4-flash")
	delete(body, "api_type")
	status, respBody := apiTypePut(t, ts.server, "api-type-clear", body)
	if status != http.StatusOK {
		t.Fatalf("PUT without api_type: status = %d, want 200 (body: %s)", status, string(respBody))
	}
	after, err := ts.mgr.GetModelStrict(t.Context(), "api-type-clear")
	if err != nil {
		t.Fatalf("GetModelStrict after PUT: %v", err)
	}
	if after.APIType != "" {
		t.Errorf("stored api_type after a PUT without the key = %q, want the empty string (full-row replace contract)", after.APIType)
	}
	if got := models.NormalizeAPIType(after.APIType); got != models.APITypeChatCompletions {
		t.Errorf("the cleared row resolves to %q, want %q", got, models.APITypeChatCompletions)
	}
	// The secondary binding itself is untouched by the clear.
	if after.SecondaryUpstreamModel != "glm-4-flash" {
		t.Errorf("PUT without api_type disturbed secondary_upstream_model: %q", after.SecondaryUpstreamModel)
	}
}

// TestServer_ModelDTO_APIType_IncompatibleProviderIsWarnOnly — the
// known-incompatible-provider posture: api_type=responses bound to
// anthropic (in the WARN list) is ACCEPTED at POST and PUT (201 / 200)
// and emits a server-log WARN naming the provider; a compatible provider
// (openai) emits nothing. No client-visible change either way.
func TestServer_ModelDTO_APIType_IncompatibleProviderIsWarnOnly(t *testing.T) {
	logBuf := apiTypeCaptureLog(t)
	ts := newModelTestServer()
	srv := ts.serve()
	defer srv.Close()

	// Compatible provider: accepted, no WARN.
	status, body := apiTypePost(t, srv, apiTypeModelPayload("api-type-openai", "API Type OpenAI", "test-cred", models.APITypeResponses, "glm-4-flash"))
	if status != http.StatusCreated {
		t.Fatalf("POST (openai + responses): status = %d, want 201 (body: %s)", status, string(body))
	}
	if logBuf.Len() != 0 {
		t.Errorf("a compatible provider must not WARN:\n%s", logBuf.String())
	}

	// Incompatible provider (anthropic): STILL accepted, plus a WARN.
	logBuf.Reset()
	status, body = apiTypePost(t, srv, apiTypeModelPayload("api-type-anthropic", "API Type Anthropic", "test-cred-anthropic", models.APITypeResponses, "glm-4-flash"))
	if status != http.StatusCreated {
		t.Fatalf("POST (anthropic + responses): status = %d, want 201 — the incompatibility is WARN-only, never a rejection (body: %s)", status, string(body))
	}
	logged := logBuf.String()
	if !strings.Contains(logged, "WARN") || !strings.Contains(logged, "anthropic") || !strings.Contains(logged, "api-type-anthropic") {
		t.Errorf("POST (anthropic + responses) must WARN naming the provider and the model:\n%s", logged)
	}

	// PUT twin.
	logBuf.Reset()
	status, body = apiTypePut(t, srv, "api-type-anthropic", apiTypeModelPayload("api-type-anthropic", "API Type Anthropic", "test-cred-anthropic", models.APITypeResponses, "glm-4-flash"))
	if status != http.StatusOK {
		t.Fatalf("PUT (anthropic + responses): status = %d, want 200 (body: %s)", status, string(body))
	}
	logged = logBuf.String()
	if !strings.Contains(logged, "WARN") || !strings.Contains(logged, "anthropic") {
		t.Errorf("PUT (anthropic + responses) must WARN naming the provider:\n%s", logged)
	}

	// A rejected write never reaches the WARN (the gate precedes it).
	logBuf.Reset()
	status, _ = apiTypePost(t, srv, apiTypeModelPayload("api-type-anthropic-bad", "API Type Anthropic Bad", "test-cred-anthropic", "weird", "glm-4-flash"))
	if status != http.StatusBadRequest {
		t.Fatalf("POST (anthropic + unknown api_type): status = %d, want 400", status)
	}
	if strings.Contains(logBuf.String(), "api_type=responses") {
		t.Errorf("a rejected write emitted the responses-incompatible WARN:\n%s", logBuf.String())
	}
}

// TestServer_ModelCopy_CarriesAPIType — C7: the copy route carries the
// flag beside the secondary binding (BuildModelCopy → modelConfigToDTO)
// for a responses row, and omits the key for an empty one.
func TestServer_ModelCopy_CarriesAPIType(t *testing.T) {
	ts := newModelTestServer()
	srv := ts.serve()
	defer srv.Close()

	src := validAPITypeSeedRow("api-type-copy-src")
	src.SecondaryUpstreamModel = "glm-4-flash"
	src.APIType = models.APITypeResponses
	if err := ts.mockModels.AddModel(src); err != nil {
		t.Fatalf("seed responses source: %v", err)
	}
	plain := validAPITypeSeedRow("api-type-copy-plain")
	if err := ts.mockModels.AddModel(plain); err != nil {
		t.Fatalf("seed plain source: %v", err)
	}

	for _, tc := range []struct {
		srcID, newID, want string
	}{
		{"api-type-copy-src", "api-type-copy-dst", models.APITypeResponses},
		{"api-type-copy-plain", "api-type-copy-plain-dst", ""},
	} {
		resp := postCopy(t, srv, tc.srcID, `{"new_id":"`+tc.newID+`"}`)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("copy %s: status = %d, want 201 (body: %s)", tc.srcID, resp.StatusCode, readBody(resp))
		}
		var echo Model
		if err := json.NewDecoder(resp.Body).Decode(&echo); err != nil {
			t.Fatalf("decode copy echo: %v", err)
		}
		if echo.APIType != tc.want {
			t.Errorf("copy of %s: APIType = %q, want %q (verbatim)", tc.srcID, echo.APIType, tc.want)
		}
		stored := ts.mockModels.GetModel(tc.newID)
		if stored == nil {
			t.Fatalf("copy %s not stored", tc.newID)
		}
		if stored.APIType != tc.want {
			t.Errorf("stored copy of %s: APIType = %q, want %q", tc.srcID, stored.APIType, tc.want)
		}
		if stored.SecondaryUpstreamModel != src.SecondaryUpstreamModel && tc.srcID == "api-type-copy-src" {
			t.Errorf("copy of %s lost the secondary binding: %q", tc.srcID, stored.SecondaryUpstreamModel)
		}
	}
}

// TestModelConfigToDTO_APIType_RawAndOmitted — C8: modelConfigToDTO
// emits the stored value RAW (never normalized) and omits the key when
// it is empty (the omitempty wire shape existing payloads rely on).
func TestModelConfigToDTO_APIType_RawAndOmitted(t *testing.T) {
	for _, v := range []string{models.APITypeResponses, models.APITypeChatCompletions, "weird", ""} {
		dto := modelConfigToDTO(&models.ModelConfig{ID: "m", Name: "m", APIType: v})
		if dto.APIType != v {
			t.Errorf("modelConfigToDTO(api_type=%q).APIType = %q, want the raw stored value", v, dto.APIType)
		}
		b, err := json.Marshal(dto)
		if err != nil {
			t.Fatalf("marshal DTO: %v", err)
		}
		hasKey := strings.Contains(string(b), `"api_type"`)
		if v == "" && hasKey {
			t.Errorf("an empty api_type must be omitted from the wire: %s", string(b))
		}
		if v != "" && !hasKey {
			t.Errorf("api_type=%q missing from the wire: %s", v, string(b))
		}
	}
}

// ──────────────────────────────────────────────────────────────────────
// dual-wire upstream / D7c — the SAVE-TIME responses-wire gate.
//
// The gate is ONE helper consulted at FOUR sites (POST, PUT, COPY,
// dry-run validate). These tests pin the four sites and the four
// branches of the gate's decision table:
//
//   - a RESOLVED minimax-family provider + api_type=responses ⇒ 400
//     with the FACTORY's own refusal wording (never a second phrasing);
//   - an UNRESOLVABLE credential ⇒ the gate is SKIPPED entirely (never
//     a panic, never a 400);
//   - minimax + chat_completions ⇒ accepted, and the gate is not even
//     consulted (no WARN);
//   - an UNKNOWN provider-type string on a resolved credential ⇒
//     advisory WARN, never a 400;
//   - the live rows (chat rows, and the responses row on an
//     opencode-go credential) all remain savable.
// ──────────────────────────────────────────────────────────────────────

// apiTypeGateRefusalPhrase is the FACTORY's own refusal wording — the
// message providers.NewProviderWithAPIType produces at the responses
// wrap step (pkg/providers/factory.go). The save-time gate must reuse
// it verbatim: a second phrasing would drift from the request-time
// refusal.
const apiTypeGateRefusalPhrase = `provider "minimax" does not support api_type "responses"`

// validAPITypeUnknownProviderCred is a credential whose provider
// identity is NOT known to the provider factory (the unknown-type
// advisory branch).
func validAPITypeUnknownProviderCred() models.CredentialConfig {
	return models.CredentialConfig{ID: "unknown-cred", Provider: "not-a-real-provider", APIKey: "k"}
}

// validAPITypeOpencodeGoCred is the wire-capable credential of the
// live coding-free2 row (responses on an opencode-go credential).
func validAPITypeOpencodeGoCred() models.CredentialConfig {
	return models.CredentialConfig{ID: "opencode-go-cred", Provider: "opencode-go", APIKey: "k"}
}

// apiTypeValidate POSTs a body map to the dry-run validate endpoint and
// returns (statusCode, rawBody).
func apiTypeValidate(t *testing.T, srv *httptest.Server, body map[string]interface{}) (int, []byte) {
	t.Helper()
	buf, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal validate body: %v", err)
	}
	resp, err := http.Post(srv.URL+"/fe/api/models/validate", "application/json", strings.NewReader(string(buf)))
	if err != nil {
		t.Fatalf("validate POST failed: %v", err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, []byte(readBody(resp))
}

// apiTypeValidateErrors extracts the dry-run endpoint's error list
// (its own dialect: {"valid": false, "errors": [...]}).
func apiTypeValidateErrors(t *testing.T, body []byte) []string {
	t.Helper()
	decoded := apiTypeDecodeMap(t, body)
	raw, _ := decoded["errors"].([]interface{})
	out := make([]string, 0, len(raw))
	for _, e := range raw {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// apiTypeErrorsContain reports whether the dry-run error list carries
// the given phrase.
func apiTypeErrorsContain(errs []string, phrase string) bool {
	for _, e := range errs {
		if strings.Contains(e, phrase) {
			return true
		}
	}
	return false
}

// TestServer_APITypeGate_ResolvedMinimaxResponsesRefusedAtAllFourSites
// — the hard 400 at EVERY gate site: POST, PUT, COPY and the dry-run
// validate endpoint. The refusal wording is the factory's own, and the
// refused write never reaches the store.
func TestServer_APITypeGate_ResolvedMinimaxResponsesRefusedAtAllFourSites(t *testing.T) {
	ts := newModelTestServer()
	ts.mockModels.AddCredential(validAPITypeMinimaxCred())
	srv := ts.serve()
	defer srv.Close()

	// --- POST ---
	status, body := apiTypePost(t, srv, apiTypeModelPayload("api-type-gate-post", "API Type Gate Post", "minimax-cred", models.APITypeResponses, "glm-4-flash"))
	if status != http.StatusBadRequest {
		t.Fatalf("POST (minimax + responses): status = %d, want 400 (body: %s)", status, string(body))
	}
	if msg := apiTypeErrorString(t, body); !strings.Contains(msg, apiTypeGateRefusalPhrase) {
		t.Errorf("POST error = %q, want the factory's own refusal wording %q", msg, apiTypeGateRefusalPhrase)
	}
	if ts.mockModels.GetModel("api-type-gate-post") != nil {
		t.Error("the refused POST reached the store")
	}

	// --- PUT (the row exists on the chat wire; the PUT flips it to responses) ---
	apiTypeSeedForPUT(t, ts, "api-type-gate-put")
	status, body = apiTypePut(t, srv, "api-type-gate-put", apiTypeModelPayload("api-type-gate-put", "API Type Gate Put", "minimax-cred", models.APITypeResponses, "glm-4-flash"))
	if status != http.StatusBadRequest {
		t.Fatalf("PUT (minimax + responses): status = %d, want 400 (body: %s)", status, string(body))
	}
	if msg := apiTypeErrorString(t, body); !strings.Contains(msg, apiTypeGateRefusalPhrase) {
		t.Errorf("PUT error = %q, want the factory's own refusal wording %q", msg, apiTypeGateRefusalPhrase)
	}
	if stored := ts.mockModels.GetModel("api-type-gate-put"); stored == nil || stored.APIType != "" {
		t.Errorf("the refused PUT changed the stored row: %+v (want the untouched chat row)", stored)
	}

	// --- COPY (the SOURCE row carries responses on a minimax credential) ---
	src := validAPITypeSeedRow("api-type-gate-copy-src")
	src.Credentials = models.TestRefs("minimax-cred")
	src.APIType = models.APITypeResponses
	if err := ts.mockModels.AddModel(src); err != nil {
		t.Fatalf("seed the minimax + responses copy source: %v", err)
	}
	copyResp := postCopy(t, srv, "api-type-gate-copy-src", `{"new_id":"api-type-gate-copy-dst"}`)
	defer copyResp.Body.Close()
	copyBody := readBody(copyResp)
	if copyResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("copy (minimax + responses source): status = %d, want 400 (body: %s)", copyResp.StatusCode, copyBody)
	}
	if msg := apiTypeErrorString(t, []byte(copyBody)); !strings.Contains(msg, apiTypeGateRefusalPhrase) {
		t.Errorf("copy error = %q, want the factory's own refusal wording %q", msg, apiTypeGateRefusalPhrase)
	}
	if ts.mockModels.GetModel("api-type-gate-copy-dst") != nil {
		t.Error("the refused copy reached the store")
	}

	// --- dry-run validate ---
	status, body = apiTypeValidate(t, srv, apiTypeModelPayload("api-type-gate-validate", "API Type Gate Validate", "minimax-cred", models.APITypeResponses, "glm-4-flash"))
	if status != http.StatusBadRequest {
		t.Fatalf("validate (minimax + responses): status = %d, want 400 (body: %s)", status, string(body))
	}
	if valid, _ := apiTypeDecodeMap(t, body)["valid"].(bool); valid {
		t.Errorf("validate (minimax + responses): valid = true, want false (body: %s)", string(body))
	}
	if errs := apiTypeValidateErrors(t, body); !apiTypeErrorsContain(errs, apiTypeGateRefusalPhrase) {
		t.Errorf("validate errors = %v, want the factory's own refusal wording %q", errs, apiTypeGateRefusalPhrase)
	}
}

// TestServer_APITypeGate_UnresolvedCredentialSkipsTheGate — an
// unresolvable provider identity (no credential, a dangling ref) ⇒ the
// gate is SKIPPED entirely: never a panic, never a 400. The dangling
// row is refused by the credential rule (b) — NOT by the gate.
func TestServer_APITypeGate_UnresolvedCredentialSkipsTheGate(t *testing.T) {
	ts := newModelTestServer()
	srv := ts.serve()
	defer srv.Close()

	// (a) POST with a DANGLING credential id: refused by rule (b) — the
	// gate did not fire (its refusal phrase is absent).
	status, body := apiTypePost(t, srv, apiTypeModelPayload("api-type-gate-dangling", "API Type Gate Dangling", "no-such-cred", models.APITypeResponses, "glm-4-flash"))
	if status != http.StatusBadRequest {
		t.Fatalf("POST (dangling credential): status = %d, want 400 (body: %s)", status, string(body))
	}
	if msg := apiTypeErrorString(t, body); strings.Contains(msg, "does not support api_type") {
		t.Errorf("the gate fired on an UNRESOLVABLE credential: %q", msg)
	}

	// (b) dry-run with NO credential at all: the provider identity
	// cannot be resolved ⇒ the gate is skipped ⇒ the dry-run is valid.
	status, body = apiTypeValidate(t, srv, map[string]interface{}{
		"id":       "api-type-gate-nocred",
		"name":     "API Type Gate NoCred",
		"internal": false,
		"api_type": models.APITypeResponses,
	})
	if status != http.StatusOK {
		t.Fatalf("validate (no credential): status = %d, want 200 (body: %s)", status, string(body))
	}
	if valid, _ := apiTypeDecodeMap(t, body)["valid"].(bool); !valid {
		t.Errorf("validate (no credential): valid = false, want true — the gate must SKIP an unresolvable credential (body: %s)", string(body))
	}
}

// TestServer_APITypeGate_MinimaxChatCompletionsAcceptedWithoutWarning
// — the PRECONDITION: the gate is consulted only for api_type=responses.
// A minimax row on the CHAT wire is serviceable and is neither gated
// nor warned about.
func TestServer_APITypeGate_MinimaxChatCompletionsAcceptedWithoutWarning(t *testing.T) {
	logBuf := apiTypeCaptureLog(t)
	ts := newModelTestServer()
	ts.mockModels.AddCredential(validAPITypeMinimaxCred())
	srv := ts.serve()
	defer srv.Close()

	status, body := apiTypePost(t, srv, apiTypeModelPayload("api-type-gate-chat", "API Type Gate Chat", "minimax-cred", models.APITypeChatCompletions, "glm-4-flash"))
	if status != http.StatusCreated {
		t.Fatalf("POST (minimax + chat_completions): status = %d, want 201 (body: %s)", status, string(body))
	}
	if logged := logBuf.String(); strings.Contains(logged, "api_type=responses") {
		t.Errorf("a chat_completions row must not be gated and must not WARN:\n%s", logged)
	}
}

// TestServer_APITypeGate_UnknownProviderTypeWarnsButIsNotRefused — an
// UNKNOWN provider-type string on a RESOLVED credential is ADVISORY: the
// row is accepted (201) and a WARN names the provider. Never a 400.
func TestServer_APITypeGate_UnknownProviderTypeWarnsButIsNotRefused(t *testing.T) {
	logBuf := apiTypeCaptureLog(t)
	ts := newModelTestServer()
	ts.mockModels.AddCredential(validAPITypeUnknownProviderCred())
	srv := ts.serve()
	defer srv.Close()

	status, body := apiTypePost(t, srv, apiTypeModelPayload("api-type-gate-unknown", "API Type Gate Unknown", "unknown-cred", models.APITypeResponses, "glm-4-flash"))
	if status != http.StatusCreated {
		t.Fatalf("POST (unknown provider + responses): status = %d, want 201 — an unknown identity is advisory, never a refusal (body: %s)", status, string(body))
	}
	logged := logBuf.String()
	if !strings.Contains(logged, "WARN") || !strings.Contains(logged, "not-a-real-provider") {
		t.Errorf("an unknown provider identity must WARN naming the provider:\n%s", logged)
	}
	if strings.Contains(logged, "WILL be refused at request-time construction") == false {
		t.Errorf("the advisory WARN must state the row WILL be refused at request-time construction:\n%s", logged)
	}
}

// TestServer_APITypeGate_LiveRowsRemainSavable — no existing row
// becomes unsavable: the chat rows (agentic-Main / agentic-sub) and
// the responses row on an opencode-go credential (coding-free2) are all
// ACCEPTED by the gate.
func TestServer_APITypeGate_LiveRowsRemainSavable(t *testing.T) {
	ts := newModelTestServer()
	ts.mockModels.AddCredential(validAPITypeOpencodeGoCred())
	srv := ts.serve()
	defer srv.Close()

	cases := []struct {
		id, cred, apiType string
	}{
		{"agentic-Main", "test-cred", models.APITypeChatCompletions},
		{"agentic-sub", "test-cred", models.APITypeChatCompletions},
		{"coding-free2", "opencode-go-cred", models.APITypeResponses},
	}
	for _, tc := range cases {
		status, body := apiTypePost(t, srv, apiTypeModelPayload(tc.id, tc.id, tc.cred, tc.apiType, "glm-4-flash"))
		if status != http.StatusCreated {
			t.Errorf("POST %s (api_type=%s): status = %d, want 201 — the gate must not make a live row unsavable (body: %s)", tc.id, tc.apiType, status, string(body))
		}
	}
}
