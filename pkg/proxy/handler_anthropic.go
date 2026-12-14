package proxy

// ─────────────────────────────────────────────────────────────────────────────
// handler_anthropic.go — the Anthropic-wire request lifecycle (/v1/messages)
// ─────────────────────────────────────────────────────────────────────────────
//
// What this file owns:
//
//   - Request lifecycle ................ HandleAnthropicMessages: auth,
//                                         model resolution, the group rewrite,
//                                         the sticky order, and the SEQUENTIAL
//                                         fallback walk (there is no race
//                                         coordinator on this lane).
//   - Attempt execution ............... attemptAnthropicModel +
//                                         doAnthropicRequest (the credential's
//                                         provider decides raw passthrough vs
//                                         the internal OpenAI translator) and
//                                         doAnthropicInternalRequest.
//   - Response shaping ................ handleAnthropicNonStreamResponse, the
//                                         buffered stream translator, and the
//                                         live IncrementalStreamTranslator.
//   - Delivered-success funnel ........ finalizeAnthropicSuccess (the only
//                                         site that sets Status="completed").
//
// Companion files:
//
//   - handler.go: the OpenAI lane. Protocol-neutral pieces (group rewrite,
//     sticky orchestrator, masking) live in handler_groups.go; the
//     request-context shape is in handler_helpers.go.
//   - adapter_anthropic.go / translator/: wire translation only.
//   - internal_handler.go: the internal provider attempt (this file only
//     orchestrates WHEN to call it).
//
// Size rationale: this file sits in the 2000-line band because ONE Anthropic
// request's lifecycle — buffered vs live stream, the passthrough/internal
// split, the per-attempt credential failover hook, and the group re-entry —
// shares one arc state machine whose fields are mutated and restored per
// attempt. Splitting the response-shaping arms into another file would
// separate the state restoration from the mutation sites that need it, which
// is exactly the coupling that makes an attempt-failure rollback auditable.
// TRIPWIRE: if this file passes ~2600 lines, split the LIVE stream translator
// driver out FIRST — it is the most self-contained block.
// ─────────────────────────────────────────────────────────────────────────────

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"time"

	"errors"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/auth"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/authz"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/credentiallb"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/modelcache"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/modelscache"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/proxy/translator"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/skipcache"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store"
	"github.com/google/uuid"
)

// Debug mode for Anthropic endpoint
var debugAnthropic = os.Getenv("DEBUG_ANTHROPIC") == "1"

func debugLog(format string, args ...interface{}) {
	if debugAnthropic {
		log.Printf("[DEBUG] "+format, args...)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// Anthropic Messages API Handler
// ─────────────────────────────────────────────────────────────────────────────

// HandleAnthropicMessages handles requests to the /v1/messages endpoint.
// It translates Anthropic Messages API requests to OpenAI Chat Completions format,
// proxies to upstream, and translates responses back to Anthropic format.
func (h *Handler) HandleAnthropicMessages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Close body when done (including error paths)
	defer r.Body.Close()

	// Parse Anthropic request
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 10*1024*1024))
	if err != nil {
		h.sendAnthropicError(w, "invalid_request_error", "Failed to read request body", http.StatusBadRequest)
		return
	}

	debugLog("=== INCOMING ANTHROPIC REQUEST ===")
	debugLog("Request Body: %s", string(bodyBytes))
	debugLog("Headers: %v", r.Header)

	var anthropicReq translator.AnthropicRequest
	if err := json.Unmarshal(bodyBytes, &anthropicReq); err != nil {
		h.sendAnthropicError(w, "invalid_request_error", "Invalid JSON body", http.StatusBadRequest)
		return
	}

	debugLog("Model: %s", anthropicReq.Model)
	debugLog("Stream: %v", anthropicReq.Stream)
	debugLog("Messages Count: %d", len(anthropicReq.Messages))
	debugLog("MaxTokens: %d", anthropicReq.MaxTokens)
	debugLog("System: %v", anthropicReq.System)

	// Validate request
	if err := validateAnthropicRequest(&anthropicReq); err != nil {
		h.sendAnthropicError(w, "invalid_request_error", err.Error(), http.StatusBadRequest)
		return
	}

	// Get config snapshot
	conf := h.config.Clone()

	// remove-external-upstream P1 (task 4, A13): the external-default
	// target URL (built from the retired global upstream setting) is GONE.
	// There is no external upstream anymore: the translated-OpenAI body
	// below is consumed by the INTERNAL arms — the OpenAI-protocol
	// internal handler (doAnthropicInternalRequest) builds its own
	// upstream target from the resolved credential, and the
	// anthropic-provider passthrough branch rebuilds arc.targetURL from
	// the credential's base URL before every doAnthropicRequest. The
	// initial arc.targetURL is therefore an empty placeholder that is
	// always overwritten before use (attemptAnthropicModel sets it on
	// the passthrough path; the OpenAI-internal path never reads it).
	isAnthropicUpstream := false

	// Build request body
	var requestBody []byte
	if isAnthropicUpstream {
		// Passthrough: use original Anthropic body as-is
		requestBody = bodyBytes
	} else {
		// Translate to OpenAI format
		openaiReq := translator.TranslateRequest(&anthropicReq, nil)
		var err error
		requestBody, err = json.Marshal(openaiReq)
		if err != nil {
			h.sendAnthropicError(w, "api_error", "Failed to translate request", http.StatusInternalServerError)
			return
		}
		debugLog("=== TRANSLATED OPENAI REQUEST ===")
		debugLog("OpenAI Body: %s", string(requestBody))
	}

	// Create request log
	reqID := uuid.New().String()
	startTime := time.Now()
	storeMessages := convertAnthropicMessagesToStore(anthropicReq.Messages)

	// Add system message if present (Anthropic has System as separate field)
	if anthropicReq.System != nil {
		systemContent := translator.TranslateSystem(anthropicReq.System)
		if systemContent != "" {
			storeMessages = append([]store.Message{{Role: "system", Content: systemContent}}, storeMessages...)
		}
	}

	isStream := anthropicReq.Stream

	// Extract app tag from x-proxy-app header for request grouping
	appTag := r.Header.Get("x-proxy-app")

	// Safely extract original model name
	originalModel := anthropicReq.Model

	reqLog := &store.RequestLog{
		ID:            reqID,
		Status:        "running",
		Model:         anthropicReq.Model,
		OriginalModel: originalModel,
		StartTime:     startTime,
		Messages:      storeMessages,
		IsStream:      isStream,
		Parameters: map[string]interface{}{
			"max_tokens": anthropicReq.MaxTokens,
			"endpoint":   "anthropic",
		},
		AppTag: appTag,
	}
	h.store.Add(reqLog)

	h.publishEvent("request_started", map[string]interface{}{"id": reqID})

	// Resolve model ID to config at the boundary
	var resolvedModel *models.ModelConfig
	if conf.ModelsConfig != nil {
		resolvedModel = conf.ModelsConfig.GetModel(originalModel)
	}

	// db-cache-layer 1D — boundary fail-fast gate (mirror of the
	// OpenAI site in handler_functions.go). nil
	// + unhealthy store → 503 config_store_unavailable, never a silent
	// external passthrough on a DB error.
	if resolvedModel == nil && conf.ModelsConfig != nil {
		if health, ok := conf.ModelsConfig.(modelscache.ConfigStoreHealth); ok && !health.Healthy() {
			h.sendAnthropicError(w, "config_store_unavailable",
				fmt.Sprintf("Configuration store is unavailable; cannot resolve model %q", originalModel),
				http.StatusServiceUnavailable)
			h.publishEvent("config_store_unavailable", map[string]interface{}{
				"id":    reqID,
				"model": originalModel,
			})
			return
		}
	}

	// remove-external-upstream P1 — unknown/non-internal 404 gate,
	// Anthropic twin (task 2). INLINE mirror of the OpenAI gate in
	// initRequestContext (handler_functions.go) — a SEPARATE gate site,
	// not a shared helper (the two inits are parallel by design).
	// Same condition, same load-bearing `!Internal` conjunct (the SOLE
	// 404 mechanism for the permanent legacy rows: GetModel never
	// filters `enabled` for non-group rows and migration 032 never
	// flips internal). Envelope is the ROUTE'S family (Anthropic):
	// not_found_error + code model_not_found — NOT the misroute guard's
	// 400-class invalid_request_error literal (R7). reqLog finalized
	// here (Status failed + Error/EndTime/Duration, re-Add
	// overwrite-by-ID) — the log row was added "running" above.
	if resolvedModel == nil || !resolvedModel.Internal {
		notFoundMsg := fmt.Sprintf("model '%s' not found", originalModel)
		reqLog.Status = "failed"
		reqLog.Error = notFoundMsg
		reqLog.EndTime = time.Now()
		reqLog.Duration = reqLog.EndTime.Sub(startTime).String()
		h.store.Add(reqLog)
		h.publishEvent("model_not_found", map[string]interface{}{
			"id":              reqID,
			"model":           originalModel,
			"outcome":         "model_not_found",
			"upstream_status": 0,
		})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(models.NewAnthropicError(
			"not_found_error", "model_not_found", notFoundMsg))
		return
	}

	// Decision Models commission / §3.1 site 8 — NEW post-resolve
	// guard on the /v1/messages (Anthropic) route. The route had
	// ZERO misroute checks today (a verified gap); a decision
	// model posted here would otherwise reach the chat upstream
	// and burn a real upstream call. Reject here, AFTER model
	// resolve (so a typo gets a real 404 elsewhere, not a 400
	// masking a misconfig) and BEFORE auth / upstream call.
	//
	// Error envelope is the ROUTE'S family (Anthropic — per
	// finding 23: route-local envelope family). The code string
	// `"decision_misroute"` is intentionally the same as the
	// chat-side guard at handler.go:~462 so consumers can pattern-
	// match the misroute class without parsing the error type.
	//
	// imggen-groups commission / D-15: the SAME guard for the
	// image-gen family. The image-gen gap on this route WAS
	// documented out-of-scope for the decision commission ("that is a
	// separate commission") — this commission IS it: an image-gen
	// model posted to /v1/messages would otherwise reach the chat
	// upstream and burn a real upstream call.
	//
	// The error envelope is the ROUTE'S family (Anthropic) and the
	// code string is the CHAT family's "image_gen_misroute" (the same
	// string the OpenAI chat route uses — the cross-route canonical
	// naming, the decision_misroute pattern).
	if resolvedModel != nil && resolvedModel.IsImageGen() {
		log.Printf("[imggen] rejecting anthropic misroute to image-gen model=%s (model is served by /v1/image_generation only)", resolvedModel.ID)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(models.NewAnthropicError(
			"invalid_request_error", imageGenMisrouteCode,
			"image-gen models are served by /v1/image_generation only"))
		h.publishEvent(imageGenMisrouteCode, map[string]interface{}{
			"id":    reqID,
			"model": originalModel,
		})
		return
	}

	if resolvedModel != nil && resolvedModel.IsDecision() {
		log.Printf("[decision] rejecting anthropic misroute to decision model=%s (model is served by /v1/decisions only)", resolvedModel.ID)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(models.NewAnthropicError(
			"invalid_request_error", decisionMisrouteCode,
			"decision models are served by /v1/decisions only"))
		h.publishEvent(decisionMisrouteCode, map[string]interface{}{
			"id":    reqID,
			"model": originalModel,
		})
		return
	}

	// Decision-groups commission — the GROUP arm of the misroute
	// guard: a GROUP whose inferred lane is decision is served by
	// /v1/decisions only. ADDITIVE and lane-gated (a chat group is
	// unaffected), and it runs BEFORE the group rewrite, so a decision
	// group can never reach the Anthropic executor.
	//
	// The runtime defence-in-depth net: a group inferred as CHAT that
	// carries a decision member must NEVER silently serve.
	if resolvedModel != nil && resolvedModel.IsGroup() {
		groupID := resolvedModel.ID
		lane, laneOK := groupLaneOf(conf.ModelsConfig, groupID)
		switch {
		case laneOK && lane == models.GroupLaneDecision:
			log.Printf("[decision] rejecting anthropic misroute to decision group=%s (the group is served by /v1/decisions only)", groupID)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(models.NewAnthropicError(
				"invalid_request_error", decisionMisrouteCode,
				"decision models are served by /v1/decisions only"))
			h.publishEvent(decisionMisrouteCode, map[string]interface{}{
				"id":    reqID,
				"model": originalModel,
			})
			return
		case laneOK && lane == models.GroupLaneImageGen:
			// imggen-groups commission / D-15: an image-gen-lane
			// GROUP is served by /v1/image_generation only. The arm
			// is ADDITIVE and lane-gated (a chat group is
			// unaffected) and it runs BEFORE the group rewrite, so
			// the misroute is structurally impossible.
			log.Printf("[imggen] rejecting anthropic misroute to image-gen group=%s (the group is served by /v1/image_generation only)", groupID)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(models.NewAnthropicError(
				"invalid_request_error", imageGenMisrouteCode,
				"image-gen models are served by /v1/image_generation only"))
			h.publishEvent(imageGenMisrouteCode, map[string]interface{}{
				"id":    reqID,
				"model": originalModel,
			})
			return
		case laneOK && lane == models.GroupLaneChat && groupHasDecisionMember(conf.ModelsConfig.GetModels(), groupID):
			log.Printf("[decision] refusing anthropic group=%s — the group carries a decision-kind member (the mixed shape must never be served on the chat lane)", groupID)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(models.NewAnthropicError(
				"invalid_request_error", decisionMisrouteCode,
				"decision models are served by /v1/decisions only"))
			h.publishEvent(decisionMisrouteCode, map[string]interface{}{
				"id":    reqID,
				"model": originalModel,
			})
			return
		}
	}

	// Build model list using resolved config
	var modelList []string
	if resolvedModel != nil {
		// Known model — use ID and fallback chain from config
		modelList = make([]string, 0, 1+len(resolvedModel.FallbackChain))
		modelList = append(modelList, resolvedModel.ID)
		modelList = append(modelList, resolvedModel.FallbackChain...)
	} else {
		// Unknown model — no fallback chain, just use raw name
		modelList = []string{originalModel}
	}

	// Set ModelID to the resolved ID (or raw name for unknown models)
	if resolvedModel != nil {
		conf.ModelID = resolvedModel.ID
	} else {
		conf.ModelID = originalModel
	}

	// Create anthropic request context
	arc := &anthropicRequestContext{
		conf: conf,
		// targetURL: empty placeholder — the retired external-default
		// build is gone (task 4/A13); the passthrough arm rebuilds it
		// from the credential before every doAnthropicRequest, and the
		// OpenAI-internal arm never reads it.
		targetURL:           "",
		reqID:               reqID,
		startTime:           startTime,
		reqLog:              reqLog,
		modelList:           modelList,
		anthropicReq:        &anthropicReq,
		requestBody:         requestBody,
		originalBody:        bodyBytes,
		isStream:            isStream,
		originalModel:       anthropicReq.Model,
		baseCtx:             r.Context(),
		method:              r.Method,
		originalHeaders:     r.Header,
		isAnthropicUpstream: isAnthropicUpstream,
		// Phase 3 / task 3.7: thread the per-request delivery mode from
		// the X-LLMProxy-Buffer-Response header (presence-aware
		// parser at handler_functions.go:bufferModeFor). Live mode
		// is the default when the header is absent; buffered mode is
		// an explicit opt-in for the legacy full-buffer delivery.
		bufferMode: bufferModeFor(r),
	}

	// Phase 3 / Task 16 — Anthropic-path affinity plumbing.
	//
	// Cache leadingUserRun here (cheap canonical walk over the
	// Anthropic-shape messages: the LEADING CONTIGUOUS run of
	// user-role messages). The Anthropic wire-shape content is string
	// OR []ContentPart (multimodal); ExtractLeadingUserRun expects the
	// OpenAI-shape messages (role/user/content map) — for Anthropic,
	// the helper still works because the role + content fields line up
	// after our pre-processing (arcMessagesAsInterfaces below). For
	// multimodals we canonicalize the JSON like the OpenAI path does.
	//
	// Resolve auth + ENFORCE it (chat-lane parity — handler.go:584-609).
	// h.authenticate returns (nil, true) when tokenStore is nil (auth
	// disabled), so this gate is a no-op when auth is off. When a
	// tokenStore IS present, a missing/invalid/expired key ⇒ 401
	// sendAuthError — the SAME contract as the OpenAI lane. The
	// pre-hotfix wiring called authenticate and DISCARDED the result
	// (its only consumer was the per-principal conversation-key salt),
	// which let anonymous callers reach every catalog model on this
	// route (defect v191, anomaly 4a231ed0).
	//
	// The original "A-1 graceful degradation" wording here described
	// the conversation-key SALTING fallback (no token ⇒ unsalted key),
	// NOT an authentication bypass. Salting still degrades correctly
	// for the only principal that can now reach this point without a
	// token: an auth-disabled binary (tokenStore == nil) keeps
	// arcTokenID == "" and the unsalted key, unchanged.
	var arcTokenID string
	var authToken *auth.AuthToken
	if h.tokenStore != nil {
		authToken, _ = h.authenticate(r)
		if authToken == nil {
			// Authentication required but failed (401, chat-lane parity)
			reqLog.Status = "failed"
			reqLog.Error = "Authentication failed: invalid or expired API key"
			reqLog.EndTime = time.Now()
			reqLog.Duration = time.Since(startTime).String()
			h.store.Add(reqLog)

			h.publishEvent("auth_failed", map[string]interface{}{
				"id":    reqID,
				"error": "invalid_api_key",
			})

			h.sendAuthError(w)
			return
		}
		arcTokenID = authToken.ID
		arc.tokenID = authToken.ID
		arc.tokenName = authToken.Name
	}
	// remove-external-upstream P1 (A11 anthropic twin, R11): the
	// `.Internal` conjunct is GONE — the boundary 404 gate above already
	// rejected unknown/non-internal models, so every surviving
	// resolvedModel is internal. The nil check stays (defensive).
	if resolvedModel != nil {
		arc.leadingUserRun = credentiallb.ExtractLeadingUserRun(arcMessagesAsInterfaces(anthropicReq.Messages))
		// POST-AUTH wiring (Task 16 / A-1): arcTokenID carries the
		// authenticated token's ID for salted conversation keys (the
		// OPENAI-path parity fix landed in W3 at handler.go:611-613).
		// Since the auth hotfix, requests reaching this point with a
		// tokenStore present are authenticated (401-gated above), so
		// arcTokenID == "" only when auth is DISABLED (tokenStore nil)
		// — the unsalted key remains the correct degradation for that
		// configuration alone (A-1's salting relaxation, not an auth
		// bypass).
		//
		// W-2 + C2 (mirrors the chat-completions post-auth site): when
		// no leading user run was extracted the key stays "" — the
		// engine picks FRESH per request and stores NO binding; the
		// ""-as-own-bucket reading is REMOVED per W-2. The caller owns
		// this gate (ComputeConversationKey never returns "" by itself).
		if arc.leadingUserRun == "" {
			arc.conversationKey = ""
			log.Printf("[LB] (anthropic) empty conversationKey for modelID=%s; engine will pick fresh per request (no binding stored)",
				resolvedModel.ID)
		} else {
			arc.conversationKey = credentiallb.ComputeConversationKey(resolvedModel.ID, arcTokenID, arc.leadingUserRun)
			tokDisp := arcTokenID
			if tokDisp == "" {
				tokDisp = "<empty>"
			}
			log.Printf("[LB] (anthropic) computed conversationKey hash=%s modelID=%s tokenID=%s len(leadingUserRun)=%d",
				arc.conversationKey[:8],
				resolvedModel.ID,
				tokDisp,
				len(arc.leadingUserRun),
			)
		}
	}

	// THE AUTHORIZATION SCOPE (ADR D2/D7) — resolved ONCE per request,
	// AFTER auth and BEFORE any candidate construction (D13). The chat
	// lane's mirror (parity by construction).
	//
	// The membersOf adapter reads the IN-MEMORY models snapshot
	// (models.GroupMembershipReader — the modelscache decorator's
	// non-copying accessor): NO DB read on the request path (Ruling 5).
	arc.scope = authz.Resolve(authToken, h.membersOf(&arc.conf))

	// === MODEL ACCESS CHECK (THE SCOPE PREDICATE — Anthropic lane) ===
	//
	// D13 (THE SCOPE DECISION PRECEDES CANDIDATE CONSTRUCTION): this
	// gate runs BEFORE the group rewrite below, so an out-of-scope
	// request creates NO group binding, NO sticky write, NO member
	// expansion and NO upstream attempt — it is denied at the entry.
	//
	// PD-9 (T2.16): the gate authorizes the RESOLVED row, never the
	// client-requested string. A claim is an ID-space alias (only
	// groups claim), so a request naming the claimed model id resolves
	// to the claiming GROUP row — and that group is what would be
	// contacted. The unit of authorization is the model that will
	// actually be contacted (ADR D1).
	//
	// AUDIT BRIDGE: for every NON-claimed request resolvedModel.ID ==
	// reqLog.Model (the client string), so this strict check is
	// behaviourally IDENTICAL to today's single check. Only the
	// claimed path differs — and there the difference IS the ruling.
	//
	// resolvedModel is non-nil on this lane by construction (the
	// boundary 404 gate above rejected unknown/non-internal rows), so
	// the chat lane's unknown-model fail-closed arm is unreachable
	// here.
	//
	// The 403 reuses the CHAT writer (h.sendModelNotAllowedError) — the
	// envelope is byte-identical across lanes (PD-14). The Anthropic
	// 502 writer below is for AVAILABILITY only.
	if arc.scope != nil {
		if !arc.scope.Allows(resolvedModel.ID) {
			h.denyAnthropicModelNotAllowed(w, arc, resolvedModel.ID)
			return
		}
	}
	// === END MODEL ACCESS CHECK ===

	// load-balance-groups §3.6.1 (Am21) — THE modelList rewrite,
	// Anthropic mirror. Calls the SAME shared helper as the OpenAI
	// site (parity by construction). Runs AFTER the conversation-
	// key derivation (post-auth tokenID is required for the
	// group-salted key) and BEFORE the sequential loop at :311+;
	// per-iteration GetModel at :418 then runs member-native. The
	// `headersSent` guard at :332-334 already enforces pre-first-
	// byte — the Am24 re-entry below respects it (no re-entry once
	// any byte has been emitted).
	//
	// The rewrite is SCOPED (ADR D6): the member pick consults the
	// token's reach, so an out-of-reach member is never picked and
	// never cooled.
	outcome := h.applyGroupRewrite(&arc.conf, arc.modelList, arc.conversationKey, arc.scope)
	if outcome.failGroupID != "" {
		if outcome.scopeExcluded {
			// PD-14: a group that is empty BECAUSE OF SCOPE is a
			// PERMISSION failure — 403 access_denied (the chat-shaped
			// envelope), NEVER the Anthropic 502 group_unservable
			// envelope. ZERO upstream attempts occurred here (the
			// rewrite is the FIRST candidate construction), so the
			// attempt-count-keyed rule agrees.
			h.denyAnthropicModelNotAllowed(w, arc, "")
			return
		}
		// Am28 / §3.8: empty-at-runtime group ⇒ the Anthropic
		// resolve-failure envelope, never a panic.
		log.Printf("[grouplb] anthropic request %s: %s", arc.reqID, groupFailMessage(outcome.failGroupID))
		arc.reqLog.Status = "failed"
		arc.reqLog.Error = groupFailMessage(outcome.failGroupID)
		arc.reqLog.EndTime = time.Now()
		arc.reqLog.Duration = time.Since(arc.startTime).String()
		h.store.Add(arc.reqLog)
		h.publishEvent("request_failed", map[string]interface{}{
			"id":    arc.reqID,
			"error": arc.reqLog.Error,
		})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(models.NewAnthropicError(
			"api_error", "group_unservable", groupFailMessage(outcome.failGroupID)))
		return
	} else if outcome.pick != nil {
		pick := outcome.pick
		arc.modelListOriginal = arc.modelList
		arc.modelList = outcome.list
		arc.groupPick = pick
		// wi-7769a812 part 2 — exhaustive member iteration: the sticky
		// pick is this request's FIRST tried member.
		arc.groupTriedMembers = map[string]bool{pick.MemberID: true}
		// Am25 metering stamp (Anthropic path meters nothing —
		// Am13; the stamp is recorded for log/FE observability only).
		if pick.MemberID != arc.reqLog.Model {
			arc.reqLog.RouteModel = pick.MemberID
		}
		log.Printf("[grouplb] anthropic request %s: group=%s → sticky member=%s (newlyBound=%v)",
			arc.reqID, pick.GroupID, pick.MemberID, pick.NewlyBound)
	} else if outcome.list != nil {
		// The rewrite ran but produced NO group pick (a dropped
		// fallback-position group — PD-12/arch PD-7). The list is still
		// swapped: the dropped entry must not survive into the
		// execution list.
		arc.modelListOriginal = arc.modelList
		arc.modelList = outcome.list
	}

	// C2 — THE REACH FILTER (ADR D6/D7): every candidate outside the
	// token's reach is removed from the execution list BEFORE the
	// sticky ordering runs (sticky promotion must never promote an
	// entry the filter would remove).
	arc.modelList = h.applyReachFilter(arc.scope, arc.modelList)

	// Sticky last-success race ORDER (design site (b)): post-group-
	// rewrite, pre-walk. The Anthropic lane has no race coordinator —
	// reordering changes walk ATTEMPT order only (index 0 = first
	// attempt), preserving sequential-fallback semantics.
	arc.modelList = h.applyStickyOrder(&arc.conf, arc.modelList, arc.conversationKey, arc.reqID)

	// PD-10 (T2.12): an empty execution list is a CONTRACT VIOLATION —
	// the caller must decide 403 (scope) or 502 (unservability) BEFORE
	// the walk. The Anthropic lane has no coordinator to refuse it, so
	// the guard lives here.
	if len(arc.modelList) == 0 {
		// Defensive conjunct (Phase-2 sec review W2): a 403 is only
		// ever correct when NO upstream attempt ran and the response
		// headers are not committed. Unreachable today (the empty list
		// ⇒ the walk never ran ⇒ attempts == 0 and no byte was written),
		// but the terminal branches carry the same conjunct; with >= 1
		// attempt this falls through to the 502 all_models_failed path
		// below.
		if arc.groupPick != nil && arc.upstreamAttempts == 0 && !arc.headersSent {
			// The group was in reach but NO member was → a scope
			// exclusion. ZERO upstream attempts ran ⇒ a permission
			// failure, never an availability failure.
			h.denyAnthropicModelNotAllowed(w, arc, "")
			return
		}
		log.Printf("[authz] anthropic request %s: EMPTY execution list with no group pick — refusing to walk", arc.reqID)
		arc.reqLog.Status = "failed"
		arc.reqLog.Error = "no executable models for this request"
		arc.reqLog.EndTime = time.Now()
		arc.reqLog.Duration = time.Since(arc.startTime).String()
		h.store.Add(arc.reqLog)
		h.publishEvent("request_failed", map[string]interface{}{
			"id":    arc.reqID,
			"error": arc.reqLog.Error,
		})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(models.NewAnthropicError(
			"api_error", "all_models_failed", arc.reqLog.Error))
		return
	}

	// Outer loop: iterate through models (original + fallbacks).
	// load-balance-groups / Am24 re-entry: a terminal member-pipeline
	// failure (all models failed, no byte sent) lets the group
	// reselect exactly once and continue the loop with the rebuilt
	// list. The `headersSent` guard at :332-334 still enforces
	// pre-first-byte — once any byte has been emitted, no member
	// switch is possible.
