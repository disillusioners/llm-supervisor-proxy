package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/credentiallb"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/events"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/proxy/normalizers"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/proxy/token"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/proxy/translator"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/skipcache"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/toolcall"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/toolrepair"
)

// suppressedAttemptError marks a MODEL-layer attempt suppression (a
// model-attributable wall live). Its 429 is FABRICATED — no upstream
// answered — so the common-status agreement must ignore it and let a
// real co-failure's status surface (D6).
type suppressedAttemptError struct{ model string }

func (e *suppressedAttemptError) Error() string {
	return fmt.Sprintf("model %s suppressed by model-layer skip cache", e.model)
}

// isSuppressedAttempt reports whether err is the synthetic suppression
// marker (never an observed upstream error).
func isSuppressedAttempt(err error) bool {
	var s *suppressedAttemptError
	return errors.As(err, &s)
}

// newProviderClient is a variable that can be overridden in tests to inject mock providers
var newProviderClient = providers.NewProvider

// newProviderClientWithAPIType is the construction seam for the responses
// wire adapter (T1.16 / E2). A "responses" api_type routes through the stage
// A factory (providers.NewProviderWithAPIType) which overlays the Responses
// wire on an OpenAI-based identity; every OTHER api_type (including "" —
// the primary path) routes through the newProviderClient VAR so the ~14
// existing test stubs keep applying and the primary path stays
// byte-identical. The empty/non-responses branch MUST call the VAR, not
// providers.NewProvider directly.
//
// api-type-01 (2026-12-11): the seam is reached with "responses" from
// EVERY leg of a responses-flagged row (dual-wire-upstream D1 — the
// attempted row determines the wire): the non-secondary leg — main,
// fallback hop or cred-failover — whether or not the row also names a
// secondary upstream, and the secondary hedge leg when it does (v211).
// Rows whose flag is not "responses" still pass "" on the primary path
// and the normalized swap-read value on the secondary path, so the ""
// lane stays byte-identical to v211.
var newProviderClientWithAPIType = func(providerType, apiKey, baseURL, apiType string) (providers.Provider, error) {
	if apiType == models.APITypeResponses {
		return providers.NewProviderWithAPIType(providerType, apiKey, baseURL, apiType)
	}
	return newProviderClient(providerType, apiKey, baseURL)
}

// flatCredentialRefs returns the FLATTENED credential refs of a model
// config (credential-groups / T-23d, A-2).
//
// A GROUP reference is expanded into its members by the ONE
// authoritative flattening seam
// (models.ModelsConfigInterface.FlattenCredentialRefs — purely
// in-memory, NO DB query, safe to call on hot paths). A group-free
// model flattens to its own raw list, so a plain model's behaviour is
// byte-identical.
//
// pkg/proxy NEVER imports pkg/store/database (the §g import guard) —
// the seam is reached through the interface only. No group OBJECT or
// group TYPE ever enters this package: the seam hands back plain
// []models.CredentialRef (the same shape as the raw list, group
// references already expanded away).
func flatCredentialRefs(modelsCfg models.ModelsConfigInterface, mc *models.ModelConfig) []models.CredentialRef {
	if modelsCfg == nil || mc == nil {
		return nil
	}
	return modelsCfg.FlattenCredentialRefs(mc)
}

// flatCredentialCount returns the number of FLATTENED credential refs
// of a model config (credential-groups / T-23d, A-2) — the count the
// credential-rotation gates must read.
func flatCredentialCount(modelsCfg models.ModelsConfigInterface, mc *models.ModelConfig) int {
	return len(flatCredentialRefs(modelsCfg, mc))
}

// raceIntProviderIsMiniMax returns true iff the resolved internal model
// has a primary credential (Credentials[0]) that resolves to a MiniMax
// credential. modelID is the upstream model id from the race
// coordinator. modelCfg may be nil for the call before
// resolveInternalConfig runs; we re-resolve by ID to keep the helper
// stateless. Used by the race-internal twin A gate (P1-8 a).
func raceIntProviderIsMiniMax(cfg *ConfigSnapshot, modelID string) bool {
	if cfg == nil || cfg.ModelsConfig == nil || modelID == "" {
		return false
	}
	// P0 shadowfix — resolve by ROW IDENTITY (directGetModel →
	// GetModelNative), not by the client-facing claims-first GetModel.
	// This is an EXECUTION-resolution read of the attempt's model row:
	// when the attempt's model ID is a member ID claimed by its own
	// group (the day-1 self-shadow shape coding-group[coding]), the
	// claims-first read returned the GROUP row (no credentials) and
	// this gate answered "not MiniMax" — the interleaved-thinking
	// split was then skipped for that member only. The client-facing
	// seam (the handler's model resolution) is untouched, so plain
	// shadow routing is unchanged.
	mc := directGetModel(cfg, modelID)
	if mc == nil {
		return false
	}
	// A-2 (credential-groups / T-23d): the primary credential is read
	// from the FLATTENED list — for a group-primary model that is the
	// group's first member, whose provider IS the group provider. The
	// RAW read (PrimaryCredentialID) returned "" for a group ref, so
	// the MiniMax reasoning-split gate was silently skipped for every
	// group-primary model.
	flatCreds := flatCredentialRefs(cfg.ModelsConfig, mc)
	if len(flatCreds) == 0 {
		return false
	}
	primaryCredentialID := flatCreds[0].CredentialID
	if primaryCredentialID == "" {
		return false
	}
	cred := cfg.ModelsConfig.GetCredential(primaryCredentialID)
	if cred == nil {
		return false
	}
	return strings.ToLower(cred.Provider) == strings.ToLower(string(providers.ProviderMiniMax))
}

// executeRequest performs the actual HTTP call to upstream
// and streams the response into the request's buffer.
// It checks if the model is internal and routes accordingly.
//
// interleaved is the X-Proxy-Interleaved-Thinking flag carried from the
// race coordinator. Drives the MiniMax reasoning_details split-mode gate
// inside the executed sub-paths; flag-absent calls short-circuit the gate
// (H5) so non-MiniMax / non-flagged requests stay byte-identical.
//
// conversationKey (Phase 3 / Task 4) is the per-request affinity key
// from the post-auth wiring site (handler.go:401+). Threaded through to
// the resolver seam (ResolveInternalConfigWithAffinity).
//
// engine (Phase 3 / Task 6) is the optional Load-Balancing engine
// (nil-safe per W-3 / E-3). Used by the post-resolution publish site
// (W-1) to choose between "publish model_credential_selected" (the
// engine stored a binding) and "do nothing" (the engine returned a
// pinned-existing binding, or no engine at all).
//
// onCredentialSelected (Phase 3 / Task 6) is the callback that emits
// model_credential_selected with the result struct. Calling it here
// keeps the publish at "single source of truth" — only this path
// publishes, never the /v1/messages paths.
func executeRequest(
	ctx context.Context,
	cfg *ConfigSnapshot,
	originalReq *http.Request,
	rawBody []byte,
	req *upstreamRequest,
	interleaved bool,
	conversationKey string,
	engine *credentiallb.Engine,
	onCredentialSelected func(modelID string, cred models.ResolvedCredential),
) error {
	req.MarkStarted()

	// Stash the inputs the resolvers and the publish site need on the
	// per-attempt struct (upstreamRequest has no extra fields; threading
	// through the function signature is the simplest). The publish site
	// consults req.resolved.NewlyBound after the internal execution
	// returns; the conversationKey + engine are reused by both resolution
	// sites (secondary + primary fallback).
	if req != nil {
		req.conversationKey = conversationKey
		req.engine = engine
		req.onCredentialSelected = onCredentialSelected
	}

	// Check if this model uses internal upstream
	// Note: ModelsConfig may be nil in tests, so check first
	if cfg.ModelsConfig != nil {
		modelConfig := directGetModel(cfg, req.modelID)

		if modelConfig != nil && modelConfig.Internal {
			err := executeInternalRequest(ctx, cfg, rawBody, req, interleaved)
			// Phase 3 / Task 6 — single-source-of-truth publish
			// site for model_credential_selected. Fires ONLY when:
			//   1. the resolver returned ok (req.resolvedOK), AND
			//   2. the engine returned newlyBound=true (W-1).
			// Per C2: empty-key fresh picks return NewlyBound=false
			// ⇒ no event. Per W-1: pinned-existing reuses return
			// NewlyBound=false ⇒ no event.
			//
			// load-balance-groups / Q15: the SAME publish site
			// fires model_member_selected when the GROUP pick was
			// newly bound (independent of the credential binding's
			// NewlyBound). Members with a chat-kind Internal=true
			// go through this branch.
			publishCredentialSelected(req)
			return err
		}
	}

	// remove-external-upstream P1 (task 3) — the external arm is GONE.
	// This branch is still REACHABLE (R5): the pre-032 group-member
	// window plus dangling fallback-chain names (legacy rows' own chains
	// hold e.g. 'MiniMax-M2.5') can land a non-internal / unresolved
	// modelID here — isServableGroupMember does NOT check Internal
	// (real in code, unreachable-in-prod per the inventory; both facts
	// stated). Return a WELL-FORMED attempt error so the per-attempt
	// path flows into the standard failure machinery (502 envelope via
	// GetFinalErrorInfo) — never a panic, never an unreachable assert.
	//
	// The load-balance-groups / Q15 member event still fires here for
	// the GROUP pick (when the picked member fails this check) — the
	// publish site owns the member axis (mirror of the deleted
	// external arm's publish-then-return shape; an unresolved member
	// carries the zero ResolvedCredential via resolvedOK=false).
	err := fmt.Errorf("model %q has no internal credential resolution; the external upstream path has been removed", req.modelID)
	publishCredentialSelected(req)
	return err
}

// publishCredentialSelected (Phase 3 / Task 6) fires the
// model_credential_selected event when the engine's NewlyBound flag is
// true for an internal execution. The single-source-of-truth here
// means the race-internal path owns event publication; no other path
// publishes — and an empty conversationKey (W-2 + C2) is
// naturally absorbed because empty-key picks return NewlyBound=false.
//
// load-balance-groups / Q15: the SAME site fires model_member_selected
// when the GROUP pick was newly bound (the group binding's W-1 signal
// — independent of the credential binding's NewlyBound; the n==1
// single-member fast path never fires it, mirroring the credential
// engine's fast-path no-event behavior).
func publishCredentialSelected(req *upstreamRequest) {
	if req == nil {
		return
	}
	// load-balance-groups / Q15: the member event fires regardless
	// of the credential resolution outcome — a member with no
	// resolvable credential (resolvedOK=false) may still have a
	// newlyBound group pick. The payload's upstream_provider/upstream_model
	// carry the resolved values when available (empty when unresolved —
	// no internal resolution exists by construction).
	if req.groupPick != nil && req.groupPick.NewlyBound && req.onMemberSelected != nil {
		cred := req.resolved
		if !req.resolvedOK {
			cred = models.ResolvedCredential{}
		}
		req.onMemberSelected(req.groupPick.MemberID, cred)
	}
	if !req.resolvedOK {
		return
	}
	if req.resolved.NewlyBound && req.onCredentialSelected != nil {
		req.onCredentialSelected(req.modelID, req.resolved)
	}
}

