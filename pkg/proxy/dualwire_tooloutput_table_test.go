package proxy

// dualwire_tooloutput_table_test.go — Phase 5 / T6 (dual-wire-upstream,
// wi-2ff031d4).
//
// The tool-output table: {string, text-parts, image-parts, object, null}
// × {chat pass-through, chat converter ON, responses wire} → the EXACT
// marshalled outbound body per cell.
//
// The three columns are three different mechanisms with three different
// nil semantics — the difference is load-bearing:
//
//   chat pass-through (a provider with NO ChatToResponsesConverter, e.g.
//   openai): the typed request is NOT touched at all. The raw converted
//   content rides out — a string stays a string, a parts array stays a
//   parts array, and an object / null leaves Content=nil ⇒ the wire
//   carries "content":null.
//
//   chat converter ON (opencode-go — the one proven chat→Responses
//   converter): the executor's D5 call site renders the content through
//   providers.NormalizeChatToolOutput(content, true) — a string stays a
//   string, text parts join with "\n", an image part renders as its
//   single-line Responses-wire JSON, and nil ⇒ "" (the W1 note: the
//   normaliser runs on the POST-conversion typed request, where an
//   object / null content has ALREADY become nil).
//
//   responses wire: the Responses adapter stringifies inherently — the
//   same rendering as the converter column, and nil ⇒ "".
//
// The assertions are on the RAW outbound bytes (exact, order-sensitive
// fragments), plus a decoded shape check so a STRING is never confused
// with a one-element array.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

// dwToolContentCase is one tool-content shape and its three expected
// outbound renderings.
type dwToolContentCase struct {
	name string
	// raw is the JSON literal placed at messages[].content.
	raw string
	// wantPassThroughFragment is the exact "content":… fragment on the
	// chat pass-through wire.
	wantPassThroughFragment string
	// wantPassThroughIsString reports whether the pass-through wire
	// carries a JSON string (false ⇒ array / null).
	wantPassThroughIsString bool
	// wantStringValue is the string VALUE both stringifying columns
	// must carry (the converter column's content and the responses
	// column's function_call_output.output).
	wantStringValue string
	// wantConverterFragment is the exact "content":… fragment on the
	// chat converter-on wire.
	wantConverterFragment string
	// wantResponsesOutput is the exact function_call_output.output VALUE
	// (a Go string) on the responses wire.
	wantResponsesOutput string
}

// dwToolContentCases is the tool-output table.
var dwToolContentCases = []dwToolContentCase{
	{
		name:                    "string",
		raw:                     `"result-text"`,
		wantPassThroughFragment: `"content":"result-text"`,
		wantPassThroughIsString: true,
		wantStringValue:         "result-text",
		wantConverterFragment:   `"content":"result-text"`,
		wantResponsesOutput:     "result-text",
	},
	{
		name: "text-parts",
		raw:  `[{"type":"text","text":"alpha"},{"type":"text","text":"beta"}]`,
		// The typed []ContentPart keeps the struct field order.
		wantPassThroughFragment: `"content":[{"type":"text","text":"alpha"},{"type":"text","text":"beta"}]`,
		wantPassThroughIsString: false,
		wantStringValue:         "alpha\nbeta",
		wantConverterFragment:   `"content":"alpha\nbeta"`,
		wantResponsesOutput:     "alpha\nbeta",
	},
	{
		name:                    "image-parts",
		raw:                     `[{"type":"image_url","image_url":{"url":"https://example.invalid/pic.png"}}]`,
		wantPassThroughFragment: `"content":[{"type":"image_url","image_url":{"url":"https://example.invalid/pic.png"}}]`,
		wantPassThroughIsString: false,
		wantStringValue:         "{\"type\":\"input_image\",\"image_url\":\"https://example.invalid/pic.png\"}",
		wantConverterFragment:   `"content":"{\"type\":\"input_image\",\"image_url\":\"https://example.invalid/pic.png\"}"`,
		wantResponsesOutput:     "{\"type\":\"input_image\",\"image_url\":\"https://example.invalid/pic.png\"}",
	},
	{
		name: "object",
		raw:  `{"k":"v"}`,
		// convertToProviderRequest maps only string / []interface{} ⇒ an
		// object leaves Content=nil ⇒ the wire carries null (pass-through)
		// or "" (converter-on / responses).
		wantPassThroughFragment: `"content":null`,
		wantPassThroughIsString: false,
		wantStringValue:         "",
		wantConverterFragment:   `"content":""`,
		wantResponsesOutput:     "",
	},
	{
		name:                    "null",
		raw:                     `null`,
		wantPassThroughFragment: `"content":null`,
		wantPassThroughIsString: false,
		wantStringValue:         "",
		wantConverterFragment:   `"content":""`,
		wantResponsesOutput:     "",
	},
}