loop:
	for {
		for modelIndex, currentModel := range arc.modelList {
			if modelIndex > 0 {
				log.Printf("Attempting fallback model: %s (index %d)", currentModel, modelIndex)
			}

			if arc.baseCtx.Err() != nil {
				log.Printf("Client disconnected, failing request")
				break loop
			}

			// Phase 3 / task 3.4 (Anthropic-path sequential fallback loop
			// guard in live mode — architect resolution per the plan),
			// wi-7769a812 part 2 AMENDED: the guard rides
			// arc.payloadCommitted — the route's OWN commit flag (first
			// NON-HEARTBEAT upstream payload frame forwarded) — NOT
			// headersSent. The lazy preamble sets headersSent on the
			// first wire-writing event INCLUDING SSE-comment keep-alives
			// (writeLiveStreamPreamble), so the old guard closed the
			// fallback window on framing-only progress; once the
			// translator has emitted actual payload (a non-ping event)
			// no member switch can happen mid-stream — the Anthropic
			// client is already committed to this stream's wire shape.
			// The guard is loop-top (NOT inside attemptAnthropicModel)
			// so we skip the wasted per-model setup on iterations that
			// can never switch. Pre-commit (iteration 0, payload not
			// forwarded) fallback is unchanged — buffered mode keeps
			// its delivery-at-end semantics (guard off, as before).
			if arc.payloadCommitted && !arc.bufferMode {
				break loop
			}

			// wi-4d2c8e17 / ruling 2 — MODEL-layer attempt suppression
			// (parity with the OpenAI lane's executor guard). A
			// model-attributable wall live on this model skips the
			// attempt at ZERO cost and the walk proceeds INTO the
			// model's chain. Placed after the commit guard: once the
			// stream is committed no member/model switch is possible.
			if arc.conf.ModelSkipCache.Marked(currentModel) {
				log.Printf("[grouplb] anthropic request %s: model %s suppressed by model-layer skip cache — advancing into chain", arc.reqID, currentModel)
				arc.servedModel = currentModel
				arc.lastStatusCode = http.StatusTooManyRequests
				arc.lastError = []byte("model suppressed by model-layer skip cache")
				arc.lastAttemptCredentialID = ""
				arc.lastAttemptProvider = ""
				arc.lastAttemptModel = ""
				if arc.conf.stickyActive(arc.conversationKey) {
					h.stickyEngine.InvalidateOnFailure(arc.conversationKey, currentModel)
				}
				continue
			}

			// Save mutable arc state for restoration on failure
			savedIsAnthropicUpstream := arc.isAnthropicUpstream
			savedTargetURL := arc.targetURL
			savedCredentialAPIKey := arc.credentialAPIKey
			savedRequestBody := make([]byte, len(arc.requestBody))
			copy(savedRequestBody, arc.requestBody)
			savedAnthropicReqModel := arc.anthropicReq.Model

			// Update model in request body
			if arc.isAnthropicUpstream {
				// For passthrough, unmarshal, update model, re-marshal
				var reqBody map[string]interface{}
				if err := json.Unmarshal(arc.requestBody, &reqBody); err != nil {
					log.Printf("Failed to unmarshal request body for model update: %v", err)
					continue
				}
				reqBody["model"] = currentModel
				newBody, err := json.Marshal(reqBody)
				if err != nil {
					log.Printf("Failed to marshal request body for model update: %v", err)
					continue
				}
				arc.requestBody = newBody
			} else {
				// For OpenAI translation path, re-translate with new model
				arc.anthropicReq.Model = currentModel
				openaiReq := translator.TranslateRequest(arc.anthropicReq, nil)
				newBody, err := json.Marshal(openaiReq)
				if err != nil {
					log.Printf("Failed to marshal translated request: %v", err)
					continue
				}
				arc.requestBody = newBody
			}

			// Sticky last-success served identity: set BEFORE the
			// attempt — finalizeAnthropicSuccess runs from inside
			// attemptAnthropicModel, so a post-success set would still
			// be empty at record time (design §4.4 ordering trap).
			//
			// The delivery gate is ATTEMPT-SCOPED: reset both fields here
			// so a previous attempt's write failure / truncation cannot
			// suppress (or admit) this attempt's record.
			arc.servedModel = currentModel
			arc.clientWriteErr = nil
			arc.deliveryTruncated = false

			// THE ATTEMPT SEAM (the Anthropic lane): the walk's attempt
			// call IS the upstream-attempt record — the counter is bumped
			// here, at the real attempt site (the model-layer suppression
			// branch above `continue`s WITHOUT reaching this line, so a
			// suppressed iteration never counts as an attempt).
			arc.upstreamAttempts++

			success := h.attemptAnthropicModel(w, arc, modelIndex, currentModel)
			if success {
				// WIN-CLEAR (wi-7769a812 part 3): the winning identity
				// is proven healthy — clear its own live skip marks and
				// ITS OWN grouplb member-cooldown row — keyed by the
				// WINNER's modelList identity (currentModel, the walk
				// entry that just won), never groupPick.MemberID: when
				// a chain entry wins, the picked head FAILED this
				// request and its cooldown must survive
				// (CRITICAL-FIX part 3 review, item 4 — mirror of the
				// OpenAI-lane hook; both lanes funnel through
				// clearWinnerLayerState). agentic-go WON at 12:49:06
				// while its marks stayed live — that must not recur.
				h.clearWinnerLayerState(&arc.conf, arc.groupPick, arc.lastAttemptCredentialID, arc.lastAttemptProvider, arc.lastAttemptModel, currentModel)
				return
			}

			// wi-7769a812 part 2 / USER RULING D3 — feed the skip cache
			// on LIMIT-CLASS failures ONLY (429/402 family — never 5xx,
			// never auth, never client-attributable 4xx). The mark
			// benches the attempt's (credential, wire-model) AND
			// (provider, wire-model) pair for the config TTL so member
			// selection becomes health-aware (Phase-0 A2 fix).
			h.markAnthropicUpstreamSkip(arc, currentModel)

			// wi-7769a812 part 2 — P2 fail-fast: a client-attributable
			// failure (400/413/415/422 / client-cancelled) stops the
			// CHAIN here — the request body does not change between
			// members, so advancing would thrash every member with the
			// same guaranteed-failing bytes. Everything else (5xx,
			// timeouts, limit classes, upstream 401/403) advances.
			if memberAdvanceBlocked(classifyAnthropicFailure(arc)) {
				log.Printf("[grouplb] anthropic request %s: client-attributable failure (status=%d) — failing fast, no further members",
					arc.reqID, arc.lastStatusCode)
				break loop
			}

			// Restore arc state for next fallback iteration
			arc.isAnthropicUpstream = savedIsAnthropicUpstream
			arc.targetURL = savedTargetURL
			arc.credentialAPIKey = savedCredentialAPIKey
			arc.requestBody = savedRequestBody
			arc.anthropicReq.Model = savedAnthropicReqModel
			// wi-7769a812 part 2 — a member advance starts a FRESH
			// translator: a pre-commit failed attempt may have advanced
			// the old translator's messageStart/ping state without any
			// wire write, and the next member's stream must open its own
			// well-formed preamble.
			arc.liveTranslator = nil
			// W4: a failed attempt (internal or otherwise) may have left partial
			// accumulation in arc.accumulatedThinking — e.g. a failed internal
			// attempt captures thinking into its sink mid-stream before the
			// failure. Persisting that would double-accumulate or pollute the
			// fallback's persisted thinking, so drop it before the next
			// attempt: the fallback's persisted thinking must carry ONLY the
			// fallback's own thinking.
			arc.accumulatedThinking.Reset()

			arc.reqLog.Status = "failed"
			arc.reqLog.Error = "Model failed"

			// Sticky last-success failure invalidation (winner-matched
			// inside the engine): only a failure of the RECORDED winner
			// unpins the slot. Between-attempt loop aborts (client
			// disconnect / payloadCommitted `break loop`) are NOT model
			// failures and never reach this arm.
			if arc.conf.stickyActive(arc.conversationKey) {
				h.stickyEngine.InvalidateOnFailure(arc.conversationKey, currentModel)
			}
		}

		// All models failed (loop body ended without success). Am24
		// re-entry for group requests — wi-7769a812 part 2 made it
		// EXHAUSTIVE: terminal member-pipeline failure ⇒ reselect +
		// rebuild + resume, up to N attempts for an N-member group
		// (the one-re-entry latch is retired). Gate is PRE-COMMIT
		// only (arc.payloadCommitted — never headersSent, which the
		// lazy preamble sets on framing-only progress) + the P2
		// client-attributable fail-fast. Non-group traffic: real
		// failure (groupPick nil).
		if arc.groupPick != nil &&
			!arc.payloadCommitted &&
			arc.groupAdvances < models.MaxGroupMembers {
			failedGroup := arc.groupPick.GroupID
			failedMember := arc.groupPick.MemberID
			fr := classifyAnthropicFailure(arc)
			if !memberAdvanceBlocked(fr) {
				// F3 (CRITICAL-FIX part 3 review, item 3): harvest THIS
				// walk's attempted set into the within-request tried-set,
				// mirroring the OpenAI lane's coordinator.AttemptedModelIDs
				// union (handler.go, winner==nil arm). The walk body above
				// records nothing, so a member attempted as ANOTHER
				// member's chain entry was invisible to the tried-set and
				// could be re-offered as a member head by the re-entry
				// below — the double-run class. Reaching this gate means
				// the inner loop exhausted arc.modelList (a break exits
				// before here), so every current entry — member head AND
				// chain entries — was attempted THIS request. Non-member
				// entries are inert here: the set is only consulted
				// against group-member offers.
				if arc.groupTriedMembers == nil {
					arc.groupTriedMembers = make(map[string]bool)
				}
				for _, attemptedModel := range arc.modelList {
					arc.groupTriedMembers[attemptedModel] = true
				}
				if h.tryGroupReentryAnthropic(arc) {
					// GROUP-layer observability (wi-4d2c8e17 — LABELS):
					// the genuine member hop is a GROUP event.
					h.publishGroupHop("group_member_failed", failedGroup, failedMember, "", fr.String())
					h.publishGroupHop("group_fallback_attempted", failedGroup, failedMember, arc.groupPick.MemberID, fr.String())
					h.publishGroupHop("group_fallback_advanced", failedGroup, failedMember, arc.groupPick.MemberID, fr.String())
					continue loop
				}
			}
			h.publishGroupHop("group_member_failed", failedGroup, failedMember, "", fr.String())
			h.publishGroupHop("group_fallback_exhausted", failedGroup, failedMember, "", fr.String())
		}
		break
	}

	// All models failed
	log.Printf("All models failed for Anthropic request")
	h.publishEvent("all_models_failed", map[string]interface{}{"id": arc.reqID})

	// ATTEMPT-COUNT-KEYED TERMINAL VERDICT (leader ruling): a re-entry
	// that exhausted ON SCOPE is a PERMISSION failure only when no
	// upstream attempt ran at all. With >= 1 attempt the terminal
	// availability envelope is UNCHANGED.
	if arc.scopeExhausted && arc.upstreamAttempts == 0 && !arc.headersSent {
		h.denyAnthropicModelNotAllowed(w, arc, "")
		return
	}

	if !arc.headersSent {
		// Use stored error if available, otherwise send generic error
		if arc.lastError != nil && arc.lastStatusCode > 0 {
			translatedError, _ := translator.TranslateError(arc.lastError, arc.lastStatusCode)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(arc.lastStatusCode)
			w.Write(translatedError)
		} else {
			h.sendAnthropicError(w, "api_error", "All models failed after retries", http.StatusBadGateway)
		}
	} else {
		// Headers already sent (streaming) - send SSE error event
		_ = h.sendAnthropicSSEError(w, "api_error", "All models failed after retries")
	}
}

