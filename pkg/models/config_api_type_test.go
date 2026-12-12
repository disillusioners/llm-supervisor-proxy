package models

// config_api_type_test.go — responses-api-adapter / wi-ac82df5d (T1.7):
// the `api_type` flag on ModelConfig, BOTH surfaces pinned (the Issue-1
// leader ruling — split BY SURFACE):
//
//   - WRITE (ModelsConfig.Validate + the JSON-file AddModel/UpdateModel
//     write path): STRICT. Absent/null/empty ⇒ accepted;
//     "chat_completions"/"responses" ⇒ accepted (api-type-01: "responses"
//     is a MODEL-LEVEL property — accepted WITH OR WITHOUT a secondary
//     binding); ANY OTHER value ⇒ REJECTED. A typo'd value must fail
//     loudly — never a silent downgrade of the wire protocol.
//   - READ/SERVE (NormalizeAPIType): DEFENSIVE. ""/"chat_completions" ⇒
//     chat_completions; "responses" ⇒ responses; an unknown PERSISTED
//     value ⇒ chat_completions + a server-log WARN naming the value.
//     No rewrite on read, never a serving failure on a bad row.
//
// Mirrors config_secondary_test.go (the sibling flag's test file).

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"testing"
)

// apiTypeTestConfig builds a VALID internal chat model config (one
// openai credential, primary glm-5.0, secondary glm-4-flash) and applies
// mutate to the model row — the base every rule case breaks exactly ONE
// rule on.
func apiTypeTestConfig(mutate func(*ModelConfig)) *ModelsConfig {
	config := NewModelsConfig()
	m := ModelConfig{
		ID:                     "api-type-model",
		Name:                   "API Type Model",
		Enabled:                true,
		Internal:               true,
		Credentials:            TestRefs("test-cred"),
		InternalModel:          "glm-5.0",
		SecondaryUpstreamModel: "glm-4-flash",
	}
	if mutate != nil {
		mutate(&m)
	}
	config.Models = []ModelConfig{m}
	config.Credentials = NewCredentialsConfig()
	_ = config.Credentials.AddCredential(CredentialConfig{
		ID:       "test-cred",
		Provider: "openai",
		APIKey:   "test-key",
	})
	return config
}

// captureServerLog routes the standard logger into a buffer for the
// duration of one test (restored via t.Cleanup). The capturing test must
// not run in parallel.
func captureServerLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(orig) })
	return &buf
}

// ─── WRITE surface — strict ───────────────────────────────────────────────

// TestAPITypeValidation_UnknownRejected — the Issue-1 WRITE-side pin:
// models-layer Validate() REJECTS an unknown api_type value (and the
// JSON-file write path AddModel/UpdateModel, which funnels through it),
// while absent/empty and both known tokens are accepted. The read-side
// behaviour is a different surface (TestNormalizeAPIType_… below) and is
// deliberately NOT asserted here.
func TestAPITypeValidation_UnknownRejected(t *testing.T) {
	// ── rejected: every value outside the two tokens ──
	for _, unknown := range []string{"weird", "RESPONSES", "Response", "chat-completions", "openai_responses", " "} {
		config := apiTypeTestConfig(func(m *ModelConfig) { m.APIType = unknown })
		err := config.Validate()
		if err == nil {
			t.Errorf("Validate() accepted unknown api_type %q — the write surface must reject it, never downgrade it", unknown)
			continue
		}
		if !strings.Contains(err.Error(), "unknown api_type") || !strings.Contains(err.Error(), unknown) {
			t.Errorf("Validate() error for %q = %q, want \"unknown api_type\" naming the offending value", unknown, err.Error())
		}
	}

	// ── accepted: absent / empty / both known tokens ──
	accepted := map[string]func(*ModelConfig){
		"absent (zero value)":            func(m *ModelConfig) {},
		"chat_completions":               func(m *ModelConfig) { m.APIType = APITypeChatCompletions },
		"responses":                      func(m *ModelConfig) { m.APIType = APITypeResponses },
		"chat_completions, no secondary": func(m *ModelConfig) { m.APIType = APITypeChatCompletions; m.SecondaryUpstreamModel = "" },
	}
	for name, mutate := range accepted {
		if err := apiTypeTestConfig(mutate).Validate(); err != nil {
			t.Errorf("%s: Validate() rejected an accepted api_type shape: %v", name, err)
		}
	}

	// ── the models-layer WRITE path (JSON-file backend) ──
	// AddModel / UpdateModel validate the proposed state via Validate()
	// before mutating — an unknown value is rejected and the in-memory
	// state is left byte-identical.
	config := apiTypeTestConfig(nil)
	if err := config.AddModel(ModelConfig{
		ID: "api-type-unknown-row", Name: "API Type Unknown Row", Enabled: true,
		Internal: true, Credentials: TestRefs("test-cred"), InternalModel: "glm-5.0",
		SecondaryUpstreamModel: "glm-4-flash", APIType: "weird",
	}); err == nil {
		t.Error("ModelsConfig.AddModel accepted an unknown api_type — the write path must reject it")
	} else if !strings.Contains(err.Error(), "unknown api_type") {
		t.Errorf("AddModel error = %q, want the unknown-api_type rule", err.Error())
	}
	for _, m := range config.Models {
		if m.ID == "api-type-unknown-row" {
			t.Error("the rejected AddModel reached the in-memory model list")
		}
	}

	updated := config.Models[0]
	updated.APIType = "weird"
	if err := config.UpdateModel("api-type-model", updated); err == nil {
		t.Error("ModelsConfig.UpdateModel accepted an unknown api_type — the write path must reject it")
	} else if !strings.Contains(err.Error(), "unknown api_type") {
		t.Errorf("UpdateModel error = %q, want the unknown-api_type rule", err.Error())
	}
	if got := config.GetModel("api-type-model").APIType; got != "" {
		t.Errorf("the rejected UpdateModel mutated the stored row (api_type = %q)", got)
	}

	// Positive control for the write path: a known token persists.
	updated.APIType = APITypeResponses
	if err := config.UpdateModel("api-type-model", updated); err != nil {
		t.Fatalf("UpdateModel with api_type=responses + secondary rejected: %v", err)
	}
	if got := config.GetModel("api-type-model").APIType; got != APITypeResponses {
		t.Errorf("stored api_type = %q, want %q", got, APITypeResponses)
	}
}

