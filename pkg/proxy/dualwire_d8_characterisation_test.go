package proxy

// dualwire_d8_characterisation_test.go — Phase 5 / T11 (dual-wire-upstream,
// wi-2ff031d4).
//
// The D8 characterisation: what changed, and what did NOT.
//
// The matrix: api_type ∈ {"", chat_completions, responses} × secondary ∈
// {none, some} × {direct, group-member}.
//
//   - EVERY LEGACY class (api_type "" or "chat_completions") must be
//     WIRE-IDENTICAL to the pre-change build — the chat-completions wire,
//     in every cell.
//   - The responses class serves the responses wire in every cell.
//   - The FLIP (pre-change ≠ post-change) happens exactly where the
//     SERVED row carries api_type=responses AND a secondary upstream:
//     that is the shape the old `SecondaryUpstreamModel == ""` guard
//     suppressed.
//
// The pre-change rule is encoded inline (dwPreChangeWire) — the exact
// guard that shipped before the commission (base 83cfc22:
//
//	if mc := directGetModel(cfg, req.modelID); mc != nil && mc.SecondaryUpstreamModel == "" && mc.APIType != "" {
//	    primaryAPIType = models.NormalizeAPIType(mc.APIType)
// )
//
// — so the characterisation is a COMPARISON against the old rule, not a
// restatement of the new one.
//
// THE GROUP-MEMBER RULE: for a credential-GROUP row the wire is read from
// the MEMBER row, never from the group row. The coordinator rewrites the
// execution list to the picked member (race_coordinator.go:444
// `modelID = c.models[0]` → :512 newUpstreamRequest) and the executor
// resolves that member through directGetModel → GetModelNative(member)
// (handler_groups.go:818-826). A group row carries no wire at all: the
// write-time validation refuses api_type and secondary_upstream_model on
// a group row (models/group.go G6) — so both dimensions of this matrix
// live on the SERVED row, which for the group-member class is the MEMBER.
//
// Every fixture in this file is hermetic (httptest upstream); no live
// store is read or written.

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

// dwPreChangeWire encodes the PRE-CHANGE primary-leg wire rule (base
// 83cfc22) as a pure function of the SERVED row.
func dwPreChangeWire(served models.ModelConfig) string {
	if served.SecondaryUpstreamModel == "" && served.APIType != "" {
		if models.NormalizeAPIType(served.APIType) == models.APITypeResponses {
			return models.APITypeResponses
		}
	}
	return models.APITypeChatCompletions
}

// dwD8Class is one row class of the matrix.
type dwD8Class string

const (
	dwD8Direct      dwD8Class = "direct"
	dwD8GroupMember dwD8Class = "group-member"
)