// denyAnthropicModelNotAllowed is THE 403 writer of the Anthropic
// lane. It reuses the CHAT writer (h.sendModelNotAllowedError), so the
// envelope is byte-identical across the two lanes (PD-14): the
// Anthropic-specific 502 writer (api_error / group_unservable) is for
// AVAILABILITY only and must never be used for a scope denial.
//
// The envelope quotes the CLIENT-REQUESTED string (arc.reqLog.Model) —
// never the canonical id of the resolved row (PD-9): for a claimed
// (shadow) id the canonical group id must not leak.
//
// resolvedID is the resolved row's id for the log line only ("" when
// the caller has no resolved row).
func (h *Handler) denyAnthropicModelNotAllowed(w http.ResponseWriter, arc *anthropicRequestContext, resolvedID string) {
	log.Printf("[AUTH] Model '%s' (ID: %s) not allowed for token %s (%s)",
		arc.reqLog.Model, resolvedID, arc.tokenID, arc.tokenName)

	arc.reqLog.Status = "failed"
	arc.reqLog.Error = fmt.Sprintf("model '%s' not allowed for this token", arc.reqLog.Model)
	arc.reqLog.EndTime = time.Now()
	arc.reqLog.Duration = time.Since(arc.startTime).String()
	h.store.Add(arc.reqLog)

	h.publishEvent("model_not_allowed", map[string]interface{}{
		"id":    arc.reqID,
		"model": arc.reqLog.Model,
		"token": arc.tokenID,
	})

	h.sendModelNotAllowedError(w, arc.reqLog.Model)
}

// anthropicAttemptLeg maps the /v1/messages candidate loop index to the
// [API-TYPE] marker's leg label.
//
// D6 (dual-wire-upstream): this route derives the leg from the
// candidate loop var (modelIndex — the walk at handler_anthropic.go:672
// feeds it into attemptAnthropicModel): index 0 ⇒ "main", index > 0 ⇒
// "fallback".
//
// This route has NO secondary-name swap and NO cred-failover LEG label,
// so "secondary" never occurs here; the cred-failover RETRY still
// happens and re-emits the marker with the SAME leg (≤2 [API-TYPE]
// markers per request) — less granular than the chat path's explicit
// "cred-failover" label. Log triage only, no behavioural impact.
func anthropicAttemptLeg(modelIndex int) string {
	if modelIndex > 0 {
		return "fallback"
	}
	return "main"
}

// attemptAnthropicModel attempts a single model request
func (h *Handler) attemptAnthropicModel(w http.ResponseWriter, arc *anthropicRequestContext, modelIndex int, currentModel string) bool {
	// Check if this model uses internal upstream
	// remove-external-upstream P1 (task 4, A15): every resolved model is
	// internal by construction (the boundary 404 gate rejects
	// unknown/non-internal models before the loop), so the internal test
	// collapses to model-config presence. modelConfig can still be nil
	// for a DANGLING fallback-chain name (legacy chains hold e.g.
	// 'MiniMax-M2.5') — that case falls to the well-formed attempt
	// failure below.
	modelConfig := directGetModel(&arc.conf, currentModel)
	isInternal := modelConfig != nil

	if arc.baseCtx.Err() != nil {
		return true // Client disconnected
	}

	var success bool
	if isInternal {
		// Phase 3 / Task 22 (Round 3b leader ruling (i)) — the
		// anthropic-passthrough internal branch now selects its
		// credential through the AFFINITY SEAM (the pre-Phase-3 read
		// was the single-credential PrimaryCredentialID()). This is the
		// second ResolveInternalConfigWithAffinity call site in this
		// file (the first is the InternalHandler construction inside
		// doAnthropicInternalRequest) — the branch participates in
		// conversation-sticky LB like the other three LB'd paths.
		//
		// The resolved credential's PROVIDER decides passthrough vs the
		// internal OpenAI handler (anthropic-provider credential ⇒ raw
		// passthrough via doAnthropicRequest; transport UNCHANGED per
		// the dispatch ruling — only the credential read + the
		// rate-limit hook are new).
		resolved, resolvedOK := arc.conf.ModelsConfig.ResolveInternalConfigWithAffinity(modelConfig.ID, arc.conversationKey)
		// D1 parity: reorder credential PREFERENCE away from a marked
		// upstream identity to an unmarked sibling (ordering only —
		// never excludes the attempt).
		if resolvedOK {
			resolved = preferUnmarkedUpstreamCredential(&arc.conf, h.credEngine, modelConfig.ID, resolved)
		}
		var cred *models.CredentialConfig
		if resolvedOK {
			cred = arc.conf.ModelsConfig.GetCredential(resolved.CredentialID)
		}
		// wi-7769a812 part 2 — stash the attempt's upstream identity
		// for the loop's skip-cache marking seam (D3) + the P2
		// classifier: wire model first (the string the upstream
		// actually receives), falling back to the row ID.
		arc.lastAttemptCredentialID = resolved.CredentialID
		arc.lastAttemptProvider = resolved.Provider
		arc.lastAttemptModel = resolved.InternalModel
		if arc.lastAttemptModel == "" {
			arc.lastAttemptModel = modelConfig.ID
		}
		credProvider := ""
		if cred != nil {
			credProvider = strings.ToLower(cred.Provider)
		}
		if credProvider == "anthropic" {
			// Anthropic provider — use passthrough mode
			arc.isAnthropicUpstream = true
			// Build passthrough target URL from credential's base_url or model config
			passthroughURL := modelConfig.InternalBaseURL
			credAPIKey := ""
			if cred != nil {
				if passthroughURL == "" {
					passthroughURL = cred.BaseURL
				}
				credAPIKey = cred.ResolveAPIKey()
			}
			if passthroughURL == "" {
				// remove-external-upstream P1 (task 4, A16): the
				// global-upstream fallback is GONE. An anthropic-provider
				// credential/model with no base URL anywhere is a
				// configuration error — fail the ATTEMPT (well-formed
				// "upstream URL not configured" envelope) and let the
				// model fallback loop / all-models 502 envelope carry it.
				// Never forward to a retired global upstream.
				log.Printf("Anthropic passthrough attempt for model %s failed: no upstream URL configured (credential base_url and internal_base_url both empty)", modelConfig.ID)
				arc.lastError = []byte("upstream URL not configured for anthropic passthrough")
				arc.lastStatusCode = http.StatusBadGateway
				return false
			}
			cleanURL := strings.TrimSuffix(passthroughURL, "/v1")
			cleanURL = strings.TrimSuffix(cleanURL, "/")
			arc.targetURL = cleanURL + "/v1/messages"
			// Use original Anthropic body (not translated)
			arc.requestBody = make([]byte, len(arc.originalBody))
			copy(arc.requestBody, arc.originalBody)
			// Set the actual upstream model name
			if modelConfig.InternalModel != "" {
				var reqBody map[string]interface{}
				if json.Unmarshal(arc.requestBody, &reqBody) == nil {
					reqBody["model"] = modelConfig.InternalModel
					var err error
					arc.requestBody, err = json.Marshal(reqBody)
					if err != nil {
						log.Printf("Failed to marshal request body for model update: %v", err)
						return false // Return false instead of proceeding with stale body
					}
				}
			}
			// Set credential API key on arc for doAnthropicRequest to use
			if credAPIKey != "" {
				arc.credentialAPIKey = credAPIKey
			}
			success = h.doAnthropicRequest(w, arc)

			// Phase 3 / Task 22 (Round 3b review #4 + Round 3c — W1),
			// wi-7769a812 part 2 WIDENED: credential failover hook on
			// the anthropic-passthrough branch. The branch produces NO
			// *ProviderError; classify via arc.lastStatusCode + body
			// vocabulary (isAnthropicLimitClass: 429 OR rate-limit body,
			// PLUS 402 / quota body; and isAnthropicUpstreamAuth: 401/403
			// — ruling #6, a pooled-credential rejection upstream
			// rotates AND advances). Pre-write guard: !arc.headersSent
			// (no Anthropic bytes written — the first-byte marker is
			// handler_anthropic.go:648-654, NOT adapter_anthropic.go
			// SetStreamHeaders). Multi-cred + engine present; single
			// retry per mode (R3-5 budget is structurally bounded — one
			// retry ≤ len(credentials)−1).
			if !success &&
				!arc.headersSent &&
				(isAnthropicLimitClass(arc) || isAnthropicUpstreamAuth(arc)) &&
				h.credEngine != nil &&
				resolvedOK &&
				// A-2 (credential-groups / T-23d): the multi-credential
				// gate reads the FLATTENED credential count — a
				// group-primary model has ONE raw ref but N members,
				// so the rotation must NOT be switched off. The seam is
				// reached through arc.conf.ModelsConfig
				// (models.ModelsConfigInterface) — pkg/proxy never
				// imports pkg/store/database.
				flatCredentialCount(arc.conf.ModelsConfig, modelConfig) > 1 {
				// wi-4b8d21e7 (F-3) — MINT-SCOPE at the CREDENTIAL
				// layer: an ACCOUNT-quota body must seed the QUOTA
				// cooldown (config credential_quota_cooldown, default
				// 15m), not the flat rate-limit policy (60s /
				// Retry-After). A walled ACCOUNT that returns to the
				// pool after 60s is the "cooldown trap" the quota class
				// exists to remove (pkg/credentiallb/failure_class.go)
				// — the account recovers on a TOP-UP, not on a short
				// timer. The upstream-auth case (401/403) keeps the
				// rate-limit policy.
				// The PROXY-side class vocabulary (the same one the race
				// lane and the internal twin use): it drives the event
				// reason AND the engine's cooldown policy.
				pclass := credFailoverRateLimit
				if isAnthropicQuotaFailure(arc) {
					pclass = credFailoverQuota
				}
				cooldown := effectiveCooldown(h.credEngine, pclass, arc.retryAfter)
				reselected, mode := h.credEngine.ExcludeAndReselectForClass(
					modelConfig.ID,
					arc.conversationKey,
					resolved.CredentialID,
					pclass.toEngineClass(),
					arc.retryAfter,
				)
				switch mode {
				case credentiallb.ReselectNone:
					// C2 narrowing: no credential available — fall
					// through to the model loop's failure handling.
					log.Printf("[LB-FAILOVER] anthropic-passthrough: model=%s no reselectable credential (mode=%v); falling through", modelConfig.ID, mode)
				default:
					// ReselectHealthy (incl. B2 no-op + empty-key fresh
					// pick per C2) OR ReselectSoonestExpiry (single
					// attempt — this hook fires once per attempt, so
					// the single-shot property is structural).
					if mode == credentiallb.ReselectSoonestExpiry {
						log.Printf("[WARN] [LB-FAILOVER] anthropic-passthrough: model=%s all credentials cooling; single attempt with soonest-expiring cred=%s", modelConfig.ID, reselected)
					}
					if reselected == "" || reselected == resolved.CredentialID {
						break // nothing new to try — propagate
					}
					newCred := arc.conf.ModelsConfig.GetCredential(reselected)
					if newCred == nil {
						break // deleted mid-flight — propagate
					}
					newKey := newCred.ResolveAPIKey()
					if newKey == "" {
						break
					}
					log.Printf("[LB-FAILOVER] anthropic-passthrough: model=%s %s on cred=%s; failing over to cred=%s (class=%s, cooldown=%s)", modelConfig.ID, pclass.readable(), resolved.CredentialID, reselected, pclass, cooldown)
					// The REAL outcome — recorded for the operator-facing
					// [MODEL-SKIP] line (review S-5).
					arc.lastFailover = &anthropicFailoverInfo{
						fromCredentialID: resolved.CredentialID,
						toCredentialID:   reselected,
						class:            pclass,
						cooldown:         cooldown,
					}
					// Task 20 — model_credential_failover event.
					h.publishAnthropicCredentialFailover(modelConfig.ID, resolved.CredentialID, reselected, arc.retryAfter, pclass, cooldown)
					// Re-apply with the reselected credential: API key
					// AND the new credential's base URL (a failover
					// credential may live on a different deployment).
					retryURL := modelConfig.InternalBaseURL
					if retryURL == "" {
						retryURL = newCred.BaseURL
					}
					if retryURL != "" {
						rc := strings.TrimSuffix(retryURL, "/v1")
						rc = strings.TrimSuffix(rc, "/")
						arc.targetURL = rc + "/v1/messages"
					}
					arc.credentialAPIKey = newKey
					// Reset pre-write state for the retry.
					arc.lastError = nil
					arc.lastStatusCode = 0
					arc.retryAfter = 0
					success = h.doAnthropicRequest(w, arc)
				}
			}
		} else {
			// D6 (dual-wire-upstream): the leg label for the [API-TYPE]
			// marker — derived from the candidate loop var (modelIndex,
			// the walk var at handler_anthropic.go:672): 0 ⇒ "main",
			// >0 ⇒ "fallback".
			success = h.doAnthropicInternalRequest(w, arc, modelConfig, anthropicAttemptLeg(modelIndex))
		}
	} else {
		// remove-external-upstream P1 (task 4): the external dispatch
		// arm is GONE. This branch is still REACHABLE — a dangling
		// fallback-chain name resolves to nil modelConfig (R5; legacy
		// chains hold e.g. 'MiniMax-M2.5'). Fail the ATTEMPT with a
		// well-formed error so the model fallback loop / all-models
		// 502 envelope carries it — never a panic, never a silent
		// forward to a retired global upstream.
		log.Printf("Anthropic attempt for model %q failed: no internal model config (dangling reference; external upstream path removed)", currentModel)
		arc.lastError = []byte(fmt.Sprintf("model %q has no internal model config", currentModel))
		arc.lastStatusCode = http.StatusBadGateway
		return false
	}

	return success
}

