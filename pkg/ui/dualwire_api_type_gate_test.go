package ui

// dualwire_api_type_gate_test.go — T9 (phase5-plan.md task 7): the
// capability-predicate + save-time validation matrix of the dual-wire
// upstream commission (wi-2ff031d4, D7c).
//
// THE SUBJECT UNDER TEST
//
// The save-time responses-wire gate is ONE helper called at FOUR sites
// (POST /fe/api/models, PUT /fe/api/models/{id}, the COPY leg, and the
// /fe/api/models/validate dry-run): gateAPITypeResponsesWire. Its
// decision predicate is providers.ResponsesWireSupported — the SAME
// exported predicate the request-time wrap step consumes
// (wrapResponsesProvider). The save-time verdict
// and the factory's verdict are therefore comparable directly: the
// gate REFUSES exactly the family the wrap step refuses, and every
// other identity is either served by the factory or surfaced as an
// advisory WARN (warnAPITypeIncompatibleProvider).
//
// NOT DUPLICATED (P3-owned, pkg/ui/server_api_type_test.go — this file
// does NOT edit that file):
//
//	TestServer_APITypeGate_ResolvedMinimaxResponsesRefusedAtAllFourSites (:897)
//	TestServer_APITypeGate_UnresolvedCredentialSkipsTheGate           (:965)
//	TestServer_APITypeGate_MinimaxChatCompletionsAcceptedWithoutWarning (:1000)
//	TestServer_APITypeGate_UnknownProviderTypeWarnsButIsNotRefused    (:1019)
//	TestServer_APITypeGate_LiveRowsRemainSavable                      (:1043)
//	TestServer_ModelDTO_APIType_IncompatibleProviderIsWarnOnly       (:691)
//	TestServer_ModelCopy_CarriesAPIType                               (:742)
//
// THE DELTA — what only this file pins:
//
//  1. The refusal-OUTCOME equivalence between the SAVE gate and the
//     FACTORY over a table of provider identities (canonical minimax,
//     case variants, an unknown type, the four construction-refused
//     identities, the servable identities) + the four invariants that
//     make the pair drift-free.
//  2. The advisory WARN for ALL FOUR construction-refused identities
//     (P3 pins anthropic only) on a resolved credential.
//  3. The precondition matrix (api_type × provider): the refusal set
//     is exactly {responses} × {minimax-family}.
//  4. The save-time 400 wording is the FACTORY's own — asserted by
//     string EQUALITY (P3 asserts phrase containment).
//  5. The COPY matrix (responses+minimax ⇒ 400; responses+opencode-go
//     ⇒ 201 with api_type carried; chat_completions ⇒ unchanged).

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
)

// ──────────────────────────────────────────────────────────────────────
// Fixtures + helpers (self-contained: this file depends on the
// package's production code and on the PRE-EXISTING generic harness
// only — never on P3's file).
// ──────────────────────────────────────────────────────────────────────

// dualWireCaptureLog routes the standard logger into a buffer for one
// test (restored via t.Cleanup; a capturing test must not run in
// parallel).
func dualWireCaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(orig) })
	return &buf
}

// dualWirePayload builds a POST/PUT body for an internal chat model
// bound to credID. The api_type key is always present ("" = the
// absent/empty value).
func dualWirePayload(id, name, credID, apiType, secondary string) map[string]interface{} {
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

// dualWirePost POSTs a body map to /fe/api/models and returns
// (status, raw body).
func dualWirePost(t *testing.T, srv *httptest.Server, body map[string]interface{}) (int, []byte) {
	t.Helper()
	buf, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal POST body: %v", err)
	}
	resp := postModel(t, srv, string(buf))
	defer resp.Body.Close()
	return resp.StatusCode, []byte(readBody(resp))
}

// dualWireValidate POSTs a body map to the dry-run validate endpoint
// and returns (status, raw body).
func dualWireValidate(t *testing.T, srv *httptest.Server, body map[string]interface{}) (int, []byte) {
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

// dualWireDecodeMap decodes a handler response body into a generic map
// (the wire-level view — no Go DTO field is involved).
func dualWireDecodeMap(t *testing.T, body []byte) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decode response body %q: %v", string(body), err)
	}
	return m
}

// dualWireErrorString extracts the {error: "..."} envelope's message
// ("" when the body carries no string error).
func dualWireErrorString(t *testing.T, body []byte) string {
	t.Helper()
	if errMsg, ok := dualWireDecodeMap(t, body)["error"].(string); ok {
		return errMsg
	}
	t.Logf("response body carries no {error} string envelope: %s", string(body))
	return ""
}