// TestDualWire_T11_D8Characterisation_WireMatrix — T11.
//
// The full matrix. For every cell the test asserts:
//   - the POST-change wire (from the [API-TYPE] marker AND the upstream
//     path);
//   - the LEGACY classes are wire-identical to the pre-change rule;
//   - the flip happens EXACTLY where the served row carries
//     api_type=responses AND a secondary upstream.
func TestDualWire_T11_D8Characterisation_WireMatrix(t *testing.T) {
	apiTypes := []string{"", models.APITypeChatCompletions, models.APITypeResponses}
	secondaries := []string{"", "glm-4-flash"}
	classes := []dwD8Class{dwD8Direct, dwD8GroupMember}

	flipCount := 0

	for _, class := range classes {
		for _, apiType := range apiTypes {
			for _, secondary := range secondaries {
				name := fmt.Sprintf("%s/api_type=%q/secondary=%v", class, apiType, secondary != "")
				t.Run(name, func(t *testing.T) {
					srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
						w.Header().Set("Content-Type", "application/json")
						if apiType == models.APITypeResponses {
							fmt.Fprint(w, dwResponsesBody)
							return
						}
						fmt.Fprint(w, dwChatBody)
					})
					logBuf := dwCaptureLog(t)

					served := models.ModelConfig{
						ID:                     "dw-served",
						Name:                   "dw-served",
						Enabled:                true,
						Internal:               true,
						Credentials:            models.TestRefs("dw-cred"),
						InternalModel:          "glm-5.0",
						SecondaryUpstreamModel: secondary,
						APIType:                apiType,
					}
					attemptID := "dw-served"
					rows := []dwRow{{
						ID:            served.ID,
						APIType:       served.APIType,
						Secondary:     served.SecondaryUpstreamModel,
						InternalModel: served.InternalModel,
						Creds:         []string{"dw-cred"},
					}}

					if class == dwD8GroupMember {
						// The group row carries the OPPOSITE api_type
						// on purpose: a group row has no wire, so the
						// member's flag must decide — a read of the
						// group row would show up as a wire flip.
						rows = append(rows, dwRow{
							ID:            "dw-group",
							APIType:       oppositeAPIType(apiType),
							InternalModel: "",
							Creds:         []string{"dw-cred"},
						})
					}

					cfg := dwConfig(rows, []models.CredentialConfig{dwCred("dw-cred", "openai", srv.URL+"/v1")})

					dwExecute(t, cfg, attemptID, modelTypeMain, `{"messages":[{"role":"user","content":"hi"}],"stream":false}`, nil)

					markers := dwMarkers(logBuf)
					if len(markers) != 1 {
						t.Fatalf("[API-TYPE] markers = %d, want exactly 1:\n%s", len(markers), logBuf.String())
					}
					got := dwMarkerField(t, markers[0], "wire")

					// The POST-change wire for this cell.
					wantWire := models.APITypeChatCompletions
					if apiType == models.APITypeResponses {
						wantWire = models.APITypeResponses
					}
					if got != wantWire {
						t.Fatalf("marker wire = %q, want %q (class=%s api_type=%q secondary=%v)", got, wantWire, class, apiType, secondary != "")
					}
					// The upstream path must agree with the marker.
					wantPath := "/v1/chat/completions"
					if wantWire == models.APITypeResponses {
						wantPath = "/v1/responses"
					}
					if path := rec.dwLast(t).Path; path != wantPath {
						t.Fatalf("upstream path = %q, want %q (the marker and the wire must agree)", path, wantPath)
					}

					// The characterisation: compare against the
					// pre-change rule.
					pre := dwPreChangeWire(served)
					flipped := pre != got
					if apiType != models.APITypeResponses {
						// LEGACY class: must be wire-identical.
						if flipped {
							t.Fatalf("legacy class flipped: pre-change wire %q, now %q (api_type=%q secondary=%v) — a legacy row must be wire-identical", pre, got, apiType, secondary != "")
						}
						if pre != models.APITypeChatCompletions {
							t.Fatalf("legacy class pre-change wire = %q, want chat_completions", pre)
						}
						return
					}
					// The responses class: the flip happens exactly
					// when the served row ALSO carries a secondary
					// upstream (the shape the old guard suppressed).
					wantFlip := secondary != ""
					if flipped != wantFlip {
						t.Fatalf("responses class: flip = %v, want %v (pre-change %q → now %q; served row: api_type=%q secondary=%v)", flipped, wantFlip, pre, got, apiType, secondary != "")
					}
					if flipped {
						flipCount++
					}
				})
			}
		}
	}

	// The flip count is reported by the caller-facing summary below (the
	// live inventory has exactly ONE flipping row — coding-free2 PRIMARY —
	// and no group member carries a responses flag; see the report).
	t.Logf("D8 flip cells (served row carries responses AND a secondary upstream): %d of 12", flipCount)
}

// oppositeAPIType returns the api_type a group row would carry if it
// were (illegally) flagged — used to prove the group row's flag is
// ignored.
func oppositeAPIType(apiType string) string {
	if apiType == models.APITypeResponses {
		return models.APITypeChatCompletions
	}
	return models.APITypeResponses
}