// dwToolBody builds the client body carrying ONE tool turn whose content
// is the given raw JSON literal.
func dwToolBody(contentRaw string) string {
	return `{"messages":[` +
		`{"role":"user","content":"hi"},` +
		`{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":` + contentRaw + `}` +
		`],"stream":false}`
}

// dwToolMessageContent decodes the tool-role message's `content` value
// out of a chat-completions body.
func dwToolMessageContent(t *testing.T, body []byte) interface{} {
	t.Helper()
	var wire struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("decode chat body %q: %v", string(body), err)
	}
	for _, m := range wire.Messages {
		if m.Role != "tool" {
			continue
		}
		var decoded interface{}
		if err := json.Unmarshal(m.Content, &decoded); err != nil {
			t.Fatalf("decode tool content %q: %v", string(m.Content), err)
		}
		return decoded
	}
	t.Fatalf("no tool-role message in the outbound body:\n%s", string(body))
	return nil
}

// ---------------------------------------------------------------------------
// T6 — the table
// ---------------------------------------------------------------------------

// TestDualWire_T6_ToolOutputTable — T6.
//
// The full table: every content shape × every wire, asserting the EXACT
// marshalled outbound body.
//
// Column 1 — chat pass-through (provider openai, api_type ""): the typed
// request is untouched; the raw converted content rides out. An object or
// null content marshals as "content":null (the raw nil is preserved — the
// marshalled body is the contract, not the Go type).
//
// Column 2 — chat converter ON (provider opencode-go, api_type ""): the D5
// call site renders the content; nil ⇒ "".
//
// Column 3 — responses wire (provider opencode-go, api_type responses): the
// adapter stringifies inherently; nil ⇒ "".
func TestDualWire_T6_ToolOutputTable(t *testing.T) {
	for _, tc := range dwToolContentCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("chat-pass-through", func(t *testing.T) {
				srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, dwChatBody)
				})
				cfg := dwConfig(
					[]dwRow{{ID: "dw-t6", APIType: "", InternalModel: "glm-5.0", Creds: []string{"dw-cred"}}},
					[]models.CredentialConfig{dwCred("dw-cred", "openai", srv.URL+"/v1")},
				)
				dwExecute(t, cfg, "dw-t6", modelTypeMain, dwToolBody(tc.raw), nil)

				call := rec.dwLast(t)
				if call.Path != "/v1/chat/completions" {
					t.Fatalf("upstream path = %q, want /v1/chat/completions", call.Path)
				}
				if !strings.Contains(string(call.Body), tc.wantPassThroughFragment) {
					t.Fatalf("outbound body does not carry the expected pass-through fragment %s:\n%s", tc.wantPassThroughFragment, string(call.Body))
				}
				// The shape check: a parts array must NOT have become a
				// string here (the pass-through keeps the raw shape).
				got := dwToolMessageContent(t, call.Body)
				if tc.wantPassThroughIsString {
					s, ok := got.(string)
					if !ok || s != tc.wantStringValue {
						t.Fatalf("tool content = %#v, want the string %q", got, tc.wantStringValue)
					}
					return
				}
				if tc.name == "object" || tc.name == "null" {
					if got != nil {
						t.Fatalf("tool content = %#v, want null (the raw nil is preserved on the pass-through wire)", got)
					}
					return
				}
				if _, ok := got.([]interface{}); !ok {
					t.Fatalf("tool content = %#v, want the raw parts ARRAY on the pass-through wire", got)
				}
			})

			t.Run("chat-converter-on", func(t *testing.T) {
				srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, dwChatBody)
				})
				cfg := dwConfig(
					[]dwRow{{ID: "dw-t6", APIType: "", InternalModel: "glm-5.0", Creds: []string{"dw-cred"}}},
					[]models.CredentialConfig{dwCred("dw-cred", "opencode-go", srv.URL+"/v1")},
				)
				dwExecute(t, cfg, "dw-t6", modelTypeMain, dwToolBody(tc.raw), nil)

				call := rec.dwLast(t)
				if call.Path != "/v1/chat/completions" {
					t.Fatalf("upstream path = %q, want /v1/chat/completions (the converter column is still the CHAT wire)", call.Path)
				}
				if !strings.Contains(string(call.Body), tc.wantConverterFragment) {
					t.Fatalf("outbound body does not carry the expected converter fragment %s:\n%s", tc.wantConverterFragment, string(call.Body))
				}
				// The shape check: on the converter wire the content is
				// ALWAYS a string — never an array, never null.
				got := dwToolMessageContent(t, call.Body)
				s, ok := got.(string)
				if !ok {
					t.Fatalf("tool content = %#v, want a STRING on the converter wire (an array is what the upstream rejects)", got)
				}
				if s != tc.wantStringValue {
					t.Fatalf("tool content = %q, want %q", s, tc.wantStringValue)
				}
			})

			t.Run("responses-wire", func(t *testing.T) {
				srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, dwResponsesBody)
				})
				cfg := dwConfig(
					[]dwRow{{ID: "dw-t6", APIType: models.APITypeResponses, InternalModel: "glm-5.0", Creds: []string{"dw-cred"}}},
					[]models.CredentialConfig{dwCred("dw-cred", "opencode-go", srv.URL+"/v1")},
				)
				dwExecute(t, cfg, "dw-t6", modelTypeMain, dwToolBody(tc.raw), nil)

				call := rec.dwLast(t)
				if call.Path != "/v1/responses" {
					t.Fatalf("upstream path = %q, want /v1/responses", call.Path)
				}
				outputs := dwResponsesToolOutput(t, call.Body)
				if len(outputs) != 1 {
					t.Fatalf("function_call_output items = %d, want 1:\n%s", len(outputs), string(call.Body))
				}
				s, ok := outputs[0].(string)
				if !ok {
					t.Fatalf("function_call_output.output = %#v, want a STRING", outputs[0])
				}
				if s != tc.wantResponsesOutput {
					t.Fatalf("function_call_output.output = %q, want %q", s, tc.wantResponsesOutput)
				}
				// The exact marshalled ITEM (struct field order), so the
				// output's own rendering is pinned byte-wise.
				wantItem := dwWantFunctionCallOutputItem(t, tc.wantResponsesOutput)
				if !strings.Contains(string(call.Body), wantItem) {
					t.Fatalf("outbound body does not carry the exact function_call_output item %s:\n%s", wantItem, string(call.Body))
				}
			})
		})
	}
}