// dualWireValidateErrors extracts the dry-run endpoint's error list
// (its own dialect: {"valid": false, "errors": [...]}).
func dualWireValidateErrors(t *testing.T, body []byte) []string {
	t.Helper()
	raw, _ := dualWireDecodeMap(t, body)["errors"].([]interface{})
	out := make([]string, 0, len(raw))
	for _, e := range raw {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// dualWireGetRaw fetches the model list as raw JSON maps and returns
// the entry for id (nil when absent) — the WIRE view of the stored
// row, including which keys are present/absent.
func dualWireGetRaw(t *testing.T, srv *httptest.Server, id string) map[string]interface{} {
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

// dualWireSeedRow returns a VALID internal chat row for the mock
// harness, bound to credID and carrying apiType.
func dualWireSeedRow(id, credID, apiType string) models.ModelConfig {
	return models.ModelConfig{
		ID:            id,
		Name:          "Seed " + id,
		Enabled:       true,
		Internal:      true,
		Credentials:   models.TestRefs(credID),
		InternalModel: "glm-5.0",
		APIType:       apiType,
	}
}

// dualWireAddCred registers a credential with the given provider
// identity on the mock harness.
func dualWireAddCred(ts *modelTestServer, id, provider string) {
	ts.mockModels.AddCredential(models.CredentialConfig{ID: id, Provider: provider, APIKey: "k"})
}

// ──────────────────────────────────────────────────────────────────────
// The two verdicts under comparison.
// ──────────────────────────────────────────────────────────────────────

// dualWireFactoryOutcome classifies what the PROVIDER FACTORY does
// with a responses binding.
type dualWireFactoryOutcome string

const (
	// dualWireFactoryServe — the factory built a provider that can
	// carry the responses wire.
	dualWireFactoryServe dualWireFactoryOutcome = "serve"
	// dualWireFactoryRefuseWrap — the base provider was built, then
	// refused at the responses WRAP step (the minimax family).
	dualWireFactoryRefuseWrap dualWireFactoryOutcome = "refuse-wrap"
	// dualWireFactoryRefuseConstruction — the base provider itself
	// could not be constructed (the four known identities and the
	// default arm for an unknown / case-variant type string).
	dualWireFactoryRefuseConstruction dualWireFactoryOutcome = "refuse-construction"
)

// dualWireFactoryVerdict asks the FACTORY what it does with
// (providerType, api_type=responses) and classifies the answer.
//
// The classification is by the error's SHAPE, not by a hard-coded
// list: the wrap refusal is the only refusal that mentions the
// api_type ("does not support api_type"); every other refusal comes
// from NewProvider's construction arms ("... not yet implemented",
// "unknown provider: ...").
func dualWireFactoryVerdict(providerType string) (dualWireFactoryOutcome, error) {
	_, err := providers.NewProviderWithAPIType(providerType, "", "", models.APITypeResponses)
	switch {
	case err == nil:
		return dualWireFactoryServe, nil
	case strings.Contains(err.Error(), "does not support api_type"):
		return dualWireFactoryRefuseWrap, err
	default:
		return dualWireFactoryRefuseConstruction, err
	}
}

// dualWireGateOutcome classifies the SAVE-TIME gate's verdict.
type dualWireGateOutcome string

const (
	// dualWireGateRefuse — the gate refused the row (400).
	dualWireGateRefuse dualWireGateOutcome = "refuse"
	// dualWireGateAcceptWarn — the gate accepted the row and logged the
	// advisory WARN (the identity is refused by the FACTORY at
	// construction).
	dualWireGateAcceptWarn dualWireGateOutcome = "accept-warn"
	// dualWireGateAcceptSilent — the gate accepted the row with no
	// warning at all (the factory serves it).
	dualWireGateAcceptSilent dualWireGateOutcome = "accept-silent"
)

// dualWireGateVerdict runs the SAVE-TIME gate — gateAPITypeResponsesWire,
// the ONE helper all four write sites call — against a resolved
// credential whose provider identity is providerType, and classifies
// the verdict.
//
// The helper is called directly (not through HTTP) so the verdict is
// the GATE's own and is not masked by an unrelated surface rule (the
// chat lane's 9router kind guard, for instance). The HTTP surfaces
// are exercised separately.
func dualWireGateVerdict(t *testing.T, ts *modelTestServer, modelID, credID, providerType, apiType string) (dualWireGateOutcome, error, string) {
	t.Helper()
	dualWireAddCred(ts, credID, providerType)
	logBuf := dualWireCaptureLog(t)
	logBuf.Reset()
	err := ts.gateAPITypeResponsesWire(modelID, apiType, models.TestRefs(credID))
	logged := logBuf.String()
	switch {
	case err != nil:
		return dualWireGateRefuse, err, logged
	case strings.Contains(logged, "api_type=responses"):
		return dualWireGateAcceptWarn, nil, logged
	default:
		return dualWireGateAcceptSilent, nil, logged
	}
}

// ──────────────────────────────────────────────────────────────────────
// 1. The refusal-OUTCOME equivalence with the factory.
// ──────────────────────────────────────────────────────────────────────

// TestDualWire_APITypeGate_OutcomeEquivalenceWithFactory — the T9
// core: for every provider identity, the SAVE gate's verdict and the
// FACTORY's verdict agree.
//
// The comparison is by OUTCOME, never by string equality of the
// comparisons: the gate lowercases the provider (the strings.ToLower
// precedent) while wrapResponsesProvider compares the RAW string. A
// case-variant therefore reaches the factory's DEFAULT arm (a
// construction refusal) while the gate refuses it as a minimax-family
// row (a wrap refusal) — the OUTCOME agrees (both refuse), the KIND
// differs. That asymmetry is pinned here on purpose.
//
// Four invariants make the pair drift-free:
//
//	INV-1 (no false refusal) — a save-time refusal never lands on a
//	    row the factory CAN serve.
//	INV-2 (the WARN set IS the construction-refusal set) — a row
//	    accepted WITH a WARN is exactly a row the factory refuses at
//	    construction. The WARN is the only channel for that fact, so
//	    the two sets must coincide.
//	INV-3 (no silent divergence) — a row accepted WITHOUT a WARN is
//	    servable by the factory.
//	INV-4 (the refusal set IS the minimax family) — the gate refuses
//	    a row iff the exported predicate says that provider cannot
//	    carry the responses wire.
func TestDualWire_APITypeGate_OutcomeEquivalenceWithFactory(t *testing.T) {
	cases := []struct {
		provider    string
		wantFactory dualWireFactoryOutcome
		wantGate    dualWireGateOutcome
	}{
		// --- the hard-refusal family: the one type the wrap step refuses ---
		{"minimax", dualWireFactoryRefuseWrap, dualWireGateRefuse},
		// Case variants: the gate lowercases, the factory compares raw
		// — the factory's DEFAULT arm refuses them at CONSTRUCTION while
		// the gate refuses them as a minimax-family row (WRAP). Both
		// refuse: the outcomes agree.
		{"MiniMax", dualWireFactoryRefuseConstruction, dualWireGateRefuse},
		{"MINIMAX", dualWireFactoryRefuseConstruction, dualWireGateRefuse},
		// --- the four construction-refused identities (advisory WARN) ---
		{"9router", dualWireFactoryRefuseConstruction, dualWireGateAcceptWarn},
		{"anthropic", dualWireFactoryRefuseConstruction, dualWireGateAcceptWarn},
		{"gemini", dualWireFactoryRefuseConstruction, dualWireGateAcceptWarn},
		{"typesafe", dualWireFactoryRefuseConstruction, dualWireGateAcceptWarn},
		// A case-variant of an advisory identity: the gate lowercases
		// it into the advisory set (WARN) while the factory's default
		// arm refuses it at construction — the same agreement.
		{"Anthropic", dualWireFactoryRefuseConstruction, dualWireGateAcceptWarn},
		// --- an unknown provider identity: advisory WARN, never a refusal ---
		{"not-a-real-provider", dualWireFactoryRefuseConstruction, dualWireGateAcceptWarn},
		// --- the servable identities: accepted, silent ---
		{"openai", dualWireFactoryServe, dualWireGateAcceptSilent},
		{"opencode-go", dualWireFactoryServe, dualWireGateAcceptSilent},
		{"opencode", dualWireFactoryServe, dualWireGateAcceptSilent},
		{"lightllm", dualWireFactoryServe, dualWireGateAcceptSilent},
		{"openrouter", dualWireFactoryServe, dualWireGateAcceptSilent},
		{"zhipu", dualWireFactoryServe, dualWireGateAcceptSilent},
	}

	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			// --- the factory's verdict ---
			gotFactory, factoryErr := dualWireFactoryVerdict(tc.provider)
			if gotFactory != tc.wantFactory {
				t.Errorf("factory verdict for %q = %q, want %q (err: %v)", tc.provider, gotFactory, tc.wantFactory, factoryErr)
			}

			// --- the save gate's verdict ---
			ts := newModelTestServer()
			modelID := "dualwire-eq-" + strings.ToLower(tc.provider)
			credID := "dualwire-eq-cred"
			gotGate, gateErr, logged := dualWireGateVerdict(t, ts, modelID, credID, tc.provider, models.APITypeResponses)
			if gotGate != tc.wantGate {
				t.Errorf("save-gate verdict for %q = %q, want %q (err: %v, log: %s)", tc.provider, gotGate, tc.wantGate, gateErr, logged)
			}

			// --- INV-1: no false refusal ---
			if gotGate == dualWireGateRefuse && gotFactory == dualWireFactoryServe {
				t.Errorf("INV-1 violated: the save gate REFUSED %q but the factory SERVES it", tc.provider)
			}
			// --- INV-2: the WARN set IS the construction-refusal set ---
			if gotGate == dualWireGateAcceptWarn && gotFactory != dualWireFactoryRefuseConstruction {
				t.Errorf("INV-2 violated: %q was accepted WITH a warning but the factory verdict is %q (a warned row must be a construction-refused row)", tc.provider, gotFactory)
			}
			// --- INV-3: no silent divergence ---
			if gotGate == dualWireGateAcceptSilent && gotFactory != dualWireFactoryServe {
				t.Errorf("INV-3 violated: %q was accepted SILENTLY but the factory verdict is %q (the WARN is the only channel for a construction refusal)", tc.provider, gotFactory)
			}
			// --- INV-4: the refusal set IS the minimax family ---
			wantRefusal := !providers.ResponsesWireSupported(strings.ToLower(tc.provider))
			gotRefusal := gotGate == dualWireGateRefuse
			if wantRefusal != gotRefusal {
				t.Errorf("INV-4 violated: ResponsesWireSupported(%q) = %v, but the gate %s the row", strings.ToLower(tc.provider), wantRefusal, map[bool]string{true: "REFUSED", false: "accepted"}[gotRefusal])
			}

			// --- the gate's verdict is what the WRITE SURFACE returns ---
			// (the chat lane refuses a 9router row by an UNRELATED rule
			// — the image-generation-only kind guard, server.go:1393 —
			// so that identity is checked on the dry-run surface
			// instead, which carries no such rule).
			srv := ts.serve()
			defer srv.Close()
			if tc.provider == "9router" {
				status, body := dualWireValidate(t, srv, dualWirePayload(modelID+"-v", modelID+"-v", credID, models.APITypeResponses, "glm-4-flash"))
				if status != http.StatusOK {
					t.Errorf("validate (9router + responses): status = %d, want 200 — the responses gate must not refuse it (body: %s)", status, string(body))
				}
				if valid, _ := dualWireDecodeMap(t, body)["valid"].(bool); !valid {
					t.Errorf("validate (9router + responses): valid = false, want true (body: %s)", string(body))
				}
				return
			}
			status, body := dualWirePost(t, srv, dualWirePayload(modelID+"-p", modelID+"-p", credID, models.APITypeResponses, "glm-4-flash"))
			switch gotGate {
			case dualWireGateRefuse:
				if status != http.StatusBadRequest {
					t.Errorf("POST (%s + responses): status = %d, want 400 — the gate refused the row (body: %s)", tc.provider, status, string(body))
				}
			case dualWireGateAcceptWarn, dualWireGateAcceptSilent:
				if status != http.StatusCreated {
					t.Errorf("POST (%s + responses): status = %d, want 201 — the gate accepted the row (body: %s)", tc.provider, status, string(body))
				}
			}
		})
	}
}