// TestValidate_APIType_ResponsesIsModelLevel — api-type-01 (2026-12-11):
// api_type is a MODEL-LEVEL property and is EFFECTIVE ON ITS OWN. The
// cross-field coupling is GONE: "responses" is ACCEPTED with OR without a
// secondary_upstream_model (the write gate no longer demands the binding).
//
// The write surface stays STRICT in every other respect:
//   - an unknown token is still REJECTED (never silently downgraded);
//   - absent / "" resolves to chat_completions (NormalizeAPIType, the
//     read-side twin);
//   - the image-gen / decision / group kinds still reject any non-empty
//     api_type (TestValidate_APIType_KindRejections — untouched);
//   - the SECONDARY field's own rule is untouched: a secondary on a
//     non-internal row still trips "secondary_upstream_model requires
//     internal to be true".
func TestValidate_APIType_ResponsesIsModelLevel(t *testing.T) {
	noSecondary := func(m *ModelConfig) { m.SecondaryUpstreamModel = "" }

	// --- the shared helper: responses WITHOUT a secondary is ACCEPTED ---
	m := ModelConfig{ID: "m", Kind: KindChat, Internal: true, APIType: APITypeResponses}
	if err := ValidateAPIType(&m); err != nil {
		t.Errorf("ValidateAPIType rejected api_type=responses without a secondary binding: %v (api_type is a MODEL-LEVEL property — it must be effective on its own)", err)
	}
	// ... and WITH a secondary it is still accepted.
	m.SecondaryUpstreamModel = "glm-4-flash"
	if err := ValidateAPIType(&m); err != nil {
		t.Errorf("ValidateAPIType rejected api_type=responses WITH a secondary: %v", err)
	}

	// --- through Validate() — the models-layer write path ---
	if err := apiTypeTestConfig(func(m *ModelConfig) { m.APIType = APITypeResponses; noSecondary(m) }).Validate(); err != nil {
		t.Errorf("Validate() rejected api_type=responses without secondary_upstream_model: %v", err)
	}
	if err := apiTypeTestConfig(func(m *ModelConfig) { m.APIType = APITypeResponses }).Validate(); err != nil {
		t.Errorf("Validate() rejected api_type=responses with a secondary: %v", err)
	}

	// --- the JSON-file write path persists it (AddModel / UpdateModel) ---
	config := apiTypeTestConfig(func(m *ModelConfig) { m.APIType = APITypeResponses; noSecondary(m) })
	if err := config.AddModel(ModelConfig{
		ID: "api-type-no-secondary", Name: "API Type No Secondary", Enabled: true,
		Internal: true, Credentials: TestRefs("test-cred"), InternalModel: "glm-5.0",
		APIType: APITypeResponses,
	}); err != nil {
		t.Errorf("AddModel rejected api_type=responses without a secondary: %v", err)
	} else if got := config.GetModel("api-type-no-secondary").APIType; got != APITypeResponses {
		t.Errorf("stored api_type = %q, want %q", got, APITypeResponses)
	}
	updated := config.Models[0]
	updated.APIType = APITypeResponses
	updated.SecondaryUpstreamModel = ""
	if err := config.UpdateModel("api-type-model", updated); err != nil {
		t.Errorf("UpdateModel rejected api_type=responses without a secondary: %v", err)
	}

	// --- an unknown token is still REJECTED (the write surface stays strict) ---
	for _, unknown := range []string{"weird", "RESPONSES", "chat-completions", " "} {
		u := ModelConfig{ID: "m", Kind: KindChat, Internal: true, APIType: unknown}
		err := ValidateAPIType(&u)
		if err == nil {
			t.Errorf("ValidateAPIType accepted the unknown api_type %q — the write surface must reject it, never downgrade it", unknown)
		} else if !strings.Contains(err.Error(), "unknown api_type") {
			t.Errorf("ValidateAPIType error for %q = %q, want \"unknown api_type\"", unknown, err.Error())
		}
	}

	// --- absent / "" resolves to chat_completions (the read-side twin) ---
	if got := NormalizeAPIType(""); got != APITypeChatCompletions {
		t.Errorf("NormalizeAPIType(\"\") = %q, want %q", got, APITypeChatCompletions)
	}
	if got := NormalizeAPIType(APITypeResponses); got != APITypeResponses {
		t.Errorf("NormalizeAPIType(%q) = %q, want %q", APITypeResponses, got, APITypeResponses)
	}

	// --- the SECONDARY field's own rule is untouched ---
	err := apiTypeTestConfig(func(m *ModelConfig) { m.APIType = APITypeResponses; m.Internal = false }).Validate()
	if err == nil || !strings.Contains(err.Error(), "secondary_upstream_model requires internal to be true") {
		t.Errorf("responses + secondary on a non-internal row: err = %v, want the secondary-requires-internal rule", err)
	}

	// --- "chat_completions" with an EMPTY secondary is accepted — the
	// always-send FE must be able to save a plain chat model ---
	if err := apiTypeTestConfig(func(m *ModelConfig) { m.APIType = APITypeChatCompletions; noSecondary(m) }).Validate(); err != nil {
		t.Errorf("Validate() rejected api_type=chat_completions with an empty secondary (harmless default): %v", err)
	}
}

