package proxy

// dualwire_group_path_test.go — W2 (pre-ship code-review follow-up,
// dual-wire-upstream wi-2ff031d4): the credential-GROUP path for D5.
//
// Every other converter fixture in this commission drives the DIRECT
// credential-ref shape (TestRefs). The live pool shape is exactly the
// other one: a model row whose SINGLE credential ref is a credential
// GROUP (GroupID, opencode-go members — agentic-go / coding3 /
// coding-free). Nothing covered it, so the one thing D5 actually
// depends on at the group site was unpinned: WHERE the converter flag
// comes from.
//
// THE POINT — the converter flag comes from the RESOLVED MEMBER's
// provider, never from the group id. The group id is not a provider
// and cannot construct a client; the executor builds its provider
// client from `resolved.Provider` (race_executor.go), which on the
// group path is the FLATTENED member credential's provider. This cell
// pins that end to end: a group ref whose members are opencode-go →
// the opencode-go ChatToResponsesConverter capability → the D5 call
// site stringifies the tool output → norm=chat_stringify AND the
// marshalled outbound body carries the STRING.
//
// The group path here is the production one, mirrored at the harness
// seam: FlattenCredentialRefs runs the ONE authoritative flatten walk
// (models.FlattenModelCredentials — the same helper the store walker
// and the cache twin delegate to), and ResolveInternalConfigWithAffinity
// mirrors the store's engine-less branch (flatten FIRST, then the
// single-credential fast path — the E-3 trap: resolving the raw list
// would resolve the GROUP id as a credential and 502). No production
// file is touched; no live store is read (every upstream is a local
// httptest server).

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

// ---------------------------------------------------------------------------
// the group-aware harness twin
// ---------------------------------------------------------------------------

// dwGroupResolver is the credential-group-aware resolution twin the
// harness uses in place of the JSON twin's group-free stubs. It embeds
// the real *models.ModelsConfig (rows + credentials are REAL) and
// serves the group seam from its fixture map, mirroring the DB-backed
// manager's shape at exactly the two seams the executor path touches:
//
//   - FlattenCredentialRefs — the ONE production flatten walk
//     (models.FlattenModelCredentials) with the group map injected as
//     the resolveGroup closure and the real credential table as the
//     memberProvider closure (so the fail-closed provider-match rule
//     runs for real).
//   - ResolveInternalConfigWithAffinity — the store's engine-less
//     branch (pkg/store/database ResolveInternalConfigWithAffinityCached:
//     nil engine ⇒ flatten, then resolve flat[0] via the shared
//     ResolveCredentialFor composition).
type dwGroupResolver struct {
	*models.ModelsConfig
	groups map[string]models.CredentialGroupConfig
}

// GetCredentialGroup / GetCredentialGroups shadow the JSON twin's nil
// stubs so this twin is coherent about its own fixture groups (the
// flatten closures below are the actual seam the executor touches).
func (g *dwGroupResolver) GetCredentialGroup(id string) *models.CredentialGroupConfig {
	grp, ok := g.groups[id]
	if !ok {
		return nil
	}
	copied := grp
	return &copied
}

func (g *dwGroupResolver) GetCredentialGroups() []models.CredentialGroupConfig {
	out := make([]models.CredentialGroupConfig, 0, len(g.groups))
	for _, grp := range g.groups {
		out = append(out, grp)
	}
	return out
}

// FlattenCredentialRefs runs the ONE authoritative flatten walk.
func (g *dwGroupResolver) FlattenCredentialRefs(model *models.ModelConfig) []models.CredentialRef {
	if model == nil {
		return nil
	}
	return models.FlattenModelCredentials(
		model,
		func(groupID string) (*models.CredentialGroupConfig, bool) {
			grp, ok := g.groups[groupID]
			if !ok {
				return nil, false
			}
			copied := grp
			return &copied, true
		},
		func(credentialID string) (string, bool) {
			c := g.ModelsConfig.GetCredential(credentialID)
			if c == nil {
				return "", false
			}
			return c.Provider, true
		},
	)
}