// resolveSpecificInternalCredential (Phase 3 / Task 18 — Round 3b B3)
// resolves the EXACT credentialID handed back by
// engine.ExcludeAndReselect for a modelTypeCredFailover row. It skips
// the affinity seam entirely (a fresh GetOrSelect could re-roll the
// pick — especially on empty-key requests where every engine call
// picks fresh) and mirrors the field derivation of
// store.resolveWithCredential: provider from the credential, baseURL =
// model override > credential default, internal model with peak-hour
// substitution. NewlyBound is false: the rebind/fresh-pick side effect
// already happened inside ExcludeAndReselect; a reselection is not a
// first binding (W-1), so no model_credential_selected fires for it.
func resolveSpecificInternalCredential(cfg *ConfigSnapshot, modelID, credentialID string) (models.ResolvedCredential, bool) {
	if cfg == nil || cfg.ModelsConfig == nil {
		return models.ResolvedCredential{}, false
	}
	modelConfig := directGetModel(cfg, modelID)
	if modelConfig == nil || !modelConfig.Internal {
		return models.ResolvedCredential{}, false
	}
	// Phase 3 / Round 3j C1 belt-and-braces — the reselected credential
	// MUST belong to this model's Credentials list. If it doesn't, the
	// engine handed back a credential for a DIFFERENT model — refusing
	// it here prevents wrong-ACCOUNT billing (running models[1]'s
	// upstream call on models[0]'s account).
	//
	// This refusal is ONE of two layers that together prevent wrong-
	// model serving on credFailover:
	//   - Spawn layer (spawn()'s modelTypeCredFailover case reads
	//     triggerInfo.modelID — Round 3j C1 critical fix) — this is
	//     what makes wrong-model serving IMPOSSIBLE for the rate-limit
	//     trigger path.
	//   - Executor refusal (this block) — defense-in-depth: even if a
	//     wrong-modelID reaches us through a future regression, the
	//     wrong ACCOUNT is still blocked here. Note: the refusal does
	//     NOT itself make wrong-model serving impossible — the
	//     credential-id-mismatch log only proves the spawn fix was
	//     bypassed; the fall-through re-resolve inside executeInternal
	//     could in principle still serve the wrong model on the
	//     correct account if the spawn fix regressed. The spawn fix
	//     is the load-bearing layer.
	//
	// Fall-through on refusal: return (zero, false) and let the
	// existing failure handling in executeInternalRequest surface it.
	//
	// A-2 (credential-groups / T-23d): the membership scan reads the
	// FLATTENED list — a reselected GROUP MEMBER belongs to the model
	// (the group expands into its members), so it is accepted instead
	// of being refused as a "wrong-model spawn".
	credBelongs := false
	for _, ref := range flatCredentialRefs(cfg.ModelsConfig, modelConfig) {
		if ref.CredentialID == credentialID {
			credBelongs = true
			break
		}
	}
	if !credBelongs {
		log.Printf("[LB-FAILOVER] refusing credential %q — not in model %s's Credentials list (possible wrong-model spawn)",
			credentialID, modelID)
		return models.ResolvedCredential{}, false
	}
	cred := cfg.ModelsConfig.GetCredential(credentialID)
	if cred == nil {
		return models.ResolvedCredential{}, false
	}
	baseURL := modelConfig.InternalBaseURL
	if baseURL == "" {
		baseURL = cred.BaseURL
	}
	internalModel := modelConfig.InternalModel
	if peakModel := modelConfig.ResolvePeakHourModel(time.Now()); peakModel != "" {
		log.Printf("[PEAK-HOUR] peak hour active for model %s: using %s instead of %s",
			modelConfig.ID, peakModel, modelConfig.InternalModel)
		internalModel = peakModel
	}
	return models.ResolvedCredential{
		Provider:      cred.Provider,
		APIKey:        cred.APIKey,
		BaseURL:       baseURL,
		InternalModel: internalModel,
		CredentialID:  credentialID,
		NewlyBound:    false, // reselection ≠ first binding (W-1)
	}, true
}

// preferUnmarkedUpstreamCredential is the UPSTREAM-layer READER
// (wi-4d2c8e17 — D1, review #2). Given the credential the resolver
// picked, if its (credential|provider, model) pair is marked in the
// upstream cache and the model has another SERVABLE credential (unmarked
// AND not engine-cooling — quota cooldowns are respected exactly like
// GetOrSelect does), re-resolve to that credential. When no candidate is
// clean it prefers the soonest-recovering one (min of skip-mark expiry
// and engine cooldown expiry). Reordering only: an attempt is never
// excluded (all-marked/all-cooling still attempts) and the group pick /
// chain membership are untouched. Pure w.r.t. engine state — no cooldown
// write, no binding change. engine MAY be nil (legacy/test embeddings:
// cooldown awareness off, marks still honored).
func preferUnmarkedUpstreamCredential(cfg *ConfigSnapshot, engine *credentiallb.Engine, modelID string, cur models.ResolvedCredential) models.ResolvedCredential {
	cache := cfg.UpstreamSkipCache
	if cache == nil || cfg.ModelsConfig == nil {
		return cur
	}
	modelCfg := directGetModel(cfg, modelID)
	if modelCfg == nil || !modelCfg.Internal {
		return cur
	}
	// A-2 (credential-groups / T-23d): the "< 2" gate and the
	// candidate scan read the FLATTENED list — a group-primary model
	// has ONE raw ref but N members, so the skip-cache reorder must
	// run for it and the group members must be reorder candidates.
	flatCreds := flatCredentialRefs(cfg.ModelsConfig, modelCfg)
	if len(flatCreds) < 2 {
		return cur
	}
	wireModel := cur.InternalModel
	if wireModel == "" {
		wireModel = modelID
	}
	if !upstreamCredMarked(cache, cur.CredentialID, cur.Provider, wireModel) {
		return cur
	}

	var soonestID string
	var soonestUntil time.Time
	for _, ref := range flatCreds {
		if ref.CredentialID == "" {
			continue
		}
		provider := ""
		if cred := cfg.ModelsConfig.GetCredential(ref.CredentialID); cred != nil {
			provider = cred.Provider
		}
		marked, markUntil := upstreamCredMarkState(cache, ref.CredentialID, provider, wireModel)
		coolingUntil, cooling := engine.CooldownUntil(modelID, ref.CredentialID)
		if !marked && !cooling {
			if nr, ok := resolveSpecificInternalCredential(cfg, modelID, ref.CredentialID); ok {
				log.Printf("[SKIP-CACHE] upstream reorder: model=%s marked cred=%s → unmarked servable cred=%s", modelID, cur.CredentialID, ref.CredentialID)
				return nr
			}
			continue
		}
		eff := markUntil
		if cooling && (eff.IsZero() || coolingUntil.Before(eff)) {
			eff = coolingUntil
		}
		if soonestID == "" || eff.Before(soonestUntil) {
			soonestID, soonestUntil = ref.CredentialID, eff
		}
	}
	// No clean candidate — still attempt, preferring the
	// soonest-recovering one (skip mark ∨ engine cooldown).
	if soonestID != "" && soonestID != cur.CredentialID {
		if nr, ok := resolveSpecificInternalCredential(cfg, modelID, soonestID); ok {
			log.Printf("[SKIP-CACHE] upstream reorder: model=%s no clean candidate; prefer soonest-recovering cred=%s (recovery in %s)", modelID, soonestID, time.Until(soonestUntil).Round(time.Second))
			return nr
		}
	}
	return cur
}

// upstreamCredMarked reports whether the credential/provider identity is
// marked for the wire model.
func upstreamCredMarked(cache *skipcache.Cache, credID, provider, wireModel string) bool {
	marked, _ := upstreamCredMarkState(cache, credID, provider, wireModel)
	return marked
}

// upstreamCredMarkState returns (marked, soonest-expiry) across the
// credential-scope and provider-scope identities for a wire model.
func upstreamCredMarkState(cache *skipcache.Cache, credID, provider, wireModel string) (bool, time.Time) {
	if cache == nil || wireModel == "" {
		return false, time.Time{}
	}
	var soonest time.Time
	marked := false
	if credID != "" && cache.Marked(skipcache.ScopeCredential, credID, wireModel) {
		marked = true
		if t, ok := cache.SoonestExpiry([]skipcache.Pair{{Scope: skipcache.ScopeCredential, ID: credID}}, wireModel); ok {
			soonest = t
		}
	}
	if provider != "" && cache.Marked(skipcache.ScopeProvider, strings.ToLower(provider), wireModel) {
		marked = true
		if t, ok := cache.SoonestExpiry([]skipcache.Pair{{Scope: skipcache.ScopeProvider, ID: strings.ToLower(provider)}}, wireModel); ok {
			if soonest.IsZero() || t.Before(soonest) {
				soonest = t
			}
		}
	}
	return marked, soonest
}

// toolRepairEventCallback builds the telemetry callback for the race
// NON-STREAM repairer — the events.ToolRepairEvent ("tool_repair") publish
// that the stream path exposes through InternalHandler.eventCallback
// (internal_handler.go:364-368). The callback is nil-safe: a nil bus yields
// a nil callback, which SetRepairer accepts.
func toolRepairEventCallback(cfg *ConfigSnapshot, reqID int) toolrepair.RepairEventCallback {
	bus := cfg.EventBus
	if bus == nil {
		return nil
	}
	return func(stats *toolrepair.RepairStats, results []*toolrepair.RepairResult) {
		if stats == nil {
			return
		}
		details := make([]events.RepairDetail, 0, len(results))
		for _, r := range results {
			if r == nil {
				continue
			}
			details = append(details, events.RepairDetail{
				ToolName:   r.ToolName,
				Success:    r.Success,
				Strategies: strings.Join(r.Strategies, ","),
				Error:      r.Error,
			})
		}
		strategies := make([]string, 0, len(stats.StrategiesUsed))
		for name := range stats.StrategiesUsed {
			strategies = append(strategies, name)
		}
		sort.Strings(strategies)
		bus.Publish(events.Event{
			Type:      "tool_repair",
			Timestamp: time.Now().Unix(),
			Data: events.ToolRepairEvent{
				RequestID:      fmt.Sprintf("%d", reqID),
				TotalToolCalls: stats.TotalToolCalls,
				Repaired:       stats.Repaired,
				Failed:         stats.Failed,
				StrategiesUsed: strategies,
				Duration:       stats.Duration.String(),
				Details:        details,
			},
		})
	}
}