// ──────────────────────────────────────────────────────────────────────
// 2. The advisory WARN for all four construction-refused identities.
// ──────────────────────────────────────────────────────────────────────

// TestDualWire_APITypeGate_AdvisoryWarnForAllFourConstructionRefusedProviders
// — the four identities the FACTORY refuses at CONSTRUCTION
// (9router / anthropic / gemini / typesafe) are ADVISORY at save: the
// row is accepted, never a 400, and a server-log WARN states that the
// row WILL be refused at request-time construction.
//
// P3's server_api_type_test.go:691 pins the anthropic leg only; this
// test covers all four (anthropic is re-asserted here for completeness
// — the P3 file is not edited).
//
// The 9router identity needs a second surface: the CHAT lane refuses
// a 9router row by an UNRELATED rule (the image-generation-only kind
// guard, server.go:1393) — that refusal is asserted explicitly below
// (with ITS wording, and with the proof that the responses gate did
// not fire), while the "never a 400" verdict for the responses gate
// itself is read on the dry-run surface, which carries no kind guard.
func TestDualWire_APITypeGate_AdvisoryWarnForAllFourConstructionRefusedProviders(t *testing.T) {
	const (
		advisoryWarnPhrase = "WILL be refused at request-time construction"
		advisoryReason     = "whose provider base cannot be constructed"
	)

	for _, tc := range []struct {
		provider string
		credID   string
	}{
		{"9router", "dualwire-adv-9router"},
		{"anthropic", "dualwire-adv-anthropic"},
		{"gemini", "dualwire-adv-gemini"},
		{"typesafe", "dualwire-adv-typesafe"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			ts := newModelTestServer()
			dualWireAddCred(ts, tc.credID, tc.provider)
			modelID := "dualwire-adv-" + tc.provider
			srv := ts.serve()
			defer srv.Close()

			logBuf := dualWireCaptureLog(t)

			// (1) the GATE's own verdict: accepted (nil error) — the
			// advisory identities are NEVER a hard refusal.
			logBuf.Reset()
			if err := ts.gateAPITypeResponsesWire(modelID, models.APITypeResponses, models.TestRefs(tc.credID)); err != nil {
				t.Fatalf("gate refused %q + responses: %v — the four construction-refused identities are advisory, never a hard refusal", tc.provider, err)
			}
			logged := logBuf.String()
			if !strings.Contains(logged, "WARN") || !strings.Contains(logged, tc.provider) || !strings.Contains(logged, modelID) {
				t.Errorf("the gate must WARN naming the provider and the model for %q:\n%s", tc.provider, logged)
			}
			if !strings.Contains(logged, advisoryWarnPhrase) {
				t.Errorf("the advisory WARN must state that the row %q:\n%s", advisoryWarnPhrase, logged)
			}
			if !strings.Contains(logged, advisoryReason) {
				t.Errorf("the advisory WARN must state the construction refusal (%q):\n%s", advisoryReason, logged)
			}

			// (2) the dry-run surface: 200 + valid — the advisory
			// identity is NEVER a 400 on a surface that carries no
			// unrelated rule (the dry-run carries no kind guard).
			logBuf.Reset()
			status, body := dualWireValidate(t, srv, dualWirePayload(modelID+"-v", modelID+"-v", tc.credID, models.APITypeResponses, "glm-4-flash"))
			if status != http.StatusOK {
				t.Fatalf("validate (%s + responses): status = %d, want 200 — the advisory identity must never be a 400 (body: %s)", tc.provider, status, string(body))
			}
			if valid, _ := dualWireDecodeMap(t, body)["valid"].(bool); !valid {
				t.Errorf("validate (%s + responses): valid = false, want true (body: %s)", tc.provider, string(body))
			}
			if !strings.Contains(logBuf.String(), "WARN") {
				t.Errorf("validate (%s + responses) must WARN:\n%s", tc.provider, logBuf.String())
			}

			// (3) the write surface.
			logBuf.Reset()
			status, body = dualWirePost(t, srv, dualWirePayload(modelID+"-p", modelID+"-p", tc.credID, models.APITypeResponses, "glm-4-flash"))
			switch tc.provider {
			case "9router":
				// The CHAT lane refuses a 9router row by an UNRELATED
				// rule (image-generation only, server.go:1393). That
				// refusal is NOT the responses gate's — proven by the
				// WARN the responses gate emitted just before it.
				if status != http.StatusBadRequest {
					t.Fatalf("POST (9router + responses, chat kind): status = %d, want 400 (the chat lane's image-generation-only kind guard) (body: %s)", status, string(body))
				}
				msg := dualWireErrorString(t, body)
				if !strings.Contains(msg, "image-generation only") {
					t.Errorf("POST (9router) error = %q, want the kind guard's own wording", msg)
				}
				if strings.Contains(msg, "does not support api_type") {
					t.Errorf("POST (9router) was refused by the RESPONSES gate (%q) — it must be advisory", msg)
				}
			default:
				if status != http.StatusCreated {
					t.Fatalf("POST (%s + responses): status = %d, want 201 — the advisory identity is accepted, never a 400 (body: %s)", tc.provider, status, string(body))
				}
			}
			if !strings.Contains(logBuf.String(), "WARN") {
				t.Errorf("POST (%s + responses) must WARN:\n%s", tc.provider, logBuf.String())
			}
		})
	}
}