// ResolveInternalConfigWithAffinity mirrors the store's engine-less
// branch: FLATTEN BEFORE every len-branch, then the single-credential
// fast path through the shared ResolveCredentialFor composition.
func (g *dwGroupResolver) ResolveInternalConfigWithAffinity(modelID, conversationKey string) (models.ResolvedCredential, bool) {
	// Execution read: the direct-ID native read (the same accessor
	// directGetModel reaches — claims are ID-space only and this
	// fixture carries no claims either way).
	mc := g.ModelsConfig.GetModelNative(modelID)
	if mc == nil || !mc.Internal {
		return models.ResolvedCredential{}, false
	}
	flat := g.FlattenCredentialRefs(mc)
	if len(flat) == 0 {
		return models.ResolvedCredential{}, false
	}
	cred := g.ModelsConfig.GetCredential(flat[0].CredentialID)
	if cred == nil {
		return models.ResolvedCredential{}, false
	}
	resolved := models.ResolveCredentialFor(mc, cred)
	// The resolved credential is the FLATTENED member (resolveSingle's
	// shape) — ResolveCredentialFor already carries cred.ID, which IS
	// flat[0]; the explicit re-stamp documents the contract.
	resolved.CredentialID = flat[0].CredentialID
	resolved.NewlyBound = false
	return resolved, true
}

// dwGroupConfig builds a ConfigSnapshot with ONE internal chat row
// whose SINGLE credential ref is a GROUP reference, the group's member
// credential registered on the real credential table, and the
// group-aware resolver wired in. The fixture group is validated with
// the production validator so the cell cannot quietly rest on an
// illegal group shape.
func dwGroupConfig(t *testing.T, modelID, groupID string, memberCred models.CredentialConfig) *ConfigSnapshot {
	t.Helper()

	mc := models.NewModelsConfig()
	mc.Models = append(mc.Models, models.ModelConfig{
		ID:            modelID,
		Name:          modelID,
		Enabled:       true,
		Internal:      true,
		InternalModel: "glm-5.0",
		APIType:       "", // the CHAT wire
		// THE SHAPE UNDER TEST: ONE raw ref, and it is a GROUP
		// reference — not a direct credential ref (the group id is
		// not a credential; the provider comes from the member).
		Credentials: []models.CredentialRef{{GroupID: groupID, Weight: 1, Position: 0}},
	})
	mc.Credentials = models.NewCredentialsConfig()
	if err := mc.Credentials.AddCredential(memberCred); err != nil {
		t.Fatalf("AddCredential(%s): %v", memberCred.ID, err)
	}

	group := models.CredentialGroupConfig{
		ID:       groupID,
		Name:     groupID,
		Provider: memberCred.Provider, // every member shares the group provider (G-6)
		Members:  []string{memberCred.ID},
	}
	if err := models.ValidateCredentialGroup(group, map[string]models.CredentialConfig{memberCred.ID: memberCred}); err != nil {
		t.Fatalf("fixture credential group %s is invalid: %v", groupID, err)
	}

	return &ConfigSnapshot{
		ModelID:            modelID,
		ModelsConfig:       &dwGroupResolver{ModelsConfig: mc, groups: map[string]models.CredentialGroupConfig{groupID: group}},
		IdleTimeout:        60 * time.Second,
		StreamDeadline:     110 * time.Second,
		MaxGenerationTime:  300 * time.Second,
		RaceMaxBufferBytes: 1024 * 1024,
	}
}

// ---------------------------------------------------------------------------
// the ONE matrix cell
// ---------------------------------------------------------------------------