// executeInternalRequest handles requests to internal providers.
//
// interleaved is the X-Proxy-Interleaved-Thinking flag (parsed at handler
// entry, threaded via executeRequest). Drives the MiniMax
// reasoning_details split-mode gate for race-internal; passed down to
// convertToProviderRequest's caller (W6) which decides whether to call
// the translator.
func executeInternalRequest(ctx context.Context, cfg *ConfigSnapshot, rawBody []byte, req *upstreamRequest, interleaved bool) error {
	// wi-4d2c8e17 / ruling 2 — MODEL-layer attempt suppression. A
	// model-attributable wall live on this model means the attempt is
	// skipped at ZERO cost (no upstream call) and the walk proceeds
	// INTO the model's chain. The group pick already chose this model
	// (policy-pure); suppression never changes the pick. A synthetic
	// plain error (NOT a *providers.ProviderError) keeps the failure
	// rotation-INELIGIBLE (no credential thrash) while remaining
	// advance-worthy (not client-attributable) — so the coordinator's
	// Case-1 advances to the chain target.
	if cfg.ModelSkipCache.Marked(req.modelID) {
		req.SetHTTPStatus(http.StatusTooManyRequests)
		log.Printf("[RACE] attempt %d model %s suppressed by model-layer skip cache (model-attributable wall live) — advancing into chain", req.id, req.modelID)
		// D6: a distinguishable synthetic error so the fabricated 429
		// is excluded from the common-status agreement.
		return &suppressedAttemptError{model: req.modelID}
	}

	// Check if we should use secondary upstream model (for modelTypeSecond)
	useSecondary := req.UseSecondaryUpstream()

	// responses-api-adapter / wi-ac82df5d (E3): the SECONDARY binding's
	// upstream wire protocol, hoisted OUT of the secondary block below so
	// it survives to the provider-construction seam. "" on every
	// non-secondary attempt (primary / credFailover). Set with READ/SERVE
	// semantics (models.NormalizeAPIType): an unknown PERSISTED value
	// serves chat_completions with a WARN, never a failure.
	//
	// api-type-01 (2026-12-11) — api_type is a MODEL-LEVEL property and is
	// EFFECTIVE ON ITS OWN: it names the wire protocol the model's upstream
	// speaks, INDEPENDENT of secondary_upstream_model. dual-wire-upstream
	// (2026-12-14, Emperor clarification: the row being attempted
	// determines the upstream protocol) — it binds to EVERY leg of the row:
	//
	//   - the row HAS a secondary upstream ⇒ BOTH legs ride the row's
	//     wire: the PRIMARY leg reads it in the read block below (the old
	//     SecondaryUpstreamModel guard is gone), the SECONDARY leg already
	//     read it in the swap (D2);
	//   - the row has NO secondary upstream ⇒ the PRIMARY leg binds it
	//     (unchanged).
	//
	// primaryAPIType is the PRIMARY leg's binding (read below in a
	// CONFIGURATION-SCOPED step: a cache-enabled hit is an in-memory RLock
	// on the modelscache with no store mutex; a miss or a claim-eviction is
	// ONE store read under the store's read lock; with the cache layer
	// disabled every call is that store read — the read block below carries
	// the full wording). secondaryLeg records WHICH leg this
	// attempt is on: it is set ONLY when the secondary block below swapped
	// the model to the row's SecondaryUpstreamModel (the SECONDARY leg).
	// Every other attempt — including a "second" attempt on a row with no
	// secondary binding — calls the model's OWN upstream and is therefore
	// on the PRIMARY leg.
	var apiType string
	var primaryAPIType string
	var secondaryLeg bool

	// attemptSourceRowFlagged carries the RAW (pre-normalisation)
	// api_type presence of the row this attempt is serving — the D6
	// marker's `source` derivation (`row_flag` vs `default`). It is
	// captured INSIDE the two existing row reads (the secondary swap
	// below and the primary-leg read further down), so the marker
	// needs NO additional model lookup: the doomed-attempt
	// zero-lookups contract (race_api_type_doomed_attempt_test.go)
	// pins exactly one lookup per live attempt. Deriving `source`
	// from the normalised leg apiType instead would mislabel EVERY
	// leg `row_flag` — NormalizeAPIType never returns "" — hence the
	// dedicated raw capture.
	var attemptSourceRowFlagged bool

	var internalModel string
	var resolved models.ResolvedCredential
	var resolvedOK bool

	// Phase 3 / Task 18 (Round 3b B3 + Round 3c C3(1)) — a
	// modelTypeCredFailover row resolves the SPECIFIC reselected
	// credential surfaced by engine.ExcludeAndReselect (pre-resolved at
	// classification time in the coordinator; rides
	// spawnTriggerInfo.credentialID). NOT a fresh GetOrSelect: for
	// empty-key requests a fresh engine call would re-roll the weighted
	// pick and could re-select the just-excluded (cooling) credential.
	if req.reselectedCredentialID != "" && cfg.ModelsConfig != nil {
		resolved, resolvedOK = resolveSpecificInternalCredential(cfg, req.modelID, req.reselectedCredentialID)
		if resolvedOK {
			log.Printf("[LB-FAILOVER] attempt %d using reselected credential %s for model %s",
				req.id, req.reselectedCredentialID, req.modelID)
		}
	}

	// Phase 3 / Task 4 — primary + secondary paths both go through the
	// affinity seam. The secondary path inherits the primary credential
	// (do NOT call the engine a second time per the contract).
	if !resolvedOK && useSecondary && cfg.ModelsConfig != nil {
		modelConfig := directGetModel(cfg, req.modelID)
		if modelConfig != nil && modelConfig.SecondaryUpstreamModel != "" && modelConfig.InternalModel != "" {
			// Resolve credential/provider from primary config, but use secondary model name
			resolved, resolvedOK = cfg.ModelsConfig.ResolveInternalConfigWithAffinity(req.modelID, req.conversationKey)
			if resolvedOK {
				internalModel = modelConfig.SecondaryUpstreamModel
				// E3: read the binding's wire protocol in the SAME step as
				// the model-name swap, so apiType and internalModel always
				// describe the same (secondary) binding.
				apiType = models.NormalizeAPIType(modelConfig.APIType)
				// D6: the raw flag of the row this (secondary-leg)
				// attempt serves. The row is the SAME one the swap
				// read (the secondary inherits the row's own
				// api_type — D2), so no second lookup is needed.
				attemptSourceRowFlagged = modelConfig.APIType != ""
				// api-type-01: this attempt is on the SECONDARY leg — the
				// swap moved the model to the row's SecondaryUpstreamModel,
				// and the row's api_type binds EVERY leg of the row (D1);
				// the swap's read above already carried that wire (D2).
				secondaryLeg = true
				log.Printf("[SECONDARY] Using secondary upstream model %s instead of %s for model %s (api_type=%s)",
					internalModel, modelConfig.InternalModel, req.modelID, apiType)

				// Publish event for frontend tracking
				if cfg.EventBus != nil {
					cfg.EventBus.Publish(events.Event{
						Type:      "race_secondary_model_used",
						Timestamp: time.Now().Unix(),
						Data: map[string]interface{}{
							"id":              fmt.Sprintf("%d", req.id),
							"model_id":        req.modelID,
							"primary_model":   modelConfig.InternalModel,
							"secondary_model": modelConfig.SecondaryUpstreamModel,
							// Additive (responses-api-adapter): the normalized
							// wire protocol of the secondary binding. No
							// existing consumer reads this key.
							"api_type": apiType,
						},
					})
				}
			}
		}
	}

	// Fallback to normal resolution if secondary not used or not configured
	if !resolvedOK {
		resolved, resolvedOK = cfg.ModelsConfig.ResolveInternalConfigWithAffinity(req.modelID, req.conversationKey)
	}

	// D1 (wi-4d2c8e17) — UPSTREAM-layer reader. Reorder credential
	// PREFERENCE away from a marked (credential|provider, model) pair to
	// an unmarked credential for the same model; if every credential is
	// marked, prefer the soonest-expiring mark. This is an ORDERING
	// input only — an attempt is NEVER excluded (all-marked still
	// attempts) and the group pick / chain are untouched. Skipped for
	// the secondary-model hedge (internalModel != "") and for a
	// credFailover row (its credential was deliberately reselected).
	if resolvedOK && internalModel == "" && req.reselectedCredentialID == "" {
		resolved = preferUnmarkedUpstreamCredential(cfg, req.engine, req.modelID, resolved)
	}

	// Capture the resolution result for the post-completion publish site
	// (Phase 3 / Task 6). The executeRequest caller reads these fields
	// after this function returns and fires the model_credential_selected
	// event when newlyBound=true (the engine's W-1 signal).
	req.resolved = resolved
	req.resolvedOK = resolvedOK

	if !resolvedOK {
		return fmt.Errorf("failed to resolve internal config for model %s", req.modelID)
	}

	// api-type-01 — the PRIMARY leg's binding. Read ONLY when this attempt
	// is on the PRIMARY leg (the secondary block above did not swap the
	// model), for the row the attempt SERVES — req.modelID: the requested
	// row on a main attempt, the hop's row on a fallback, the member row
	// on a group lane. dual-wire-upstream (2026-12-14, Emperor
	// clarification: the row being attempted determines the upstream
	// protocol): the old `mc.SecondaryUpstreamModel == ""` clause is GONE —
	// a row WITH a secondary upstream now binds its PRIMARY leg to its own
	// api_type too, exactly like the secondary leg already did (D2).
	//
	// Placement: AFTER the resolution bail above, so an attempt that failed
	// credential resolution returns before this read — a doomed attempt
	// pays no model lookup (and never reaches provider construction, so it
	// emits no [API-TYPE] marker either).
	//
	// The read is CONFIGURATION-SCOPED. directGetModel is the SAME accessor
	// the secondary path uses. On the default cache-enabled path
	// (CACHE_LAYER_ENABLED on) a hit is an in-memory RLock on the
	// modelscache with no store mutex (the known live hazard: the store's
	// write mutex held across a DB read stalls the request path). It is NOT
	// read-free in every configuration: a cache miss — or an entry a
	// concurrent group write just evicted through the claim-eviction hook
	// — falls through to ONE store read (SQL, under the store's read
	// lock), and with the cache layer disabled EVERY call is that store
	// read. READ/SERVE semantics (models.NormalizeAPIType): absent / null /
	// empty resolve to chat_completions and NEVER rewrite the stored row.
	//
	// The `mc.APIType != ""` guard keeps the "" lane DEAD CODE: an absent /
	// empty flag never reaches NormalizeAPIType, never leaves this block
	// with a non-empty binding, and never reaches the responses lane.
	if !secondaryLeg && cfg.ModelsConfig != nil {
		if mc := directGetModel(cfg, req.modelID); mc != nil && mc.APIType != "" {
			primaryAPIType = models.NormalizeAPIType(mc.APIType)
			// D6: the raw row flag this (primary-leg) attempt
			// serves — captured on the SAME read (no second
			// lookup); the pre-construction [API-TYPE] log that
			// used to live here moved BELOW provider construction
			// so it can report the wire actually used.
			attemptSourceRowFlagged = mc.APIType != ""
		}
	}

	// Phase 3 / Task 18 (Round 3b B3) — a modelTypeCredFailover row
	// resolves the SPECIFIC reselected credential surfaced by
	// engine.ExcludeAndReselect at the coordinator layer (above). The
	// `req.reselectedCredentialID` field is consumed by the executor's
	// primary resolution path (race_executor.go just above) via
	// resolveSpecificInternalCredential — there is NO secondary
	// override to apply here. The downstream provider call below reads
	// `resolved.CredentialID` / `resolved.APIKey` directly, so the
	// reselect already propagates end-to-end. (The original Round-3
	// `if` block was a no-op placeholder from the case-1 prototype
	// and is removed — Round 3j W2.)

	provider := resolved.Provider
	apiKey := resolved.APIKey
	baseURL := resolved.BaseURL
	if internalModel == "" {
		internalModel = resolved.InternalModel
	}

	// E4/T1.16 — the responses lane is active on EVERY leg of a row whose
	// api_type carries the "responses" wire protocol (dual-wire-upstream
	// D1 — the attempted row determines the wire):
	//
	//   - the non-secondary leg — main, fallback hop or cred-failover —
	//     of a "responses" row, with or without a secondary upstream
	//     (api-type-01: primaryResponses below, read from the row the
	//     attempt serves — req.modelID);
	//   - the SECONDARY leg of such a row (v211 — the swap read the row's
	//     own flag into apiType, D2).
	//
	// A row whose flag does NOT carry "responses" leaves this false, so the
	// seam routes through the newProviderClient VAR and the lane stays
	// byte-identical to v211.
	//
	// primaryResponses is the api-type-01 branch. dual-wire-upstream:
	// it is LIVE for any row whose api_type is "responses" on a
	// non-secondary attempt — with or without a secondary upstream
	// (primaryAPIType is only ever non-empty when the stored flag is
	// non-empty, and only "responses" opens the branch).
	primaryResponses := !secondaryLeg && primaryAPIType == models.APITypeResponses
	useResponses := (useSecondary && apiType == models.APITypeResponses) || primaryResponses

	// The construction seam's apiType argument: "" on a primary path
	// whose row carries no responses flag (never "chat_completions" —
	// the "" lane stays byte-identical to v211 for those rows), the
	// normalized SECONDARY binding's value on the secondary path, and
	// "responses" on a primary leg whose ROW binds the responses wire —
	// with or without a secondary upstream (dual-wire-upstream D1).
	seamAPIType := apiType
	if primaryResponses {
		seamAPIType = models.APITypeResponses
	}

	// Create provider client. The api_type-aware seam overlays the
	// Responses wire when useResponses; otherwise it delegates to the
	// newProviderClient VAR (byte-identical primary path, test stubs intact).
	providerClient, err := newProviderClientWithAPIType(provider, apiKey, baseURL, seamAPIType)
	if err != nil {
		return fmt.Errorf("failed to create provider: %w", err)
	}

	// D6 (dual-wire-upstream) — ONE [API-TYPE] marker per attempt, emitted
	// AFTER provider construction so `wire` reports the wire ACTUALLY used
	// (a construction failure returns above with zero markers: the error
	// path is the signal). Replaces the pre-construction log in the
	// primary-leg read block.
	//
	// Field derivations:
	//   client_model  — the row this attempt serves (req.modelID: the
	//                   coordinator's pick; on a group lane the MEMBER row).
	//   internal_model— the upstream model name after the leg's swap
	//                   (the secondary name on a secondary attempt).
	//   leg           — main | secondary | fallback | cred-failover. A
	//                   "second" attempt whose swap did not happen serves
	//                   the primary binding, so it reports main.
	//   wire          — NormalizeAPIType(seamAPIType): post-construction
	//                   truth (seam "" ⇒ chat_completions).
	//   provider      — the provider identity the client was built for.
	//   norm          — the normalisation actually applied on this
	//                   attempt: wire_stringify on the responses lane
	//                   (the adapter stringifies inherently — NOT none),
	//                   chat_stringify when the D5 call site below will
	//                   normalise (chat wire + proven converter), none
	//                   otherwise.
	//   source        — row_flag | default, from the RAW (pre-
	//                   normalisation) row flag captured during the
	//                   existing reads above (attemptSourceRowFlagged):
	//                   deriving it from the normalised leg apiType
	//                   would mislabel every leg row_flag.
	chatWireConverter := false
	if conv, ok := providerClient.(providers.ChatToResponsesConverter); ok {
		chatWireConverter = conv.ChatToResponsesConverter()
	}
	attemptLeg := "main"
	switch {
	case secondaryLeg:
		attemptLeg = "secondary"
	case req.modelType == modelTypeCredFailover:
		attemptLeg = "cred-failover"
	case req.modelType == modelTypeFallback:
		attemptLeg = "fallback"
	}
	attemptNorm := "none"
	switch {
	case useResponses:
		attemptNorm = "wire_stringify"
	case chatWireConverter:
		attemptNorm = "chat_stringify"
	}
	attemptSource := "default"
	if attemptSourceRowFlagged {
		attemptSource = "row_flag"
	}
	log.Printf(apiTypeMarkerFormat,
		req.modelID, internalModel, attemptLeg, models.NormalizeAPIType(seamAPIType), provider, attemptNorm, attemptSource)

	// opencode-go attribution (opencode-go commission): attach the
	// provider-native x-opencode-session + User-Agent headers. Kind-
	// checked no-op for every other provider. The session id derives
	// from the request's conversationKey (threaded handler →
	// coordinator → executeRequest → req) — a pure function of it, so
	// every race attempt / credential-failover re-drive of THIS request
	// re-derives the SAME session id (retry-stable ses_ contract).
	providers.AttachOpenCodeGoAttribution(providerClient, req.conversationKey, req.modelID, resolved.CredentialID)

	log.Printf("[DEBUG] Race attempt %d calling internal provider: %s (model=%s, baseURL=%s, credential_id=%s)", req.id, provider, internalModel, baseURL, resolved.CredentialID)

	// Parse request body
	var bodyMap map[string]interface{}
	if err := json.Unmarshal(rawBody, &bodyMap); err != nil {
		return fmt.Errorf("failed to parse request body: %w", err)
	}

	// Check if streaming
	isStream := false
	if stream, ok := bodyMap["stream"].(bool); ok {
		isStream = stream
	}

	// P1-8(a) gate widening (fix/minimax-reasoning-translation-gate):
	// the MiniMax reasoning translation must fire whenever the client
	// ECHOED `reasoning_content` in messages — not only when they
	// opted-in via X-Proxy-Interleaved-Thinking. On a fallback the
	// proxy chose MiniMax, so a client that never heard of the
	// header still needs its reasoning_content translated to
	// reasoning_details + reasoning_split=true. Empty string does
	// NOT count (matches TranslateMessagesReasoning's empty-skip).
	hasReasoning := translator.HasReasoningContent(bodyMap)

	// P1-8(a): twin A — gate runs in this CALLER of convertToProviderRequest
	// per W6 (converter stays pure). When the gate fires, the translator
	// mutates bodyMap in place (top-level reasoning_split + per-message
	// reasoning_details) BEFORE the converter hydrates the typed
	// *ChatCompletionRequest; the converter then carries the mutations
	// through map→struct hydration (D1 reasoning_details on ChatMessage +
	// top-level reasoning_split is set by the caller after convertRequest
	// returns — see the typed-field setter below).
	if (interleaved || hasReasoning) && raceIntProviderIsMiniMax(cfg, req.modelID) && !useResponses {
		if err := translator.TranslateRequestBody(bodyMap); err != nil {
			return fmt.Errorf("race-internal translator: %w", err)
		}
	}

	// Convert to provider request
	providerReq, err := convertToProviderRequest(bodyMap, internalModel)
	if err != nil {
		// toolcall-buffer-integrity: an unpairable tool-call id is a
		// CLIENT-ATTRIBUTABLE validation failure. Stamp the 400 on the
		// attempt so the coordinator surfaces it verbatim (the existing
		// invalid_request_error envelope) instead of masking it as a
		// 502 — the same posture the F2 client-attributable 400s take
		// (race_coordinator.go GetFinalErrorInfo). No upstream is
		// contacted: the conversion happens BEFORE the provider call.
		if errors.Is(err, ErrInvalidToolCallID) {
			req.SetHTTPStatus(http.StatusBadRequest)
			log.Printf("[WARN] rejecting request with an unpairable tool-call id: %v", err)
		}
		return fmt.Errorf("failed to convert request: %w", err)
	}

	// D5 (dual-wire-upstream) — chat-wire tool-output normalisation for a
	// chat→Responses converter upstream (opencode-go). Such an upstream
	// rejects a non-string tool-result content on the CHAT wire, so every
	// tool-role message's content is stringified through
	// providers.NormalizeChatToolOutput (the responses wire's own
	// rendering) BEFORE the request leaves. Gated on !useResponses: the
	// Responses lane stringifies inherently (norm=wire_stringify), and a
	// converter is never consulted there. Providers without the optional
	// ChatToResponsesConverter capability (chatWireConverter=false) keep
	// the byte-identical pass-through — the typed messages are not
	// touched at all.
	//
	// Placement: on the TYPED request (the sole producer of the outbound
	// body), NOT on the raw bodyMap — the raw map feeds the translator
	// gates above and the events replay; mutating it here would change
	// what those consumers see.
	if !useResponses && chatWireConverter {
		for i := range providerReq.Messages {
			if providerReq.Messages[i].Role == "tool" {
				providerReq.Messages[i].Content = providers.NormalizeChatToolOutput(providerReq.Messages[i].Content, chatWireConverter)
			}
		}
	}

	// P1-8(d) on race-internal (typed-field setter — the remaining twin
	// after the escalation-lane removal). When the gate fired above, bodyMap now
	// carries reasoning_split at the top level.
	//
	// This typed setter is REQUIRED, not belt-and-suspenders:
	// convertToProviderRequest does not propagate top-level reasoning_split
	// from bodyMap into the typed struct, so without this explicit
	// assignment providerReq.ReasoningSplit would stay nil and
	// json.Marshal(req) would drop the field via omitempty whenever the
	// struct is re-marshalled (logging, future typed sites, etc.).
	//
	// P1-8(d) gate widening (fix/minimax-reasoning-translation-gate):
	// condition MUST mirror the TranslateRequestBody gate above —
	// translation without the typed ReasoningSplit is an untested
	// half-state (the known-good ensemble path always has both).
	if (interleaved || hasReasoning) && raceIntProviderIsMiniMax(cfg, req.modelID) && !useResponses && providerReq.ReasoningSplit == nil {
		t := true
		providerReq.ReasoningSplit = &t
	}

	// T1.10b (B4/B3) — responses-lane request-construction gates, applied
	// AFTER convertToProviderRequest because that converter has zero read
	// sites for top_p / metadata / reasoning_effort, never reads
	// max_completion_tokens, and Anthropic-mangles tool_choice. These keys
	// are re-applied from the raw body map (the proven ReasoningSplit-setter
	// pattern). Gated on useResponses: every non-responses lane stays
	// byte-identical (these fields stay nil ⇒ omitempty).
	if useResponses {
		if v, ok := bodyMap["reasoning_effort"].(string); ok && v != "" {
			providerReq.ReasoningEffort = v
		}
		if v, ok := bodyMap["top_p"].(float64); ok {
			providerReq.TopP = &v
		}
		if v, ok := bodyMap["metadata"].(map[string]interface{}); ok {
			providerReq.Metadata = v
		}
		// max_completion_tokens → MaxTokens ONLY when max_tokens did not
		// already set it (D2: max_tokens wins).
		if providerReq.MaxTokens == nil {
			if v, ok := bodyMap["max_completion_tokens"].(float64); ok {
				maxCompletionTokens := int(v)
				providerReq.MaxTokens = &maxCompletionTokens
			}
		}
		// B3 — tool_choice gate: replace the Anthropic-mangled value
		// (none→auto, required→any, named→{type:"tool"}) with the
		// CC-native value from the raw body, so `none` reaches the
		// provider as `none` (the ResponsesProvider maps the native
		// domain: "auto"/"none"/"required" literals and
		// {type:"function",function:{name}}).
		if tc, exists := bodyMap["tool_choice"]; exists {
			providerReq.ToolChoice = tc
		}
		// R2/AC-STRICT-1 — carry tools[].function.strict onto the typed
		// tool so the ResponsesProvider flattens it onto the wire. The
		// shared converter (convertToProviderRequest) never reads strict,
		// so without this gated post-conversion setter a client's
		// strict:true/false is silently dropped. This is the same B4
		// mechanism used for reasoning_effort/top_p/metadata above: gated
		// on useResponses, so every non-responses lane keeps its
		// byte-identical body (nil Strict ⇒ omitempty drops the key).
		//
		// Match by function NAME, not by index. Today's
		// convertToProviderRequest allocates len(tools) and fills it
		// index-by-index, so positional order DOES hold there; but the
		// ResponsesProvider drops non-function tools LATER (responsesTools
		// skips non-"function" entries), and a future converter change could
		// drop entries too — either would decouple raw-body position from the
		// typed slice. Name matching is exact for unique names regardless, and
		// the from-cursor below consumes duplicate names IN ORDER, so two
		// same-named functions get their own strict values rather than both
		// writing the first typed entry. strict:false is a real value and is
		// carried as false; an absent or non-bool key leaves Strict nil (key
		// omitted).
		if tools, ok := bodyMap["tools"].([]interface{}); ok {
			from := 0
			for _, t := range tools {
				tMap, ok := t.(map[string]interface{})
				if !ok {
					continue
				}
				fn, ok := tMap["function"].(map[string]interface{})
				if !ok {
					continue
				}
				name, _ := fn["name"].(string)
				if name == "" {
					continue
				}
				strictVal, ok := fn["strict"].(bool)
				if !ok {
					continue
				}
				// Consume matches in order: resume each scan where the
				// previous match left off, so duplicate function names map to
				// successive typed entries (last-write-wins would lose data).
				for i := from; i < len(providerReq.Tools); i++ {
					if providerReq.Tools[i].Function.Name == name {
						s := strictVal
						providerReq.Tools[i].Function.Strict = &s
						from = i + 1
						break
					}
				}
			}
		}
		// `user` — the typed request carries User (interface.go) and the
		// ResponsesProvider forwards it under the same key, but the shared
		// converter never reads body["user"]. Same gated one-line read
		// (nil ⇒ key omitted on every non-responses lane).
		if v, ok := bodyMap["user"].(string); ok && v != "" {
			providerReq.User = v
		}
	}

	// E8/W6 — on every NON-responses lane the encrypted-reasoning blob
	// (ReasoningDetailEntry.Data) must never re-marshal into an outbound
	// chat-completions body. Two rules:
	//
	//   (a) DROP a "reasoning.encrypted" entry that carries a non-empty
	//       Data — the client-echoed blob (the W6 carve-out) never rides
	//       out.
	//   (b) CLEAR Data on every OTHER kept entry while preserving the
	//       entry and its remaining fields. The Data field is new on this
	//       struct (stage A), so before its introduction the field did
	//       not exist and a client-fabricated `{"type":"reasoning.text",
	//       "data":"x"}` re-marshalled WITHOUT a `data` key. Clearing
	//       Data restores that exact pre-change byte shape for every
	//       entry type; a no-Data entry (the MiniMax reasoning.text
	//       shape) is untouched (Data already ""), and a request with no
	//       reasoning_details is untouched byte-for-byte.
	//
	// On the responses lane nothing is stripped: the encrypted blob MUST
	// replay as a reasoning input item.
	if !useResponses {
		for i := range providerReq.Messages {
			details := providerReq.Messages[i].ReasoningDetails
			if len(details) == 0 {
				continue
			}
			kept := details[:0]
			for _, d := range details {
				if d.Type == providers.ReasoningEncryptedType && d.Data != "" {
					continue // (a) drop the encrypted blob
				}
				d.Data = "" // (b) restore the pre-change no-data shape
				kept = append(kept, d)
			}
			providerReq.Messages[i].ReasoningDetails = kept
		}
	}

	if isStream {
		// Detect provider for normalization context
		provider := normalizers.DetectProvider(cfg.ModelsConfig, req.modelID)
		normCtx := normalizers.NewContext(provider, fmt.Sprintf("%d", req.id))
		normalizers.GetRegistry().ResetAll(normCtx)
		return handleInternalStream(ctx, providerClient, providerReq, req, internalModel, normCtx, cfg.ToolRepair, cfg.StreamDeadline, rawBody, useResponses)
	}

	// remove-external-upstream P5: wire the tool-call repairer onto the
	// provider for the NON-STREAM path only. Capability-interface assertion
	// (B2): both *OpenAIProvider and *ResponsesProvider implement
	// RepairerSetter, so non-stream tool repair lands on the responses wire.
	// (Streaming repair is owned by the toolcall buffer in
	// handleInternalStream, so it is deliberately NOT wired here.)
	if cfg.ToolRepair.Enabled {
		if setter, ok := providerClient.(providers.RepairerSetter); ok {
			setter.SetRepairer(toolrepair.NewRepairer(&cfg.ToolRepair), toolRepairEventCallback(cfg, req.id))
		}
	}
	return handleInternalNonStream(ctx, providerClient, providerReq, req, internalModel, rawBody)
}