// TestValidate_APIType_EmptyOK — absent/empty is accepted on a row with
// or without a secondary (mirrors config_secondary_test.go's
// empty-is-valid case); the gate never fires on the zero value.
func TestValidate_APIType_EmptyOK(t *testing.T) {
	for name, secondary := range map[string]string{"with secondary": "glm-4-flash", "without secondary": ""} {
		m := ModelConfig{ID: "m", Kind: KindChat, Internal: true, SecondaryUpstreamModel: secondary}
		if err := ValidateAPIType(&m); err != nil {
			t.Errorf("%s: ValidateAPIType rejected an empty api_type: %v", name, err)
		}
	}
	if err := apiTypeTestConfig(func(m *ModelConfig) { m.SecondaryUpstreamModel = "" }).Validate(); err != nil {
		t.Errorf("Validate() rejected an absent api_type on a plain chat row: %v", err)
	}
	if err := ValidateAPIType(nil); err != nil {
		t.Errorf("ValidateAPIType(nil) = %v, want nil (nil-safe like ValidateKindRules)", err)
	}
}

// TestValidate_APIType_KindRejections — image-gen / decision / group
// rows have NO secondary binding: any non-empty api_type is rejected by
// ValidateKindRules (the per-kind twins of the secondary_upstream_model
// rejections), by ValidateAPIType, and through Validate(). An EMPTY
// api_type never trips the api_type rule.
func TestValidate_APIType_KindRejections(t *testing.T) {
	imgGen := func() *ModelConfig {
		return &ModelConfig{
			ID: "img", Kind: KindImageGen, Internal: true, InternalModel: "image-01",
			Credentials: TestRefs("minimax-cred"),
		}
	}
	decision := func() *ModelConfig {
		return &ModelConfig{
			ID: "dec", Kind: KindDecision, Internal: true, InternalModel: "gpt-6-luna",
			Credentials: TestRefs("openai-cred"),
		}
	}
	group := func() *ModelConfig {
		return &ModelConfig{
			ID: "grp", Kind: KindGroup, Internal: true,
			Members: []GroupMember{{ModelID: "member-a", Weight: 1}},
		}
	}
	cases := []struct {
		name     string
		row      func() *ModelConfig
		provider string
	}{
		{"image-gen", imgGen, "minimax"},
		{"decision", decision, "openai"},
		{"group", group, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Clean row: the api_type rule does not fire.
			if err := ValidateKindRules(tc.row(), tc.provider); err != nil {
				t.Fatalf("precondition — the clean %s row fails ValidateKindRules for another reason: %v", tc.name, err)
			}

			for _, v := range []string{APITypeChatCompletions, APITypeResponses} {
				row := tc.row()
				row.APIType = v

				// ValidateKindRules (the shared kind-rule seam — both
				// write paths call it).
				err := ValidateKindRules(row, tc.provider)
				if err == nil {
					t.Errorf("ValidateKindRules accepted api_type=%q on a %s row", v, tc.name)
				} else if !strings.Contains(err.Error(), `does not support api_type`) || !strings.Contains(err.Error(), tc.name) {
					t.Errorf("ValidateKindRules error = %q, want \"kind %q does not support api_type\"", err.Error(), tc.name)
				}

				// ValidateAPIType (the shared api_type seam — the admin
				// POST/PUT gates and the store mirror).
				err = ValidateAPIType(row)
				if err == nil {
					t.Errorf("ValidateAPIType accepted api_type=%q on a %s row", v, tc.name)
				} else if !strings.Contains(err.Error(), "does not support api_type") {
					t.Errorf("ValidateAPIType error = %q, want the kind phrase", err.Error())
				}
			}

			// Through the collection-level Validate(): image-gen and
			// decision reach the kind rules at the end of the chat loop;
			// the group row takes the group branch.
			config := NewModelsConfig()
			row := tc.row()
			row.APIType = APITypeChatCompletions
			config.Models = []ModelConfig{
				*row,
				{ID: "member-a", Name: "Member A", Enabled: true, Kind: KindChat},
			}
			config.Credentials = NewCredentialsConfig()
			_ = config.Credentials.AddCredential(CredentialConfig{ID: "minimax-cred", Provider: "minimax", APIKey: "k"})
			_ = config.Credentials.AddCredential(CredentialConfig{ID: "openai-cred", Provider: "openai", APIKey: "k"})
			if err := config.Validate(); err == nil {
				t.Errorf("Validate() accepted api_type on a %s row", tc.name)
			} else if !strings.Contains(err.Error(), "does not support api_type") {
				t.Errorf("Validate() error = %q, want the kind api_type phrase", err.Error())
			}
		})
	}
}