// TestDualWire_CredentialGroupPath_ConverterFlagFromMember — the
// credential-GROUP cell of the tool-output matrix (W2).
//
// A model row whose SINGLE credential ref is a credential GROUP with an
// opencode-go member, serving the CHAT wire (api_type ""), carrying a
// tool-role message whose content is a text-parts array — the exact
// shape the live upstream rejected.
//
// The point being pinned: the D5 converter flag comes from the
// RESOLVED MEMBER's provider (the flattening seam expanded the group to
// its opencode-go member, the provider client built from THAT provider
// reports the ChatToResponsesConverter capability), NOT from the group
// id. If the flag were (wrongly) derived from the group id — or the
// group path failed to surface the member's provider at all — the tool
// output would ride out as the raw parts array and the marker would
// read norm=none.
//
// Assertions, both on the same attempt:
//
//  (a) the [API-TYPE] marker reports norm=chat_stringify (and its
//      provider field is the MEMBER's provider identity, never the
//      group id);
//  (b) the marshalled OUTBOUND body's tool content is a STRING —
//      never an array, never null.
func TestDualWire_CredentialGroupPath_ConverterFlagFromMember(t *testing.T) {
	// The parts-array content — the shape the live upstream rejected
	// (two text parts, so the join is also pinned).
	const partsRaw = `[{"type":"text","text":"alpha"},{"type":"text","text":"beta"}]`
	const wantStringValue = "alpha\nbeta"
	// The exact marshalled converter fragment (backtick raw string —
	// the \n is the two-character JSON escape, same convention as the
	// T6 table's wantConverterFragment column).
	const wantFragment = `"content":"alpha\nbeta"`

	srv, rec := dwUpstream(t, func(w http.ResponseWriter, _ string, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, dwChatBody)
	})
	logBuf := dwCaptureLog(t)

	cfg := dwGroupConfig(t, "dw-group-row", "dw-credgroup", models.CredentialConfig{
		ID:       "dw-member-cred",
		Provider: "opencode-go",
		APIKey:   "test-key",
		BaseURL:  srv.URL + "/v1",
	})

	dwExecute(t, cfg, "dw-group-row", modelTypeMain, dwToolBody(partsRaw), nil)

	// (a) the marker: exactly one attempt ⇒ exactly one marker, and it
	// reports the converter normalisation on the CHAT wire.
	markers := dwMarkers(logBuf)
	if len(markers) != 1 {
		t.Fatalf("[API-TYPE] markers = %d, want exactly 1:\n%s", len(markers), logBuf.String())
	}
	if got := dwMarkerField(t, markers[0], "norm"); got != "chat_stringify" {
		t.Fatalf("marker norm = %q, want chat_stringify — the D5 converter flag did NOT reach the executor through the credential-GROUP path:\n%s", got, markers[0])
	}
	// The provider identity on the marker is the RESOLVED MEMBER's —
	// never the group id (a group id is not a provider).
	if got := dwMarkerField(t, markers[0], "provider"); got != "opencode-go" {
		t.Fatalf("marker provider = %q, want opencode-go — the provider must be the resolved MEMBER's provider, not the group id:\n%s", got, markers[0])
	}
	if got := dwMarkerField(t, markers[0], "wire"); got != models.APITypeChatCompletions {
		t.Fatalf("marker wire = %q, want chat_completions (this cell is the CHAT wire)", got)
	}

	// (b) the marshalled outbound body: the tool content is a STRING.
	call := rec.dwLast(t)
	if call.Path != "/v1/chat/completions" {
		t.Fatalf("upstream path = %q, want /v1/chat/completions (the group cell is still the CHAT wire)", call.Path)
	}
	if !strings.Contains(string(call.Body), wantFragment) {
		t.Fatalf("outbound body does not carry the stringified tool output %s — the converter flag did not reach the executor through the group path:\n%s", wantFragment, string(call.Body))
	}
	if strings.Contains(string(call.Body), partsRaw) {
		t.Fatalf("the parts array reached the upstream un-stringified on the credential-GROUP path:\n%s", string(call.Body))
	}
	// The shape check: a STRING, never a one-element array, never null.
	got := dwToolMessageContent(t, call.Body)
	s, ok := got.(string)
	if !ok {
		t.Fatalf("tool content = %#v, want a STRING (a parts array is what the live upstream rejects)", got)
	}
	if s != wantStringValue {
		t.Fatalf("tool content = %q, want %q", s, wantStringValue)
	}
}