// handleInternalNonStream handles non-streaming requests for internal providers
func handleInternalNonStream(ctx context.Context, provider providers.Provider, req *providers.ChatCompletionRequest, upstreamReq *upstreamRequest, internalModel string, rawBody []byte) error {
	resp, err := provider.ChatCompletion(ctx, req)
	if err != nil {
		// Extract HTTP status from ProviderError if available
		if providerErr, ok := err.(*providers.ProviderError); ok && providerErr.StatusCode > 0 {
			upstreamReq.SetHTTPStatus(providerErr.StatusCode)
		}
		return err
	}

	// Extract usage from response and store it
	if resp.Usage.PromptTokens > 0 || resp.Usage.CompletionTokens > 0 || resp.Usage.TotalTokens > 0 {
		upstreamReq.SetUsage(&TokenUsage{
			PromptTokens:     resp.Usage.PromptTokens,
			CompletionTokens: resp.Usage.CompletionTokens,
			TotalTokens:      resp.Usage.TotalTokens,
		})
	}

	// Marshal response to JSON
	data, err := json.Marshal(resp)
	if err != nil {
		return fmt.Errorf("failed to marshal response: %w", err)
	}

	// If provider didn't return usage, use fallback token counting
	if usage := upstreamReq.GetUsage(); usage == nil || (usage.PromptTokens == 0 && usage.CompletionTokens == 0 && usage.TotalTokens == 0) {
		if token.FallbackEnabled() {
			tokenizer := token.GetTokenizer()
			// Convert bodyMap back to rawBody for fallback counting
			reqBody, _ := json.Marshal(req)
			promptTokens, err := tokenizer.CountPromptTokens(reqBody, internalModel)
			if err != nil {
				log.Printf("[DEBUG][fallback-token-count] error counting prompt tokens: %v, model=%s", err, internalModel)
			}
			// Extract completion text from the response we already have
			var respMap map[string]interface{}
			json.Unmarshal(data, &respMap)
			var completionText string
			if choices, ok := respMap["choices"].([]interface{}); ok && len(choices) > 0 {
				if choice, ok := choices[0].(map[string]interface{}); ok {
					if msg, ok := choice["message"].(map[string]interface{}); ok {
						if content, ok := msg["content"].(string); ok {
							completionText = content
						}
					}
				}
			}
			completionTokens, err := tokenizer.CountCompletionTokens(completionText, internalModel)
			if err != nil {
				log.Printf("[DEBUG][fallback-token-count] error counting completion tokens: %v, model=%s", err, internalModel)
			}
			upstreamReq.SetUsage(&TokenUsage{
				PromptTokens:     promptTokens,
				CompletionTokens: completionTokens,
				TotalTokens:      promptTokens + completionTokens,
			})
			log.Printf("[DEBUG][fallback-token-count] internal non-streaming: model=%s prompt=%d completion=%d total=%d",
				internalModel, promptTokens, completionTokens, promptTokens+completionTokens)
		}
	}

	// Add the response as a single chunk. D5 (wi-4d2c8e17): ONLY count
	// it as model CONTENT when a choice carries usable output (non-empty
	// text, tool_calls, reasoning content/details). A non-stream 200
	// whose choices are all empty is framing only — Add (not AddContent)
	// so the execute()-level empty-response guard treats it as a failure
	// and the chain advances (mirror of the stream-lane F3 fix).
	buf := upstreamReq.GetBuffer()
	if responseHasUsableContent(resp) {
		if !buf.AddContent(data) {
			return fmt.Errorf("buffer limit exceeded: non-streaming response for model %s", internalModel)
		}
	} else {
		if !buf.Add(data) {
			return fmt.Errorf("buffer limit exceeded: non-streaming response for model %s", internalModel)
		}
	}

	return nil
}