// doAnthropicRequest performs a single upstream request
func (h *Handler) doAnthropicRequest(w http.ResponseWriter, arc *anthropicRequestContext) bool {
	// Create HTTP request
	req, err := http.NewRequestWithContext(arc.baseCtx, arc.method, arc.targetURL, bytes.NewReader(arc.requestBody))
	if err != nil {
		log.Printf("Failed to create Anthropic upstream request: %v", err)
		return false
	}

	// Copy headers based on upstream protocol
	if arc.isAnthropicUpstream {
		copyAnthropicHeadersPassthrough(req, arc.originalHeaders)
	} else {
		copyAnthropicHeaders(req, arc.originalHeaders)
	}

	// Resolve credential and set auth header
	// remove-external-upstream P1 (task 4, A17): the
	// env-credential (retired upstream-credential setting) arm is GONE
	// with the external
	// path; the passthrough branch authenticates with the model's OWN
	// resolved credential (arc.credentialAPIKey).
	if arc.credentialAPIKey != "" {
		// Internal model passthrough: use credential's API key
		req.Header.Del("Authorization")
		req.Header.Del("X-API-Key")
		req.Header.Del("x-api-key")
		req.Header.Del("api-key")
		if arc.isAnthropicUpstream {
			req.Header.Set("x-api-key", arc.credentialAPIKey)
		} else {
			req.Header.Set("Authorization", "Bearer "+arc.credentialAPIKey)
		}
	}

	// Send request
	resp, err := h.client.Do(req)
	if err != nil {
		if resp != nil {
			resp.Body.Close()
		}
		log.Printf("Anthropic upstream request failed: %v", err)
		return false
	}
	defer resp.Body.Close()

	// Handle non-OK status
	if resp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(resp.Body)
		log.Printf("Anthropic upstream returned %d: %s", resp.StatusCode, string(bodyBytes))
		debugLog("=== UPSTREAM ERROR RESPONSE ===")
		debugLog("Status: %d", resp.StatusCode)
		debugLog("Body: %s", string(bodyBytes))
		arc.lastError = bodyBytes
		arc.lastStatusCode = resp.StatusCode
		// Phase 3 / Task 22 (Round 3c — W1): the anthropic-passthrough
		// branch produces no *ProviderError, so Retry-After cannot be
		// recovered from the provider-error struct. Capture it here at
		// the existing lastStatusCode set-site so the rate-limit hook
		// can use it as the cooldown seed without re-parsing the body.
		captureRetryAfterHeader(arc, resp)
		return false
	}

	// Handle response based on upstream protocol
	if arc.isAnthropicUpstream {
		// Passthrough: forward upstream response as-is (already in Anthropic format)
		if arc.isStream {
			return h.handlePassthroughStreamResponse(w, resp, arc)
		}
		return h.handlePassthroughNonStreamResponse(w, resp, arc)
	}

	// Translation mode: translate OpenAI response to Anthropic format
	if arc.isStream {
		// Phase 3 / task 3.3: live mode dispatches to the new
		// incremental-translator-driven handler; buffered mode
		// stays on the existing handleAnthropicStreamResponse path
		// (byte-for-byte legacy per task 3.8).
		if !arc.bufferMode {
			return h.handleAnthropicLiveStreamResponse(w, resp, arc)
		}
		return h.handleAnthropicStreamResponse(w, resp, arc)
	}
	return h.handleAnthropicNonStreamResponse(w, resp, arc)
}

// flushingResponseRecorder wraps httptest.ResponseRecorder to implement http.Flusher
type flushingResponseRecorder struct {
	*httptest.ResponseRecorder
}

func (f *flushingResponseRecorder) Flush() {
	// No-op: the ResponseRecorder already captures all written data
}

// doAnthropicInternalRequest handles requests for internal models (direct provider calls)
// It uses the InternalHandler to call the provider directly, then translates the response
// from OpenAI format to Anthropic format.
//
// leg is the [API-TYPE] marker's leg label for this attempt — "main" or
// "fallback" (D6, dual-wire-upstream; see anthropicAttemptLeg). It is a
// LABEL only: it is installed on the InternalHandler and never steers
// behaviour.
func (h *Handler) doAnthropicInternalRequest(w http.ResponseWriter, arc *anthropicRequestContext, modelConfig *models.ModelConfig, leg string) bool {
	// Parse the OpenAI request body
	var openaiReq map[string]interface{}
	if err := json.Unmarshal(arc.requestBody, &openaiReq); err != nil {
		log.Printf("Failed to parse OpenAI request body: %v", err)
		return false
	}

	log.Printf("[DEBUG ANTHROPIC] Creating InternalHandler for model: %s", modelConfig.ID)

	// Side-channel sink for thinking/reasoning text. Buffered mode
	// (legacy) keeps the recorder + TranslateBufferedStream path;
	// live mode threads the true `w` through InternalHandler so the
	// per-event Anthropic-shape emissions reach the client wire
	// directly (recorder is replaced — see Phase 3 / task 3.4).
	var capturedThinking strings.Builder

	// The sink capture is preserved in BOTH modes — see
	// internal_handler.go invariant comment (updated in Phase 3
	// / task 3.9 for dual-mode wording).
	sinkForLive := false
	if !arc.bufferMode {
		// Live mode: we still capture into a sink so the persistence
		// path (finalizeAnthropicSuccess → store.Message.Thinking)
		// gets populated. The wire emission is ADDITIONAL via the
		// translator — that's the deliberate, documented wire-shape
		// change for the internal non-Anthropic variant in live mode.
		sinkForLive = true
	}

	// Use InternalHandler to make the request
	internalHandler := NewInternalHandler(modelConfig, arc.conf.ModelsConfig)
	// D6 (dual-wire-upstream): label this attempt for the [API-TYPE]
	// marker — "main" (the requested row) or "fallback" (a chain hop),
	// derived from the candidate loop var. The label is consumed by the
	// marker at the provider-construction site in internal_handler.go.
	internalHandler.WithAttemptLeg(leg)
	// Phase 3 / Task 22 — install the engine + bus so the
	// InternalHandler seam owns the /v1/messages rate-limit failover
	// hook (ExcludeAndReselect + single retry) for this request. The
	// handler is constructed fresh above, so per-request state (sink,
	// failover hooks) cannot leak across requests.
	internalHandler.SetCredentialFailover(h.credEngine, h.bus)

	// Live-mode wiring: construct the translator and install it via
	// the new SetLiveTranslator setter (mirrors SetThinkingSink at
	// internal_handler.go:109-115). The internal handler's case
	// "content"/"thinking"/"tool_call" arms will drive ProcessEvent
	// instead of writing raw OpenAI SSE chunks to the recorder.
	var arcTranslator *translator.IncrementalStreamTranslator
	if sinkForLive {
		arcTranslator = translator.NewIncrementalStreamTranslator(arc.originalModel)
		arc.liveTranslator = arcTranslator
		if err := internalHandler.SetThinkingSink(&capturedThinking); err != nil {
			log.Printf("[DEBUG ANTHROPIC] Failed to install thinking sink (programming error): %v", err)
			arc.lastError = []byte(err.Error())
			arc.lastStatusCode = http.StatusBadGateway
			return false
		}
		if err := internalHandler.SetLiveTranslator(arcTranslator); err != nil {
			log.Printf("[DEBUG ANTHROPIC] Failed to install live translator (programming error): %v", err)
			arc.lastError = []byte(err.Error())
			arc.lastStatusCode = http.StatusBadGateway
			return false
		}
		// Install the arc reference so emitLivePreamble can set
		// headersSent lazily on the first wire-writing arm. Without
		// this the lazy preamble cannot fire (the internal handler
		// lives in this package but arc is constructed in
		// HandleAnthropicMessages and threaded in).
		internalHandler.SetLiveArc(arc)
	} else {
		// Buffered mode (legacy): keep the recorder + sink + batch
		// translation path.
		recorder := &flushingResponseRecorder{httptest.NewRecorder()}
		if err := internalHandler.SetThinkingSink(&capturedThinking); err != nil {
			log.Printf("[DEBUG ANTHROPIC] Failed to install thinking sink (programming error): %v", err)
			arc.lastError = []byte(err.Error())
			arc.lastStatusCode = http.StatusBadGateway
			return false
		}

		err := internalHandler.HandleRequest(arc.baseCtx, openaiReq, recorder, arc.isStream, arc.conversationKey)
		if err != nil {
			log.Printf("[DEBUG ANTHROPIC] Internal request failed: %v", err)
			anthropicStoreUpstreamFailure(arc, err)
			return false
		}

		// Check response status
		if recorder.Code != http.StatusOK {
			arc.lastError = recorder.Body.Bytes()
			arc.lastStatusCode = recorder.Code
			log.Printf("[DEBUG ANTHROPIC] Internal request returned %d: %s", recorder.Code, string(arc.lastError))
			return false
		}

		// Persist any captured thinking text (side channel) so the
		// final store.Message.Thinking field still gets populated.
		// This runs BEFORE the response handler because
		// handleAnthropicInternalStreamResponse calls
		// extractOpenAIResponseContentFromSSE, which will now return
		// an empty thinking string (the recorder no longer carries
		// thinking SSE).
		if capturedThinking.Len() > 0 {
			arc.accumulatedThinking.WriteString(capturedThinking.String())
		}

		log.Printf("[DEBUG ANTHROPIC] Recorder body length: %d bytes", recorder.Body.Len())

		// Translate response from OpenAI to Anthropic format
		if arc.isStream {
			log.Printf("[DEBUG ANTHROPIC] Calling handleAnthropicInternalStreamResponse")
			return h.handleAnthropicInternalStreamResponse(w, recorder.Body.Bytes(), arc)
		}
		log.Printf("[DEBUG ANTHROPIC] Calling handleAnthropicInternalNonStreamResponse")
		return h.handleAnthropicInternalNonStreamResponse(w, recorder.Body.Bytes(), arc)
	}

	// Live branch (only reached if sinkForLive == true). We use the
	// TRUE w (not a recorder) so the translator's per-event Anthropic
	// emissions reach the client wire directly. The handler emits
	// SSE headers itself via SetStreamHeaders inside handleStream.

	// IMPORTANT: the live preamble is NOT emitted up-front here. The
	// fallback loop guard at the loop-top (handler_anthropic.go
	// :256-264) breaks on `arc.headersSent && !arc.bufferMode`. If
	// we set headersSent now and the internal attempt fails before
	// any provider event lands, the fallback would be blocked even
	// though no byte reached the client. The preamble is instead
	// lazy-emitted from handleStream's first wire-writing arm
	// (case "content"/"thinking"/"tool_call"), which preserves the
	// pre-first-byte fallback semantics. This mirrors the recorder-
	// based buffered path where headersSent is set only AFTER the
	// recorder has captured all chunks (handleAnthropicInternalStreamResponse
	// :735-749), so a failed internal attempt never trips the
	// fallback guard.

	// Drive the InternalHandler with the TRUE w — translator events
	// reach the wire directly. Per-event writeMu-equivalent
	// discipline is the translator's single-wire-writer contract
	// (no concurrent writers in the internal handler event loop).
	err := internalHandler.HandleRequest(arc.baseCtx, openaiReq, w, arc.isStream, arc.conversationKey)
	if err != nil {
		log.Printf("[DEBUG ANTHROPIC] Internal request failed: %v", err)
		// remove-external-upstream P5: a NON-STREAM provider error is
		// raised before any wire write (handleNonStream returns the
		// provider error without writing — internal_handler.go:424-427),
		// so nothing has reached the client. Surface it through the
		// standard error-envelope path (lastError/lastStatusCode → the
		// caller's `!headersSent` branch) instead of returning true,
		// which would leave the client with an empty 200.
		if !arc.isStream {
			anthropicStoreUpstreamFailure(arc, err)
			return false
		}
		// Mid-stream error path (NB2): the InternalHandler's
		// case "error" arm has already run translator.Finalize()
		// + emitted a well-formed Anthropic error event on the wire
		// (see internal_handler.go case "error"). Headers are
		// already sent and we cannot change the wire shape
		// retroactively. Returning true aborts the fallback loop
		// (arc.headersSent is now true) — the client receives the
		// error envelope and can reconnect. arc.lastError is NOT
		// set here so a future retry sees a clean state.
		return true // Don't retry after headers sent
	}

	// Review-fix #1 (Phase 3 review): ProcessEvent is now the SINGLE
	// source of truth for the arc mirror in live mode. The translator
	// accumulates into StreamState directly (mirroring accumulateChunk
	// in ProcessChunk) and the arc mirror reads from State() below.
	// The legacy capturedThinking→arc write is REMOVED here because:
	//   1. State().ThinkingContent already carries the full thinking
	//      text accumulated during typed events.
	//   2. Writing capturedThinking too produced a duplicate append on
	//      every internal live-mode streaming response, leaking one
	//      full copy of the thinking text into store.Message.Thinking.
	// Buffered mode (else branch above) still uses the capturedThinking
	// side channel because the legacy recorder-based path doesn't drive
	// the translator — that path is unchanged.

	// F3 parity (fix round #1 — Anthropic lane, live internal stream):
	// a STREAM that carried no usable output (no content/thinking/tool
	// events) is not a win — UNLESS the finalize frames were already
	// written (D-A, fix round #2: the done arm commits the client to
	// this stream once message_delta + message_stop are on the wire);
	// then the completion stays SERVED and no switch is possible.
	// Nothing payload-bearing emitted ⇒ failing the attempt keeps the
	// pre-commit switch window open and the walk continues.
	// STREAM-only: a non-stream live request never drives the
	// translator (its usable gate lives in handleNonStream).
	if arc.isStream && arcTranslator != nil && !arc.payloadCommitted {
		if st := arcTranslator.State(); st == nil ||
			!usableModelOutput(st.AccumulatedContent.String(), st.ThinkingContent.String(), len(st.ToolCalls), 0) {
			log.Printf("[ANTHROPIC] request %s: model %s live internal stream carried no usable output — continuing the fallback walk", arc.reqID, arc.servedModel)
			return false
		}
	}

	// Mirror the translator's accumulated text + tool-calls into the
	// arc builders (the StreamState is the source of truth; the arc
	// builders feed finalizeAnthropicSuccess).
	if arcTranslator != nil {
		st := arcTranslator.State()
		if st != nil {
			arc.accumulatedResponse.WriteString(st.AccumulatedContent.String())
			arc.accumulatedThinking.WriteString(st.ThinkingContent.String())
			// Mirror tool calls from the StreamState into the
			// store-format list.
			for _, tc := range st.ToolCalls {
				if tc.ID == "" || tc.Name == "" {
					continue
				}
				arc.accumulatedToolCalls = append(arc.accumulatedToolCalls, store.ToolCall{
					ID:   tc.ID,
					Type: "tool_use",
					Function: store.Function{
						Name:      tc.Name,
						Arguments: tc.Arguments.String(),
					},
				})
			}
		}
	}

	// Finalize with assistant message
	h.finalizeAnthropicSuccess(arc)

	return true
}