// dwWantFunctionCallOutputItem builds the exact marshalled
// function_call_output item the responses wire must carry for the given
// output value.
func dwWantFunctionCallOutputItem(t *testing.T, output string) string {
	t.Helper()
	encoded, err := json.Marshal(output)
	if err != nil {
		t.Fatalf("marshal expected output: %v", err)
	}
	return `{"type":"function_call_output","call_id":"call_1","output":` + string(encoded) + `}`
}

// ---------------------------------------------------------------------------
// T6 — the RED mutant (the codified assertion that bites)
// ---------------------------------------------------------------------------

// TestDualWire_T6_RedMutant_ConverterWireToolOutputIsStringified — T6
// RED mutant.
//
// THE MUTANT: delete the D5 call site in race_executor.go (the
// `if !useResponses && chatWireConverter { … NormalizeChatToolOutput … }`
// block). This test MUST flip RED when that happens — it is the codified
// full-path assertion on the MARSHALLED OUTBOUND BODY that proves the
// normalisation is really on the wire (not merely in the Go struct).
//
// Proof recipe (run against a SCRATCH COPY of the tree — the worktree
// under test is never modified):
//
//	cp -a <worktree> /tmp/dw-mutant-check
//	# delete the D5 block from /tmp/dw-mutant-check/pkg/proxy/race_executor.go
//	cd /tmp/dw-mutant-check && go test ./pkg/proxy/ -run TestDualWire_T6_RedMutant -count=1
//	⇒ FAIL: the parts array reaches the upstream un-stringified
//
// The assertions below are deliberately the CONVERTER-ON column only: the
// pass-through column must NOT flip (it never normalised anything), and
// the responses column must NOT flip (the adapter stringifies on its own).
func TestDualWire_T6_RedMutant_ConverterWireToolOutputIsStringified(t *testing.T) {
	// The parts-array content — the shape the live upstream rejected.
	const partsRaw = `[{"type":"text","text":"alpha"}]`
	const wantFragment = `"content":"alpha"`

	srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, dwChatBody)
	})
	cfg := dwConfig(
		[]dwRow{{ID: "dw-mutant", APIType: "", InternalModel: "glm-5.0", Creds: []string{"dw-cred"}}},
		[]models.CredentialConfig{dwCred("dw-cred", "opencode-go", srv.URL+"/v1")},
	)
	dwExecute(t, cfg, "dw-mutant", modelTypeMain, dwToolBody(partsRaw), nil)

	call := rec.dwLast(t)
	if !strings.Contains(string(call.Body), wantFragment) {
		t.Fatalf("outbound body does not carry the stringified tool output %s — the D5 call site is NOT effective:\n%s", wantFragment, string(call.Body))
	}
	// And the array must NOT be on the wire any more.
	if strings.Contains(string(call.Body), `"content":[{"type":"text","text":"alpha"}]`) {
		t.Fatalf("the parts array reached the upstream un-stringified — the D5 call site is NOT effective:\n%s", string(call.Body))
	}
}