// usableModelOutput is the ONE usable-content predicate shared by BOTH
// protocol lanes (F3 parity — the race lane's winner gate and the
// Anthropic walk's content gate). Semantics: non-empty text, tool calls,
// or reasoning output are a usable win. An agentic response with ONLY
// tool_calls or reasoning IS a legitimate win — text is NOT required.
func usableModelOutput(text, reasoning string, toolCalls, reasoningDetails int) bool {
	if strings.TrimSpace(text) != "" || strings.TrimSpace(reasoning) != "" {
		return true
	}
	return toolCalls > 0 || reasoningDetails > 0
}

// responseHasUsableContent reports whether a non-stream completion
// carries forwardable model output. Delegates to usableModelOutput per
// choice (the shared lane predicate), plus the finish_reason shapes a
// client must still receive (fix-round #1): a `content_filter` (or
// `length`) completion IS the answer the upstream gave — withholding it
// would trade a filtered/empty-but-terminal completion for a 502.
func responseHasUsableContent(resp *providers.ChatCompletionResponse) bool {
	if resp == nil {
		return false
	}
	for i := range resp.Choices {
		ch := &resp.Choices[i]
		switch ch.FinishReason {
		case "content_filter", "length":
			// The upstream delivered its terminal answer (possibly with
			// empty content) — that IS the completion to forward.
			return true
		}
		msg := ch.Message
		if msg == nil {
			msg = ch.Delta
		}
		if msg == nil {
			continue
		}
		if usableModelOutput(contentString(msg.Content), msg.ReasoningContent, len(msg.ToolCalls), len(msg.ReasoningDetails)) {
			return true
		}
		switch c := msg.Content.(type) {
		case []providers.ContentPart:
			if len(c) > 0 {
				return true
			}
		case []interface{}:
			if len(c) > 0 {
				return true
			}
		}
	}
	return false
}