// openAIBodyTerminalFinish reports whether an OpenAI-shaped body's
// choices carry a TERMINAL finish_reason ("content_filter" / "length").
// D-B (fix round #2): such a completion — even with empty content — is
// the upstream's final answer and must be forwarded, mirroring the race
// lane's responseHasUsableContent rule. Local read of the raw body; the
// shared extractors deliberately keep their signatures unchanged.
func openAIBodyTerminalFinish(body []byte) bool {
	var parsed struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return false
	}
	for _, ch := range parsed.Choices {
		switch ch.FinishReason {
		case "content_filter", "length":
			return true
		}
	}
	return false
}

// handleAnthropicInternalNonStreamResponse handles non-streaming internal responses
func (h *Handler) handleAnthropicInternalNonStreamResponse(w http.ResponseWriter, openaiBody []byte, arc *anthropicRequestContext) bool {
	debugLog("=== INTERNAL OPENAI RESPONSE ===")
	debugLog("OpenAI Body: %s", string(openaiBody))

	// Extract content for storage before translation
	content, thinking, toolCalls := extractOpenAIResponseContentFromJSON(openaiBody)
	arc.accumulatedResponse.WriteString(content)
	arc.accumulatedThinking.WriteString(thinking)
	arc.accumulatedToolCalls = append(arc.accumulatedToolCalls, toolCalls...)

	// F3 parity (fix round #1) + D-B (fix round #2): a content-less 200
	// is not a usable win — EXCEPT the terminal finish_reason shapes
	// (content_filter / length): that completion IS the upstream's
	// answer and must be forwarded, mirroring the race lane's rule.
	// The gate sits BEFORE any client byte is written, so the walk can
	// continue into the chain (shared predicate usableModelOutput).
	if !usableModelOutput(content, thinking, len(toolCalls), 0) && !openAIBodyTerminalFinish(openaiBody) {
		log.Printf("[ANTHROPIC] request %s: model %s answered a content-less 200 — continuing the fallback walk", arc.reqID, arc.servedModel)
		return false
	}

	// Translate to Anthropic format
	anthropicResp, err := translator.TranslateNonStreamResponse(openaiBody, arc.originalModel)
	if err != nil {
		log.Printf("Failed to translate Anthropic internal response: %v", err)
		return false
	}

	debugLog("=== ANTHROPIC RESPONSE ===")
	debugLog("Anthropic Body: %s", string(anthropicResp))

	// Send response. Capture the write outcome: finalize below uses it to
	// gate the sticky record (a dropped body is not a delivered success).
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, arc.clientWriteErr = w.Write(anthropicResp)

	// Finalize with assistant message
	h.finalizeAnthropicSuccess(arc)

	return true
}

// handleAnthropicInternalStreamResponse handles streaming internal responses
func (h *Handler) handleAnthropicInternalStreamResponse(w http.ResponseWriter, openaiBody []byte, arc *anthropicRequestContext) bool {
	// Extract content for storage before translation
	content, thinking, toolCalls := extractOpenAIResponseContentFromSSE(openaiBody)
	arc.accumulatedResponse.WriteString(content)
	arc.accumulatedThinking.WriteString(thinking)
	arc.accumulatedToolCalls = append(arc.accumulatedToolCalls, toolCalls...)

	// F3 parity (fix round #1): content-less buffered stream — gate
	// BEFORE any client byte is written so the walk continues.
	if !usableModelOutput(content, thinking, len(toolCalls), 0) {
		log.Printf("[ANTHROPIC] request %s: model %s answered a content-less stream — continuing the fallback walk", arc.reqID, arc.servedModel)
		return false
	}

	// Translate buffered OpenAI stream to Anthropic format
	anthropicEvents, err := translator.TranslateBufferedStream(openaiBody, arc.originalModel)
	if err != nil {
		log.Printf("Failed to translate Anthropic internal stream: %v", err)
		_ = h.sendAnthropicSSEError(w, "api_error", "Stream translation failed")
		return true // Don't retry after headers sent
	}

	// Send headers if not already sent
	if !arc.headersSent {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		arc.headersSent = true

		// Send initial comment to establish byte stream
		w.Write([]byte(": connected\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}

	// Write translated events (last-write outcome gates the sticky record)
	_, arc.clientWriteErr = w.Write(anthropicEvents)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}

	// Finalize with assistant message
	h.finalizeAnthropicSuccess(arc)

	return true
}

// handleAnthropicNonStreamResponse handles a non-streaming response
func (h *Handler) handleAnthropicNonStreamResponse(w http.ResponseWriter, resp *http.Response, arc *anthropicRequestContext) bool {
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))
	if err != nil {
		log.Printf("Failed to read Anthropic upstream response: %v", err)
		return false
	}

	// Extract content for storage before translation
	content, thinking, toolCalls := extractOpenAIResponseContentFromJSON(bodyBytes)
	arc.accumulatedResponse.WriteString(content)
	arc.accumulatedThinking.WriteString(thinking)
	arc.accumulatedToolCalls = append(arc.accumulatedToolCalls, toolCalls...)

	// F3 parity (fix round #1) + D-B (fix round #2): content-less 200 —
	// gate before any client byte so the walk continues, with the same
	// content_filter / length terminal-finish exception as the race lane.
	if !usableModelOutput(content, thinking, len(toolCalls), 0) && !openAIBodyTerminalFinish(bodyBytes) {
		log.Printf("[ANTHROPIC] request %s: model %s answered a content-less 200 — continuing the fallback walk", arc.reqID, arc.servedModel)
		return false
	}

	// Translate to Anthropic format
	anthropicResp, err := translator.TranslateNonStreamResponse(bodyBytes, arc.originalModel)
	if err != nil {
		log.Printf("Failed to translate Anthropic response: %v", err)
		return false
	}

	// Send response (last-write outcome gates the sticky record)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, arc.clientWriteErr = w.Write(anthropicResp)

	// Finalize with assistant message
	h.finalizeAnthropicSuccess(arc)

	return true
}

// handleAnthropicLiveStreamResponse (Phase 3 / task 3.3) drives the new
// IncrementalStreamTranslator off the upstream scanner loop, flushing
// per-emitted event. Live mode (X-LLMProxy-Buffer-Response absent)
// replaces the buffered handleAnthropicStreamResponse path so the
// first Anthropic content byte lands BEFORE upstream completion.
//
// Mirrors the passthrough scanner shape at :1245-1290 (bufio.Scanner
// with the 1MB buffer cap from :821); the only material difference
// is that we feed each line through translator.IncrementalStreamTranslator
// instead of forwarding bytes verbatim, and we flush after each
// translated event instead of after each line.
//
// Preamble emit (NB8): the SSE preamble `: connected\n\n` + initial
// flush is emitted ONCE on the FIRST wire-writing event — lazy-emit
// rather than up-front so the fallback-loop guard at :256-264
// (`arc.headersSent && !arc.bufferMode`) does NOT trip until the
// first byte has actually been written. This preserves pre-first-
// byte fallback semantics: if the upstream returns no chunks (or
// errors before sending data), the fallback chain still runs.
func (h *Handler) handleAnthropicLiveStreamResponse(w http.ResponseWriter, resp *http.Response, arc *anthropicRequestContext) bool {
	debugLog("=== LIVE STREAM START ===")
	debugLog("Request ID: %s", arc.reqID)
	debugLog("Model: %s", arc.originalModel)

	// Construct the per-request translator. Installed lazily so tests
	// can pre-inspect/inject it; the scanner-driven loop below feeds
	// it raw SSE lines via ProcessChunk.
	if arc.liveTranslator == nil {
		arc.liveTranslator = translator.NewIncrementalStreamTranslator(arc.originalModel)
	}
	tr := arc.liveTranslator

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024) // 1MB cap, mirrors :821
	var doneSeen bool

	for scanner.Scan() {
		if arc.baseCtx.Err() != nil {
			log.Printf("Client disconnected during live stream")
			// Client-disconnect terminal: the stream was cut mid-flight, so
			// this attempt is not a delivered success.
			arc.deliveryTruncated = true
			break
		}

		line := scanner.Bytes()

		// Skip empty lines and SSE comments.
		if len(line) == 0 {
			continue
		}

		// Check for [DONE] — finalize on the way out.
		if bytes.HasPrefix(line, []byte("data: [DONE]")) {
			doneSeen = true
			break
		}

		// Review-fix #5 (Phase 3 review): the legacy `forward non-data
		// lines verbatim` rule leaked OpenAI-shape bytes (e.g. `event:`
		// lines, blank framing) onto the Anthropic wire when the upstream
		// emitted non-Anthropic framing. Buffered mode (`stream.go`
		// scanner) only passes `data:` lines into the translator, so
		// live mode now matches that hygiene: forward ONLY SSE comments
		// (`: ...` lines — heartbeat keep-alives the Anthropic client
		// tolerates) and DROP every other non-`data:` line.
		if !bytes.HasPrefix(line, []byte("data: ")) {
			if bytes.HasPrefix(line, []byte(":")) {
				if !arc.headersSent {
					writeLiveStreamPreamble(w, arc)
				}
				w.Write(line)
				w.Write([]byte("\n"))
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			}
			// non-comment, non-data line (e.g. `event: ...`, blank
			// framing) — drop it. The buffered path also drops these
			// because it only feeds `data:` lines into the translator.
			continue
		}

		events, err := tr.ProcessChunk(line)
		if err != nil {
			// Review-fix #3 (Phase 3 review): ProcessChunk emits the
			// preamble BEFORE attempting to parse the JSON body, and
			// returns the preamble events alongside the parse error.
			// The legacy `continue` here DROPPED those events: by the
			// time we hit this line messageStartSent / pingSent are
			// already true, but the wire has never seen message_start
			// or ping — the client gets a stream that starts at the
			// first parseable chunk instead of the well-formed
			// message_start preamble the Anthropic wire protocol
			// expects.
			//
			// Fix: still emit whatever events ProcessChunk returned.
			// The parse error only means THIS chunk's body was bad;
			// the preamble and any preceding successful chunks are
			// still valid wire bytes. Dropping them violates the
			// well-formed-stream contract.
			log.Printf("Live stream translator chunk failed: %v (continuing with %d preamble events)", err, len(events))
		}

		if len(events) > 0 && !arc.headersSent {
			writeLiveStreamPreamble(w, arc)
		}

		// Mirror per-event payload into arc.accumulated* and write
		// each emitted event to the wire, flushing after each.
		// wi-7769a812 part 2: the FIRST forwarded non-ping event is
		// the COMMIT (first non-heartbeat upstream payload frame) —
		// the lazy preamble above only set headersSent (framing).
		for _, ev := range events {
			mirrorTranslatorEventIntoArc(ev, arc)
			if _, err := w.Write([]byte(ev)); err != nil {
				log.Printf("Live stream wire write failed: %v", err)
				return true
			}
			if !arc.payloadCommitted && !anthropicEventIsPing(ev) {
				arc.payloadCommitted = true
			}
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	}

	if err := scanner.Err(); err != nil {
		log.Printf("Live stream scanner error: %v", err)
		// Scanner read error: truncated upstream terminal.
		arc.deliveryTruncated = true
	}

	// Finalize — emit block-stops + message_delta + message_stop on
	// the wire. Whether [DONE] was seen or not, Finalize always emits
	// message_stop (mirrors stream.go:238-241 batch parity).
	finalEvents, err := tr.Finalize()
	if err != nil {
		log.Printf("Live stream finalize failed: %v", err)
	} else {
		if len(finalEvents) > 0 && !arc.headersSent {
			writeLiveStreamPreamble(w, arc)
		}
		for _, ev := range finalEvents {
			mirrorTranslatorEventIntoArc(ev, arc)
			// Last-write outcome for the live path: recorded on BOTH the
			// success path and the existing break so finalize sees the
			// last write the attempt actually performed.
			_, werr := w.Write([]byte(ev))
			arc.clientWriteErr = werr
			if werr != nil {
				log.Printf("Live stream final wire write failed: %v", werr)
				break
			}
			// wi-7769a812 part 2 — NO commit here: Finalize's events
			// (block-stops / message_delta / message_stop) are
			// SYNTHESIZED by the translator, not upstream payload
			// frames — on an empty stream Finalize still emits
			// message_stop, and treating that as a commit would close
			// the fallback window on framing-only progress (the exact
			// defect the commit flag exists to prevent). The scan phase
			// above is the authoritative commit site: every real
			// upstream payload frame passes through it.
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	}

	// If the stream ended without [DONE], the documented contract is
	// a well-formed Anthropic error event AFTER message_stop
	// (handler_anthropic.go:880-886 baseline). This matches the
	// buffered path's error envelope shape.
	if !doneSeen {
		// Missing upstream [DONE]: truncated terminal — closed with an
		// error event and never recorded (the sticky gate reads this).
		arc.deliveryTruncated = true
		arc.clientWriteErr = h.sendAnthropicSSEError(w, "api_error", "Stream ended unexpectedly")
	}

	// F3 parity (fix round #1): no payload frame was ever forwarded
	// (payloadCommitted stays false on a content-less stream — the
	// translator's synthesized framing deliberately does not commit).
	// Nothing usable reached the client, so the attempt is a failure and
	// the walk continues (the pre-commit switch window is open).
	if !arc.payloadCommitted {
		log.Printf("[ANTHROPIC] request %s: model %s live stream carried no payload frame — continuing the fallback walk", arc.reqID, arc.servedModel)
		return false
	}

	// Persist the assistant message and publish completion.
	h.finalizeAnthropicSuccess(arc)
	return true
}

// writeLiveStreamPreamble emits the SSE preamble (: connected\n\n)
// and sets arc.headersSent. Called lazily on the first wire-writing
// event so the fallback-loop guard at :256-264 does not trip until
// at least one byte has been written to the client.
func writeLiveStreamPreamble(w http.ResponseWriter, arc *anthropicRequestContext) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	arc.headersSent = true
	fmt.Fprint(w, ": connected\n\n")
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// mirrorTranslatorEventIntoArc scans a single Anthropic SSE event
// string and appends any text/thinking/tool_use delta payload to the
// arc.accumulated* builders — same shape as the buffered path's
// extractOpenAIResponseContentFromSSE on the recorder body. The
// single source of truth is the translator's StreamState, but the
// arc builders are the persistence path's contract (see
// finalizeAnthropicSuccess at handler_anthropic.go:961-983).
func mirrorTranslatorEventIntoArc(eventStr string, arc *anthropicRequestContext) {
	// Cheap line-prefix scan — full event-by-event parse is overkill
	// here because the payload is already typed for us. We just need
	// to fold each text/thinking/input_json_delta into the right
	// arc builder so finalizeAnthropicSuccess has the full text +
	// thinking + tool-calls at hand.
	lines := strings.Split(eventStr, "\n")
	var currentEvent string
	for _, ln := range lines {
		switch {
		case strings.HasPrefix(ln, "event: "):
			currentEvent = strings.TrimPrefix(ln, "event: ")
		case strings.HasPrefix(ln, "data: "):
			payload := strings.TrimPrefix(ln, "data: ")
			applyTranslatorEventPayloadToArc(currentEvent, payload, arc)
			currentEvent = ""
		}
	}
}

// applyTranslatorEventPayloadToArc folds one data line's parsed JSON
// payload into the arc.accumulated* builders.
func applyTranslatorEventPayloadToArc(eventType, payload string, arc *anthropicRequestContext) {
	var p map[string]interface{}
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		return
	}
	switch eventType {
	case string(translator.EventContentBlockDelta):
		delta, ok := p["delta"].(map[string]interface{})
		if !ok {
			return
		}
		switch delta["type"] {
		case "text_delta":
			if t, ok := delta["text"].(string); ok {
				arc.accumulatedResponse.WriteString(t)
			}
		case "thinking_delta":
			if t, ok := delta["thinking"].(string); ok {
				arc.accumulatedThinking.WriteString(t)
			}
		case "input_json_delta":
			// Tool call args accumulate on the liveTranslator's
			// StreamState.ToolCalls; we mirror a synthetic tool-call
			// entry here so the persisted ToolCalls list is populated.
			if pj, ok := delta["partial_json"].(string); ok {
				// Append into the LAST tool call's Arguments (or
				// append a new tool call entry if none yet).
				if len(arc.accumulatedToolCalls) == 0 {
					arc.accumulatedToolCalls = append(arc.accumulatedToolCalls, store.ToolCall{
						Function: store.Function{Arguments: pj},
					})
				} else {
					last := &arc.accumulatedToolCalls[len(arc.accumulatedToolCalls)-1]
					last.Function.Arguments += pj
				}
			}
		}
	case string(translator.EventContentBlockStart):
		// Track tool_use id/name so persisted ToolCalls are populated.
		if cb, ok := p["content_block"].(map[string]interface{}); ok {
			if cb["type"] == "tool_use" {
				id, _ := cb["id"].(string)
				name, _ := cb["name"].(string)
				// Review-fix #2 (Phase 3 review): the legacy code
				// only filled the last entry's empty id/name — when a
				// second tool_use block started (tool B arrives after
				// tool A already has id+name), the new id/name was
				// SILENTLY DROPPED and B's input_json_deltas later
				// appended into A's Arguments, producing one persisted
				// tool call with concatenated JSON from both tools.
				//
				// The fix:
				//   - if the last entry has a DIFFERENT id (or is empty),
				//     APPEND a fresh entry — that's a new tool call.
				//   - else (same id, or first entry) fill the empty
				//     id/name on the last entry — that mirrors the
				//     OpenAI upstream's split-arrival quirk (id in one
				//     delta, name in a later one) and the translator's
				//     own id+name buffering.
				if len(arc.accumulatedToolCalls) > 0 {
					last := &arc.accumulatedToolCalls[len(arc.accumulatedToolCalls)-1]
					if last.ID != "" && last.ID != id {
						arc.accumulatedToolCalls = append(arc.accumulatedToolCalls, store.ToolCall{
							ID:       id,
							Type:     "tool_use",
							Function: store.Function{Name: name},
						})
					} else {
						if last.ID == "" {
							last.ID = id
						}
						if last.Function.Name == "" {
							last.Function.Name = name
						}
						last.Type = "tool_use"
					}
				} else {
					arc.accumulatedToolCalls = append(arc.accumulatedToolCalls, store.ToolCall{
						ID:       id,
						Type:     "tool_use",
						Function: store.Function{Name: name},
					})
				}
			}
		}
	}
}