// TestDualWire_T6_RedMutant_ContextIsTheChatPath — T6 RED mutant (guard).
//
// The mutant test above is only meaningful on the CHAT path: the D5 call
// site is gated `!useResponses`. This guard pins the gate's other half —
// on the responses wire the adapter stringifies on its own, so the SAME
// parts-array content arrives as a string WITHOUT the D5 call site. If
// this guard ever flips RED, the mutant proof is ambiguous (the failure
// would no longer be attributable to the D5 call site alone).
func TestDualWire_T6_RedMutant_ContextIsTheChatPath(t *testing.T) {
	const partsRaw = `[{"type":"text","text":"alpha"}]`

	srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, dwResponsesBody)
	})
	cfg := dwConfig(
		[]dwRow{{ID: "dw-mutant-guard", APIType: models.APITypeResponses, InternalModel: "glm-5.0", Creds: []string{"dw-cred"}}},
		[]models.CredentialConfig{dwCred("dw-cred", "opencode-go", srv.URL+"/v1")},
	)
	dwExecute(t, cfg, "dw-mutant-guard", modelTypeMain, dwToolBody(partsRaw), nil)

	call := rec.dwLast(t)
	outputs := dwResponsesToolOutput(t, call.Body)
	if len(outputs) != 1 {
		t.Fatalf("function_call_output items = %d, want 1:\n%s", len(outputs), string(call.Body))
	}
	if _, ok := outputs[0].(string); !ok {
		t.Fatalf("function_call_output.output = %#v, want a STRING", outputs[0])
	}
}