// contentString extracts the string form of a ChatMessage Content when
// it is one (multimodal arrays are handled by the caller).
func contentString(content interface{}) string {
	if s, ok := content.(string); ok {
		return s
	}
	return ""
}

// handleInternalStream handles streaming requests for internal providers.
//
// useResponses is the lane flag: true when the leg carrying this attempt
// (secondary when present, otherwise primary) speaks responses. Every
// responses-lane touch below is guarded on it, so a chat-completions
// attempt (useResponses=false) is byte-identical to the pre-widening
// renderer.
func handleInternalStream(ctx context.Context, provider providers.Provider, req *providers.ChatCompletionRequest, upstreamReq *upstreamRequest, internalModel string, normCtx *normalizers.NormalizeContext, toolRepairConfig toolrepair.Config, streamDeadline time.Duration, rawBody []byte, useResponses bool) error {
	// Snapshot the buffer once: Cancel() (client disconnect) releases the
	// buffer field concurrently (cleanup sets it to nil), so this handler
	// must never re-read upstreamReq.buffer after this point. The snapshot
	// stays valid after Close() — Add returns false, GetAllRawBytesOnce
	// still returns the buffered chunks (regression: nil-deref SIGSEGV in
	// the fallback token-count path).
	buf := upstreamReq.GetBuffer()

	eventCh, err := provider.StreamChatCompletion(ctx, req)
	if err != nil {
		// Extract HTTP status from ProviderError if available
		if providerErr, ok := err.(*providers.ProviderError); ok && providerErr.StatusCode > 0 {
			upstreamReq.SetHTTPStatus(providerErr.StatusCode)
		}
		return err
	}

	upstreamReq.MarkStreaming()

	// Track state for proper streaming format
	firstChunk := true
	nextToolCallIndex := 0
	seenToolCallIDs := make(map[string]int)

	// writeRoleChunk emits the standalone CC role chunk (delta.role =
	// assistant, no content). It is used by the responses lane only, to
	// prepend the role on a reasoning-first or tool-first stream — the
	// content arm emits role inline with its first delta, but the thinking
	// and tool arms never did (GAP-1). Server-built and deterministic, so it
	// is not run through the normalizers.
	writeRoleChunk := func() error {
		roleChunk := map[string]interface{}{
			"id":      fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
			"object":  "chat.completion.chunk",
			"created": time.Now().Unix(),
			"model":   internalModel,
			"choices": []map[string]interface{}{
				{"index": 0, "delta": map[string]interface{}{"role": "assistant"}},
			},
		}
		roleData, _ := json.Marshal(roleChunk)
		if !buf.AddContent([]byte(fmt.Sprintf("data: %s\n", roleData))) {
			return fmt.Errorf("buffer limit exceeded: role chunk for model %s", internalModel)
		}
		return nil
	}

	// Create tool call buffer with integrated repair
	// This replaces the separate accumulator + post-stream repair pattern
	// Repair happens during streaming when tool calls are emitted
	var toolCallBuffer *toolcall.ToolCallBuffer
	if toolRepairConfig.Enabled {
		toolCallBuffer = toolcall.NewToolCallBufferWithRepair(
			5*1024*1024, // 5MB default
			internalModel,
			fmt.Sprintf("%d", upstreamReq.id),
			&toolRepairConfig,
		)
	} else {
		// Buffer without repair (repair disabled)
		// This is still needed to accumulate chunked tool call arguments
		toolCallBuffer = toolcall.NewToolCallBuffer(
			5*1024*1024, // 5MB default
			internalModel,
			fmt.Sprintf("%d", upstreamReq.id),
		)
	}

	for event := range eventCh {
		// Check for context cancellation or explicit cancellation
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		// Check if the request was cancelled to exit promptly
		// This ensures the goroutine exits immediately when Cancel() is called,
		// even if context cancellation hasn't propagated yet
		if upstreamReq.IsCancelled() {
			return context.Canceled
		}

		switch event.Type {
		case "content":
			// Write SSE data event
			// OpenAI streaming format: role is only present in FIRST chunk
			// Use map to control exactly what gets serialized (avoid zero-value string issue)
			var data []byte
			if firstChunk {
				// First chunk includes role
				chunk := map[string]interface{}{
					"id":      fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
					"object":  "chat.completion.chunk",
					"created": time.Now().Unix(),
					"model":   internalModel,
					"choices": []map[string]interface{}{
						{
							"index": 0,
							"delta": map[string]interface{}{
								"role":    "assistant",
								"content": event.Content,
							},
						},
					},
				}
				data, _ = json.Marshal(chunk)
			} else {
				// Subsequent chunks: NO role field at all (not even empty string)
				chunk := map[string]interface{}{
					"id":      fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
					"object":  "chat.completion.chunk",
					"created": time.Now().Unix(),
					"model":   internalModel,
					"choices": []map[string]interface{}{
						{
							"index": 0,
							"delta": map[string]interface{}{
								"content": event.Content,
							},
						},
					},
				}
				data, _ = json.Marshal(chunk)
			}
			line := fmt.Sprintf("data: %s\n", data)
			// Apply normalization to ensure consistent format
			normalizedLine, modified, normalizerName := normalizers.NormalizeWithContextAndName([]byte(line), normCtx)
			if modified {
				log.Printf("[DEBUG] Race attempt %d (internal): normalized chunk by %s", upstreamReq.id, normalizerName)
			}
			if !buf.AddContent(normalizedLine) {
				return fmt.Errorf("buffer limit exceeded: content chunk for model %s", internalModel)
			}
			firstChunk = false

		case "tool_call":
			// Write tool_call delta
			// Must include index field for each tool call (required for streaming)
			// Use map to control exactly what gets serialized
			if len(event.ToolCalls) > 0 {
				// responses-lane touch #2 — initial-role emission for a
				// tool-first stream: prepend the CC role chunk so the very
				// first client-visible chunk carries delta.role.
				if useResponses && firstChunk {
					if err := writeRoleChunk(); err != nil {
						return err
					}
					firstChunk = false
				}
				toolCalls := make([]map[string]interface{}, len(event.ToolCalls))
				for i, tc := range event.ToolCalls {
					// Use the index from the tool call delta directly.
					// The provider (OpenAI) already assigns correct indices based on the upstream response.
					// Reassigning indices here causes mismatches when arguments chunks don't have IDs.
					index := tc.Index
					if index == 0 && tc.ID == "" && tc.Function.Name == "" {
						// Fallback: if index is 0 but this is actually position-based (no ID, no name),
						// use position-based index as a last resort
						index = i
					}

					// Track seen IDs for debugging/logging purposes only
					if tc.ID != "" {
						if _, seen := seenToolCallIDs[tc.ID]; !seen {
							seenToolCallIDs[tc.ID] = index
							if index >= nextToolCallIndex {
								nextToolCallIndex = index + 1
							}
						}
					}

					toolCalls[i] = map[string]interface{}{
						"index": index,
						"id":    tc.ID,
						"type":  tc.Type,
						"function": map[string]interface{}{
							"name":      tc.Function.Name,
							"arguments": tc.Function.Arguments,
						},
					}
				}
				chunk := map[string]interface{}{
					"id":      fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
					"object":  "chat.completion.chunk",
					"created": time.Now().Unix(),
					"model":   internalModel,
					"choices": []map[string]interface{}{
						{
							"index": 0,
							"delta": map[string]interface{}{
								"tool_calls": toolCalls,
							},
						},
					},
				}
				data, _ := json.Marshal(chunk)
				line := fmt.Sprintf("data: %s\n", data)

				// Apply normalization to ensure consistent format
				normalizedLine, modified, normalizerName := normalizers.NormalizeWithContextAndName([]byte(line), normCtx)
				if modified {
					log.Printf("[DEBUG] Race attempt %d (internal): normalized chunk by %s", upstreamReq.id, normalizerName)
				}

				// Process through tool call buffer with integrated repair
				// The buffer accumulates fragments and repairs when complete
				var chunksToEmit [][]byte
				if toolCallBuffer != nil {
					chunksToEmit = toolCallBuffer.ProcessChunk(normalizedLine)
				} else {
					chunksToEmit = [][]byte{normalizedLine}
				}

				// Add all chunks to buffer
				for _, chunk := range chunksToEmit {
					if !buf.AddContent(chunk) {
						return fmt.Errorf("buffer limit exceeded: tool_call chunk for model %s", internalModel)
					}
				}
			}

		case "thinking":
			// Write thinking/reasoning content (DeepSeek-style reasoning_content field)
			// Use map to control exactly what gets serialized
			// responses-lane touch #2 — initial-role emission for a
			// reasoning-first stream: prepend the CC role chunk so the
			// very first client-visible chunk carries delta.role.
			if useResponses && firstChunk {
				if err := writeRoleChunk(); err != nil {
					return err
				}
				firstChunk = false
			}
			chunk := map[string]interface{}{
				"id":      fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
				"object":  "chat.completion.chunk",
				"created": time.Now().Unix(),
				"model":   internalModel,
				"choices": []map[string]interface{}{
					{
						"index": 0,
						"delta": map[string]interface{}{
							"reasoning_content": event.ReasoningContent,
						},
					},
				},
			}
			data, _ := json.Marshal(chunk)
			line := fmt.Sprintf("data: %s\n", data)
			// Apply normalization to ensure consistent format
			normalizedLine, modified, normalizerName := normalizers.NormalizeWithContextAndName([]byte(line), normCtx)
			if modified {
				log.Printf("[DEBUG] Race attempt %d (internal): normalized chunk by %s", upstreamReq.id, normalizerName)
			}
			if !buf.AddContent(normalizedLine) {
				return fmt.Errorf("buffer limit exceeded: thinking chunk for model %s", internalModel)
			}

		case "done":
			// Flush any remaining buffered tool calls with repair
			if toolCallBuffer != nil {
				flushChunks := toolCallBuffer.Flush()
				for _, chunk := range flushChunks {
					if !buf.AddContent(chunk) {
						log.Printf("[WARN] Race attempt %d (internal): failed to flush tool call chunk", upstreamReq.id)
					}
				}

				// Log repair stats if any repairs occurred
				stats := toolCallBuffer.GetRepairStats()
				if stats.Attempted > 0 {
					log.Printf("[TOOL-BUFFER] Race attempt %d (internal): Repair stats: attempted=%d, success=%d, failed=%d",
						upstreamReq.id, stats.Attempted, stats.Successful, stats.Failed)
				}
			}

			// responses-lane touch #1 (D-3, B6/B7/B13) — emit the dedicated
			// delta.reasoning_details chunk immediately BEFORE the finish
			// chunk, carrying the done message's ReasoningDetails (the
			// encrypted-reasoning entry). Nil-guarded: the degenerate
			// usage-only done (nil Choices) flows through this shared arm for
			// ALL providers, so an unguarded Choices[0] read would panic
			// production streams. Emitted via AddContent (NOT Add) so an
			// encrypted-only stream passes the HasModelContent winner gate.
			if useResponses && event.Response != nil && len(event.Response.Choices) > 0 &&
				event.Response.Choices[0].Message != nil &&
				len(event.Response.Choices[0].Message.ReasoningDetails) > 0 {
				// Initial-role emission for an ENCRYPTED-ONLY stream: no
				// content, thinking or tool delta preceded this done, so
				// firstChunk is still true. The details chunk would otherwise
				// be the first client-visible chunk with no role. Prepend a
				// bare CC role chunk the same way the THINKING and TOOL arms
				// do (the CONTENT arm instead inlines role with its first
				// delta); on streams that already emitted a delta firstChunk
				// is false ⇒ no change. The CC lane never enters here (this
				// whole arm is useResponses-guarded).
				if firstChunk {
					if err := writeRoleChunk(); err != nil {
						return err
					}
					firstChunk = false
				}
				detailsChunk := map[string]interface{}{
					"id":      fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
					"object":  "chat.completion.chunk",
					"created": time.Now().Unix(),
					"model":   internalModel,
					"choices": []map[string]interface{}{
						{
							"index": 0,
							"delta": map[string]interface{}{
								"reasoning_details": event.Response.Choices[0].Message.ReasoningDetails,
							},
							"finish_reason": nil,
						},
					},
				}
				detailsData, _ := json.Marshal(detailsChunk)
				if !buf.AddContent([]byte(fmt.Sprintf("data: %s\n", detailsData))) {
					return fmt.Errorf("buffer limit exceeded: reasoning_details chunk for model %s", internalModel)
				}
			}

			// Write final chunk with finish_reason before [DONE]
			// This is required by OpenAI streaming format - clients expect finish_reason in the last chunk
			// Use the finish_reason from the event (e.g., "tool_calls" for tool calls, "stop" for normal completion)
			finishReason := event.FinishReason
			if finishReason == "" {
				finishReason = "stop"
			}

			// Validate finish_reason
			validReasons := map[string]bool{"stop": true, "tool_calls": true, "length": true, "content_filter": true}
			if !validReasons[finishReason] {
				log.Printf("[WARN] Invalid finish_reason: %s, defaulting to 'stop'", finishReason)
				finishReason = "stop"
			}

			// Build final chunk - include usage if available from the done event
			finalChunk := map[string]interface{}{
				"id":      fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
				"object":  "chat.completion.chunk",
				"created": time.Now().Unix(),
				"model":   internalModel,
				"choices": []map[string]interface{}{
					{
						"index":         0,
						"delta":         map[string]interface{}{},
						"finish_reason": finishReason,
					},
				},
			}

			// Inject usage from the full response if available
			// This is critical for clients to track token usage for streaming responses
			if event.Response != nil && (event.Response.Usage.PromptTokens > 0 || event.Response.Usage.CompletionTokens > 0 || event.Response.Usage.TotalTokens > 0) {
				// responses-lane touch #3 (T1.14b) — on the responses lane
				// carry the nested CC-keyed breakdowns
				// (usage.prompt_tokens_details.cached_tokens /
				// usage.completion_tokens_details.reasoning_tokens) when the
				// done Response.UsageDetails carries them; a nil sub-pointer
				// omits its nested level. The CC lane keeps EXACTLY today's
				// flat map[string]int (same keys, same bytes).
				if useResponses && event.Response.UsageDetails != nil {
					usageMap := map[string]interface{}{
						"prompt_tokens":     event.Response.Usage.PromptTokens,
						"completion_tokens": event.Response.Usage.CompletionTokens,
						"total_tokens":      event.Response.Usage.TotalTokens,
					}
					if d := event.Response.UsageDetails.PromptTokensDetails; d != nil {
						usageMap["prompt_tokens_details"] = map[string]int{"cached_tokens": d.CachedTokens}
					}
					if d := event.Response.UsageDetails.CompletionTokensDetails; d != nil {
						usageMap["completion_tokens_details"] = map[string]int{"reasoning_tokens": d.ReasoningTokens}
					}
					finalChunk["usage"] = usageMap
				} else {
					finalChunk["usage"] = map[string]int{
						"prompt_tokens":     event.Response.Usage.PromptTokens,
						"completion_tokens": event.Response.Usage.CompletionTokens,
						"total_tokens":      event.Response.Usage.TotalTokens,
					}
				}

				// Also store usage for retrieval after race completes
				upstreamReq.SetUsage(&TokenUsage{
					PromptTokens:     event.Response.Usage.PromptTokens,
					CompletionTokens: event.Response.Usage.CompletionTokens,
					TotalTokens:      event.Response.Usage.TotalTokens,
				})
			}

			finalData, _ := json.Marshal(finalChunk)
			finalLine := fmt.Sprintf("data: %s\n", finalData)
			if !buf.Add([]byte(finalLine)) {
				return fmt.Errorf("buffer limit exceeded: final chunk for model %s", internalModel)
			}

			// Write [DONE] marker
			if !buf.Add([]byte("data: [DONE]\n")) {
				return fmt.Errorf("buffer limit exceeded: done marker for model %s", internalModel)
			}

			// If provider didn't return usage in the done event, use fallback
			if usage := upstreamReq.GetUsage(); usage == nil || (usage.PromptTokens == 0 && usage.CompletionTokens == 0 && usage.TotalTokens == 0) {
				if token.FallbackEnabled() {
					tokenizer := token.GetTokenizer()
					promptTokens, err := tokenizer.CountPromptTokens(rawBody, internalModel)
					if err != nil {
						log.Printf("[DEBUG][fallback-token-count] error counting prompt tokens: %v, model=%s", err, internalModel)
					}
					rawBytes := buf.GetAllRawBytesOnce()
					completionText := token.ExtractCompletionTextFromChunks(rawBytes)
					completionTokens, err := tokenizer.CountCompletionTokens(completionText, internalModel)
					if err != nil {
						log.Printf("[DEBUG][fallback-token-count] error counting completion tokens: %v, model=%s", err, internalModel)
					}
					upstreamReq.SetUsage(&TokenUsage{
						PromptTokens:     promptTokens,
						CompletionTokens: completionTokens,
						TotalTokens:      promptTokens + completionTokens,
					})
					log.Printf("[DEBUG][fallback-token-count] internal streaming: model=%s prompt=%d completion=%d total=%d",
						internalModel, promptTokens, completionTokens, promptTokens+completionTokens)
				}
			}

			return nil

		case "error":
			// responses-lane touch #4 (Issue 5 / T1.19b) — preserve the typed
			// in-stream error so errors.As downstream recovers
			// *providers.ProviderError (StatusCode/Message/ErrorType/ErrorCode)
			// and classifyAttemptFailure / memberAdvanceBlocked see the real
			// status. A nil event.Error falls through to the byte-identical
			// %s wording below.
			if useResponses && event.Error != nil {
				log.Printf("[RACE] Internal provider stream error: %s", event.Error.Error())
				return fmt.Errorf("provider stream error: %w", event.Error)
			}
			errMsg := "unknown error"
			if event.Error != nil {
				errMsg = event.Error.Error()
			}
			log.Printf("[RACE] Internal provider stream error: %s", errMsg)
			return fmt.Errorf("provider stream error: %s", errMsg)
		}
	}

	// If we get here without "done", the stream ended unexpectedly
	return fmt.Errorf("stream ended without done signal")
}