// handleAnthropicStreamResponse handles a streaming response
func (h *Handler) handleAnthropicStreamResponse(w http.ResponseWriter, resp *http.Response, arc *anthropicRequestContext) bool {
	debugLog("=== STREAM RESPONSE START ===")
	debugLog("Request ID: %s", arc.reqID)
	debugLog("Model: %s", arc.originalModel)

	// Send headers immediately for TTFB
	if !arc.headersSent {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		arc.headersSent = true

		// Send initial comment to establish byte stream
		w.Write([]byte(": connected\n\n"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		debugLog("Headers sent, connection established")
	}

	// Buffer all OpenAI chunks
	var buffer bytes.Buffer
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024) // Increase max token size from default 64KB to 1MB
	chunkCount := 0

	for scanner.Scan() {
		line := scanner.Bytes()
		chunkCount++

		// Buffer the line
		buffer.Write(line)
		buffer.WriteByte('\n')

		// Log chunk (truncated for large content)
		lineStr := string(line)
		if len(lineStr) > 200 {
			debugLog("Chunk #%d: %s...", chunkCount, lineStr[:200])
		} else {
			debugLog("Chunk #%d: %s", chunkCount, lineStr)
		}

		// Check for [DONE]
		if bytes.HasPrefix(line, []byte("data: [DONE]")) {
			debugLog("Stream complete, received %d chunks, translating...", chunkCount)

			// Extract content for storage before translation
			content, thinking, toolCalls := extractOpenAIResponseContentFromSSE(buffer.Bytes())
			arc.accumulatedResponse.WriteString(content)
			arc.accumulatedThinking.WriteString(thinking)
			arc.accumulatedToolCalls = append(arc.accumulatedToolCalls, toolCalls...)

			// F3 parity (fix round #1): content-less buffered stream.
			// Headers/framing may already be on the wire, but NO payload
			// frame has been forwarded — the pre-commit advance window
			// is open, so the walk continues.
			if !usableModelOutput(content, thinking, len(toolCalls), 0) {
				log.Printf("[ANTHROPIC] request %s: model %s answered a content-less stream — continuing the fallback walk", arc.reqID, arc.servedModel)
				return false
			}

			// Translate buffered stream and flush
			anthropicEvents, err := translator.TranslateBufferedStream(buffer.Bytes(), arc.originalModel)
			if err != nil {
				log.Printf("Failed to translate Anthropic stream: %v", err)
				_ = h.sendAnthropicSSEError(w, "api_error", "Stream translation failed")
				return true // Don't retry after headers sent
			}

			// Log translated events
			eventLines := strings.Split(string(anthropicEvents), "\n")
			debugLog("=== TRANSLATED EVENTS (%d lines) ===", len(eventLines))
			for i, eventLine := range eventLines {
				if strings.TrimSpace(eventLine) != "" {
					debugLog("Event line %d: %s", i+1, eventLine)
				}
			}

			_, arc.clientWriteErr = w.Write(anthropicEvents)
			// wi-7769a812 part 2: the translated event batch is the
			// payload frame (the buffered path delivers everything at
			// [DONE] — this write IS the first payload frame).
			arc.payloadCommitted = true
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}

			// Finalize with assistant message
			h.finalizeAnthropicSuccess(arc)

			debugLog("=== STREAM COMPLETE ===")
			return true
		}
	}

	// Stream ended without [DONE]
	if err := scanner.Err(); err != nil {
		log.Printf("Anthropic stream error: %v", err)
	}

	_ = h.sendAnthropicSSEError(w, "api_error", "Stream ended unexpectedly")
	return true // Don't retry after headers sent
}

// ─────────────────────────────────────────────────────────────────────────────
// Helper Functions
// ─────────────────────────────────────────────────────────────────────────────

// anthropicRequestContext holds state for an Anthropic request
// anthropicFailoverInfo records one credential rotation performed by
// the Anthropic passthrough branch (wi-4b8d21e7, review S-5).
type anthropicFailoverInfo struct {
	fromCredentialID string
	toCredentialID   string
	class            credFailoverClass
	cooldown         time.Duration
}

type anthropicRequestContext struct {
	conf                ConfigSnapshot
	targetURL           string
	reqID               string
	startTime           time.Time
	reqLog              *store.RequestLog
	modelList           []string
	anthropicReq        *translator.AnthropicRequest
	requestBody         []byte // request body to send (translated or passthrough)
	originalBody        []byte // original Anthropic body (always preserved)
	isStream            bool
	originalModel       string
	baseCtx             context.Context
	method              string
	originalHeaders     http.Header
	headersSent         bool
	lastError           []byte
	lastStatusCode      int
	isAnthropicUpstream bool   // true when upstream speaks Anthropic protocol
	credentialAPIKey    string // resolved API key from model's credential (for internal passthrough)

	// tokenID / tokenName identify the AUTHENTICATED token of this
	// request ("" when the token store is absent — the auth-disabled
	// degradation). The chat lane carries the same pair on its request
	// context; the Anthropic lane kept the token in a local until the
	// scope work needed it on the denial path.
	tokenID   string
	tokenName string

	// payloadCommitted (wi-7769a812 part 2) — the Anthropic route's
	// OWN commit flag: true once the FIRST NON-HEARTBEAT upstream
	// payload frame has been forwarded to the client. The lazy
	// preamble boundary (": connected" + headers) sets headersSent
	// WITHOUT setting this — headersSent is PROVEN non-committing
	// (writeLiveStreamPreamble fires on the first wire-writing event,
	// including SSE comment keep-alives), so the fallback-iteration
	// gate reads THIS flag, never headersSent. Set at every payload
	// write site: the live translator loop (non-ping events), the
	// passthrough pipe (non-ping data lines), the buffered stream
	// final write, and the non-stream body write.
	payloadCommitted bool

	// lastAttempt* (wi-7769a812 part 2) — the upstream identity of
	// the MOST RECENT attempt, stashed by attemptAnthropicModel so
	// the sequential loop can feed the skip cache on LIMIT-CLASS
	// failures (D3) without re-resolving. Zero values on resolution
	// failure = no mark.
	lastAttemptCredentialID string
	lastAttemptProvider     string
	lastAttemptModel        string

	// scope is THE authorization scope of this request (ADR D2/D7) — the
	// chat lane's mirror. nil => UNRESTRICTED (anonymous or a wildcard
	// token); denyAll => DENY-ALL; otherwise a restricted reach set.
	scope *authz.Scope

	// upstreamAttempts counts the upstream attempts this request made
	// (the Anthropic lane is a SEQUENTIAL walk: the counter is bumped
	// at the attempt site — the h.attemptAnthropicModel call).
	//
	// It is the seam for the attempt-count-keyed terminal verdict
	// (leader ruling): ZERO attempts + every remaining candidate
	// scope-excluded => 403 access_denied; >= 1 attempt => the terminal
	// availability envelope is UNCHANGED.
	upstreamAttempts int

	// scopeExhausted records that the group re-entry exhausted ON
	// SCOPE (every remaining member was outside this token's reach).
	scopeExhausted bool

	// lastFailover (wi-4b8d21e7, review S-5) — the credential rotation
	// the passthrough branch performed on THIS attempt: the account it
	// moved AWAY from, the account it moved to, the failure class and
	// the cooldown the engine ACTUALLY seeded. The operator-facing
	// [MODEL-SKIP] line and the model_credential_failover event report
	// the REAL outcome — not an assumption about which layer was
	// touched. nil when no rotation happened.
	lastFailover *anthropicFailoverInfo

	// anthropicRequestContext P2 group fields (Am21/Am24 mirror of
	// requestContext): original list preserved for the re-entry
	// rebuild; groupPick for metering-adjacent identity + failure
	// semantics. wi-7769a812 part 2: groupReentered (max-ONE
	// re-entry) is RETIRED — groupAdvances + groupTriedMembers bound
	// the member iteration to N attempts for an N-member group,
	// mirroring the OpenAI route.
	modelListOriginal []string
	groupPick         *groupPickInfo
	groupAdvances     int
	groupTriedMembers map[string]bool

	// bufferMode is the per-request delivery mode (real-streaming-default
	// plan, Phase 3 / task 3.7): true = buffered (legacy, header opt-in
	// via X-LLMProxy-Buffer-Response), false = live streaming (the
	// default when the header is absent). Threaded at
	// HandleAnthropicMessages via bufferModeFor(r). Buffered mode keeps
	// today's handleAnthropicStreamResponse + TranslateBufferedStream
	// code paths; live mode dispatches to handleAnthropicLiveStreamResponse
	// + the new IncrementalStreamTranslator.
	bufferMode bool

	// Phase 3 / Task 16 — Anthropic-path affinity plumbing.
	//
	// leadingUserRun is cached at attempt-anthropic-model time (cheap
	// walk over the LEADING CONTIGUOUS user-message run in the
	// Anthropic-shape messages). conversationKey is computed
	// POST-AUTH on the Anthropic path equivalent of handler.go's
	// post-auth wiring site (HandleAnthropicMessages after auth
	// populates authToken / tokenID), then threaded through
	// NewInternalHandler.HandleRequest so
	// /v1/messages internal resolution uses ResolveInternalConfigWithAffinity.
	//
	// Retry-After (Round 3c — W1): the anthropic-passthrough branch
	// produces NO *ProviderError; doAnthropicRequest discards
	// resp.Header. captured at the existing arc.lastStatusCode set-site
	// (handler_anthropic.go:423-424) so the Task 22 W1 classifier +
	// ExcludeAndReselect retry can read it.
	leadingUserRun  string
	conversationKey string
	retryAfter      time.Duration

	// servedModel is the CONCRETE model id the walk is about to attempt
	// — set at walk-top, immediately BEFORE the attempt (design §4.4
	// ordering trap: setting it post-success would be too late, because
	// finalizeAnthropicSuccess runs from INSIDE attemptAnthropicModel).
	// On a delivered success the last pre-attempt set is exactly the
	// serving model (a group MEMBER id — keyspace-consistent with the
	// sticky choke-point lists); on failure it is never read (no
	// finalize runs); marshal-failure `continue`s skip the set for
	// never-attempted models; group re-entry overwrites it on the
	// rebuilt walk.
	servedModel string

	// clientWriteErr / deliveryTruncated are the DELIVERY GATE for the
	// sticky last-success record (reviewer ruling: FULL SYMMETRY with the
	// OpenAI lanes). They describe the LAST attempt only — both are RESET
	// at walk-top beside servedModel so nothing leaks across attempts.
	//
	//   clientWriteErr      — the outcome of the last client write this
	//                         attempt performed before finalize (nil when
	//                         every write succeeded). A failed last write
	//                         means the response did not fully reach the
	//                         client, so the record is skipped.
	//   deliveryTruncated   — the attempt ended in a TRUNCATED terminal:
	//                         missing upstream [DONE] on the live path,
	//                         a scanner read error, or a client
	//                         disconnect. These are closed with an error
	//                         event, never recorded (mirrors the buffered
	//                         path's existing skip).
	//
	// NOT gated (documented residual, pkg/stickyorder doc.go): the
	// internal-LIVE path — its writes happen inside internal_handler.go
	// and are not surfaced here.
	clientWriteErr    error
	deliveryTruncated bool

	// Response tracking (for storing assistant message)
	accumulatedResponse  strings.Builder
	accumulatedThinking  strings.Builder
	accumulatedToolCalls []store.ToolCall

	// liveTranslator is set ONLY in live mode (bufferMode==false) by
	// doAnthropicInternalRequest. The internal typed-event path drives
	// it via ProcessEvent; the scanner-driven live handler
	// (handleAnthropicLiveStreamResponse) feeds it raw SSE lines via
	// ProcessChunk. nil in buffered mode.
	liveTranslator *translator.IncrementalStreamTranslator
}