// ──────────────────────────────────────────────────────────────────────
// 3. The precondition matrix: the refusal set is exactly
//    {responses} × {minimax-family}.
// ──────────────────────────────────────────────────────────────────────

// TestDualWire_APITypeGate_PreconditionMatrix_OnlyResponsesMinimaxIsRefused
// — the gate is consulted ONLY when the row's api_type is "responses"
// (server.go:2506): every other api_type is accepted SILENTLY, for
// every provider identity — including the minimax family, which is
// perfectly serviceable on the chat wire.
//
// P3's TestServer_APITypeGate_MinimaxChatCompletionsAcceptedWithoutWarning
// (:1000) pins ONE cell of this matrix (minimax × chat_completions) at
// the HTTP level; this test pins the FULL matrix at the gate level and
// re-asserts that one cell over HTTP (the P3 file is not edited).
func TestDualWire_APITypeGate_PreconditionMatrix_OnlyResponsesMinimaxIsRefused(t *testing.T) {
	cases := []struct {
		apiType  string
		provider string
		wantGate dualWireGateOutcome
	}{
		// --- the precondition: a NON-responses row is never gated ---
		{"", "minimax", dualWireGateAcceptSilent},
		{"", "MiniMax", dualWireGateAcceptSilent},
		{"", "openai", dualWireGateAcceptSilent},
		{"", "anthropic", dualWireGateAcceptSilent},
		{"", "not-a-real-provider", dualWireGateAcceptSilent},
		{models.APITypeChatCompletions, "minimax", dualWireGateAcceptSilent},
		{models.APITypeChatCompletions, "MiniMax", dualWireGateAcceptSilent},
		{models.APITypeChatCompletions, "openai", dualWireGateAcceptSilent},
		{models.APITypeChatCompletions, "anthropic", dualWireGateAcceptSilent},
		{models.APITypeChatCompletions, "not-a-real-provider", dualWireGateAcceptSilent},
		// --- the responses row: the refusal set IS the minimax family ---
		{models.APITypeResponses, "minimax", dualWireGateRefuse},
		{models.APITypeResponses, "MiniMax", dualWireGateRefuse},
		{models.APITypeResponses, "openai", dualWireGateAcceptSilent},
		{models.APITypeResponses, "anthropic", dualWireGateAcceptWarn},
		{models.APITypeResponses, "not-a-real-provider", dualWireGateAcceptWarn},
	}

	for _, tc := range cases {
		name := "api_type=" + tc.apiType + "|provider=" + tc.provider
		t.Run(name, func(t *testing.T) {
			ts := newModelTestServer()
			modelID := "dualwire-pre-" + strings.ToLower(tc.provider)
			gotGate, gateErr, logged := dualWireGateVerdict(t, ts, modelID, "dualwire-pre-cred", tc.provider, tc.apiType)
			if gotGate != tc.wantGate {
				t.Errorf("gate verdict for %s = %q, want %q (err: %v, log: %s)", name, gotGate, tc.wantGate, gateErr, logged)
			}
			if tc.wantGate == dualWireGateAcceptSilent && strings.Contains(logged, "api_type=responses") {
				t.Errorf("a non-responses row must never WARN:\n%s", logged)
			}
		})
	}

	// --- the headline cell over HTTP: minimax + chat_completions is
	// accepted (201) and emits NO responses warning (the
	// precondition's teeth). P3 pins this cell at :1000; it is
	// re-asserted here for completeness.
	logBuf := dualWireCaptureLog(t)
	ts := newModelTestServer()
	dualWireAddCred(ts, "dualwire-pre-chat-cred", "minimax")
	srv := ts.serve()
	defer srv.Close()
	status, body := dualWirePost(t, srv, dualWirePayload("dualwire-pre-chat", "Dual Wire Pre Chat", "dualwire-pre-chat-cred", models.APITypeChatCompletions, "glm-4-flash"))
	if status != http.StatusCreated {
		t.Fatalf("POST (minimax + chat_completions): status = %d, want 201 (body: %s)", status, string(body))
	}
	if logged := logBuf.String(); strings.Contains(logged, "api_type=responses") {
		t.Errorf("a chat_completions row must not be gated and must not WARN:\n%s", logged)
	}
}