// convertToProviderRequest converts map[string]interface{} to providers.ChatCompletionRequest
func convertToProviderRequest(body map[string]interface{}, model string) (*providers.ChatCompletionRequest, error) {
	req := &providers.ChatCompletionRequest{}
	req.Model = model

	if messages, ok := body["messages"].([]interface{}); ok {
		// toolcall-buffer-integrity: HARD validation of the tool-call
		// ids, on the RAW client bytes, BEFORE any hydration. An
		// unpairable id (a tool result without the id of the call it
		// answers, or a declared tool call with an empty id) is a
		// CLIENT-ATTRIBUTABLE 400 — forwarding it is what produced
		// MiniMax's `tool call result does not follow tool call (2013)`
		// and `duplicate tool_call id:  (2013)`. The previous check at
		// this exact spot only WARNed.
		if err := validateToolCallIDs(messages); err != nil {
			return nil, err
		}
		for msgIdx, m := range messages {
			if msg, ok := m.(map[string]interface{}); ok {
				chatMsg := providers.ChatMessage{}
				if role, ok := msg["role"].(string); ok {
					chatMsg.Role = role
				}
				if content, ok := msg["content"]; ok {
					switch c := content.(type) {
					case string:
						chatMsg.Content = content
					case []interface{}:
						// Multimodal content - handle each part
						contentParts := make([]providers.ContentPart, len(c))
						for i, part := range c {
							if partMap, ok := part.(map[string]interface{}); ok {
								cp := providers.ContentPart{}
								if partType, ok := partMap["type"].(string); ok {
									cp.Type = partType
								}
								if text, ok := partMap["text"].(string); ok {
									cp.Text = text
								}
								if imageURL, ok := partMap["image_url"].(map[string]interface{}); ok {
									if url, ok := imageURL["url"].(string); ok {
										cp.ImageURL = &providers.ImageURL{
											URL: url,
										}
									}
								}
								contentParts[i] = cp
							}
						}
						chatMsg.Content = contentParts
					}
				}
				if toolCalls, ok := msg["tool_calls"].([]interface{}); ok {
					chatMsg.ToolCalls = make([]providers.ToolCall, len(toolCalls))
					for i, tc := range toolCalls {
						if tcMap, ok := tc.(map[string]interface{}); ok {
							toolCall := providers.ToolCall{}
							if id, ok := tcMap["id"].(string); ok {
								toolCall.ID = id
							}
							if tcType, ok := tcMap["type"].(string); ok {
								toolCall.Type = tcType
							}
							if fn, ok := tcMap["function"].(map[string]interface{}); ok {
								toolCall.Function = providers.ToolCallFunction{}
								if name, ok := fn["name"].(string); ok {
									toolCall.Function.Name = name
								}
								if args, ok := fn["arguments"].(string); ok {
									toolCall.Function.Arguments = args
								}
							}
							chatMsg.ToolCalls[i] = toolCall
						}
					}
				}
				// Handle tool_call_id for tool role messages.
				//
				// The pointer keeps "absent" and "present but empty" apart
				// on the wire (see providers.ToolCallID / HydrateToolCallID).
				// A present-but-non-string id is discarded here (hydrates to
				// nil) — log the discarded shape (role + index + %T, type
				// name only) so the internal lane is observable; the race
				// lane's validator (validateToolCallIDs) rejects the same
				// shape before hydration.
				if raw, present := msg["tool_call_id"]; present {
					if ptr := providers.HydrateToolCallID(raw); ptr != nil {
						chatMsg.ToolCallID = ptr
					} else if _, ok := raw.(string); !ok {
						log.Printf("[WARN] [PROXY] discarded present-but-non-string tool_call_id at messages[%d] role=%q (got %T) — discarded; the key is left absent", msgIdx, chatMsg.Role, raw)
					}
				}
				// Handle reasoning_content for DeepSeek R1-style thinking models
				if reasoningContent, ok := msg["reasoning_content"].(string); ok {
					chatMsg.ReasoningContent = reasoningContent
				}
				// D1 carry: hydrate MiniMax per-message reasoning_details
				// into ChatMessage.ReasoningDetails (local ReasoningDetailEntry
				// per R3 — pkg/providers does not import pkg/proxy/translator).
				// The field exists for request-side map→struct hydration so
				// the typed openai.go marshaler emits reasoning_details on
				// the wire (P1-8 d). Delegated to providers.HydrateReasoningDetails
				// to eliminate the twin-divergence duplication in the
				// request-side hydration (M4 dedup).
				chatMsg.ReasoningDetails = providers.HydrateReasoningDetails(msg)
				// Handle name field for preserving message sender identity
				if name, ok := msg["name"].(string); ok {
					chatMsg.Name = name
				}
				// toolcall-buffer-integrity: the WARN-only check that used
				// to sit here is GONE — an unpairable tool id is now a
				// HARD validation (validateToolCallIDs, called on the raw
				// message list above), because forwarding the
				// conversation anyway is what produced MiniMax's
				// `tool call result does not follow tool call (2013)`.
				req.Messages = append(req.Messages, chatMsg)
			}
		}
	}

	if temperature, ok := body["temperature"].(float64); ok {
		req.Temperature = &temperature
	}

	if maxTokens, ok := body["max_tokens"].(float64); ok {
		maxTokensInt := int(maxTokens)
		req.MaxTokens = &maxTokensInt
	}

	if stream, ok := body["stream"].(bool); ok {
		req.Stream = stream
	}

	if tools, ok := body["tools"].([]interface{}); ok {
		req.Tools = make([]providers.Tool, len(tools))
		for i, t := range tools {
			if tMap, ok := t.(map[string]interface{}); ok {
				tool := providers.Tool{}
				if toolType, ok := tMap["type"].(string); ok {
					tool.Type = toolType
				}
				if fn, ok := tMap["function"].(map[string]interface{}); ok {
					tool.Function = providers.ToolFunction{}
					if name, ok := fn["name"].(string); ok {
						tool.Function.Name = name
					}
					if desc, ok := fn["description"].(string); ok {
						tool.Function.Description = desc
					}
					if params, ok := fn["parameters"].(map[string]interface{}); ok {
						tool.Function.Parameters = params
					}
				}
				req.Tools[i] = tool
			}
		}
	}

	if toolChoice, exists := body["tool_choice"]; exists {
		req.ToolChoice = translator.TranslateOpenAIToolChoiceToAnthropic(toolChoice)
	}

	if extra, ok := body["extra"].(map[string]interface{}); ok {
		req.Extra = extra
	}

	return req, nil
}