// sendAnthropicError sends an error response in Anthropic format
func (h *Handler) sendAnthropicError(w http.ResponseWriter, errorType, message string, statusCode int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)

	errorResp := map[string]interface{}{
		"type": "error",
		"error": map[string]interface{}{
			"type":    errorType,
			"message": message,
		},
	}
	errBytes, err := json.Marshal(errorResp)
	if err != nil {
		log.Printf("failed to marshal error response: %v", err)
		return
	}
	w.Write(errBytes)
}

// finalizeAnthropicSuccess updates the request log and appends the assistant message.
// This is the equivalent of finalizeSuccess in handler_functions.go.
func (h *Handler) finalizeAnthropicSuccess(arc *anthropicRequestContext) {
	// Build assistant message from accumulated response
	assistantMsg := store.Message{
		Role:     "assistant",
		Content:  arc.accumulatedResponse.String(),
		Thinking: arc.accumulatedThinking.String(),
	}

	// Include tool calls if any were accumulated
	if len(arc.accumulatedToolCalls) > 0 {
		assistantMsg.ToolCalls = arc.accumulatedToolCalls
	}

	// Append to messages array
	arc.reqLog.Messages = append(arc.reqLog.Messages, assistantMsg)

	// Update status and timing
	arc.reqLog.Status = "completed"
	arc.reqLog.EndTime = time.Now()
	arc.reqLog.Duration = time.Since(arc.startTime).String()
	h.store.Add(arc.reqLog)
	h.publishEvent("request_completed", map[string]interface{}{"id": arc.reqID})

	// Sticky last-success: this finalize funnel is the ONLY site on the
	// Anthropic lane that reaches completion, but "finalize ran" is not
	// the same as "the client received the response". Mirror the OpenAI
	// shape: the shared predicate + the attempt's DELIVERY outcome.
	//   - clientWriteErr   — the last client write failed (did not reach
	//                        the client);
	//   - deliveryTruncated — truncated terminal (no [DONE], scanner
	//                        error, client disconnect) closed with an
	//                        error event.
	// Status codes, envelopes, store.Add, logging and the return value
	// are untouched — this gate applies to the sticky record ONLY.
	if arc.conf.stickyActive(arc.conversationKey) && arc.servedModel != "" &&
		arc.clientWriteErr == nil && !arc.deliveryTruncated {
		h.stickyEngine.RecordSuccess(arc.conversationKey, arc.servedModel)
	}
}

// extractOpenAIResponseContent extracts content, thinking, and tool calls from OpenAI response.
func extractOpenAIResponseContentFromJSON(openaiBody []byte) (content, thinking string, toolCalls []store.ToolCall) {
	var resp map[string]interface{}
	if err := json.Unmarshal(openaiBody, &resp); err != nil {
		return "", "", nil
	}

	choices, _ := resp["choices"].([]interface{})
	if len(choices) == 0 {
		return "", "", nil
	}

	choice, _ := choices[0].(map[string]interface{})
	message, _ := choice["message"].(map[string]interface{})
	if message == nil {
		return "", "", nil
	}

	// Extract content
	content, _ = message["content"].(string)

	// Extract thinking (from reasoning_content if present)
	thinking, _ = message["reasoning_content"].(string)

	// Extract tool calls
	if tcs, ok := message["tool_calls"].([]interface{}); ok {
		for _, tc := range tcs {
			if tcMap, ok := tc.(map[string]interface{}); ok {
				toolCall := store.ToolCall{
					ID:   getStringVal(tcMap, "id"),
					Type: getStringVal(tcMap, "type"),
				}
				if fn, ok := tcMap["function"].(map[string]interface{}); ok {
					toolCall.Function.Name = getStringVal(fn, "name")
					toolCall.Function.Arguments = getStringVal(fn, "arguments")
				}
				toolCalls = append(toolCalls, toolCall)
			}
		}
	}
	return content, thinking, toolCalls
}

// extractOpenAIResponseContentFromSSE extracts content, thinking, and tool calls from buffered OpenAI SSE lines.
// Unlike FromJSON, this parses each "data: {...}" line and accumulates content from streaming deltas.
func extractOpenAIResponseContentFromSSE(sseBuffer []byte) (content, thinking string, toolCalls []store.ToolCall) {
	scanner := bufio.NewScanner(bytes.NewReader(sseBuffer))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()

		// Only process data lines
		if !bytes.HasPrefix(line, []byte("data: ")) {
			continue
		}

		data := bytes.TrimPrefix(line, []byte("data: "))

		// Skip [DONE] marker
		if bytes.Equal(data, []byte("[DONE]")) {
			continue
		}

		// Parse the chunk JSON
		var chunk map[string]interface{}
		if err := json.Unmarshal(data, &chunk); err != nil {
			log.Printf("extractOpenAIResponseContentFromSSE: skipping malformed SSE line: %v", err)
			continue
		}

		choices, ok := chunk["choices"].([]interface{})
		if !ok || len(choices) == 0 {
			continue
		}

		choice, ok := choices[0].(map[string]interface{})
		if !ok {
			continue
		}

		delta, ok := choice["delta"].(map[string]interface{})
		if !ok {
			continue
		}

		// Accumulate text content
		if c, ok := delta["content"].(string); ok {
			content += c
		}

		// Accumulate thinking (reasoning_content or thinking field)
		if r, ok := delta["reasoning_content"].(string); ok {
			thinking += r
		}
		if t, ok := delta["thinking"].(string); ok {
			thinking += t
		}

		// Accumulate tool calls by index
		if tcs, ok := delta["tool_calls"].([]interface{}); ok {
			for _, tc := range tcs {
				tcMap, ok := tc.(map[string]interface{})
				if !ok {
					continue
				}

				index := 0
				if idx, ok := tcMap["index"].(float64); ok {
					index = int(idx)
				}

				// Ensure we have enough slots
				for len(toolCalls) <= index {
					toolCalls = append(toolCalls, store.ToolCall{})
				}

				if id, ok := tcMap["id"].(string); ok && id != "" {
					toolCalls[index].ID = id
				}

				if fn, ok := tcMap["function"].(map[string]interface{}); ok {
					if name, ok := fn["name"].(string); ok {
						toolCalls[index].Function.Name = name
					}
					if args, ok := fn["arguments"].(string); ok {
						toolCalls[index].Function.Arguments += args
					}
				}
			}
		}
	}

	return content, thinking, toolCalls
}

// getStringVal safely extracts a string from a map
func getStringVal(m map[string]interface{}, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

// sendAnthropicSSEError sends an error as an SSE event in Anthropic format.
// It RETURNS the error-event write outcome so callers on the delivered-
// success path can feed it into the sticky delivery gate (the error event
// is the LAST client write of a truncated attempt). Callers that never
// finalize simply ignore the return value.
func (h *Handler) sendAnthropicSSEError(w http.ResponseWriter, errorType, message string) error {
	errorEvent := map[string]interface{}{
		"type": "error",
		"error": map[string]interface{}{
			"type":    errorType,
			"message": message,
		},
	}
	eventBytes, err := json.Marshal(errorEvent)
	if err != nil {
		log.Printf("failed to marshal error response: %v", err)
		return err
	}
	// The error event is itself a client write: its outcome is the last
	// write of the attempt, so it is returned for the sticky gate.
	_, werr := fmt.Fprintf(w, "event: error\ndata: %s\n\n", string(eventBytes))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	return werr
}

// validateAnthropicRequest validates an Anthropic request
func validateAnthropicRequest(req *translator.AnthropicRequest) error {
	if req.Model == "" {
		return fmt.Errorf("model is required")
	}
	if req.MaxTokens == 0 {
		return fmt.Errorf("max_tokens is required")
	}
	if len(req.Messages) == 0 {
		return fmt.Errorf("messages is required")
	}
	for _, msg := range req.Messages {
		if msg.Role != "user" && msg.Role != "assistant" {
			return fmt.Errorf("invalid role: %s (must be 'user' or 'assistant')", msg.Role)
		}
	}
	return nil
}

// copyAnthropicHeadersPassthrough forwards all original Anthropic headers as-is.
// Unlike copyAnthropicHeaders, this does NOT convert x-api-key to Authorization Bearer.
func copyAnthropicHeadersPassthrough(dst *http.Request, src http.Header) {
	for name, values := range src {
		switch strings.ToLower(name) {
		case "content-length", "host":
			continue
		}
		for _, value := range values {
			dst.Header.Add(name, value)
		}
	}
	dst.Header.Set("Content-Type", "application/json")
}

// handlePassthroughNonStreamResponse forwards a non-streaming Anthropic response as-is.
func (h *Handler) handlePassthroughNonStreamResponse(w http.ResponseWriter, resp *http.Response, arc *anthropicRequestContext) bool {
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 10*1024*1024))
	if err != nil {
		log.Printf("Failed to read passthrough response: %v", err)
		return false
	}

	// Extract content for storage (and the per-attempt usable tally the
	// F3 gate below reads).
	var anthropicResp translator.AnthropicResponse
	blockText, blockThinking := "", ""
	blockToolCalls := 0
	if err := json.Unmarshal(bodyBytes, &anthropicResp); err == nil {
		for _, block := range anthropicResp.Content {
			switch block.Type {
			case "text":
				arc.accumulatedResponse.WriteString(block.Text)
				blockText += block.Text
			case "thinking":
				arc.accumulatedThinking.WriteString(block.Thinking)
				blockThinking += block.Thinking
			case "tool_use":
				inputStr := string(block.Input)
				arc.accumulatedToolCalls = append(arc.accumulatedToolCalls, store.ToolCall{
					ID:   block.ID,
					Type: block.Type,
					Function: store.Function{
						Name:      block.Name,
						Arguments: inputStr,
					},
				})
				blockToolCalls++
			}
		}
	}

	// F3 parity (fix round #1): a 200 whose content blocks carry no
	// usable output is not a win — gate BEFORE the client write so the
	// walk continues.
	if !usableModelOutput(blockText, blockThinking, blockToolCalls, 0) {
		log.Printf("[ANTHROPIC] request %s: model %s answered a content-less 200 — continuing the fallback walk", arc.reqID, arc.servedModel)
		return false
	}

	// Forward response as-is (last-write outcome gates the sticky record)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, arc.clientWriteErr = w.Write(bodyBytes)
	// wi-7769a812 part 2: the whole JSON body is the payload frame.
	arc.payloadCommitted = true

	h.finalizeAnthropicSuccess(arc)
	return true
}

// handlePassthroughStreamResponse pipes Anthropic SSE events directly to the client.
// No translation needed — just forward each line as-is for real-time streaming.
// Also extracts content from SSE events for request logging.
func (h *Handler) handlePassthroughStreamResponse(w http.ResponseWriter, resp *http.Response, arc *anthropicRequestContext) bool {
	debugLog("=== PASSTHROUGH STREAM START ===")
	debugLog("Request ID: %s", arc.reqID)
	debugLog("Model: %s", arc.originalModel)

	// Send headers immediately for TTFB
	if !arc.headersSent {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		arc.headersSent = true

		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		debugLog("Headers sent, connection established")
	}

	// Pipe upstream SSE to client, parsing for content extraction
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		// Check if client disconnected
		if arc.baseCtx.Err() != nil {
			log.Printf("Client disconnected during passthrough stream")
			break
		}

		line := scanner.Bytes()

		// Extract text from content_block_delta events for logging
		if bytes.HasPrefix(line, []byte("data: ")) {
			data := bytes.TrimPrefix(line, []byte("data: "))
			var event map[string]interface{}
			if json.Unmarshal(data, &event) == nil {
				// wi-7769a812 part 2: the first forwarded non-ping data
				// line is the COMMIT (non-heartbeat payload frame);
				// ping keep-alives stay framing.
				if eventType, _ := event["type"].(string); eventType == string(translator.EventPing) {
					// ping — framing, no commit
				} else if !arc.payloadCommitted {
					arc.payloadCommitted = true
				}
				switch eventType := event["type"]; eventType {
				case "content_block_delta":
					if delta, ok := event["delta"].(map[string]interface{}); ok {
						if delta["type"] == "text_delta" {
							if text, ok := delta["text"].(string); ok {
								arc.accumulatedResponse.WriteString(text)
							}
						} else if delta["type"] == "thinking_delta" {
							if thinking, ok := delta["thinking"].(string); ok {
								arc.accumulatedThinking.WriteString(thinking)
							}
						}
					}
				case "message_delta":
					// stop_reason available here if needed
				}
			}
		}

		// Forward the line as-is. `werr` is the per-line local: the line
		// write and its newline write are assigned AFTER the pair so the
		// LAST outcome of the pair is what finalize sees.
		_, werr := w.Write(line)
		if _, nerr := w.Write([]byte("\n")); nerr != nil {
			werr = nerr
		}
		if werr != nil {
			arc.clientWriteErr = werr
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}

	if err := scanner.Err(); err != nil {
		log.Printf("Passthrough stream scanner error: %v", err)
		arc.deliveryTruncated = true
	}

	// F3 parity (fix round #1): zero payload frames forwarded — nothing
	// usable reached the client; fail the attempt so the walk continues
	// (pre-commit switch window open).
	if !arc.payloadCommitted {
		log.Printf("[ANTHROPIC] request %s: model %s passthrough stream carried no payload frame — continuing the fallback walk", arc.reqID, arc.servedModel)
		return false
	}

	h.finalizeAnthropicSuccess(arc)
	return true
}

// copyAnthropicHeaders copies headers for upstream request
func copyAnthropicHeaders(dst *http.Request, src http.Header) {
	for name, values := range src {
		// Skip certain headers
		switch strings.ToLower(name) {
		case "content-length", "host":
			continue
		case "x-api-key":
			// Translate x-api-key to Authorization Bearer for OpenAI upstream
			if len(values) > 0 {
				dst.Header.Set("Authorization", "Bearer "+values[0])
			}
			continue
		}
		for _, value := range values {
			dst.Header.Add(name, value)
		}
	}
	dst.Header.Set("Content-Type", "application/json")
}

// convertAnthropicMessagesToStore converts Anthropic messages to store format
func convertAnthropicMessagesToStore(messages []translator.AnthropicMessage) []store.Message {
	var result []store.Message
	for _, msg := range messages {
		content := ""
		switch c := msg.Content.(type) {
		case string:
			content = c
		case []interface{}:
			// Extract text from content blocks
			var sb strings.Builder
			for _, block := range c {
				if bm, ok := block.(map[string]interface{}); ok {
					if t, ok := bm["text"].(string); ok {
						sb.WriteString(t)
					}
				}
			}
			content = sb.String()
		}
		result = append(result, store.Message{
			Role:    msg.Role,
			Content: content,
		})
	}
	return result
}

// publishAnthropicCredentialFailover (Phase 3 / Task 20 / R3-8) emits
// the model_credential_failover event from the anthropic-passthrough
// branch with the canonical payload shape. attempt_index is 1 (single
// retry per hook fire).
//
// wi-4b8d21e7 (review S-5): reason and cooldown_ms carry the REAL
// values — the failure CLASS vocabulary (the same one the race lane and
// the internal twin publish: "rate_limit" / "quota_exceeded") and the
// EFFECTIVE cooldown the engine seeded (the quota class seeds the long
// quota cooldown, not the flat 60s default). The previous payload
// hard-coded reason="rate_limit" and cooldown_ms=60000 while the
// engine benched the account for 15m — the FE EventLog renders those
// fields, so the operator saw a policy that never ran.
func (h *Handler) publishAnthropicCredentialFailover(modelID, fromID, toID string, retryAfter time.Duration, class credFailoverClass, cooldown time.Duration) {
	h.publishEvent(credentiallb.EventCredentialFailover, map[string]interface{}{
		"model_id":           modelID,
		"from_credential_id": fromID,
		"to_credential_id":   toID,
		"reason":             class.String(),
		"retry_after_ms":     retryAfter.Milliseconds(),
		"cooldown_ms":        cooldown.Milliseconds(),
		"attempt_index":      1,
	})
}