// TestDualWire_T11_GroupMemberRule_WireComesFromTheMember — T11 (the
// group-member rule, isolated).
//
// The group row's own api_type is NEVER the wire: the wire is read from
// the MEMBER row the coordinator picked. Three members, three wires,
// under ONE group row that is itself flagged (illegally, but the
// fixture can set it) — the member decides every time.
func TestDualWire_T11_GroupMemberRule_WireComesFromTheMember(t *testing.T) {
	cases := []struct {
		memberAPIType string
		wantWire      string
		wantPath      string
	}{
		{memberAPIType: "", wantWire: models.APITypeChatCompletions, wantPath: "/v1/chat/completions"},
		{memberAPIType: models.APITypeChatCompletions, wantWire: models.APITypeChatCompletions, wantPath: "/v1/chat/completions"},
		{memberAPIType: models.APITypeResponses, wantWire: models.APITypeResponses, wantPath: "/v1/responses"},
	}

	for _, tc := range cases {
		t.Run("member api_type="+tc.memberAPIType, func(t *testing.T) {
			srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
				w.Header().Set("Content-Type", "application/json")
				if tc.memberAPIType == models.APITypeResponses {
					fmt.Fprint(w, dwResponsesBody)
					return
				}
				fmt.Fprint(w, dwChatBody)
			})
			logBuf := dwCaptureLog(t)

			cfg := dwConfig(
				[]dwRow{
					// The group row: flagged (a group row may not be
					// flagged in production — this fixture pins that
					// its flag is IRRELEVANT).
					{ID: "dw-group-rule", APIType: models.APITypeResponses, InternalModel: "", Creds: []string{"dw-cred"}},
					// The member row: the SERVED row.
					{ID: "dw-member-rule", APIType: tc.memberAPIType, InternalModel: "glm-5.0", Creds: []string{"dw-cred"}},
				},
				[]models.CredentialConfig{dwCred("dw-cred", "openai", srv.URL+"/v1")},
			)

			// The coordinator targets the picked MEMBER
			// (race_coordinator.go:444 → :512).
			dwExecute(t, cfg, "dw-member-rule", modelTypeMain, `{"messages":[{"role":"user","content":"hi"}],"stream":false}`, nil)

			markers := dwMarkers(logBuf)
			if len(markers) != 1 {
				t.Fatalf("[API-TYPE] markers = %d, want exactly 1:\n%s", len(markers), logBuf.String())
			}
			if got := dwMarkerField(t, markers[0], "client_model"); got != "dw-member-rule" {
				t.Fatalf("marker client_model = %q, want dw-member-rule (the wire must be read from the MEMBER row)", got)
			}
			if got := dwMarkerField(t, markers[0], "wire"); got != tc.wantWire {
				t.Fatalf("marker wire = %q, want %q (the MEMBER row decides)", got, tc.wantWire)
			}
			if path := rec.dwLast(t).Path; path != tc.wantPath {
				t.Fatalf("upstream path = %q, want %q", path, tc.wantPath)
			}
		})
	}
}

// TestDualWire_T11_LegacyRowsStayOnTheChatWire — T11 (the live-inventory
// invariant, in one assertion).
//
// The deployment acceptance rule: every LEGACY row — unflagged or
// chat_completions, with or without a secondary upstream — keeps the
// chat-completions wire on every leg. This is the "zero live traffic
// change" guarantee for the 73 unflagged live rows.
func TestDualWire_T11_LegacyRowsStayOnTheChatWire(t *testing.T) {
	for _, apiType := range []string{"", models.APITypeChatCompletions} {
		for _, secondary := range []string{"", "glm-4-flash"} {
			t.Run(fmt.Sprintf("api_type=%q/secondary=%v", apiType, secondary != ""), func(t *testing.T) {
				srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, dwChatBody)
				})
				logBuf := dwCaptureLog(t)

				cfg := dwConfig(
					[]dwRow{{ID: "dw-legacy", APIType: apiType, Secondary: secondary, InternalModel: "glm-5.0", Creds: []string{"dw-cred"}}},
					[]models.CredentialConfig{dwCred("dw-cred", "openai", srv.URL+"/v1")},
				)

				// Main leg.
				dwExecute(t, cfg, "dw-legacy", modelTypeMain, `{"messages":[{"role":"user","content":"hi"}],"stream":false}`, nil)
				markers := dwMarkers(logBuf)
				if len(markers) != 1 {
					t.Fatalf("[API-TYPE] markers = %d, want exactly 1:\n%s", len(markers), logBuf.String())
				}
				if got := dwMarkerField(t, markers[0], "wire"); got != models.APITypeChatCompletions {
					t.Fatalf("main leg wire = %q, want chat_completions (a legacy row must never flip)", got)
				}
				if path := rec.dwLast(t).Path; path != "/v1/chat/completions" {
					t.Fatalf("main leg upstream path = %q, want /v1/chat/completions", path)
				}

				// Secondary leg (when the row has one).
				if secondary == "" {
					return
				}
				logBuf2 := dwCaptureLog(t)
				dwExecute(t, cfg, "dw-legacy", modelTypeSecond, `{"messages":[{"role":"user","content":"hi"}],"stream":false}`, func(r *upstreamRequest) {
					r.SetUseSecondaryUpstream(true)
				})
				markers2 := dwMarkers(logBuf2)
				if len(markers2) != 1 {
					t.Fatalf("[API-TYPE] markers = %d, want exactly 1:\n%s", len(markers2), logBuf2.String())
				}
				if got := dwMarkerField(t, markers2[0], "wire"); got != models.APITypeChatCompletions {
					t.Fatalf("secondary leg wire = %q, want chat_completions (a legacy row must never flip)", got)
				}
				if path := rec.dwLast(t).Path; path != "/v1/chat/completions" {
					t.Fatalf("secondary leg upstream path = %q, want /v1/chat/completions", path)
				}
				if !strings.Contains(string(rec.dwLast(t).Body), "glm-4-flash") {
					t.Fatalf("secondary leg must still call the SECONDARY model name:\n%s", string(rec.dwLast(t).Body))
				}
			})
		}
	}
}