// getNormalizerDescription returns a human-readable description of what a normalizer fixes
func getNormalizerDescription(normalizerName string) string {
	switch normalizerName {
	case "fix_empty_role":
		return "Fixed empty role field in delta (changed to 'assistant')"
	case "fix_tool_call_index":
		return "Added missing index field to tool_calls"
	case "tool_call_arguments_repair":
		return "Repaired malformed JSON in tool_call arguments"
	default:
		return "Normalized stream chunk"
	}
}

// intValue safely converts an interface{} to int
func intValue(v interface{}) int {
	switch val := v.(type) {
	case float64:
		return int(val)
	case int:
		return val
	case int64:
		return int(val)
	default:
		return 0
	}
}

// extractUsageFromSSEChunk extracts usage data from an SSE chunk if present
// The chunk is expected to be in the format: "data: {...json...}\n"
//
// F12 dedupe guard (opencode-go commission, R4 live capture): the OpenCode
// Go surface emits usage TWICE per stream — on the combined finish chunk
// AND verbatim in a trailing usage-only chunk (choices:[]) — while OpenAI's
// own stream_options.include_usage convention delivers usage ONLY in such
// a trailing chunk. So usage-bearing chunks are never blanket-ignored;
// instead the metering slot is COUNT-ONCE-IDEMPOTENT with LAST-WINS
// semantics (documented in the design note): an identical repeat of the
// already-stored (prompt, completion, total) triple is absorbed as a
// duplicate emission (no state change), and a genuinely NEW triple (e.g.
// running estimate → final totals) updates the slot. Either way the
// meter reads exactly ONE final value per stream ⇒ exactly ONE meter
// increment, for every provider and every usage shape.
//
// Framing note (review): this raw-seam guard is DEFENSIVE-ONLY since
// the remove-external-upstream commission deleted the external
// env-upstream path it used to guard — the raw SSE seam now has no
// production caller (the internal arm consumes the typed seam). The
// LOAD-BEARING F12 fix is the typed seam (lastStreamUsage,
// pkg/providers/openai.go); SetUsage here is a single-slot overwrite
// read once per completion (race_request.go), never an accumulator.
func extractUsageFromSSEChunk(req *upstreamRequest, line []byte) {
	// Check if this is a data line
	const dataPrefix = "data: "
	if len(line) <= len(dataPrefix) {
		return
	}
	if !bytes.HasPrefix(line, []byte(dataPrefix)) {
		return
	}

	// Extract JSON part (skip "data: " prefix)
	jsonPart := line[len(dataPrefix):]

	// Quick filter: skip unmarshaling if chunk likely has no usage data
	// Most chunks don't contain usage/choices fields, so avoid expensive JSON parse
	if !bytes.Contains(jsonPart, []byte(`"usage"`)) && !bytes.Contains(jsonPart, []byte(`"choices"`)) {
		return
	}

	// Try to parse as JSON
	var chunk map[string]interface{}
	if err := json.Unmarshal(jsonPart, &chunk); err != nil {
		return
	}

	// Look for usage field
	usageMap, ok := chunk["usage"].(map[string]interface{})
	if !ok {
		return
	}

	promptTokens := intValue(usageMap["prompt_tokens"])
	completionTokens := intValue(usageMap["completion_tokens"])
	totalTokens := intValue(usageMap["total_tokens"])

	// Only set if we have meaningful usage data
	if promptTokens > 0 || completionTokens > 0 || totalTokens > 0 {
		// F12 dedupe guard: absorb an identical repeat of the
		// already-stored triple (Go-surface trailing usage-only chunk
		// duplicates the finish chunk verbatim). Last-wins for new
		// values is preserved — only exact repeats are absorbed.
		if cur := req.GetUsage(); cur != nil &&
			cur.PromptTokens == promptTokens &&
			cur.CompletionTokens == completionTokens &&
			cur.TotalTokens == totalTokens {
			return
		}
		req.SetUsage(&TokenUsage{
			PromptTokens:     promptTokens,
			CompletionTokens: completionTokens,
			TotalTokens:      totalTokens,
		})
	}
}

// getKeys returns the keys of a map as a slice
func getKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