// arcMessagesAsInterfaces (Phase 3 / Task 16) converts Anthropic-shape
// messages to the OpenAI-shape []interface{} that
// credentiallb.ExtractLeadingUserRun walks. The conversion is
// minimal: each Anthropic message becomes a {"role": "...", "content": ...}
// map. String content is preserved; []ContentBlock / multimodal
// content is wrapped as []interface{} for the canonical-JSON path.
func arcMessagesAsInterfaces(messages []translator.AnthropicMessage) []interface{} {
	out := make([]interface{}, 0, len(messages))
	for _, msg := range messages {
		m := map[string]interface{}{
			"role": msg.Role,
		}
		switch c := msg.Content.(type) {
		case string:
			m["content"] = c
		case []interface{}:
			// Already []interface{} — pass through.
			m["content"] = c
		case []translator.ContentBlock:
			blocks := make([]interface{}, 0, len(c))
			for _, b := range c {
				blocks = append(blocks, map[string]interface{}{
					"type": b.Type,
					"text": b.Text,
				})
			}
			m["content"] = blocks
		default:
			m["content"] = ""
		}
		out = append(out, m)
	}
	return out
}

// captureRetryAfterHeader (Phase 3 / Task 22 — Round 3c — W1): the
// anthropic-passthrough branch produces no *ProviderError; doAnthropicRequest
// discards resp.Header. captureRetryAfterHeader is called at the
// existing arc.lastStatusCode set-site (handler_anthropic.go:423-424)
// to recover the Retry-After duration into arc.retryAfter so the
// downstream rate-limit classifier (lastStatusCode==429) can pair
// the retry budget + cooldown seeding without re-parsing the response.
func captureRetryAfterHeader(arc *anthropicRequestContext, resp *http.Response) {
	h := resp.Header.Get("Retry-After")
	if h == "" {
		arc.retryAfter = 0
		return
	}
	if secs, err := strconv.Atoi(h); err == nil {
		arc.retryAfter = time.Duration(secs) * time.Second
		return
	}
	if t, err := time.Parse(time.RFC1123, h); err == nil {
		arc.retryAfter = time.Until(t)
		if arc.retryAfter < 0 {
			arc.retryAfter = 0
		}
		return
	}
	arc.retryAfter = 0
}

// isAnthropicRateLimit (Phase 3 / Task 22 — Round 3c — W1) classifies
// the anthropic-passthrough branch's stored error as a rate-limit
// condition: arc.lastStatusCode == 429 OR the body `type` field
// (extracted from arc.lastError when set) contains the substring
// "rate_limit". HTTP-200-with-embedded-rate-limit is OUT OF SCOPE
// per R3-1 vocabulary pinning.
func isAnthropicRateLimit(arc *anthropicRequestContext) bool {
	if arc == nil {
		return false
	}
	if arc.lastStatusCode == 429 {
		return true
	}
	if len(arc.lastError) == 0 {
		return false
	}
	var body struct {
		Type  string `json:"type"`
		Code  string `json:"code"`
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(arc.lastError, &body); err != nil {
		return false
	}
	if strings.Contains(strings.ToLower(body.Type), "rate_limit") {
		return true
	}
	if strings.Contains(strings.ToLower(body.Error.Type), "rate_limit") {
		return true
	}
	switch body.Code {
	case "rate_limit", "rate_limit_error", "rate_limit_exceeded":
		return true
	}
	switch body.Error.Code {
	case "rate_limit", "rate_limit_error", "rate_limit_exceeded":
		return true
	}
	return false
}

// ─────────────────────────────────────────────────────────────────────────────
// wi-7769a812 part 2 — Anthropic-route exhaustive pre-commit group
// fallback helpers: the failure classifier (P2 input), the skip-cache
// marking seam (USER RULING D3), and the lazy-preamble-boundary
// commit predicate.
// ─────────────────────────────────────────────────────────────────────────────

// anthropicStoreUpstreamFailure records a failed internal attempt's
// error on the arc — preserving the TRUE upstream HTTP status when
// the error carries a *providers.ProviderError (errors.As), instead
// of the blanket 502 the site used to store. wi-7769a812 part 2: the
// P2 client-attributable fail-fast (memberAdvanceBlocked) and the
// final error envelope both read this status, so the 400 a client's
// own payload provoked must not be laundered into a 502.
func anthropicStoreUpstreamFailure(arc *anthropicRequestContext, err error) {
	arc.lastError = []byte(err.Error())
	arc.lastStatusCode = http.StatusBadGateway
	var pe *providers.ProviderError
	if errors.As(err, &pe) && pe != nil && pe.StatusCode > 0 {
		arc.lastStatusCode = pe.StatusCode
	}
}

// anthropicQuotaBody is the DECODED upstream error body the Anthropic
// lane classifies on (wi-4b8d21e7, review S-2).
//
// DECODE-FIRST: the classification reads the DECODED fields — the
// top-level type/code/message/status and the nested error.{type,code,
// message}. The raw-body scan is the FALLBACK for a body that does not
// decode (a non-JSON body, a JSON array, a truncated document).
//
// Why decode-first: the raw-body scan was wrong in BOTH directions —
// over-bench (a quota phrase in ANY field of an otherwise healthy
// answer flipped a healthy credential to the 15m quota cooldown) and
// under-bench (a JSON-escaped marker — "token\u0020plan" — never
// matched the raw text while the DECODED message does).
//
// The code fields are json.RawMessage because the observed 9router
// shape carries a NUMERIC code (429) — a string-typed field would
// fail the whole decode and lose the message.
type anthropicQuotaBody struct {
	Type    string          `json:"type"`
	Status  string          `json:"status"`
	Code    json.RawMessage `json:"code"`
	Message string          `json:"message"`
	Error   *struct {
		Type    string          `json:"type"`
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
	} `json:"error"`
}

// jsonScalarString renders a decoded JSON scalar as a string. A raw
// JSON string is unquoted; a number keeps its digits ("429"); anything
// else is empty.
func jsonScalarString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return n.String()
	}
	return ""
}

// firstNonEmpty returns the first non-empty argument.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// anthropicQuotaFields decodes the upstream error body's quota
// vocabulary fields. ok=false when the body does not decode as a JSON
// object — the caller then falls back to the raw-body scan.
func anthropicQuotaFields(body []byte) (errType, errCode, message string, ok bool) {
	var doc anthropicQuotaBody
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", "", "", false
	}
	errType = doc.Type
	errCode = jsonScalarString(doc.Code)
	message = doc.Message
	if doc.Error != nil {
		errType = firstNonEmpty(errType, doc.Error.Type)
		errCode = firstNonEmpty(errCode, jsonScalarString(doc.Error.Code))
		message = firstNonEmpty(message, doc.Error.Message)
	}
	// The Google-style "status" field carries the observed 9router
	// resource wall ("status":"RESOURCE_EXHAUSTED"); it is a TYPE-shaped
	// token, so it folds into the type slot.
	errType = firstNonEmpty(errType, doc.Status)
	return errType, errCode, message, true
}

// anthropicCredentialAttributableStatus reports whether an upstream
// status may be attributed to the CREDENTIAL (the account) rather than
// to the client's request.
//
// wi-4b8d21e7 (review S-3): the MESSAGE-driven quota path is gated on
// it. A 400/422 (and any other client-attributable 4xx) carrying a
// quota PHRASE must NOT rotate or bench a credential — the upstream was
// complaining about the REQUEST, not about the account. The pre-branch
// behavior is restored exactly for that path (the base classifies a
// 400+Token-Plan body as NOT limit-class: no rotation, no cooldown).
//
// The STRUCTURED path (the body's type/code says quota) is NOT gated:
// that behavior predates this branch and is left untouched.
func anthropicCredentialAttributableStatus(status int) bool {
	switch status {
	case http.StatusPaymentRequired, // 402
		http.StatusTooManyRequests, // 429
		http.StatusUnauthorized,    // 401
		http.StatusForbidden:       // 403
		return true
	default:
		return false
	}
}

// isAnthropicQuotaFailure classifies the stored anthropic error as
// QUOTA-class — the D3 limit-class sibling of isAnthropicRateLimit.
// HTTP-200-with-embedded quota text is OUT OF SCOPE, same as the
// rate-limit R3-1 pinning.
//
// ONE CANONICAL CLASSIFIER (wi-4b8d21e7, review S-4): the lane calls
// providers.ClassifyQuotaBody — the SAME vocabulary the chat lane
// uses. The local list it carried (and the bare "insufficient"/"credit"
// /"billing"/"payment" substring checks) is GONE: it drifted from the
// chat lane in both directions (code=payment_required was QUOTA in the
// race lane and NOT quota here; code=credit_balance_too_low was the
// mirror image) and it classified an INVENTED token
// ("insufficient_parameters" — a CLIENT error, never a quota).
//
// The ACCOUNT-quota MESSAGE vocabulary is included (review S-1): the
// observed z.ai Token-Plan body and the 9router account-quota body
// carry their class in the MESSAGE, and a body that is not recognized
// as a quota would seed the flat 60s rate-limit cooldown — the walled
// account re-enters the pool after a minute (the cooldown trap).
func isAnthropicQuotaFailure(arc *anthropicRequestContext) bool {
	if arc == nil {
		return false
	}
	if arc.lastStatusCode == http.StatusPaymentRequired {
		return true
	}
	if len(arc.lastError) == 0 {
		return false
	}
	errType, errCode, message, decoded := anthropicQuotaFields(arc.lastError)
	if !decoded {
		// FALLBACK ONLY (decode failure): the raw-body scan. The
		// message path is status-gated like the decoded one.
		return providers.IsQuotaMessage(string(arc.lastError)) &&
			anthropicCredentialAttributableStatus(arc.lastStatusCode)
	}
	switch providers.ClassifyQuotaBody(errType, errCode, message) {
	case providers.QuotaBodyStructured:
		// The structured signal is precise and PRE-EXISTING: it is not
		// status-gated (a body whose TYPE says quota is an account
		// wall whatever the status).
		return true
	case providers.QuotaBodyMessage:
		// The message signal is free text: it only rotates/benches on a
		// CREDENTIAL-attributable status (review S-3).
		return anthropicCredentialAttributableStatus(arc.lastStatusCode)
	default:
		return false
	}
}

// isAnthropicLimitClass is the anthropic-route LIMIT-CLASS check
// (rate-limit OR quota) — the D3 marking vocabulary. NEVER 5xx.
func isAnthropicLimitClass(arc *anthropicRequestContext) bool {
	return isAnthropicRateLimit(arc) || isAnthropicQuotaFailure(arc)
}

// isAnthropicUpstreamAuth reports an upstream 401/403 — the ruling-#6
// pooled-credential rejection (rotate + advance).
func isAnthropicUpstreamAuth(arc *anthropicRequestContext) bool {
	return arc != nil && (arc.lastStatusCode == http.StatusUnauthorized || arc.lastStatusCode == http.StatusForbidden)
}

// classifyAnthropicFailure maps the anthropic route's stored failure
// (arc.lastStatusCode + arc.lastError + arc.baseCtx) onto the shared
// failureReason vocabulary so the SAME P2 predicate
// (memberAdvanceBlocked) gates both routes. Cancelled wins first
// (client gone — nothing more to try); then rate-limit vocabulary;
// then the status family; then unknown. Bounded + id-only (no body
// text rides the reason).
func classifyAnthropicFailure(arc *anthropicRequestContext) failureReason {
	if arc == nil {
		return failureReason{Class: reasonClassUnknown}
	}
	if arc.baseCtx.Err() != nil {
		return failureReason{Class: reasonClassCancelled}
	}
	status := arc.lastStatusCode
	switch {
	case status == http.StatusTooManyRequests:
		return failureReason{Class: reasonClassRateLimit, Status: status}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return failureReason{Class: reasonClassAuth, Status: status}
	case status == http.StatusConflict:
		return failureReason{Class: reasonClassConflict, Status: status}
	case status == http.StatusPaymentRequired:
		return failureReason{Class: reasonClassRateLimit, Status: status}
	case status >= 500:
		return failureReason{Class: reasonClassUpstream5xx, Status: status}
	case isModelNotInPlanBytes(status, arc.lastError):
		return failureReason{Class: reasonClassModelNotInPlan, Status: status}
	case status >= 400:
		return failureReason{Class: reasonClassUpstream4xx, Status: status}
	}
	// 200-with-embedded-error or no status: mine the body vocabulary
	// the W1 seam already trusts.
	if isAnthropicRateLimit(arc) {
		return failureReason{Class: reasonClassRateLimit, Status: status}
	}
	return failureReason{Class: reasonClassUnknown, Status: status}
}

// markAnthropicUpstreamSkip (wi-7769a812 part 2 / USER RULING D3)
// feeds the global upstream skip cache from a FAILED anthropic
// attempt — LIMIT-CLASS failures ONLY (isAnthropicLimitClass). The
// identities benched are the attempt's resolved (credential,
// wire-model) and (provider, wire-model) pairs for the config-owned
// TTL. No-op when the cache is unwired or the attempt failed before
// resolving an upstream identity.
//
//	ORDERING-NOT-FILTERING DOCTRINE (part 3 supersedes the D3
//	skip/degrade wording): the cache is an optimization, not the
//	truth: it may reorder candidates, never exclude them — a marked
//	identity is DEMOTED (soonest-expiring first), never invisible,
//	and a WIN clears its own marks (clearWinnerLayerState).
func (h *Handler) markAnthropicUpstreamSkip(arc *anthropicRequestContext, modelKey string) {
	if arc == nil || arc.conf.UpstreamSkipCache == nil {
		return
	}
	if !isAnthropicLimitClass(arc) {
		return
	}
	wireModel := arc.lastAttemptModel
	if wireModel == "" {
		wireModel = arc.originalModel
	}
	upstreamDemoted := false
	if arc.lastAttemptCredentialID != "" || arc.lastAttemptProvider != "" {
		ttl := arc.conf.UpstreamSkipCacheTTL
		arc.conf.UpstreamSkipCache.Mark(skipcache.ScopeCredential, arc.lastAttemptCredentialID, wireModel, ttl)
		arc.conf.UpstreamSkipCache.Mark(skipcache.ScopeProvider, strings.ToLower(arc.lastAttemptProvider), wireModel, ttl)
		upstreamDemoted = ttl > 0
	}
	// wi-4d2c8e17 / ruling 2 — MODEL layer (parity with the OpenAI
	// lane's markModelWallForErrorLocked): a MODEL-SCOPED wall marks
	// the MODEL identity so the walk suppresses that model's next
	// attempt at zero cost and proceeds into its chain. Keyed by the
	// ROW identity (modelKey) — the same key the suppression site
	// reads.
	//
	// MINT-SCOPE (wi-4b8d21e7, user ruling 2026-11-17): an
	// ACCOUNT-scoped body (the Token-Plan class, any quota / credit /
	// balance vocabulary) NEVER marks the model layer — the account ≈
	// the credential, so the model's sibling credentials must stay
	// reachable. The scope decision lives in pkg/modelcache (scope.go).
	if arc.conf.ModelSkipCache != nil && modelKey != "" && len(arc.lastError) > 0 {
		now := time.Now()
		// The classify→clamp→mark policy lives in ONE place (tidier
		// High-1): modelcache.ApplyScopedWall owns the scope gate, the
		// DefaultTTL fallback, the [1m,24h] clamp (fixed AND reset
		// windows) and the MarkUntil-vs-Mark branch.
		scope, modelMarked := modelcache.ApplyScopedWall(arc.conf.ModelSkipCache, modelKey, string(arc.lastError), arc.conf.ModelSkipCacheTTL, now)
		// [MODEL-SKIP] — the Anthropic lane reaches this site AFTER
		// the attempt, so the credential rotation has already happened
		// (the passthrough branch retries inside the attempt): the
		// line can name the REAL outcome.
		if upstreamDemoted && !modelMarked {
			var rotation string
			var cooldown time.Duration
			if arc.lastFailover != nil {
				rotation = arc.lastFailover.toCredentialID
				cooldown = arc.lastFailover.cooldown
			}
			logModelScopeSkip(modelScopeSkipLog{
				lane:        "anthropic",
				model:       modelKey,
				credID:      arc.lastAttemptCredentialID,
				scope:       scope,
				upstreamTTL: arc.conf.UpstreamSkipCacheTTL,
				rotation:    rotation,
				cooldown:    cooldown,
			})
		}
	}
}

// anthropicEventIsPing reports whether a translated Anthropic SSE
// event is a pure heartbeat (`event: ping`) — NON-COMMITTING framing
// under the part-2 commit semantics. The event string is the full
// "event: X\ndata: {...}" shape the translator emits.
func anthropicEventIsPing(eventStr string) bool {
	for _, ln := range strings.Split(eventStr, "\n") {
		if strings.HasPrefix(ln, "event: ") {
			return strings.TrimSpace(strings.TrimPrefix(ln, "event: ")) == string(translator.EventPing)
		}
	}
	return false
}