// ──────────────────────────────────────────────────────────────────────
// 4. The save-time 400 wording IS the factory's own wording.
// ──────────────────────────────────────────────────────────────────────

// TestDualWire_APITypeGate_SaveTime400WordingEqualsFactoryWording — the
// save-time refusal body is the FACTORY's own error, asserted by
// string EQUALITY (not containment): the gate calls the factory
// (responsesWireRefusalError → providers.NewProviderWithAPIType), so no
// second phrasing can drift from the request-time refusal.
//
// The equality is asserted on all three surfaces that answer the
// refusal: POST, the dry-run validate endpoint and COPY.
func TestDualWire_APITypeGate_SaveTime400WordingEqualsFactoryWording(t *testing.T) {
	_, factoryErr := providers.NewProviderWithAPIType("minimax", "", "", models.APITypeResponses)
	if factoryErr == nil {
		t.Fatal("the factory must refuse minimax on the responses wire")
	}
	want := factoryErr.Error()
	if !strings.Contains(want, "does not support api_type") {
		t.Fatalf("the factory's refusal %q is not the wrap refusal — the comparison would be meaningless", want)
	}

	ts := newModelTestServer()
	dualWireAddCred(ts, "dualwire-wording-cred", "minimax")
	srv := ts.serve()
	defer srv.Close()

	// --- POST ---
	status, body := dualWirePost(t, srv, dualWirePayload("dualwire-wording-post", "Dual Wire Wording Post", "dualwire-wording-cred", models.APITypeResponses, "glm-4-flash"))
	if status != http.StatusBadRequest {
		t.Fatalf("POST (minimax + responses): status = %d, want 400 (body: %s)", status, string(body))
	}
	if got := dualWireErrorString(t, body); got != want {
		t.Errorf("POST 400 body = %q, want the factory's own wording %q (exact equality)", got, want)
	}

	// --- dry-run validate ---
	status, body = dualWireValidate(t, srv, dualWirePayload("dualwire-wording-validate", "Dual Wire Wording Validate", "dualwire-wording-cred", models.APITypeResponses, "glm-4-flash"))
	if status != http.StatusBadRequest {
		t.Fatalf("validate (minimax + responses): status = %d, want 400 (body: %s)", status, string(body))
	}
	found := false
	for _, e := range dualWireValidateErrors(t, body) {
		if e == want {
			found = true
		}
	}
	if !found {
		t.Errorf("validate errors = %v, want an entry equal to the factory's own wording %q", dualWireValidateErrors(t, body), want)
	}

	// --- COPY ---
	src := dualWireSeedRow("dualwire-wording-copy-src", "dualwire-wording-cred", models.APITypeResponses)
	if err := ts.mockModels.AddModel(src); err != nil {
		t.Fatalf("seed the minimax + responses copy source: %v", err)
	}
	resp := postCopy(t, srv, "dualwire-wording-copy-src", `{"new_id":"dualwire-wording-copy-dst"}`)
	defer resp.Body.Close()
	copyBody := readBody(resp)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("copy (minimax + responses source): status = %d, want 400 (body: %s)", resp.StatusCode, copyBody)
	}
	if got := dualWireErrorString(t, []byte(copyBody)); got != want {
		t.Errorf("copy 400 body = %q, want the factory's own wording %q (exact equality)", got, want)
	}
}