// TestBuildModelCopy_CarriesAPIType — the copy builder carries the flag
// beside the secondary binding it configures (verbatim), for every
// value including the empty default.
func TestBuildModelCopy_CarriesAPIType(t *testing.T) {
	for _, v := range []string{APITypeResponses, APITypeChatCompletions, ""} {
		src := copySourceFixture()
		src.APIType = v
		cp, err := BuildModelCopy(src, "copy-"+v+"-api-type")
		if err != nil {
			t.Fatalf("BuildModelCopy(api_type=%q): %v", v, err)
		}
		if cp.APIType != v {
			t.Errorf("copy api_type = %q, want %q (verbatim)", cp.APIType, v)
		}
		if cp.SecondaryUpstreamModel != src.SecondaryUpstreamModel {
			t.Errorf("copy secondary_upstream_model = %q, want %q", cp.SecondaryUpstreamModel, src.SecondaryUpstreamModel)
		}
	}
}

// ─── READ/SERVE surface — defensive ───────────────────────────────────────

// TestNormalizeAPIType_UnknownValueToChatCompletionsWithWarn — the
// Issue-1 READ-side pin: an unknown PERSISTED value resolves to
// chat_completions AND emits a server-log WARN naming the value (the
// log is captured, not eyeballed). Known tokens and "" resolve WITHOUT
// a WARN. NormalizeAPIType never decides write acceptance — that is
// ValidateAPIType's surface.
func TestNormalizeAPIType_UnknownValueToChatCompletionsWithWarn(t *testing.T) {
	// Known inputs: no WARN.
	logBuf := captureServerLog(t)
	for in, want := range map[string]string{
		"":                     APITypeChatCompletions,
		APITypeChatCompletions: APITypeChatCompletions,
		APITypeResponses:       APITypeResponses,
	} {
		if got := NormalizeAPIType(in); got != want {
			t.Errorf("NormalizeAPIType(%q) = %q, want %q", in, got, want)
		}
	}
	if logBuf.Len() != 0 {
		t.Errorf("NormalizeAPIType logged on known inputs (must be silent):\n%s", logBuf.String())
	}

	// Unknown persisted values: chat_completions + a WARN naming the value.
	for _, unknown := range []string{"weird", "RESPONSES", "Response"} {
		logBuf.Reset()
		got := NormalizeAPIType(unknown)
		if got != APITypeChatCompletions {
			t.Errorf("NormalizeAPIType(%q) = %q, want %q (defensive: never serve a garbage protocol)", unknown, got, APITypeChatCompletions)
		}
		logged := logBuf.String()
		if logged == "" {
			t.Errorf("NormalizeAPIType(%q) logged nothing — an unknown persisted value must WARN", unknown)
			continue
		}
		if !strings.Contains(logged, "WARN") || !strings.Contains(logged, unknown) {
			t.Errorf("NormalizeAPIType(%q) log = %q, want a WARN naming the offending value", unknown, logged)
		}
	}
}