// ──────────────────────────────────────────────────────────────────────
// 5. The COPY matrix.
// ──────────────────────────────────────────────────────────────────────

// TestDualWire_APITypeGate_CopyMatrix — the copy route's three
// responses-wire outcomes:
//
//	(a) a responses + minimax SOURCE  ⇒ 400 (the factory's wording),
//	    and nothing is written;
//	(b) a responses + opencode-go SOURCE ⇒ 201 and the COPIED row
//	    CARRIES api_type=responses (read back over the wire AND from
//	    the store);
//	(c) a chat_completions SOURCE ⇒ unchanged behaviour: 201, the
//	    copy carries the chat api_type verbatim, the source is
//	    untouched, and no responses warning is emitted.
//
// P3's TestServer_ModelCopy_CarriesAPIType (:742) pins the "copy
// carries api_type" mechanism on a responses+openai source, and
// P3's four-sites pin covers the (a) refusal at the copy site; both
// are re-asserted here inside the matrix (the P3 file is not edited)
// — the NEW coverage here is the opencode-go copy (the wire-capable
// identity) and the chat_completions copy.
func TestDualWire_APITypeGate_CopyMatrix(t *testing.T) {
	ts := newModelTestServer()
	dualWireAddCred(ts, "dualwire-copy-minimax", "minimax")
	dualWireAddCred(ts, "dualwire-copy-opencode-go", "opencode-go")
	dualWireAddCred(ts, "dualwire-copy-openai", "openai")
	srv := ts.serve()
	defer srv.Close()

	_, factoryErr := providers.NewProviderWithAPIType("minimax", "", "", models.APITypeResponses)
	if factoryErr == nil {
		t.Fatal("the factory must refuse minimax on the responses wire")
	}

	// --- (a) a responses + minimax source ⇒ 400 ---
	logBuf := dualWireCaptureLog(t)
	srcMinimax := dualWireSeedRow("dualwire-copy-src-minimax", "dualwire-copy-minimax", models.APITypeResponses)
	if err := ts.mockModels.AddModel(srcMinimax); err != nil {
		t.Fatalf("seed the minimax + responses copy source: %v", err)
	}
	logBuf.Reset()
	resp := postCopy(t, srv, "dualwire-copy-src-minimax", `{"new_id":"dualwire-copy-dst-minimax"}`)
	defer resp.Body.Close()
	body := readBody(resp)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("copy (responses + minimax source): status = %d, want 400 (body: %s)", resp.StatusCode, body)
	}
	if got := dualWireErrorString(t, []byte(body)); got != factoryErr.Error() {
		t.Errorf("copy 400 body = %q, want the factory's own wording %q", got, factoryErr.Error())
	}
	if ts.mockModels.GetModel("dualwire-copy-dst-minimax") != nil {
		t.Error("the refused copy reached the store")
	}

	// --- (b) a responses + opencode-go source ⇒ 201 + api_type carried ---
	logBuf.Reset()
	srcGo := dualWireSeedRow("dualwire-copy-src-opencode-go", "dualwire-copy-opencode-go", models.APITypeResponses)
	if err := ts.mockModels.AddModel(srcGo); err != nil {
		t.Fatalf("seed the opencode-go + responses copy source: %v", err)
	}
	resp = postCopy(t, srv, "dualwire-copy-src-opencode-go", `{"new_id":"dualwire-copy-dst-opencode-go"}`)
	defer resp.Body.Close()
	body = readBody(resp)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("copy (responses + opencode-go source): status = %d, want 201 (body: %s)", resp.StatusCode, body)
	}
	var echo Model
	if err := json.Unmarshal([]byte(body), &echo); err != nil {
		t.Fatalf("decode the copy echo: %v", err)
	}
	if echo.APIType != models.APITypeResponses {
		t.Errorf("copy echo APIType = %q, want %q (the copied row must carry api_type)", echo.APIType, models.APITypeResponses)
	}
	stored := ts.mockModels.GetModel("dualwire-copy-dst-opencode-go")
	if stored == nil {
		t.Fatal("the copy was not stored")
	}
	if stored.APIType != models.APITypeResponses {
		t.Errorf("stored copy APIType = %q, want %q", stored.APIType, models.APITypeResponses)
	}
	row := dualWireGetRaw(t, srv, "dualwire-copy-dst-opencode-go")
	if row == nil {
		t.Fatal("the copied row is absent from the wire listing")
	}
	if row["api_type"] != models.APITypeResponses {
		t.Errorf("wire listing api_type = %v, want %q (read back over the wire)", row["api_type"], models.APITypeResponses)
	}
	if logged := logBuf.String(); strings.Contains(logged, "api_type=responses") {
		t.Errorf("an opencode-go responses row must not WARN (the factory serves it):\n%s", logged)
	}

	// --- (c) a chat_completions source ⇒ unchanged behaviour ---
	logBuf.Reset()
	srcChat := dualWireSeedRow("dualwire-copy-src-chat", "dualwire-copy-openai", models.APITypeChatCompletions)
	if err := ts.mockModels.AddModel(srcChat); err != nil {
		t.Fatalf("seed the chat_completions copy source: %v", err)
	}
	resp = postCopy(t, srv, "dualwire-copy-src-chat", `{"new_id":"dualwire-copy-dst-chat"}`)
	defer resp.Body.Close()
	body = readBody(resp)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("copy (chat_completions source): status = %d, want 201 (body: %s)", resp.StatusCode, body)
	}
	if err := json.Unmarshal([]byte(body), &echo); err != nil {
		t.Fatalf("decode the chat copy echo: %v", err)
	}
	if echo.APIType != models.APITypeChatCompletions {
		t.Errorf("chat copy echo APIType = %q, want %q (the chat wire is unchanged)", echo.APIType, models.APITypeChatCompletions)
	}
	chatStored := ts.mockModels.GetModel("dualwire-copy-dst-chat")
	if chatStored == nil {
		t.Fatal("the chat copy was not stored")
	}
	if chatStored.APIType != models.APITypeChatCompletions {
		t.Errorf("stored chat copy APIType = %q, want %q", chatStored.APIType, models.APITypeChatCompletions)
	}
	if src := ts.mockModels.GetModel("dualwire-copy-src-chat"); src == nil || src.APIType != models.APITypeChatCompletions {
		t.Errorf("the copy disturbed its source row: %+v", src)
	}
	if logged := logBuf.String(); strings.Contains(logged, "api_type=responses") {
		t.Errorf("a chat_completions copy must not WARN about the responses wire:\n%s", logged)
	}
}