// TestModelConfig_APIType_AbsentIsChatCompletions — absent (key missing,
// explicit null, or empty) all mean chat_completions: the zero value is
// "", the JSON tag is `api_type,omitempty` (an empty value is omitted on
// the wire, so existing payloads round-trip unchanged), and the serve
// path resolves "" to chat_completions. The stored value is NEVER
// rewritten on read.
func TestModelConfig_APIType_AbsentIsChatCompletions(t *testing.T) {
	// Zero value.
	var zero ModelConfig
	if zero.APIType != "" {
		t.Errorf("zero-value APIType = %q, want \"\"", zero.APIType)
	}
	if NormalizeAPIType(zero.APIType) != APITypeChatCompletions {
		t.Errorf("NormalizeAPIType(zero) = %q, want %q", NormalizeAPIType(zero.APIType), APITypeChatCompletions)
	}

	// Wire key + omitempty.
	if got := NormalizeAPIType(APITypeChatCompletions); got != APITypeChatCompletions {
		t.Errorf("const mismatch: NormalizeAPIType(%q) = %q", APITypeChatCompletions, got)
	}
	b, err := json.Marshal(ModelConfig{ID: "m", Name: "m"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(b), "api_type") {
		t.Errorf("an empty api_type must be omitted from the wire (omitempty): %s", string(b))
	}
	b, err = json.Marshal(ModelConfig{ID: "m", Name: "m", APIType: APITypeResponses})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(b), `"api_type":"responses"`) {
		t.Errorf("wire key must be `api_type` (decisions.md D-5 ruling): %s", string(b))
	}

	// Absent / null / empty on the wire all decode to "".
	for name, payload := range map[string]string{
		"key absent":    `{"id":"m","name":"m"}`,
		"explicit null": `{"id":"m","name":"m","api_type":null}`,
		"empty string":  `{"id":"m","name":"m","api_type":""}`,
	} {
		var m ModelConfig
		if err := json.Unmarshal([]byte(payload), &m); err != nil {
			t.Fatalf("%s: unmarshal %s: %v", name, payload, err)
		}
		if m.APIType != "" {
			t.Errorf("%s: decoded APIType = %q, want \"\" (no rewrite on read)", name, m.APIType)
		}
		if NormalizeAPIType(m.APIType) != APITypeChatCompletions {
			t.Errorf("%s: NormalizeAPIType = %q, want %q", name, NormalizeAPIType(m.APIType), APITypeChatCompletions)
		}
	}

	// A stored unknown value is returned RAW by the read path (the admin
	// GET does not normalize) — normalization happens only where the
	// wire protocol is chosen.
	var m ModelConfig
	if err := json.Unmarshal([]byte(`{"id":"m","name":"m","api_type":"weird"}`), &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if m.APIType != "weird" {
		t.Errorf("stored unknown value was rewritten on read: %q", m.APIType)
	}
}

// TestModelConfig_APIType_JSONRoundTrip — the persisted value survives a
// marshal → unmarshal cycle verbatim (the JSON-file backend's storage
// contract for the new field).
func TestModelConfig_APIType_JSONRoundTrip(t *testing.T) {
	for _, v := range []string{APITypeResponses, APITypeChatCompletions, ""} {
		src := ModelConfig{ID: "m", Name: "m", APIType: v}
		b, err := json.Marshal(src)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var dst ModelConfig
		if err := json.Unmarshal(b, &dst); err != nil {
			t.Fatalf("unmarshal %s: %v", string(b), err)
		}
		if dst.APIType != v {
			t.Errorf("round trip api_type: got %q, want %q", dst.APIType, v)
		}
	}
}
