package ui

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/auth"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/bufferstore"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/config"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/events"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/identity"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/proxy"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store/database"
)

// Model is the wire DTO exposed by the model CRUD handlers
// (`handleModels`, `handleModelDetail`, `handleValidateModel`).
//
// Phase 4 wire shape: the multi-credential `credentials[]` slice is
// the SINGLE application source of truth on the API surface. The DB
// column `models.credential_id` is retained only as a derived shadow
// (= `credentials[0].credential_id`) for legacy/external readers
// until migration 029 lands; the API contract never re-exposes it as
// a top-level field. A legacy top-level `credential_id` key in a
// POST/PUT payload is silently DROPPED by the decoder as an unknown
// field during the deprecation window — when `credentials[]` is
// present, the array wins; when `credentials[]` is absent on an
// internal model, the server returns 400 telling the operator to
// reload the Web UI and re-save. The single-credential test endpoint
// (`TestModelRequest`) is the only legitimate carrier of a top-level
// credential identifier; it remains exempt from this gate by design.
type Model struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Enabled        bool     `json:"enabled"`
	FallbackChain  []string `json:"fallback_chain"`
	TruncateParams []string `json:"truncate_params,omitempty"`
	// Kind discriminates between chat and image-generation models
	// (ImgGen Models commission / BE-D3). The wire form is a plain
	// string with omitempty so existing payloads (no kind field)
	// round-trip unchanged. Validated server-side by the shared
	// models.ValidateKindRules helper.
	Kind string `json:"kind,omitempty"`
	// Internal upstream fields
	Internal        bool                   `json:"internal"`
	Credentials     []models.CredentialRef `json:"credentials,omitempty"`       // Ordered, weighted credential refs (Phase 4 wire shape)
	InternalBaseURL string                 `json:"internal_base_url,omitempty"` // Base URL override (optional)
	InternalModel   string                 `json:"internal_model,omitempty"`
	// Stream buffering deadline
	ReleaseStreamChunkDeadline models.Duration `json:"release_stream_chunk_deadline,omitempty"`
	// Peak hour auto-switch fields
	PeakHourEnabled  bool   `json:"peak_hour_enabled"`
	PeakHourStart    string `json:"peak_hour_start"`
	PeakHourEnd      string `json:"peak_hour_end"`
	PeakHourTimezone string `json:"peak_hour_timezone"`
	PeakHourModel    string `json:"peak_hour_model"`
	// Secondary upstream model for retry logic
	SecondaryUpstreamModel string `json:"secondary_upstream_model,omitempty"`
	// APIType is the upstream wire protocol of the MODEL
	// (responses-api-adapter / wi-ac82df5d; api-type-01 2026-12-11): "" or
	// "chat_completions" (default) = /chat/completions; "responses" =
	// /v1/responses. At serve time the row's flag applies to EVERY leg
	// attempted for the row — main leg, secondary hedge, fallback hop and
	// cred-failover retry alike; the client-sent model selects only the
	// first leg. The pre-D1 behaviour — primary on plain chat while a
	// secondary is set — is GONE as of D1 (commit 6c6380b). The
	// wire key is `api_type`; omitempty so existing payloads round-trip
	// unchanged. WRITE validation is strict (models.ValidateAPIType —
	// unknown ⇒ 400) at POST and PUT. PUT is a FULL-ROW replace like
	// every other field: an absent api_type on PUT CLEARS a stored
	// "responses" (direct API clients must always send it; the FE does).
	APIType string `json:"api_type,omitempty"`
	// Group membership + ID-space claim (load-balance-groups /
	// migration 031): kind=="group" rows only. Members is the flat
	// [{model_id, weight}] list; ShadowModelID the optional claim.
	Members       []models.GroupMember `json:"members,omitempty"`
	ShadowModelID string               `json:"shadow_model_id,omitempty"`
}

// Credential represents a credential for API authentication (with masked API key)
type Credential struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	APIKey   string `json:"api_key"` // Masked API key (e.g., "sk-abcde***")
	BaseURL  string `json:"base_url,omitempty"`
}

// CredentialGroup is the wire DTO of a credential group
// (credential-groups / T-28).
//
// NO SECRETS: a group holds credential REFERENCES (member ids), never
// keys — the member credentials keep their own (masked) surface.
//
// The JSON keys are FIXED by the frontend contract (lowercase
// snake_case): id, name, provider, members, used_by — plus the
// OPTIONAL member_shares (credential-group internal shares,
// 2026-12-13), which is emitted ONLY when non-empty (omitempty on a
// plain map: nil and empty both omit the key, so legacy submissions
// produce exactly the day-1 shape). `used_by` is the SERVER-side list
// of model ids referencing the group (A-10) — it is carried on BOTH
// the list and the detail response so the frontend never has to
// derive it from its own (possibly stale) model list.
//
// The tags are explicit and mandatory: without them Go's encoder would
// emit "ID"/"Members"/"UsedBy" and the frontend would read undefined
// for every field.
type CredentialGroup struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Provider     string         `json:"provider"`
	Members      []string       `json:"members"`
	MemberShares map[string]int `json:"member_shares,omitempty"`
	UsedBy       []string       `json:"used_by"`
}

// credentialGroupRequest is the POST/PUT payload of the credential
// group endpoints. `id` is required on POST and IMMUTABLE on PUT (the
// path id wins there). `members` is optional (an empty group is legal —
// the create-then-populate flow, G-8).
//
// MemberShares is the OPTIONAL internal-split payload
// (credential-group internal shares). The POINTER preserves the
// three-case contract (arch §2.4):
//
//	nil       = omitted / null  — POST: create legacy; PUT: PRESERVE
//	                            the stored shares (an old client must
//	                            never erase operator shares)
//	non-nil {}                  — explicitly CLEAR back to legacy
//	non-nil populated           — shares mode (replace)
//
// The preserve itself runs IN-STORE inside the existing locked span
// (UpdateCredentialGroup) — the handler never pre-reads or merges.
type credentialGroupRequest struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Provider     string          `json:"provider"`
	Members      []string        `json:"members"`
	MemberShares *map[string]int `json:"member_shares,omitempty"`
}

//go:embed static/*
var staticFiles embed.FS

type Server struct {
	bus          *events.Bus
	configMgr    config.ManagerInterface      // Config manager
	proxyConfig  *proxy.Config                // Keep for models config access
	modelsConfig models.ModelsConfigInterface // Models config
	store        *store.RequestStore
	bufferStore  *bufferstore.BufferStore
	tokenStore   auth.TokenStoreInterface
	dbStore      *database.Store
	idProvider   identity.Provider
	mu           sync.Mutex
}

func NewServer(bus *events.Bus, configMgr config.ManagerInterface, proxyConfig *proxy.Config, modelsConfig models.ModelsConfigInterface, store *store.RequestStore, bufferStore *bufferstore.BufferStore, tokenStore auth.TokenStoreInterface, dbStore *database.Store) *Server {
	return &Server{
		bus:          bus,
		configMgr:    configMgr,
		proxyConfig:  proxyConfig,
		modelsConfig: modelsConfig,
		store:        store,
		bufferStore:  bufferStore,
		tokenStore:   tokenStore,
		dbStore:      dbStore,
	}
}

// SetIdentityProvider installs the internal OAuth2 identity provider.
// A nil provider means internal OAuth2 is dormant. Nil-safe.
func (s *Server) SetIdentityProvider(p identity.Provider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.idProvider = p
}

// identityProvider returns the installed provider (nil when dormant).
func (s *Server) identityProvider() identity.Provider {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.idProvider
}

// version is set at build time via -ldflags (passed from main package)
var version = "dev"

// SetVersion allows the main package to set the version at startup
func SetVersion(v string) {
	version = v
}

func (s *Server) RegisterHandlers(mux *http.ServeMux) {
	// Static files
	staticFS, _ := fs.Sub(staticFiles, "static")
	fileServer := http.FileServer(http.FS(staticFS))

	// UI at /ui
	mux.HandleFunc("/ui/", func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/ui/")
		if path == "" || path == "index.html" {
			r.URL.Path = "/"
			fileServer.ServeHTTP(w, r)
			return
		}
		// Try static file first
		f, err := staticFS.Open(path)
		if err == nil {
			f.Close()
			http.StripPrefix("/ui/", fileServer).ServeHTTP(w, r)
			return
		}
		// Fallback to index.html for SPA client-side routing
		r.URL.Path = "/"
		fileServer.ServeHTTP(w, r)
	})

	// Redirect root to UI
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/ui/", http.StatusTemporaryRedirect)
			return
		}
		http.NotFound(w, r)
	})

	// API at /fe/api
	mux.HandleFunc("/fe/api/version", s.handleVersion)
	// Internal OAuth2 identity probe (registered ALWAYS so the SPA can
	// distinguish "dormant" from "enabled but signed out" in one call).
	mux.HandleFunc("/fe/api/auth/me", s.handleAuthMe)
	mux.HandleFunc("/fe/api/ram", s.handleRam)
	mux.HandleFunc("/fe/api/config", s.handleConfig)
	mux.HandleFunc("/fe/api/models", s.handleModels)
	mux.HandleFunc("/fe/api/models/", s.handleModelDetail)
	mux.HandleFunc("/fe/api/models/validate", s.handleValidateModel)
	mux.HandleFunc("/fe/api/models/test", s.handleTestModel)
	// Decision-model TEST button — NEW sibling of the chat test
	// route above (the chat path cannot serve decisions: the
	// "typesafe" decision adapter is not a chat provider and the
	// chat body is not a legal decision body). See
	// pkg/ui/handlers_decision_test.go.
	mux.HandleFunc("/fe/api/decisions/test", s.handleDecisionTest)
	// Image-generation TEST button — NEW sibling of the chat test
	// route above. The chat path CANNOT serve image-gen rows: the
	// "minimax" chat provider posts to /chat/completions and never
	// touches /image_generation, so the failure would be SILENT (a
	// wrong upstream, not an error). See pkg/ui/handlers_imggen.go.
	mux.HandleFunc("/fe/api/image_generation/test", s.handleImgGenTest)
	mux.HandleFunc("/fe/api/events", s.handleEvents)
	mux.HandleFunc("/fe/api/requests", s.handleRequests)
	// /fe/api/requests/{id} and /fe/api/requests/{id}/summary share a
	// single mux entry because stdlib ServeMux matches the registered
	// PREFIX /fe/api/requests/ as a subtree: both /fe/api/requests/x
	// and /fe/api/requests/x/summary land here. handleRequestDetail
	// and handleRequestSummary are dispatched from inside this single
	// handler based on the URL suffix, not by ServeMux longest-prefix
	// resolution (only ONE pattern ending in "/" can match any
	// subtree, so we can't register them separately and still keep
	// the summary route working).
	mux.HandleFunc("/fe/api/requests/", s.handleRequestDetailOrSummary)
	mux.HandleFunc("/fe/api/app-tags", s.handleAppTags)
	mux.HandleFunc("/fe/api/buffers/", s.handleBufferContent)
	// Token management
	mux.HandleFunc("/fe/api/tokens", s.handleTokens)
	mux.HandleFunc("/fe/api/tokens/", s.handleTokenDetail)
	// Credential management
	mux.HandleFunc("/fe/api/credentials", s.handleCredentials)
	mux.HandleFunc("/fe/api/credentials/", s.handleCredentialDetail)
	// Credential GROUP management (credential-groups / T-27).
	//
	// The {id} handler registers with the LITERAL TRAILING SLASH
	// (A-12vi) — the stdlib ServeMux matches a trailing-slash pattern
	// as a PREFIX subtree, so "/fe/api/credential-groups/{id}" lands
	// here (same precedent as the credentials pair above).
	mux.HandleFunc("/fe/api/credential-groups", s.handleCredentialGroups)
	mux.HandleFunc("/fe/api/credential-groups/", s.handleCredentialGroupDetail)
	// Provider list
	mux.HandleFunc("/fe/api/providers", s.handleProviders)
	// Usage API
	mux.HandleFunc("/fe/api/usage", s.handleUsage)
	mux.HandleFunc("/fe/api/usage/tokens", s.handleUsageTokens)
	mux.HandleFunc("/fe/api/usage/summary", s.handleUsageSummary)
	mux.HandleFunc("/fe/api/usage/models", s.handleUsageModels)
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"version": version})
}

// DormantAuthMeBody is the EXACT dormant /fe/api/auth/me wire body — the ONE
// source of truth for those bytes (review item S11, internal-oauth2 round 1;
// tidier #3). The dormant branch used to re-marshal a map[string]any on every
// request; map marshalling relies on Go's sorted-key encoding, so the bytes
// are PINNED here and guarded by TestHandleAuthMe_DormantBodyByteStable,
// which proves three ways this literal is exactly what the old map
// re-marshal produced (constant == json.Encoder(map) == live handler write),
// trailing newline included.
//
// Field order on the wire (sorted, as the legacy map marshal emitted it):
// authenticated, enabled, state_store_count, user.
//
// The byte view below is what the handler writes; the cmd-level boot test
// pins against this same constant (ui.DormantAuthMeBody) instead of keeping a
// second copy of the literal.
const DormantAuthMeBody = `{"authenticated":false,"enabled":false,"state_store_count":0,"user":null}` + "\n"

// dormantAuthMeBody is the byte view of DormantAuthMeBody.
var dormantAuthMeBody = []byte(DormantAuthMeBody)

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	p := s.identityProvider()
	if p == nil || !p.Enabled() {
		// Dormant — one fixed write of the pre-marshalled constant.
		// The bytes are byte-identical to the previous per-request
		// map re-marshal (pinned by TestHandleAuthMe_DormantBodyByteStable).
		w.Write(dormantAuthMeBody)
		return
	}
	count := p.StateStoreCount()
	id, err := p.Current(r)
	if err != nil || id == nil {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]any{"error": "unauthenticated", "enabled": true, "authenticated": false, "user": nil, "state_store_count": count})
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"enabled": true, "authenticated": true, "user": id, "state_store_count": count})
}

func (s *Server) handleRam(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	// Alloc is bytes of allocated heap objects (current usage)
	allocBytes := m.Alloc
	allocMB := float64(allocBytes) / 1024 / 1024

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"alloc_bytes": allocBytes,
		"alloc_mb":    allocMB,
	})
}

func (s *Server) handleProviders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	providersList := providers.GetProviders()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(providersList)
}

// RequestSummary is the metadata-only projection returned by
// handleRequests() and handleRequestSummary() (P0-1).
//
// Heavy fields (`messages`, `parameters`) are deliberately omitted so
// that a default /fe/api/requests fetch returns a tiny payload (~50 KB
// instead of ~96 MB for a 100-entry store). FE clients that need the
// full body can either:
//
//   - request the detail endpoint: GET /fe/api/requests/{id} (full
//     shape including messages), OR
//   - opt-in via /fe/api/requests?include=messages (legacy parity).
//
// Adding fields here is intentionally a no-default-omission change —
// every json tag is plain (no `omitempty` on required projection fields)
// so the wire shape is stable. Fields that are zero in the source are
// emitted as zero values so the FE schema is predictable.
//
// New fields added by this struct:
//   - MessageCount: int — number of stored messages on this request.
//   - TotalSizeBytes: int — approximate in-memory byte cost (see
//     store.RequestLog.Size for the heuristic). Surfaced so the UI can
//     show payload weights and the operator can spot outlier requests
//     before opening them.
type RequestSummary struct {
	ID               string                      `json:"id"`
	Status           string                      `json:"status"`
	Model            string                      `json:"model"`
	StartTime        time.Time                   `json:"startTime"`
	EndTime          time.Time                   `json:"endTime"`
	Duration         string                      `json:"duration"`
	Retries          int                         `json:"retries"`
	Error            string                      `json:"error,omitempty"`
	Usage            *store.Usage                `json:"usage,omitempty"`
	TokenID          string                      `json:"token_id,omitempty"`
	TokenName        string                      `json:"token_name,omitempty"`
	OriginalModel    string                      `json:"original_model,omitempty"`
	FallbackUsed     []string                    `json:"fallback_used,omitempty"`
	CurrentFallback  string                      `json:"current_fallback,omitempty"`
	IsStream         bool                        `json:"is_stream"`
	AppTag           string                      `json:"app_tag,omitempty"`
	UpstreamRequests store.UpstreamRequestStatus `json:"upstream_requests,omitempty"`
	// P0-1 summary projection additions:
	MessageCount   int   `json:"message_count"`
	TotalSizeBytes int64 `json:"total_size_bytes"`
}

// summaryFromRequest builds a RequestSummary from a stored *store.RequestLog.
// Cheap: only the per-string-field copies are touched. The TotalSizeBytes
// value uses the O(1) sizeByID lookup via store.SizeOf(id) — NOT r.Size()
// (which is O(n) over messages and would dominate the list endpoint's
// cost on the FE API payload fix). The list path calls this once per
// entry so the per-entry constant matters.
func summaryFromRequest(s *Server, r *store.RequestLog) RequestSummary {
	return RequestSummary{
		ID:               r.ID,
		Status:           r.Status,
		Model:            r.Model,
		StartTime:        r.StartTime,
		EndTime:          r.EndTime,
		Duration:         r.Duration,
		Retries:          r.Retries,
		Error:            r.Error,
		Usage:            r.Usage,
		TokenID:          r.TokenID,
		TokenName:        r.TokenName,
		OriginalModel:    r.OriginalModel,
		FallbackUsed:     r.FallbackUsed,
		CurrentFallback:  r.CurrentFallback,
		IsStream:         r.IsStream,
		AppTag:           r.AppTag,
		UpstreamRequests: r.UpstreamRequests,
		MessageCount:     len(r.Messages),
		TotalSizeBytes:   s.store.SizeOf(r.ID),
	}
}

// Pagination defaults & caps for handleRequests (P0-1).
const (
	defaultListLimit = 50
	maxListLimit     = 200
)

// parsePagination extracts limit/offset query parameters with the
// following rules:
//
//   - limit: defaults to defaultListLimit (50) when absent, blank,
//     non-numeric, negative, or zero. Values above maxListLimit (200)
//     are clamped DOWN to maxListLimit. Non-numeric strings silently
//     fall back to the default (NOT a 400 — bad input is treated as
//     "no input" so an old URL with stale query junk still works).
//   - offset: defaults to 0; negative values are clamped UP to 0.
//
// Returns limit, offset, and a bool indicating whether the caller
// passed ANY pagination parameter (even an invalid one). The handler
// uses that bool to decide whether to apply pagination OR (when
// include=messages AND no pagination params) return everything.
func parsePagination(q url.Values) (limit, offset int, hasParams bool) {
	limit = defaultListLimit
	offset = 0

	if v := q.Get("limit"); v != "" {
		hasParams = true
		if n, err := strconv.Atoi(v); err == nil {
			if n > 0 {
				limit = n
			} else {
				// n <= 0 (including negative): fall back to default.
				limit = defaultListLimit
			}
		}
		// err != nil: leave limit at default; bad input is non-fatal.
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}

	if v := q.Get("offset"); v != "" {
		hasParams = true
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			offset = n
		}
		// err != nil OR n <= 0: leave offset at 0 (negative clamps up).
	}

	return limit, offset, hasParams
}

// applyPagination returns a sub-slice of items bounded by offset and
// limit. The returned slice MAY alias items' backing array — callers
// must not mutate the elements (which are pointers; mutating *RequestLog
// fields through the sub-slice would mutate the originals). The slice
// itself is a fresh slice header with its own len/cap pointing into
// the source's storage; mutating the header (e.g. items[0] = nil) is
// safe but mutating *items[i] is NOT.
func applyPagination(items []*store.RequestLog, limit, offset int) []*store.RequestLog {
	if offset >= len(items) {
		return []*store.RequestLog{}
	}
	items = items[offset:]
	if len(items) > limit {
		items = items[:limit]
	}
	return items
}

func (s *Server) handleRequests(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	q := r.URL.Query()
	appFilter := q.Get("app")
	includeMessages := q.Get("include") == "messages"
	limit, offset, hasPaginationParams := parsePagination(q)

	var requests []*store.RequestLog
	switch appFilter {
	case "", "all":
		requests = s.store.List()
	case "default":
		requests = s.store.ListFiltered("")
	default:
		requests = s.store.ListFiltered(appFilter)
	}

	// Legacy parity: include=messages WITHOUT pagination params returns
	// the entire filtered list (external scripts may depend on this).
	// Any pagination param (limit or offset, even invalid) switches
	// us into the paginated/contracted path. include=messages WITH
	// pagination params is honored: messages stay in payload, but the
	// page is bounded by limit/offset.
	if includeMessages && !hasPaginationParams {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(requests)
		return
	}

	requests = applyPagination(requests, limit, offset)

	w.Header().Set("Content-Type", "application/json")
	if includeMessages {
		// include=messages WITH pagination → full per-item shape,
		// but paged.
		json.NewEncoder(w).Encode(requests)
		return
	}

	summaries := make([]RequestSummary, len(requests))
	for i, req := range requests {
		summaries[i] = summaryFromRequest(s, req)
	}
	json.NewEncoder(w).Encode(summaries)
}

func (s *Server) handleAppTags(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	tags := s.store.GetUniqueAppTags()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(tags)
}

func (s *Server) handleRequestDetail(w http.ResponseWriter, r *http.Request) {
	// /fe/api/requests/{id} — full payload incl. messages
	id := r.URL.Path[len("/fe/api/requests/"):]
	if id == "" {
		http.Error(w, "Missing ID", http.StatusBadRequest)
		return
	}

	req := s.store.Get(id)
	if req == nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(req)
}

// handleRequestDetailOrSummary dispatches /fe/api/requests/{id} and
// /fe/api/requests/{id}/summary to the right handler. Both share the
// same prefix (which is why we route them through one mux entry: the
// stdlib ServeMux's subtree match for /fe/api/requests/ catches both).
//
// The suffix /summary goes to handleRequestSummary; anything else
// (including the bare /fe/api/requests/ prefix with no ID) goes to
// handleRequestDetail. We intentionally do NOT split into two mux
// entries — stdlib ServeMux would not allow both /fe/api/requests/
// (catch-all) and /fe/api/requests/{anything} (exact match) to coexist
// with deterministic ordering, so the dispatcher keeps the routing
// surface explicit and testable.
func (s *Server) handleRequestDetailOrSummary(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/summary") {
		s.handleRequestSummary(w, r)
		return
	}
	s.handleRequestDetail(w, r)
}

// handleRequestSummary serves GET /fe/api/requests/{id}/summary — the
// metadata-only projection of a single request, no `messages`.
//
// Used by the FE to insert brand-new rows arriving via SSE
// `request_started` events WITHOUT triggering a full list refetch. The
// shape is exactly one element of the default handleRequests() output,
// so the FE can append the JSON directly into its list state.
func (s *Server) handleRequestSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Path is /fe/api/requests/{id}/summary
	const prefix = "/fe/api/requests/"
	const suffix = "/summary"
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, prefix), suffix)
	if id == "" {
		http.Error(w, "Missing ID", http.StatusBadRequest)
		return
	}

	req := s.store.Get(id)
	if req == nil {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(summaryFromRequest(s, req))
}

func (s *Server) handleBufferContent(w http.ResponseWriter, r *http.Request) {
	// /fe/api/buffers/{id}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	id := r.URL.Path[len("/fe/api/buffers/"):]
	if id == "" {
		http.Error(w, "Missing buffer ID", http.StatusBadRequest)
		return
	}

	if s.bufferStore == nil {
		http.Error(w, "Buffer storage not configured", http.StatusServiceUnavailable)
		return
	}

	content, err := s.bufferStore.Get(id)
	if err != nil {
		http.Error(w, "Buffer not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(content)
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(s.configMgr.Get())
		return

	case http.MethodPut: // Changed from POST to RESTful convention
		// Limit request body to 64KB to prevent memory exhaustion attacks
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

		var cfg config.Config
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			http.Error(w, fmt.Sprintf("Invalid JSON: %v", err), http.StatusBadRequest)
			return
		}

		// Clear read-only fields (prevent client manipulation)
		cfg.Version = ""   // Will be set by Save()
		cfg.UpdatedAt = "" // Will be set by Save()

		result, err := s.configMgr.Save(cfg)
		if err != nil {
			if strings.Contains(err.Error(), "validation failed") {
				http.Error(w, err.Error(), http.StatusBadRequest)
			} else if strings.Contains(err.Error(), "read-only") {
				http.Error(w, "Config file is read-only", http.StatusForbidden)
			} else {
				http.Error(w, fmt.Sprintf("Failed to save: %v", err), http.StatusInternalServerError)
			}
			return
		}

		// Include restart hint in response
		response := struct {
			config.Config
			RestartRequired bool     `json:"restart_required"`
			ChangedFields   []string `json:"changed_fields,omitempty"`
		}{
			Config:          s.configMgr.Get(),
			RestartRequired: result.RestartRequired,
			ChangedFields:   result.ChangedFields,
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(response)
		return

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
		return
	}

	sub, err := s.bus.Subscribe()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer s.bus.Unsubscribe(sub)

	// We need to know when client disconnects
	ctx := r.Context()

	// Add heartbeat ticker to keep connection alive
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case evt := <-sub:
			data, _ := json.Marshal(evt)
			if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
				// Client disconnected or write error
				return
			}
			flusher.Flush()
		case <-ticker.C:
			// Send comment heartbeat
			if _, err := fmt.Fprintf(w, ": heartbeat\n\n"); err != nil {
				// Client disconnected
				return
			}
			flusher.Flush()
		case <-ctx.Done():
			return
		}
	}
}

// validateCredentials enforces the Phase-1 multi-credential validation
// matrix on a wire-shape []models.CredentialRef slice before it is
// persisted as a `models.ModelConfig.Credentials` field. It mirrors
// the rules in `pkg/models/config.go` ModelsConfig.Validate
// (lines ~584-636) so that UI and persisted-DB validation agree on
// every error path.
//
// Rules enforced (in order):
//
//   (a) internal=true && len(creds)==0 → at least one credential
//
//	is required.
//
//   (b) each entry's credential identifier is non-empty AND exists in
//
//	`existingCreds` (looked up by id).
//
//   (c) each entry's weight is strictly positive (> 0).
//   (d) all entries' providers match the first entry's provider
//
//	(case-insensitive, same as pkg/models).
//
//   (e) no duplicate credential identifiers within the slice.
//   (f) len(creds) <= models.MaxCredentialRefs (16).
//
// CREDENTIAL GROUPS (credential-groups / T-28c — LOAD-BEARING):
// rule (b) is relaxed for a GROUP ref: a reference names EITHER a
// credential (`credential_id`) OR a credential group (`group_id`) —
// never both, never neither. A group ref is additionally checked for
// (i) the group EXISTING and (ii) the model KIND being chat (the
// non-chat kinds forbid group refs — R-5). The DIRECT-ref rules stay
// byte-identical.
//
// Without this relaxation the mirror rejected EVERY group ref with
// 400 "credentials[0]: identifier is empty", which made
// group-referencing models un-creatable / un-editable / un-copyable /
// un-validatable through the API — the headline feature was
// unreachable and the store-level group-aware validation
// (models.ValidateCredentialRefs) was dead code on the API path.
//
// On acceptance, the function walks the slice and STAMPS each
// entry's Position to the slice index (0-based) so callers persist
// deterministic ordering regardless of the operator's payload order
// (the frontend sends positions only as a server-managed hint —
// see Phase 1 plan-overview).
//
// Returns a slice of human-readable error messages (empty on success).
// The caller decides the HTTP response shape (POST/PUT return
// 400 {error}; the validate endpoint returns {valid:false,
// errors:[...]}).
func validateCredentials(creds []models.CredentialRef, internal bool, existingCreds []models.CredentialConfig, groups []models.CredentialGroupConfig, kind string) []string {
	var errs []string

	// Build a lookup index by id for rule (b) and rule (d).
	byID := make(map[string]models.CredentialConfig, len(existingCreds))
	for _, c := range existingCreds {
		byID[c.ID] = c
	}

	// Build a lookup index for the credential groups (T-28c): a group
	// reference must name an EXISTING group.
	groupByID := make(map[string]models.CredentialGroupConfig, len(groups))
	for _, g := range groups {
		groupByID[g.ID] = g
	}

	// Rule (a) — internal models must carry at least one credential.
	if internal && len(creds) == 0 {
		errs = append(errs, "credentials: at least one credential is required when internal is true (the legacy single-credential field was removed — reload the Web UI and re-save)")
	}

	// Rule (f) — size cap. Checked before per-entry loops so a 17-entry
	// payload reports the cap, not 17 weight errors.
	if len(creds) > models.MaxCredentialRefs {
		errs = append(errs, fmt.Sprintf("credentials: list exceeds max of %d refs (got %d)", models.MaxCredentialRefs, len(creds)))
	}

	// Pre-resolve primary provider (rule (d) anchor) for the
	// case-insensitive same-provider comparison.
	//
	// T-28c: the primary may be a GROUP reference — the group's
	// provider anchors the comparison (all group members share it).
	// primaryLabel is the identifier rendered in the rule-(d) message.
	var primaryProvider string
	primaryLabel := ""
	if len(creds) > 0 {
		if creds[0].IsGroupRef() {
			if g, ok := groupByID[creds[0].GroupID]; ok {
				primaryProvider = strings.ToLower(g.Provider)
				primaryLabel = creds[0].GroupID
			}
		} else if primary, ok := byID[creds[0].CredentialID]; ok {
			primaryProvider = strings.ToLower(primary.Provider)
			primaryLabel = creds[0].CredentialID
		}
	}

	seen := make(map[string]bool, len(creds))
	for idx, ref := range creds {
		// Rule (b) — non-empty id that exists.
		//
		// T-28c: a reference names EITHER a credential OR a group.
		// Both-set and neither-set are rejected (R-1); a group ref
		// must name an existing group and the model kind must allow
		// group refs (R-5).
		switch {
		case ref.CredentialID != "" && ref.GroupID != "":
			errs = append(errs, fmt.Sprintf("credentials[%d]: both credential_id and group_id set", idx))
		case ref.CredentialID == "" && ref.GroupID == "":
			errs = append(errs, fmt.Sprintf("credentials[%d]: identifier is empty", idx))
		case ref.IsGroupRef():
			if _, ok := groupByID[ref.GroupID]; !ok {
				errs = append(errs, fmt.Sprintf("credentials[%d]: group_id %q references an unknown credential group", idx, ref.GroupID))
			} else if !kindAllowsCredentialGroups(kind) {
				errs = append(errs, fmt.Sprintf("credentials[%d]: credential groups are not allowed for kind %q", idx, kind))
			}
		default:
			if _, ok := byID[ref.CredentialID]; !ok {
				errs = append(errs, fmt.Sprintf("credentials[%d]: identifier %q references an unknown credential", idx, ref.CredentialID))
			}
		}

		// Rule (c) — strictly positive weight.
		if ref.Weight <= 0 {
			if ref.IsGroupRef() {
				errs = append(errs, fmt.Sprintf("credentials[%d] (group_id=%q): weight must be > 0, got %d", idx, ref.GroupID, ref.Weight))
			} else {
				errs = append(errs, fmt.Sprintf("credentials[%d] (identifier=%q): weight must be > 0, got %d", idx, ref.CredentialID, ref.Weight))
			}
		}

		// Rule (e) — no duplicates within the slice.
		if ref.CredentialID != "" {
			if seen[ref.CredentialID] {
				errs = append(errs, fmt.Sprintf("credentials[%d]: duplicate identifier %q in credentials list", idx, ref.CredentialID))
			}
			seen[ref.CredentialID] = true
		} else if ref.IsGroupRef() {
			if seen["group:"+ref.GroupID] {
				errs = append(errs, fmt.Sprintf("credentials[%d]: duplicate group_id %q in credentials list", idx, ref.GroupID))
			}
			seen["group:"+ref.GroupID] = true
		}

		// Rule (d) — all entries share the primary provider
		// (case-insensitive). Only enforced once both the primary
		// and the current entry resolve to existing credentials;
		// otherwise the (b) error above already covers it.
		if idx > 0 && primaryProvider != "" {
			if ref.IsGroupRef() {
				if g, ok := groupByID[ref.GroupID]; ok && strings.ToLower(g.Provider) != primaryProvider {
					errs = append(errs, fmt.Sprintf("credentials[%d] (group_id=%q): provider %q does not match primary provider %q", idx, ref.GroupID, g.Provider, primaryLabel))
				}
			} else if cur, ok := byID[ref.CredentialID]; ok {
				if strings.ToLower(cur.Provider) != primaryProvider {
					errs = append(errs, fmt.Sprintf("credentials[%d] (identifier=%q): provider %q does not match primary provider %q", idx, ref.CredentialID, cur.Provider, primaryLabel))
				}
			}
		}
	}

	if len(errs) == 0 {
		// Rule (g) — stamp positions to the slice index on acceptance.
		for i := range creds {
			creds[i].Position = i
		}
	}

	return errs
}

// kindAllowsCredentialGroups reports whether a model kind may carry a
// CREDENTIAL GROUP reference (credential-groups / R-5).
//
// The non-chat kinds (decision, image-gen, group) forbid group refs:
// their test buttons and resolvers read the RAW credential list
// (handlers_decision.go / handlers_imggen.go read Credentials[0]), so
// a group ref there would resolve to an empty credential id. An empty
// kind is the legacy default and means CHAT.
func kindAllowsCredentialGroups(kind string) bool {
	return kind == "" || kind == models.KindChat
}

// flatCredentialRefs returns the FLATTENED credential refs of a raw
// ref list (credential-groups / T-23d, A-2).
//
// A group reference is expanded into its members by the ONE
// authoritative flattening seam
// (models.ModelsConfigInterface.FlattenCredentialRefs — purely
// in-memory, NO DB query, safe to call per attempt). A group-free
// list flattens to itself, so a plain model's behaviour is unchanged.
//
// modelID is only used for the seam's diagnostic log line.
func (s *Server) flatCredentialRefs(modelID string, refs []models.CredentialRef) []models.CredentialRef {
	if s.modelsConfig == nil || len(refs) == 0 {
		return nil
	}
	probe := &models.ModelConfig{ID: modelID, Credentials: refs}
	return s.modelsConfig.FlattenCredentialRefs(probe)
}

// flatPrimaryCredential returns the PRIMARY credential of a raw ref
// list — the FIRST FLATTENED member (A-2).
//
// For a group-primary model that is the group's first member, whose
// provider IS the group provider (every member shares it) — so the
// provider guards (the 9router-primary guards, the kind-provider
// gates) fire for a group whose provider is the guarded one. Before
// this change a group ref bypassed every one of those guards, because
// Credentials[0].CredentialID was EMPTY.
//
// Returns nil when the flat list is empty (an empty group) — the
// caller then has no provider to compare and no index to panic on.
func (s *Server) flatPrimaryCredential(modelID string, refs []models.CredentialRef) *models.CredentialConfig {
	flat := s.flatCredentialRefs(modelID, refs)
	if len(flat) == 0 {
		return nil
	}
	return s.modelsConfig.GetCredential(flat[0].CredentialID)
}

// firstFlattenedGroupMember returns the FIRST flattened member of a
// credential GROUP (credential-groups / A-11 / T-28b) — the credential
// the model's TEST button must exercise when the operator picked the
// group instead of a single credential.
//
// The expansion goes through the ONE authoritative flattening seam
// (models.ModelsConfigInterface.FlattenCredentialRefs), so the
// fail-closed provider rule applies: a member whose provider diverges
// from the group's provider is skipped, exactly as in selection.
//
// Returns "" when the id is not a group, the group does not exist, or
// the group contributes no member.
func (s *Server) firstFlattenedGroupMember(groupID string) string {
	if s.modelsConfig == nil || groupID == "" {
		return ""
	}
	probe := &models.ModelConfig{
		ID:          groupID,
		Credentials: []models.CredentialRef{{GroupID: groupID, Weight: 1}},
	}
	for _, ref := range s.modelsConfig.FlattenCredentialRefs(probe) {
		if ref.CredentialID != "" {
			return ref.CredentialID
		}
	}
	return ""
}

// handleModels handles GET and POST /fe/api/models
func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// ImgGen Models commission / BE-D4: optional ?kind= server-side
		// filter. Absent ⇒ today's behavior (all models). kind=image-gen
		// ⇒ only IsImageGen(). kind=chat ⇒ only non-image-gen. An
		// unknown value is treated as chat with a server log warning
		// (per the approver advisory; the operator-visible default
		// keeps the back-compat posture of the chat picker).
		kindParam := r.URL.Query().Get("kind")
		var kindFilter func(*models.ModelConfig) bool
		switch kindParam {
		case "":
			kindFilter = nil // no filter
		case models.KindImageGen:
			kindFilter = func(m *models.ModelConfig) bool { return m.IsImageGen() }
		case models.KindDecision:
			// Decision Models commission / §3.1 site 7: only
			// decision-kind models. The chat-arm fix below is
			// critical — adding KindDecision WITHOUT also extending
			// the chat arm to exclude decision kinds leaks decision
			// models into `?kind=chat` for any non-UI direct API
			// consumer (finding 1, the highest-severity review
			// finding).
			kindFilter = func(m *models.ModelConfig) bool { return m.IsDecision() }
		case models.KindGroup:
			// load-balance-groups / P1.6: only group-kind rows (the
			// FE Group Models tab feed).
			kindFilter = func(m *models.ModelConfig) bool { return m.IsGroup() }
		case models.KindChat:
			// Decision Models / §3.1 site 7 — chat arm EXTENDED.
			// Without `&& !m.IsDecision()`, decision models leak
			// into `?kind=chat` (the FE ModelsTab.filter mitigates
			// the in-UI path but direct API consumers do not see
			// the in-UI filter; the leak was the Review Round 1
			// chat-arm-leak finding). load-balance-groups: the same
			// leak class applies to groups — `&& !m.IsGroup()` keeps
			// the chat tab pure (groups get their own tab; §6.4
			// lock-step arm 1 of 4).
			kindFilter = func(m *models.ModelConfig) bool { return !m.IsImageGen() && !m.IsDecision() && !m.IsGroup() }
		default:
			// load-balance-groups — default-arm warning wording
			// updated for 4 kinds (chat / image-gen / decision /
			// group). Unknown value keeps the chat-arm treatment
			// (groups excluded, like image-gen/decision).
			log.Printf("[models] GET /fe/api/models unknown kind=%q, treating as chat (server-log warning; accepted kinds: %q, %q, %q, %q)",
				kindParam, models.KindChat, models.KindImageGen, models.KindDecision, models.KindGroup)
			kindFilter = func(m *models.ModelConfig) bool { return !m.IsImageGen() && !m.IsDecision() && !m.IsGroup() }
		}

		modelConfigs := s.modelsConfig.GetModels()
		out := make([]Model, 0, len(modelConfigs))
		for i := range modelConfigs {
			mc := &modelConfigs[i]
			if kindFilter != nil && !kindFilter(mc) {
				continue
			}
			out = append(out, modelConfigToDTO(mc))
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)

	case http.MethodPost:
		// Limit request body to 64KB to prevent memory exhaustion attacks
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

		var newModel Model
		if err := json.NewDecoder(r.Body).Decode(&newModel); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Validate model
		if newModel.Name == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "model name is required"})
			return
		}

		// load-balance-groups / P1 review 🟡#1 [P2 polish, do it]:
		// hoist the ID generation ABOVE the group mirror so G8
		// self-part + the uniqueness-scan self-skip always see a
		// consistent identifier (empty-safe: a client-supplied ID
		// stays untouched; only the empty case is filled).
		if newModel.ID == "" {
			newModel.ID = fmt.Sprintf("model-%d", time.Now().UnixNano())
		}

		// load-balance-groups / P1.6 + §5.2: POST-inline mirror of
		// models.validateGroupRules + models.ValidateGroupMembers
		// (G1-G8). Runs BEFORE validateCredentials — its rule (a)
		// ("internal ⇒ credentials non-empty") rejects exactly the
		// group-row shape (Internal=true, Credentials=[]), the Am23
		// hazard at the wire layer — and BEFORE the generic
		// peak-hour/secondary checks so G-rule phrasing wins. The
		// mirror is intentionally inline-duplicated (PUT carries an
		// identical copy) per the T1.2.3 design; the parity test
		// (kind_rules_parity_test.go) is the drift lock.
		if newModel.Kind == models.KindGroup {
			groupReject := func(errMsg string) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": errMsg})
			}
			// G1
			if !newModel.Internal {
				groupReject(`kind "group" requires internal to be true`)
				return
			}
			// G2
			if len(newModel.Members) == 0 {
				groupReject(`kind "group" requires at least one member`)
				return
			}
			if len(newModel.Members) > models.MaxGroupMembers {
				groupReject(fmt.Sprintf(`kind "group" members list exceeds max of %d entries (got %d)`, models.MaxGroupMembers, len(newModel.Members)))
				return
			}
			// G6
			if len(newModel.FallbackChain) != 0 {
				groupReject(`kind "group" does not support fallback_chain`)
				return
			}
			if newModel.SecondaryUpstreamModel != "" {
				groupReject(`kind "group" does not support secondary_upstream_model`)
				return
			}
			// G6 twin (responses-api-adapter): api_type is a MODEL-LEVEL
			// property — a group row has no upstream wire to name. Runs
			// here — BEFORE the shared api_type gate further down — so the
			// G-rule phrasing wins for group rows exactly like the secondary
			// rule above.
			if newModel.APIType != "" {
				groupReject(`kind "group" does not support api_type`)
				return
			}
			if newModel.PeakHourEnabled {
				groupReject(`kind "group" does not support peak_hour_enabled`)
				return
			}
			if newModel.ReleaseStreamChunkDeadline != 0 {
				groupReject(`kind "group" does not support release_stream_chunk_deadline`)
				return
			}
			// (Former G7 exclusion flag — retired
			// with the ultimate model subsystem; no gate remains.)
			// G8 self-part (an empty newModel.ID is re-checked with
			// the generated ID by the DB-layer validator).
			if newModel.ShadowModelID != "" && newModel.ShadowModelID == newModel.ID {
				groupReject(`kind "group" shadow_model_id cannot be the group's own ID`)
				return
			}
			// Collection-aware half (G3/G4/G5 + G8 target and
			// uniqueness scan) against the live model set.
			existingModels := s.modelsConfig.GetModels()
			seenMembers := make(map[string]bool, len(newModel.Members))
			memberKinds := make([]string, 0, len(newModel.Members))
			for idx, member := range newModel.Members {
				if member.ModelID == "" {
					groupReject(fmt.Sprintf(`kind "group" members[%d].model_id is empty`, idx))
					return
				}
				if member.Weight <= 0 {
					groupReject(fmt.Sprintf(`kind "group" members[%d] (model_id=%q): weight must be > 0, got %v`, idx, member.ModelID, member.Weight))
					return
				}
				if seenMembers[member.ModelID] {
					groupReject(fmt.Sprintf(`kind "group" duplicate member model_id %q in members list`, member.ModelID))
					return
				}
				seenMembers[member.ModelID] = true
				var target *models.ModelConfig
				for i := range existingModels {
					if existingModels[i].ID == member.ModelID {
						target = &existingModels[i]
						break
					}
				}
				if target == nil {
					// The clause is LANE-AWARE from the SURVIVING
					// members (the dangling one carries no kind
					// evidence) — the shared helper's wording, so the
					// three sites can never drift.
					groupReject(fmt.Sprintf(`kind "group" member %q does not exist (%s)`, member.ModelID, models.MemberExistenceClause(models.SurvivingMemberKinds(newModel.Members, existingModels))))
					return
				}
				if target.Kind == models.KindGroup {
					groupReject(fmt.Sprintf(`kind "group" member %q is itself a group (flat membership only — group-as-member is forbidden)`, member.ModelID))
					return
				}
				memberKinds = append(memberKinds, target.Kind)
			}
			// The group's LANE (decision-groups commission) — derived
			// from the members, never persisted. A MIXED-kind group is
			// rejected with a dedicated message; the member-kind error
			// is worded with the group's lane (the CHAT wording is
			// byte-identical to the historical text).
			groupLane := models.DeriveGroupLane(memberKinds)
			if lanes := models.GroupLanesOf(memberKinds); len(lanes) > 1 {
				for idx, kind := range memberKinds {
					lane, ok := models.MemberLane(kind)
					if !ok || lane == groupLane {
						continue
					}
					groupReject(models.MixedGroupMembersError(newModel.ID, newModel.Members[idx].ModelID, kind))
					return
				}
			}
			for idx, kind := range memberKinds {
				if _, ok := models.MemberLane(kind); ok {
					continue
				}
				groupReject(models.InvalidMemberKindError(newModel.ID, newModel.Members[idx].ModelID, string(groupLane), kind))
				return
			}
			if newModel.ShadowModelID != "" {
				var shadowTarget *models.ModelConfig
				for i := range existingModels {
					if existingModels[i].ID == newModel.ShadowModelID {
						shadowTarget = &existingModels[i]
						break
					}
				}
				if shadowTarget == nil {
					groupReject(fmt.Sprintf(`kind "group" shadow_model_id %q does not exist (must reference an existing %s-kind model)`, newModel.ShadowModelID, groupLane))
					return
				}
				if shadowTarget.Kind == models.KindGroup {
					groupReject(fmt.Sprintf(`kind "group" shadow_model_id %q must reference %s %s-kind model, not a group`, newModel.ShadowModelID, models.LaneArticle(string(groupLane)), groupLane))
					return
				}
				if shadowLane, ok := models.MemberLane(shadowTarget.Kind); !ok || shadowLane != groupLane {
					groupReject(fmt.Sprintf(`kind "group" shadow_model_id %q must reference %s %s-kind model (got kind %q)`, newModel.ShadowModelID, models.LaneArticle(string(groupLane)), groupLane, shadowTarget.Kind))
					return
				}
				// G8 uniqueness scan — no OTHER enabled group claims
				// the same ID.
				for i := range existingModels {
					other := &existingModels[i]
					if other.ID == newModel.ID || other.Kind != models.KindGroup {
						continue
					}
					if other.Enabled && other.ShadowModelID == newModel.ShadowModelID {
						groupReject(fmt.Sprintf(`kind "group" shadow_model_id %q is already claimed by enabled group %q`, newModel.ShadowModelID, other.ID))
						return
					}
				}
			}
		}

		// Validate peak hour requires internal upstream
		if newModel.PeakHourEnabled && !newModel.Internal {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{
				"error": "peak_hour_enabled requires internal upstream to be enabled",
			})
			return
		}

		// Validate secondary_upstream_model requires internal upstream
		if newModel.SecondaryUpstreamModel != "" && !newModel.Internal {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{
				"error": "secondary_upstream_model requires internal to be true",
			})
			return
		}

		// responses-api-adapter / wi-ac82df5d — the WRITE-surface api_type
		// gate (STRICT, a MODEL-LEVEL gate in its own right). The SAME
		// shared helper serves ModelsConfig.Validate and the DB store
		// mirror, so the three sites cannot drift: absent/empty ⇒
		// accepted (chat_completions); "chat_completions"/"responses" ⇒
		// accepted (api-type-01: api_type is a MODEL-LEVEL property —
		// "responses" is accepted with OR without a secondary binding);
		// ANY OTHER value ⇒ 400 — never a silent downgrade of the wire
		// protocol. Non-chat kinds carry no upstream wire ⇒ any non-empty
		// value is rejected (group rows were already handled by the G6
		// mirror).
		if err := models.ValidateAPIType(&models.ModelConfig{
			ID:      newModel.ID,
			Kind:    newModel.Kind,
			APIType: newModel.APIType,
		}); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		// dual-wire upstream / D7c — the SAVE-TIME responses-wire gate
		// (POST leg of the four identical gate sites: POST, PUT, COPY,
		// dry-run validate). A RESOLVED minimax-family provider is
		// REFUSED (400, the factory's own wording — that family cannot
		// carry the responses wire); every other provider is accepted,
		// with an advisory WARN for the identities the factory refuses at
		// construction (and for an unknown identity). An UNRESOLVABLE
		// credential ⇒ the gate is skipped entirely (never a panic,
		// never a 400).
		if err := s.gateAPITypeResponsesWire(newModel.ID, newModel.APIType, newModel.Credentials); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Phase 4 multi-credential validation. validateCredentials
		// stamps positions into the slice on acceptance — so the
		// persisted ModelConfig carries deterministic ordering even
		// when the operator's payload didn't include (or had
		// inconsistent) position values. The validator emits ALL
		// applicable errors in one pass (not just the first); we
		// collapse them to a single 400 by joining with "; " so the
		// API contract keeps the {error: "..."} shape (no array
		// support in POST/PUT response per house style).
		//
		// load-balance-groups / Am23 wire twin: group rows bypass
		// the credential validation ENTIRELY (same posture as the
		// DB write path's validateBeforeWrite routing) — rule (a)
		// ("internal ⇒ credentials non-empty") rejects exactly the
		// group-row shape; groups carry no credentials by design.
		if newModel.Kind != models.KindGroup {
			if credErrs := validateCredentials(newModel.Credentials, newModel.Internal, s.modelsConfig.GetCredentials(), s.modelsConfig.GetCredentialGroups(), newModel.Kind); len(credErrs) > 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "invalid credentials: " + strings.Join(credErrs, "; "),
				})
				return
			}
		}

		// ImgGen Models commission / T1.2.3: inline image-gen
		// validation mirroring models.ValidateKindRules (the shared
		// helper is also called by AddModel → store/ModelsManager
		// → validateModelAgainstCredentials; this is the inline
		// fast-path that returns 400 + {"error": "..."} in the
		// house pattern of server.go:792-798). Unknown kind value
		// ⇒ 400. Decision Models / §3.1 site 7 + §5.6 mirror:
		// "decision" added to the whitelist; 3-kind error wording.
		// load-balance-groups / P1.6: "group" added; 4-kind wording.
		if newModel.Kind != "" && newModel.Kind != models.KindChat && newModel.Kind != models.KindImageGen && newModel.Kind != models.KindDecision && newModel.Kind != models.KindGroup {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{
				"error": fmt.Sprintf("unknown kind %q (expected %q, %q, %q, or %q)", newModel.Kind, models.KindChat, models.KindImageGen, models.KindDecision, models.KindGroup),
			})
			return
		}
		if (newModel.Kind == "" || newModel.Kind == models.KindChat) && len(newModel.Credentials) > 0 {
			primaryProvider := ""
			if pcred := s.flatPrimaryCredential(newModel.ID, newModel.Credentials); pcred != nil {
				primaryProvider = strings.ToLower(pcred.Provider)
			}
			if primaryProvider == "9router" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": fmt.Sprintf("kind %q cannot use %q provider (image-generation only)", models.KindChat, "9router"),
				})
				return
			}
		}
		// The write-time half of the rewrite-boundary lane check
		// (the decision-groups commission): a chat model's
		// fallback chain must not name a DECISION-lane group (the
		// chat lane would carry the decision member into its race
		// list). Runs at the top level so it applies to every kind,
		// not only the kind-specific branches.
		if err := models.ValidateFallbackChainLanes(&models.ModelConfig{
			ID:            newModel.ID,
			Kind:          newModel.Kind,
			FallbackChain: newModel.FallbackChain,
		}, s.modelsConfig.GetModels()); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		if newModel.Kind == models.KindImageGen {
			if !newModel.Internal {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "kind \"image-gen\" requires internal to be true",
				})
				return
			}
			if newModel.InternalModel == "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "kind \"image-gen\" requires internal_model to be set (the body-rewrite alias has nothing to resolve)",
				})
				return
			}
			if len(newModel.Credentials) == 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "kind \"image-gen\" requires at least one credential",
				})
				return
			}
			// Derive the primary credential's provider (T1.2.3:
			// "internal_provider == \"minimax\" — the only provider
			// Phase 1 ships" — derived from the primary credential
			// via the same lookup the shared ValidateKindRules
			// helper uses).
			primaryProvider := ""
			if pcred := s.flatPrimaryCredential(newModel.ID, newModel.Credentials); pcred != nil {
				primaryProvider = strings.ToLower(pcred.Provider)
			}
			if primaryProvider != "" && primaryProvider != "minimax" && primaryProvider != "9router" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": fmt.Sprintf("kind \"image-gen\" requires the primary credential's provider to be %q or %q (got %q)", "minimax", "9router", primaryProvider),
				})
				return
			}
			if len(newModel.FallbackChain) != 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "kind \"image-gen\" does not support fallback_chain",
				})
				return
			}
			if newModel.SecondaryUpstreamModel != "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "kind \"image-gen\" does not support secondary_upstream_model",
				})
				return
			}
			if newModel.PeakHourEnabled {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "kind \"image-gen\" does not support peak_hour_enabled",
				})
				return
			}
			if newModel.ReleaseStreamChunkDeadline != 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "kind \"image-gen\" does not support release_stream_chunk_deadline (image responses are not streamed)",
				})
				return
			}
		}
		// Decision Models commission / §3.1 site 7 + §5.6:
		// POST-inline mirror of models.validateDecisionRules
		// (D1-D9). The parity test (P1.9) asserts POST ≡ PUT ≡
		// ValidateKindRules; the rule set IS validateDecisionRules,
		// just spelled out inline so the 400 carries the route's
		// house {"error":"..."} envelope instead of bubbling a
		// DB-layer error message (architectural posture — T1.2.3).
		if newModel.Kind == models.KindDecision {
			if !newModel.Internal {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "kind \"decision\" requires internal to be true",
				})
				return
			}
			if newModel.InternalModel == "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "kind \"decision\" requires internal_model to be set",
				})
				return
			}
			if len(newModel.Credentials) == 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "kind \"decision\" requires at least one credential",
				})
				return
			}
			// D4 provider gate — recommended identity B
			// ("openai" reused + "typesafe" new + "openrouter" System One).
			primaryProvider := ""
			if pcred := s.flatPrimaryCredential(newModel.ID, newModel.Credentials); pcred != nil {
				primaryProvider = strings.ToLower(pcred.Provider)
			}
			if primaryProvider != "" && primaryProvider != "openai" && primaryProvider != "typesafe" && primaryProvider != "openrouter" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": fmt.Sprintf("kind \"decision\" requires the primary credential's provider to be %q, %q or %q (got %q)", "openai", "typesafe", "openrouter", primaryProvider),
				})
				return
			}
			// D5
			if len(newModel.FallbackChain) != 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "kind \"decision\" does not support fallback_chain",
				})
				return
			}
			// D6
			if newModel.SecondaryUpstreamModel != "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "kind \"decision\" does not support secondary_upstream_model",
				})
				return
			}
			// D7
			if newModel.PeakHourEnabled {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "kind \"decision\" does not support peak_hour_enabled",
				})
				return
			}
			// D8
			if newModel.ReleaseStreamChunkDeadline != 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "kind \"decision\" does not support release_stream_chunk_deadline (decision responses are not streamed)",
				})
				return
			}
			// (Former D9 exclusion flag — retired
			// with the ultimate model subsystem; no gate remains.)
		}

		// Generate ID if not provided
		if newModel.ID == "" {
			newModel.ID = fmt.Sprintf("model-%d", time.Now().UnixNano())
		}

		// Convert to models.ModelConfig. Positions have already been
		// stamped by validateCredentials (or the slice is empty for
		// an external model — both are legal).
		modelConfig := models.ModelConfig{
			ID:                         newModel.ID,
			Name:                       newModel.Name,
			Enabled:                    newModel.Enabled,
			FallbackChain:              newModel.FallbackChain,
			TruncateParams:             newModel.TruncateParams,
			Kind:                       newModel.Kind,
			Internal:                   newModel.Internal,
			Credentials:                newModel.Credentials,
			InternalBaseURL:            newModel.InternalBaseURL,
			InternalModel:              newModel.InternalModel,
			ReleaseStreamChunkDeadline: newModel.ReleaseStreamChunkDeadline,
			PeakHourEnabled:            newModel.PeakHourEnabled,
			PeakHourStart:              newModel.PeakHourStart,
			PeakHourEnd:                newModel.PeakHourEnd,
			PeakHourTimezone:           newModel.PeakHourTimezone,
			PeakHourModel:              newModel.PeakHourModel,
			SecondaryUpstreamModel:     newModel.SecondaryUpstreamModel,
			APIType:                    newModel.APIType,
			Members:                    newModel.Members,
			ShadowModelID:              newModel.ShadowModelID,
		}

		if err := s.modelsConfig.AddModel(modelConfig); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Persist changes to disk
		if err := s.modelsConfig.Save(); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(newModel)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleModelDetail handles PUT and DELETE /fe/api/models/{id}, and
// dispatches the nested POST /fe/api/models/{id}/copy route.
//
// The stdlib ServeMux matches the registered PREFIX "/fe/api/models/"
// as a subtree, so BOTH "/fe/api/models/{id}" and
// "/fe/api/models/{id}/copy" land here — the same precedent as
// "/fe/api/requests/{id}" + "/fe/api/requests/{id}/summary" (see
// handleRequestDetailOrSummary). A remainder ending in "/copy" enters
// the copy branch. If a model row whose id is literally the full
// remainder exists (e.g. "foo/copy"), that row takes precedence:
// POST copies it, while PUT/DELETE fall through to normal id handling.
//
// Phase 4 replaced the single-ref DTO; the legacy top-level
// `credential_id` field is dropped as an unknown JSON field during the
// deprecation window. TestModelRequest (the operator-driven test
// endpoint) remains the only legitimate carrier of a top-level
// credential identifier — exempt from this gate by design.
func (s *Server) handleModelDetail(w http.ResponseWriter, r *http.Request) {
	// /fe/api/models/{id} (or /fe/api/models/{id}/copy)
	remainder := r.URL.Path[len("/fe/api/models/"):]

	// Nested copy route — dispatched BEFORE the id is taken, because
	// the remainder of a copy path is "{id}/copy", not "{id}".
	// Dispatched for POST only. Any non-POST method on a "/copy"-suffixed
	// path falls through to detail handling with id = full remainder (e.g.
	// "foo/copy"), preserving pre-copy behaviour for PUT/DELETE/GET/PATCH.
	if strings.HasSuffix(remainder, "/copy") && r.Method == http.MethodPost {
		exact := s.resolveModelRowByID(remainder)
		trimmed := strings.TrimSuffix(remainder, "/copy")
		src := s.resolveModelRowByID(trimmed)

		if exact != nil && src != nil && exact.ID != src.ID {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{
				"error": fmt.Sprintf("ambiguous copy source: %q and %q both exist", trimmed, exact.ID),
			})
			return
		}
		if exact != nil {
			s.handleModelCopy(w, r, exact.ID)
			return
		}
		s.handleModelCopy(w, r, trimmed)
		return
	}

	id := remainder
	if id == "" {
		http.Error(w, "Missing ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodPut:
		// Limit request body to 64KB to prevent memory exhaustion attacks
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

		var updatedModel Model
		if err := json.NewDecoder(r.Body).Decode(&updatedModel); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Validate model
		if updatedModel.Name == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "model name is required"})
			return
		}

		// load-balance-groups / P1 review 🟡#1 [P2 polish, do it]:
		// stamp the ROUTE id into the payload BEFORE the group
		// mirror so G8 self-part + the uniqueness-scan self-skip
		// always see a consistent identifier (id is the authoritative
		// identity, not the body-supplied updatedModel.ID which may
		// be empty on a sparse PUT).
		updatedModel.ID = id

		// ADR-1 — the kind-immutability guard for group members (the
		// API mirror of the canonical write-path guard): a model that
		// is a member of ANY group has an immutable kind — the lane of
		// a group is inferred from its members, so a retyping member
		// could silently re-lane the group. The rejection names BOTH
		// ids and rides the group-save rejection family (the bare
		// {"error":"…"} envelope, 400).
		//
		// It runs BEFORE the credential gate: a retyping attempt is
		// refused on the group commitment itself, whatever else the
		// payload carries.
		if err := guardGroupMemberKindChange(s.modelsConfig.GetModels(), id, updatedModel.Kind); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// load-balance-groups / P1.6 + §5.2: PUT-inline mirror of
		// models.validateGroupRules + models.ValidateGroupMembers
		// (G1-G8) — identical rule set to the POST mirror above and
		// to the helpers; the parity test enforces all three stay
		// in sync. Runs BEFORE validateCredentials (rule (a)
		// rejects the group-row shape — the Am23 hazard) and before
		// the generic checks. The G8 self-skip keys on the ROUTE id
		// (the authoritative identity; updatedModel.ID is stamped
		// further below).
		if updatedModel.Kind == models.KindGroup {
			groupReject := func(errMsg string) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": errMsg})
			}
			// G1
			if !updatedModel.Internal {
				groupReject(`kind "group" requires internal to be true`)
				return
			}
			// G2
			if len(updatedModel.Members) == 0 {
				groupReject(`kind "group" requires at least one member`)
				return
			}
			if len(updatedModel.Members) > models.MaxGroupMembers {
				groupReject(fmt.Sprintf(`kind "group" members list exceeds max of %d entries (got %d)`, models.MaxGroupMembers, len(updatedModel.Members)))
				return
			}
			// G6
			if len(updatedModel.FallbackChain) != 0 {
				groupReject(`kind "group" does not support fallback_chain`)
				return
			}
			if updatedModel.SecondaryUpstreamModel != "" {
				groupReject(`kind "group" does not support secondary_upstream_model`)
				return
			}
			// G6 twin (responses-api-adapter; PUT twin of the POST mirror):
			// api_type is a MODEL-LEVEL property — a group row has no
			// upstream wire to name. Runs here — BEFORE the shared api_type
			// gate further down — so the G-rule phrasing wins for group rows
			// exactly like the secondary rule above.
			if updatedModel.APIType != "" {
				groupReject(`kind "group" does not support api_type`)
				return
			}
			if updatedModel.PeakHourEnabled {
				groupReject(`kind "group" does not support peak_hour_enabled`)
				return
			}
			if updatedModel.ReleaseStreamChunkDeadline != 0 {
				groupReject(`kind "group" does not support release_stream_chunk_deadline`)
				return
			}
			// (Former G7 exclusion flag — retired
			// with the ultimate model subsystem; no gate remains.)
			// G8 self-part — the group cannot claim its own ID (the
			// route id is the row identity).
			if updatedModel.ShadowModelID != "" && updatedModel.ShadowModelID == id {
				groupReject(`kind "group" shadow_model_id cannot be the group's own ID`)
				return
			}
			// Collection-aware half (G3/G4/G5 + G8 target and
			// uniqueness scan) against the live model set; the OLD
			// row of this group is skipped by route id.
			existingModels := s.modelsConfig.GetModels()
			seenMembers := make(map[string]bool, len(updatedModel.Members))
			memberKinds := make([]string, 0, len(updatedModel.Members))
			for idx, member := range updatedModel.Members {
				if member.ModelID == "" {
					groupReject(fmt.Sprintf(`kind "group" members[%d].model_id is empty`, idx))
					return
				}
				if member.Weight <= 0 {
					groupReject(fmt.Sprintf(`kind "group" members[%d] (model_id=%q): weight must be > 0, got %v`, idx, member.ModelID, member.Weight))
					return
				}
				if seenMembers[member.ModelID] {
					groupReject(fmt.Sprintf(`kind "group" duplicate member model_id %q in members list`, member.ModelID))
					return
				}
				seenMembers[member.ModelID] = true
				var target *models.ModelConfig
				for i := range existingModels {
					if existingModels[i].ID == member.ModelID {
						target = &existingModels[i]
						break
					}
				}
				if target == nil {
					// The clause is LANE-AWARE from the SURVIVING
					// members (the dangling one carries no kind
					// evidence) — the shared helper's wording, so the
					// three sites can never drift.
					groupReject(fmt.Sprintf(`kind "group" member %q does not exist (%s)`, member.ModelID, models.MemberExistenceClause(models.SurvivingMemberKinds(updatedModel.Members, existingModels))))
					return
				}
				if target.Kind == models.KindGroup {
					groupReject(fmt.Sprintf(`kind "group" member %q is itself a group (flat membership only — group-as-member is forbidden)`, member.ModelID))
					return
				}
				memberKinds = append(memberKinds, target.Kind)
			}
			// The group's LANE (decision-groups commission) — the PUT
			// twin of the POST mirror (helper ≡ POST ≡ PUT is the
			// parity discipline; see kind_rules_parity_test.go).
			groupLane := models.DeriveGroupLane(memberKinds)
			if lanes := models.GroupLanesOf(memberKinds); len(lanes) > 1 {
				for idx, kind := range memberKinds {
					lane, ok := models.MemberLane(kind)
					if !ok || lane == groupLane {
						continue
					}
					groupReject(models.MixedGroupMembersError(updatedModel.ID, updatedModel.Members[idx].ModelID, kind))
					return
				}
			}
			for idx, kind := range memberKinds {
				if _, ok := models.MemberLane(kind); ok {
					continue
				}
				groupReject(models.InvalidMemberKindError(updatedModel.ID, updatedModel.Members[idx].ModelID, string(groupLane), kind))
				return
			}
			if updatedModel.ShadowModelID != "" {
				var shadowTarget *models.ModelConfig
				for i := range existingModels {
					if existingModels[i].ID == updatedModel.ShadowModelID {
						shadowTarget = &existingModels[i]
						break
					}
				}
				if shadowTarget == nil {
					groupReject(fmt.Sprintf(`kind "group" shadow_model_id %q does not exist (must reference an existing %s-kind model)`, updatedModel.ShadowModelID, groupLane))
					return
				}
				if shadowTarget.Kind == models.KindGroup {
					groupReject(fmt.Sprintf(`kind "group" shadow_model_id %q must reference %s %s-kind model, not a group`, updatedModel.ShadowModelID, models.LaneArticle(string(groupLane)), groupLane))
					return
				}
				if shadowLane, ok := models.MemberLane(shadowTarget.Kind); !ok || shadowLane != groupLane {
					groupReject(fmt.Sprintf(`kind "group" shadow_model_id %q must reference %s %s-kind model (got kind %q)`, updatedModel.ShadowModelID, models.LaneArticle(string(groupLane)), groupLane, shadowTarget.Kind))
					return
				}
				// G8 uniqueness scan — no OTHER enabled group claims
				// the same ID.
				for i := range existingModels {
					other := &existingModels[i]
					if other.ID == id || other.Kind != models.KindGroup {
						continue
					}
					if other.Enabled && other.ShadowModelID == updatedModel.ShadowModelID {
						groupReject(fmt.Sprintf(`kind "group" shadow_model_id %q is already claimed by enabled group %q`, updatedModel.ShadowModelID, other.ID))
						return
					}
				}
			}
		}

		// Validate peak hour requires internal upstream
		if updatedModel.PeakHourEnabled && !updatedModel.Internal {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{
				"error": "peak_hour_enabled requires internal upstream to be enabled",
			})
			return
		}

		// Validate secondary_upstream_model requires internal upstream
		if updatedModel.SecondaryUpstreamModel != "" && !updatedModel.Internal {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{
				"error": "secondary_upstream_model requires internal to be true",
			})
			return
		}

		// responses-api-adapter / wi-ac82df5d — the WRITE-surface api_type
		// gate (PUT twin of the POST gate above; same shared helper —
		// api-type-01: "responses" is accepted with OR without a secondary
		// binding).
		// NOTE: PUT is a full-row replace — an ABSENT api_type is the
		// accepted empty value and CLEARS a stored "responses".
		if err := models.ValidateAPIType(&models.ModelConfig{
			ID:      updatedModel.ID,
			Kind:    updatedModel.Kind,
			APIType: updatedModel.APIType,
		}); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		// dual-wire upstream / D7c — the SAVE-TIME responses-wire gate
		// (PUT leg; identical rules to POST — one helper, four sites).
		if err := s.gateAPITypeResponsesWire(updatedModel.ID, updatedModel.APIType, updatedModel.Credentials); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Phase 4 multi-credential validation. Same rules as POST
		// (see validateCredentials above). Positions are stamped
		// into the slice on acceptance so persistence is
		// deterministic.
		//
		// load-balance-groups / Am23 wire twin: group rows bypass
		// the credential validation entirely (POST-twin posture).
		if updatedModel.Kind != models.KindGroup {
			if credErrs := validateCredentials(updatedModel.Credentials, updatedModel.Internal, s.modelsConfig.GetCredentials(), s.modelsConfig.GetCredentialGroups(), updatedModel.Kind); len(credErrs) > 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": "invalid credentials: " + strings.Join(credErrs, "; "),
				})
				return
			}
		}

		// ImgGen Models commission / T1.2.3: PUT mirrors the POST
		// inline image-gen validation. Identical rules (helper
		// would invite drift; the inline form matches the existing
		// peak-hour / secondary-upstream 400 patterns at
		// server.go:1042-1059). Decision Models / §3.1 site 7 +
		// §5.6: PUT-inline mirror of models.validateDecisionRules
		// (D1-D9). Same rule set as POST — the P1.9 parity test
		// asserts POST ≡ PUT ≡ ValidateKindRules.
		// load-balance-groups / P1.6: "group" added; 4-kind wording.
		if updatedModel.Kind != "" && updatedModel.Kind != models.KindChat && updatedModel.Kind != models.KindImageGen && updatedModel.Kind != models.KindDecision && updatedModel.Kind != models.KindGroup {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{
				"error": fmt.Sprintf("unknown kind %q (expected %q, %q, %q, or %q)", updatedModel.Kind, models.KindChat, models.KindImageGen, models.KindDecision, models.KindGroup),
			})
			return
		}
		if (updatedModel.Kind == "" || updatedModel.Kind == models.KindChat) && len(updatedModel.Credentials) > 0 {
			primaryProvider := ""
			if pcred := s.flatPrimaryCredential(updatedModel.ID, updatedModel.Credentials); pcred != nil {
				primaryProvider = strings.ToLower(pcred.Provider)
			}
			if primaryProvider == "9router" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": fmt.Sprintf("kind %q cannot use %q provider (image-generation only)", models.KindChat, "9router"),
				})
				return
			}
		}
		// The write-time half of the rewrite-boundary lane check
		// (the decision-groups commission): a chat model's
		// fallback chain must not name a DECISION-lane group. Runs
		// at the top level so it applies to every kind.
		if err := models.ValidateFallbackChainLanes(&models.ModelConfig{
			ID:            updatedModel.ID,
			Kind:          updatedModel.Kind,
			FallbackChain: updatedModel.FallbackChain,
		}, s.modelsConfig.GetModels()); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		if updatedModel.Kind == models.KindImageGen {
			if !updatedModel.Internal {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "kind \"image-gen\" requires internal to be true"})
				return
			}
			if updatedModel.InternalModel == "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "kind \"image-gen\" requires internal_model to be set (the body-rewrite alias has nothing to resolve)"})
				return
			}
			if len(updatedModel.Credentials) == 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "kind \"image-gen\" requires at least one credential"})
				return
			}
			primaryProvider := ""
			if pcred := s.flatPrimaryCredential(updatedModel.ID, updatedModel.Credentials); pcred != nil {
				primaryProvider = strings.ToLower(pcred.Provider)
			}
			if primaryProvider != "" && primaryProvider != "minimax" && primaryProvider != "9router" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": fmt.Sprintf("kind \"image-gen\" requires the primary credential's provider to be %q or %q (got %q)", "minimax", "9router", primaryProvider),
				})
				return
			}
			if len(updatedModel.FallbackChain) != 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "kind \"image-gen\" does not support fallback_chain"})
				return
			}
			if updatedModel.SecondaryUpstreamModel != "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "kind \"image-gen\" does not support secondary_upstream_model"})
				return
			}
			if updatedModel.PeakHourEnabled {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "kind \"image-gen\" does not support peak_hour_enabled"})
				return
			}
			if updatedModel.ReleaseStreamChunkDeadline != 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "kind \"image-gen\" does not support release_stream_chunk_deadline (image responses are not streamed)"})
				return
			}
		}
		// Decision Models PUT-inline mirror (D1-D9; Decision
		// Models / §3.1 site 7 + §5.6). Same rule set as POST
		// above and as models.validateDecisionRules — the P1.9
		// parity test enforces that all three stay in sync.
		if updatedModel.Kind == models.KindDecision {
			if !updatedModel.Internal {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "kind \"decision\" requires internal to be true"})
				return
			}
			if updatedModel.InternalModel == "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "kind \"decision\" requires internal_model to be set"})
				return
			}
			if len(updatedModel.Credentials) == 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "kind \"decision\" requires at least one credential"})
				return
			}
			// D4 — recommended identity B (openai + typesafe + openrouter).
			primaryProvider := ""
			if pcred := s.flatPrimaryCredential(updatedModel.ID, updatedModel.Credentials); pcred != nil {
				primaryProvider = strings.ToLower(pcred.Provider)
			}
			if primaryProvider != "" && primaryProvider != "openai" && primaryProvider != "typesafe" && primaryProvider != "openrouter" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{
					"error": fmt.Sprintf("kind \"decision\" requires the primary credential's provider to be %q, %q or %q (got %q)", "openai", "typesafe", "openrouter", primaryProvider),
				})
				return
			}
			// D5
			if len(updatedModel.FallbackChain) != 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "kind \"decision\" does not support fallback_chain"})
				return
			}
			// D6
			if updatedModel.SecondaryUpstreamModel != "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "kind \"decision\" does not support secondary_upstream_model"})
				return
			}
			// D7
			if updatedModel.PeakHourEnabled {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "kind \"decision\" does not support peak_hour_enabled"})
				return
			}
			// D8
			if updatedModel.ReleaseStreamChunkDeadline != 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]string{"error": "kind \"decision\" does not support release_stream_chunk_deadline (decision responses are not streamed)"})
				return
			}
			// (Former D9 exclusion flag — retired
			// with the ultimate model subsystem; no gate remains.)
		}

		// Keep the same ID
		updatedModel.ID = id

		// Convert to models.ModelConfig and update. Positions are
		// already stamped by validateCredentials above.
		modelConfig := models.ModelConfig{
			ID:                         updatedModel.ID,
			Name:                       updatedModel.Name,
			Enabled:                    updatedModel.Enabled,
			FallbackChain:              updatedModel.FallbackChain,
			TruncateParams:             updatedModel.TruncateParams,
			Kind:                       updatedModel.Kind,
			Internal:                   updatedModel.Internal,
			Credentials:                updatedModel.Credentials,
			InternalBaseURL:            updatedModel.InternalBaseURL,
			InternalModel:              updatedModel.InternalModel,
			ReleaseStreamChunkDeadline: updatedModel.ReleaseStreamChunkDeadline,
			PeakHourEnabled:            updatedModel.PeakHourEnabled,
			PeakHourStart:              updatedModel.PeakHourStart,
			PeakHourEnd:                updatedModel.PeakHourEnd,
			PeakHourTimezone:           updatedModel.PeakHourTimezone,
			PeakHourModel:              updatedModel.PeakHourModel,
			SecondaryUpstreamModel:     updatedModel.SecondaryUpstreamModel,
			APIType:                    updatedModel.APIType,
			Members:                    updatedModel.Members,
			ShadowModelID:              updatedModel.ShadowModelID,
		}

		if err := s.modelsConfig.UpdateModel(id, modelConfig); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Persist changes to disk
		if err := s.modelsConfig.Save(); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(updatedModel)

	case http.MethodDelete:
		if err := s.modelsConfig.RemoveModel(id); err != nil {
			// Council note #1 [P2 if TRIVIAL, else P4 — do it]: an
			// Am27 "in-use" deletion (a model referenced by a
			// group) is semantically a CONFLICT, not a not-found.
			// Map the distinguishing substring to 409 Conflict; the
			// ErrModelNotFound path keeps 404; everything else is
			// 500.
			w.Header().Set("Content-Type", "application/json")
			status := http.StatusInternalServerError
			switch {
			case errors.Is(err, models.ErrModelNotFound):
				status = http.StatusNotFound
			case strings.Contains(err.Error(), "is a member of group"):
				status = http.StatusConflict
			}
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Persist changes to disk
		if err := s.modelsConfig.Save(); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		w.WriteHeader(http.StatusNoContent)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// ModelCopyRequest is the body of POST /fe/api/models/{id}/copy.
//
// The body carries ONLY the new id: every other attribute of the copy
// is derived from the source row by models.BuildModelCopy (see
// pkg/models/copy.go) — the copy route cannot be used to smuggle a
// different model shape through.
type ModelCopyRequest struct {
	NewID string `json:"new_id"`
}

// handleModelCopy serves POST /fe/api/models/{id}/copy — clones an
// existing model row under a NEW id.
//
// Semantics (pkg/models/copy.go owns the fidelity contract):
//
//   - the copy is DORMANT (enabled=false): it is not auto-selected and
//     appears in no /v1/models listing, race chain or pool; a client
//     that names its id explicitly is still served;
//   - the copy SHARES the source's credential ROWS (refs only — no
//     secret is duplicated, the credentials table is never written);
//   - the copy is STANDALONE: group membership lives on the group
//     row, so the copy is in no group and this route never writes a
//     group row;
//   - a group source is refused (400) — a group's identity IS its
//     membership.
//
// Error envelope: the model-API dialect — flat {"error":"<string>"}.
// Status vocabulary: 201 created / 400 validation + duplicate /
// 404 missing source / 500 store error.
func (s *Server) handleModelCopy(w http.ResponseWriter, r *http.Request, sourceID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Limit request body to 64KB to prevent memory exhaustion attacks
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

	var req ModelCopyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	// Resolve the SOURCE row by ROW IDENTITY (direct id) — NOT via the
	// claims-first GetModel: a source whose id is claimed by an ENABLED
	// group resolves to the GROUP row there, and copying that row
	// would duplicate a group's membership. The copy is a row-identity
	// operation, so the true row is the source.
	src := s.resolveModelRowByID(sourceID)
	if src == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{"error": "model not found"})
		return
	}

	// Build the copy fully in memory. Every validation below happens
	// BEFORE the single write, so a failed copy leaves NOTHING behind.
	copyModel, err := models.BuildModelCopy(src, req.NewID)
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, models.ErrCopyEmptyNewID),
			errors.Is(err, models.ErrCopyInvalidNewID),
			errors.Is(err, models.ErrCopySameID),
			errors.Is(err, models.ErrCopyGroupNotCopyable):
			status = http.StatusBadRequest
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	// Duplicate guard (defense in depth: route pre-check (first guard) →
	// store in-lock duplicate SELECT → ErrDuplicateModelID (second guard)
	// at pkg/store/database/store.go:1608-1614 → JSON-backend twin →
	// cache-layer delegation). The underlying store query is an UPSERT
	// (PostgreSQL "ON CONFLICT (id) DO UPDATE" —
	// pkg/store/database/querybuilder.go:99; SQLite "INSERT OR REPLACE" —
	// :122) that would silently overwrite an existing row without the
	// duplicate guards. Pre-check here as the first line of defense so a
	// copy can never clobber a live row.
	if s.resolveModelRowByID(copyModel.ID) != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": models.ErrDuplicateModelID.Error()})
		return
	}

	// Claims guard: if the proposed new id is claimed by an enabled
	// group via shadow_model_id, claims-first GetModel would resolve to
	// that group row forever, rendering the copy invisible.
	if claimed := s.modelsConfig.GetModel(copyModel.ID); claimed != nil && claimed.ID != copyModel.ID {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "model ID is claimed by an enabled group"})
		return
	}

	// Credential parity with the create path: the copy carries the
	// source's credential REFS, so they are validated (and position-
	// stamped) exactly like a fresh create payload.
	if credErrs := validateCredentials(copyModel.Credentials, copyModel.Internal, s.modelsConfig.GetCredentials(), s.modelsConfig.GetCredentialGroups(), copyModel.Kind); len(credErrs) > 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{
			"error": "invalid credentials: " + strings.Join(credErrs, "; "),
		})
		return
	}

	// Every write is stamped internal=true by the store (remove-
	// external-upstream P1, pkg/store/database/store.go:1596) and an
	// internal row must carry at least one credential ref. A legacy
	// EXTERNAL source (no credentials) therefore cannot be written
	// as a copy — refuse it here with a 400 instead of letting the
	// store fail with a 500.
	//
	// Ruling deviation note: the specification ruling lists `internal`
	// among the copied-verbatim fields and lists no such refusal.
	// However, because AddModel force-stamps internal=true regardless of
	// the source's internal setting and requires >=1 credential for any
	// internal row, a zero-credential copy could only ever surface as a
	// 500 store validation error. Refusing it with 400 here is the honest
	// outcome.
	if len(copyModel.Credentials) == 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "source model has no credentials and cannot be copied"})
		return
	}

	// Stamp internal=true: the store/cache persist internal=true on write
	// (pkg/store/database/store.go:1596, pkg/modelscache/models.go:808); the
	// response DTO must tell the truth about the stored row.
	copyModel.Internal = true

	// dual-wire upstream / D7c — the SAVE-TIME responses-wire gate
	// (COPY leg; identical rules to POST/PUT — one helper, four
	// sites). The copy carries the SOURCE's credential REFS, so the
	// gate resolves the SOURCE's own credential: a copy of a
	// minimax+responses row is refused (400) exactly as the source row
	// would be, and a copy of a responses row on a wire-capable provider
	// is created with its api_type carried verbatim (pkg/models/copy.go).
	if err := s.gateAPITypeResponsesWire(copyModel.ID, copyModel.APIType, copyModel.Credentials); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	// Single write — the same AddModel + Save path the create route
	// uses (handleModels POST). Every AddModel error is mapped to 400
	// (mirroring server.go:1269-1274); 500 remains only for Save failure.
	if err := s.modelsConfig.AddModel(*copyModel); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	// Persist changes to disk
	if err := s.modelsConfig.Save(); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(modelConfigToDTO(copyModel))
}

// resolveModelRowByID resolves a model row by DIRECT id (row
// identity), bypassing the claims-first redirect that GetModel applies
// (pkg/store/database/store.go:1052-1065 — an id claimed by an
// ENABLED group resolves to the GROUP row).
//
// GetModel is tried first (the cheap path); when it answers with a
// different row (the claim redirect) the exact-id scan over the
// model snapshot takes over. Returns nil when no row carries that id.
func (s *Server) resolveModelRowByID(id string) *models.ModelConfig {
	if m := s.modelsConfig.GetModel(id); m != nil && m.ID == id {
		return m
	}
	rows := s.modelsConfig.GetModels()
	for i := range rows {
		if rows[i].ID == id {
			row := rows[i]
			return &row
		}
	}
	return nil
}

// modelConfigToDTO maps a model row onto the wire DTO exposed by the
// model CRUD handlers. The GET listing uses the same mapping so the
// two surfaces cannot drift when the DTO grows a field.
func modelConfigToDTO(mc *models.ModelConfig) Model {
	return Model{
		ID:                         mc.ID,
		Name:                       mc.Name,
		Enabled:                    mc.Enabled,
		FallbackChain:              mc.FallbackChain,
		TruncateParams:             mc.TruncateParams,
		Kind:                       mc.Kind,
		Internal:                   mc.Internal,
		Credentials:                mc.Credentials,
		InternalBaseURL:            mc.InternalBaseURL,
		InternalModel:              mc.InternalModel,
		ReleaseStreamChunkDeadline: mc.ReleaseStreamChunkDeadline,
		PeakHourEnabled:            mc.PeakHourEnabled,
		PeakHourStart:              mc.PeakHourStart,
		PeakHourEnd:                mc.PeakHourEnd,
		PeakHourTimezone:           mc.PeakHourTimezone,
		PeakHourModel:              mc.PeakHourModel,
		SecondaryUpstreamModel:     mc.SecondaryUpstreamModel,
		APIType:                    mc.APIType, // RAW stored value — the admin GET does not normalize
		Members:                    mc.Members,
		ShadowModelID:              mc.ShadowModelID,
	}
}

// apiTypeResponsesAdvisoryProviders lists the provider identities the
// provider FACTORY refuses at CONSTRUCTION (providers.NewProvider's
// not-implemented arms) when a responses binding is requested.
//
// ADVISORY ONLY: the save-time gate does NOT hard-refuse them (leader
// decision: no hard refusal on unproven absence) — a row bound to one
// of these is accepted and earns a server-log WARN whose text states the
// row WILL be refused at request-time construction.
//
// The minimax family is NOT listed: it is refused at the responses WRAP
// step (providers.ResponsesWireSupported — the exported single source
// of truth) and is HARD-refused at save by gateAPITypeResponsesWire, so
// the refusal fact comes from the factory, not from a second list. A
// hard-coded list would need an edit on every config-only provider
// addition and would block the primary follow-up, hence the narrow
// advisory set.
var apiTypeResponsesAdvisoryProviders = map[string]bool{
	"9router":   true,
	"anthropic": true,
	"gemini":    true,
	"typesafe":  true,
}

// warnAPITypeIncompatibleProvider emits a SERVER-LOG WARN (no
// client-visible behaviour) when api_type=responses is bound to a
// provider identity the factory refuses at construction.
//
// The WARN text states the row WILL be refused at request-time
// construction — for these identities the refusal is a FACT (the factory
// refuses them), not a "may fail" guess.
//
// provider is the RESOLVED, lowercased provider identity and reason
// names the refusal; the caller (gateAPITypeResponsesWire) owns the
// resolution, so the gate and the warning can never disagree about
// which credential was consulted.
func (s *Server) warnAPITypeIncompatibleProvider(modelID, provider, reason string) {
	log.Printf("[WARN] [models] model %s: api_type=responses is configured with provider %q, %s — the row WILL be refused at request-time construction (accepted as configured; no provider allowlist is enforced)",
		modelID, provider, reason)
}

// gateAPITypeResponsesWire is the SAVE-TIME responses-wire gate
// (dual-wire upstream, D7c). ONE helper, FOUR call sites: POST
// /fe/api/models, PUT /fe/api/models/{id}, the COPY route
// (handleModelCopy) and the dry-run validate endpoint
// (handleValidateModel). The rules are IDENTICAL at every site:
//
//   - PRECONDITION — the gate is consulted ONLY when the row's api_type
//     is "responses". A chat_completions row (or an absent api_type) is
//     never gated and never warned about: the minimax family is
//     perfectly serviceable on the chat wire.
//   - The provider identity is resolved the way the existing
//     model→credential gates resolve it (flatPrimaryCredential: the
//     first FLATTENED ref, so a credential-GROUP primary resolves to the
//     group's first member — the group's provider). An UNRESOLVABLE
//     credential (no credential, a dangling ref, an empty group) ⇒ the
//     gate is SKIPPED ENTIRELY — never a panic, never a 400 (the
//     request path resolves the provider per attempt anyway).
//   - On a RESOLVED credential a minimax-family provider (compared
//     LOWERCASED) is HARD-REFUSED: the provider factory refuses that
//     family at the responses wrap step, so the row could never serve.
//     The refusal wording is the FACTORY's own (responsesWireRefusalError
//     calls the factory — no second phrasing can drift from the
//     request-time refusal).
//   - The four construction-refused identities (9router / anthropic /
//     gemini / typesafe) and an UNKNOWN provider-type string stay
//     ADVISORY: accepted, with a server-log WARN, never a 400.
//
// Returns nil when the row may be saved; a non-nil error is the 400
// body (the model-API dialect: {"error": "<string>"}).
func (s *Server) gateAPITypeResponsesWire(modelID, apiType string, refs []models.CredentialRef) error {
	if apiType != models.APITypeResponses {
		return nil
	}
	pcred := s.flatPrimaryCredential(modelID, refs)
	if pcred == nil {
		return nil
	}
	provider := strings.ToLower(pcred.Provider)
	if !providers.ResponsesWireSupported(provider) {
		return responsesWireRefusalError(provider)
	}
	switch {
	case apiTypeResponsesAdvisoryProviders[provider]:
		s.warnAPITypeIncompatibleProvider(modelID, provider, "whose provider base cannot be constructed")
	case !providers.IsProviderSupported(provider):
		s.warnAPITypeIncompatibleProvider(modelID, provider, "which is not a known provider identity")
	}
	return nil
}

// responsesWireRefusalError returns the FACTORY's own refusal error for
// a provider type that cannot carry the responses wire.
//
// The factory is CALLED (the wording is not re-phrased here) so the
// save-time refusal can never drift from the request-time refusal:
// providers.NewProviderWithAPIType refuses the minimax family at the
// responses wrap step with `provider %q does not support api_type %q`.
//
// The provider type is lowercased before the call: the gate compares
// case-insensitively (the ResponsesWireSupported precedent), so a
// case-variant must produce the SAME refusal wording as the canonical
// spelling. The credential's api key and base URL are NOT passed — the
// refusal wording depends on neither, and no secret is touched.
func responsesWireRefusalError(providerType string) error {
	if _, err := providers.NewProviderWithAPIType(providerType, "", "", models.APITypeResponses); err != nil {
		return err
	}
	// Unreachable — the factory refuses every provider the predicate
	// refuses. The fallback keeps the gate total and still carries the
	// factory's own phrasing.
	return fmt.Errorf("provider %q does not support api_type %q", providerType, models.APITypeResponses)
}

// handleValidateModel handles POST /fe/api/models/validate
func (s *Server) handleValidateModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Limit request body to 64KB to prevent memory exhaustion attacks
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

	var model Model
	if err := json.NewDecoder(r.Body).Decode(&model); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}

	// Validate model name
	if model.Name == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": "model name is required"})
		return
	}

	// Validate fallback chain - check that all models in the chain exist
	modelConfigs := s.modelsConfig.GetModels()

	existingModels := make(map[string]bool)
	for _, m := range modelConfigs {
		existingModels[m.Name] = true
	}

	// Add the current model being validated to the check
	existingModels[model.Name] = true

	var validationErrors []string
	for _, fallback := range model.FallbackChain {
		if !existingModels[fallback] {
			validationErrors = append(validationErrors, fmt.Sprintf("fallback model '%s' not found", fallback))
		}
	}

	// Phase 4 multi-credential validation. Same rules as POST/PUT
	// (see validateCredentials above). The validator does NOT stamp
	// positions on this path — the validate endpoint is dry-run and
	// the caller's payload is read-only.
	if credErrs := validateCredentials(model.Credentials, model.Internal, s.modelsConfig.GetCredentials(), s.modelsConfig.GetCredentialGroups(), model.Kind); len(credErrs) > 0 {
		validationErrors = append(validationErrors, credErrs...)
	}

	// dual-wire upstream / D7c — the SAVE-TIME responses-wire gate
	// (dry-run leg; identical rules to POST/PUT/COPY — one helper, four
	// sites). This surface gated NOTHING before; it now reports the same
	// refusal the write surfaces return, so the operator sees the
	// refusal BEFORE the save. The endpoint's own dialect answers
	// {"valid": false, "errors": [...]}, so the gate's message (the
	// FACTORY's own wording — identical to the write surfaces' 400 body)
	// joins the error list instead of replacing the shape.
	if err := s.gateAPITypeResponsesWire(model.ID, model.APIType, model.Credentials); err != nil {
		validationErrors = append(validationErrors, err.Error())
	}

	w.Header().Set("Content-Type", "application/json")
	if len(validationErrors) > 0 {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"valid":  false,
			"errors": validationErrors,
		})
		return
	}

	json.NewEncoder(w).Encode(map[string]interface{}{
		"valid": true,
	})
}

// TestModelRequest represents the request body for testing a model
type TestModelRequest struct {
	CredentialID    string `json:"credential_id,omitempty"` // Credential to use
	APIKey          string `json:"api_key,omitempty"`       // API key override (optional)
	InternalBaseURL string `json:"internal_base_url"`       // Base URL override (optional)
	InternalModel   string `json:"internal_model"`          // Provider's model name to test
}

// TestModelResponse represents the response for testing a model
type TestModelResponse struct {
	Success  bool   `json:"success"`
	Response string `json:"response,omitempty"`
	Model    string `json:"model,omitempty"`
	Error    string `json:"error,omitempty"`
}

// handleTestModel handles POST /fe/api/models/test
func (s *Server) handleTestModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Limit request body to 64KB to prevent memory exhaustion attacks
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

	var req TestModelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(TestModelResponse{
			Success: false,
			Error:   fmt.Sprintf("Invalid JSON: %v", err),
		})
		return
	}

	var apiKey, provider, baseURL string

	// If credential_id is provided, look up the credential
	if req.CredentialID != "" {
		cred := s.modelsConfig.GetCredential(req.CredentialID)
		if cred == nil {
			// A-11 (credential-groups / T-28b): the posted id may be a
			// CREDENTIAL GROUP id — expand it to the FIRST flattened
			// member and test THAT member. Without this expansion the
			// frontend's Test button on a group-referencing model
			// dead-ends with "Credential not found: <group id>" (a
			// 400, not a 404).
			if memberID := s.firstFlattenedGroupMember(req.CredentialID); memberID != "" {
				cred = s.modelsConfig.GetCredential(memberID)
			}
		}
		if cred == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(TestModelResponse{
				Success: false,
				Error:   fmt.Sprintf("Credential not found: %s", req.CredentialID),
			})
			return
		}
		apiKey = cred.APIKey
		provider = cred.Provider
		baseURL = cred.BaseURL
	}

	// Use request values as overrides
	if req.InternalBaseURL != "" {
		baseURL = req.InternalBaseURL
	}
	if req.APIKey != "" {
		apiKey = req.APIKey
	}

	// Validate required fields
	if provider == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(TestModelResponse{
			Success: false,
			Error:   "credential_id is required (provider is determined from credential)",
		})
		return
	}

	if apiKey == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(TestModelResponse{
			Success: false,
			Error:   "credential has no API key (decryption may have failed - try re-saving the credential)",
		})
		return
	}

	if req.InternalModel == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(TestModelResponse{
			Success: false,
			Error:   "internal_model is required",
		})
		return
	}

	// Create provider using the factory
	providerClient, err := providers.NewProvider(provider, apiKey, baseURL)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(TestModelResponse{
			Success: false,
			Error:   fmt.Sprintf("Failed to create provider: %v", err),
		})
		return
	}

	// opencode-go attribution (opencode-go commission): the synthetic
	// test request has no conversation anchor, so it derives from the
	// degenerate seed (stable per (model, credential) across test
	// clicks). Kind-checked no-op for every other provider — without
	// this, the Go gateway 400s (MissingSessionID) and the operator
	// cannot validate an opencode-go credential from the UI.
	providers.AttachOpenCodeGoAttribution(providerClient, "", req.InternalModel, req.CredentialID)

	// Create a minimal chat completion request with "hi" message
	model := req.InternalModel
	if model == "" {
		model = "gpt-4o" // default model
	}

	chatReq := &providers.ChatCompletionRequest{
		Model: model,
		Messages: []providers.ChatMessage{
			{
				Role:    "user",
				Content: "hi",
			},
		},
	}

	// Send the request
	resp, err := providerClient.ChatCompletion(r.Context(), chatReq)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(TestModelResponse{
			Success: false,
			Error:   fmt.Sprintf("Request failed: %v", err),
		})
		return
	}

	// Extract response content
	var responseText string
	if len(resp.Choices) > 0 && resp.Choices[0].Message != nil {
		// Content can be string or array
		switch c := resp.Choices[0].Message.Content.(type) {
		case string:
			responseText = c
		case []interface{}:
			// Flatten array content to string
			var sb strings.Builder
			for _, part := range c {
				if partMap, ok := part.(map[string]interface{}); ok {
					if text, ok := partMap["text"].(string); ok {
						sb.WriteString(text)
					}
				}
			}
			responseText = sb.String()
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(TestModelResponse{
		Success:  true,
		Response: responseText,
		Model:    resp.Model,
	})
}

// ─────────────────────────────────────────────────────────────────────────────
// Token Management Handlers
// ─────────────────────────────────────────────────────────────────────────────

// TokenResponse represents a token in API responses (without sensitive data).
//
// The two grant axes are *[]string pointers that the handlers ALWAYS
// populate (never leave nil), so an ABSENT axis serialises as JSON `null`
// rather than disappearing from the payload (plan §2.8 PD-15): the FE
// round-trips `null` ≡ ABSENT and must be able to distinguish it from
// `[]` ≡ PRESENT-and-empty.
type TokenResponse struct {
	ID                   string    `json:"id"`
	Name                 string    `json:"name"`
	ExpiresAt            *string   `json:"expires_at,omitempty"`
	CreatedAt            string    `json:"created_at"`
	CreatedBy            string    `json:"created_by"`
	AllowedModels        *[]string `json:"allowed_models,omitempty"` // nil = ABSENT; [] = PRESENT-empty (grants nothing)
	AllowedGroups        *[]string `json:"allowed_groups,omitempty"` // same tri-state, GROUP axis
	AllowedModelsInvalid bool      `json:"allowed_models_invalid"`   // fail-closed: unreadable model axis => DENY-ALL
	AllowedGroupsInvalid bool      `json:"allowed_groups_invalid"`   // fail-closed: unreadable group axis => DENY-ALL
}

// CreateTokenRequest represents the request body for creating a token.
//
// nil / omitted => that axis is ABSENT (storage NULL).
// [] => that axis is PRESENT-and-empty (grants NOTHING on that axis).
// ids => PRESENT (plan §2.8 — the frozen wire contract).
type CreateTokenRequest struct {
	Name          string    `json:"name"`
	ExpiresAt     *string   `json:"expires_at,omitempty"`     // ISO 8601 format, optional
	AllowedModels *[]string `json:"allowed_models,omitempty"` // nil = ABSENT; [] = PRESENT-empty
	AllowedGroups *[]string `json:"allowed_groups,omitempty"` // nil = ABSENT; [] = PRESENT-empty
}

// CreateTokenResponse includes the plaintext token (shown only once)
type CreateTokenResponse struct {
	TokenResponse
	Token string `json:"token"` // Plaintext token - show only once!
}

// handleTokens handles GET (list) and POST (create) for tokens
func (s *Server) handleTokens(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	switch r.Method {
	case http.MethodGet:
		s.listTokens(ctx, w, r)
	case http.MethodPost:
		s.createToken(ctx, w, r)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleTokenDetail handles DELETE and PATCH for a specific token
func (s *Server) handleTokenDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := strings.TrimPrefix(r.URL.Path, "/fe/api/tokens/")
	if id == "" {
		http.Error(w, "Token ID required", http.StatusBadRequest)
		return
	}

	if s.tokenStore == nil {
		http.Error(w, "Token store not configured", http.StatusInternalServerError)
		return
	}

	switch r.Method {
	case http.MethodDelete:
		err := s.tokenStore.DeleteToken(ctx, id)
		if err != nil {
			if err == auth.ErrTokenNotFound {
				http.Error(w, "Token not found", http.StatusNotFound)
				return
			}
			http.Error(w, fmt.Sprintf("Failed to delete token: %v", err), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)

	case http.MethodPatch:
		s.updateTokenPermission(ctx, w, r, id)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// UpdateTokenPermissionRequest represents the request body for updating token permission.
//
// Per axis (plan §2.8):
//
//	nil / omitted => KEEP EXISTING (the column is not written at all — see
//	                 the column-skip merge note on updateTokenPermission)
//	[]            => REPLACE WITH EMPTY (grants nothing; never NULL)
//	ids           => replace
type UpdateTokenPermissionRequest struct {
	AllowedModels *[]string `json:"allowed_models,omitempty"` // nil = keep; [] = explicit-empty
	AllowedGroups *[]string `json:"allowed_groups,omitempty"` // nil = keep; [] = explicit-empty
}

// updateTokenPermission handles PATCH /fe/api/tokens/{id}
func (s *Server) updateTokenPermission(ctx context.Context, w http.ResponseWriter, r *http.Request, id string) {
	// Limit request body to 64KB to prevent memory exhaustion attacks
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

	var req UpdateTokenPermissionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON body", http.StatusBadRequest)
		return
	}

	// 404 FIRST (unchanged error precedence). The stored token is NOT read
	// into the merge: an omitted axis is not merged into a value here at all —
	// it is left nil so the store skips that column (the fail-closed
	// preservation rule; see the merge note below).
	if _, err := s.tokenStore.GetTokenByID(ctx, id); err != nil {
		if err == auth.ErrTokenNotFound {
			http.Error(w, "Token not found", http.StatusNotFound)
			return
		}
		http.Error(w, fmt.Sprintf("Failed to get token: %v", err), http.StatusInternalServerError)
		return
	}

	// Merge per axis (TWO-state wire, Ruling 2 / Q13(a)):
	//   key omitted OR present-with-explicit-null (both decode to a nil
	//   *[]string in Go) => Set:false => the store OMITS that SQL column, so
	//   whatever bytes are stored survive — including the bytes of an
	//   unreadable (DENY-ALL) axis, which must NEVER be healed to NULL by a
	//   merge that says nothing about it (plan §6.1 PD-3, ADR §4.2/§7, D10).
	//   []  (non-nil, empty) => Set:true with an empty value => writes '[]'
	//   ids => Set:true with the ids => replaces the array.
	//
	// Wildcard promotion on edit is INTENTIONALLY INEXPRESSIBLE: there is no
	// wire state that resets an axis to ABSENT — only creation can do that.
	perm := auth.OptionalTokenPermission{}
	if req.AllowedModels != nil {
		v := *req.AllowedModels
		perm.AllowedModels = auth.OptionalAllowlist{Set: true, Values: &v}
	}
	if req.AllowedGroups != nil {
		v := *req.AllowedGroups
		perm.AllowedGroups = auth.OptionalAllowlist{Set: true, Values: &v}
	}

	// VALIDATE THE INBOUND SET ONLY (plan §6.3 anti-wedge rule): an id that is
	// merely being KEPT (its axis is omitted / explicit-null) is never
	// re-checked, so a token pointing at a since-deleted model stays editable.
	if msg := s.validateTokenGrants(ctx, perm); msg != "" {
		writeJSONError(w, http.StatusBadRequest, msg)
		return
	}

	err := s.tokenStore.UpdateTokenPermission(ctx, id, perm)
	if err != nil {
		if err == auth.ErrTokenNotFound {
			http.Error(w, "Token not found", http.StatusNotFound)
			return
		}
		http.Error(w, fmt.Sprintf("Failed to update token permission: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]bool{"success": true})
}

func (s *Server) listTokens(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	if s.tokenStore == nil {
		// Return empty list if token store not configured
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode([]TokenResponse{})
		return
	}

	tokens, err := s.tokenStore.ListTokens(ctx)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to list tokens: %v", err), http.StatusInternalServerError)
		return
	}

	response := make([]TokenResponse, len(tokens))
	for i := range tokens {
		t := &tokens[i]
		response[i] = TokenResponse{
			ID:                   t.ID,
			Name:                 t.Name,
			CreatedAt:            t.CreatedAt.Format(time.RFC3339),
			CreatedBy:            t.CreatedBy,
			AllowedModels:        &t.AllowedModels,
			AllowedGroups:        &t.AllowedGroups,
			AllowedModelsInvalid: t.ModelsInvalid,
			AllowedGroupsInvalid: t.GroupsInvalid,
		}
		if t.ExpiresAt != nil {
			iso := t.ExpiresAt.Format(time.RFC3339)
			response[i].ExpiresAt = &iso
		}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (s *Server) createToken(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	if s.tokenStore == nil {
		http.Error(w, "Token store not configured", http.StatusInternalServerError)
		return
	}

	var req CreateTokenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "Invalid JSON body", http.StatusBadRequest)
		return
	}

	if req.Name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}

	// Parse optional expiry
	var expiresAt *time.Time
	if req.ExpiresAt != nil && *req.ExpiresAt != "" {
		t, err := time.Parse(time.RFC3339, *req.ExpiresAt)
		if err != nil {
			http.Error(w, "Invalid expires_at format (use ISO 8601)", http.StatusBadRequest)
			return
		}
		expiresAt = &t
	}

	// Get creator from request (could be from OAuth header in production)
	createdBy := "api"
	if user := r.Header.Get("X-User"); user != "" {
		createdBy = user
	}

	// Both axes keep the tri-state: nil = ABSENT (NULL), [] = PRESENT-empty
	// ('[]'), ids = PRESENT. Copying through the pointer's value preserves
	// nil-vs-empty exactly.
	var allowedModels, allowedGroups []string
	if req.AllowedModels != nil {
		allowedModels = *req.AllowedModels
	}
	if req.AllowedGroups != nil {
		allowedGroups = *req.AllowedGroups
	}
	// CREATE is a full write: both axes are Set, so both columns are written.
	// FullPermission keeps the value tri-state intact (nil => NULL/ABSENT,
	// [] => '[]'/PRESENT-empty, ids => array).
	perm := auth.FullPermission(allowedModels, allowedGroups)

	// VALIDATE the inbound grant axes (plan §6.3 / PD-8). On POST every axis
	// supplied is inbound, so both are checked; an omitted axis is nil and is
	// skipped by the helper.
	if msg := s.validateTokenGrants(ctx, perm); msg != "" {
		writeJSONError(w, http.StatusBadRequest, msg)
		return
	}

	plaintext, token, err := s.tokenStore.CreateToken(ctx, req.Name, expiresAt, createdBy, perm)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to create token: %v", err), http.StatusInternalServerError)
		return
	}

	response := CreateTokenResponse{
		TokenResponse: TokenResponse{
			ID:                   token.ID,
			Name:                 token.Name,
			CreatedAt:            token.CreatedAt.Format(time.RFC3339),
			CreatedBy:            token.CreatedBy,
			AllowedModels:        &token.AllowedModels,
			AllowedGroups:        &token.AllowedGroups,
			AllowedModelsInvalid: token.ModelsInvalid,
			AllowedGroupsInvalid: token.GroupsInvalid,
		},
		Token: plaintext, // Show once!
	}
	if token.ExpiresAt != nil {
		iso := token.ExpiresAt.Format(time.RFC3339)
		response.TokenResponse.ExpiresAt = &iso
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(response)
}

// tokenGrantModelGetter is the claim-BLIND row lookup used for token-grant
// validation (structural assertion precedent: pkg/proxy's directModelGetter,
// pkg/proxy/handler_groups.go:552-589).
//
// Validation MUST be claim-blind: a group id that is also claimed by another
// row would be redirected by the claims-aware GetModel, and the operator
// would be told "not a group" about the very row they named.
type tokenGrantModelGetter interface {
	GetModelNative(modelID string) *models.ModelConfig
}

// tokenGrantRow resolves a model row for grant validation, preferring the
// claim-blind GetModelNative when the backend implements it and falling back
// to the claims-aware GetModel (the JSON twin has no native lookup).
func (s *Server) tokenGrantRow(id string) *models.ModelConfig {
	if s.modelsConfig == nil {
		return nil
	}
	if ng, ok := s.modelsConfig.(tokenGrantModelGetter); ok {
		if row := ng.GetModelNative(id); row != nil {
			return row
		}
	}
	// FALLBACK (claim-aware GetModel): accept the row ONLY when it IS the
	// requested id. A stale claim (a row's ShadowModelID naming a deleted
	// row) makes GetModel redirect to a different id; treating that redirect
	// as "exists" would let validation accept a nonexistent group id. The
	// runtime resolver is claims-first and would 403 anyway — this is an
	// admin-side validation-integrity gap.
	row := s.modelsConfig.GetModel(id)
	if row == nil || row.ID != id {
		return nil
	}
	return row
}

// validateTokenGrants checks the INBOUND grant axes of a token write
// (plan §6.3 / PD-8). It returns "" when the request is acceptable, or the
// message for the bare {"error": "..."} envelope.
//
// Rules:
//   - allowed_groups: every id must EXIST and be kind='group'. A model id
//     (chat / decision / image-gen) is a 400 here — it belongs in
//     allowed_models, where reach semantics differ (I7: a group id there
//     grants the target only, never its members).
//   - allowed_models: every id must EXIST (any kind — a group id is legal and
//     means a target-only grant, plan §2.4).
//
// ONLY the SET (inbound) axes are validated. A Set:false axis means "keep"
// (PATCH) or "not supplied" (POST) — re-checking a KEPT id would wedge the
// operator out of editing a token whose model was deleted (anti-wedge, R1.9).
//
// ctx is accepted for signature stability with the plan's stated shape, so a
// future DB-backed existence check must not need a signature change at every
// call site. It is NOT threaded into the lookup today, and the lookup is NOT
// guaranteed non-blocking: only the cache-layer HIT path is in-memory. A
// miss falls through to a strict DB fill, and with CACHE_LAYER_ENABLED=OFF
// the lookup IS the raw manager's GetModel (pkg/store/database/store.go) —
// a live SELECT under the models manager's writer-preferring RLock, with NO
// deadline. Threading ctx into that read is a behavior change and is out of
// scope here.
func (s *Server) validateTokenGrants(ctx context.Context, perm auth.OptionalTokenPermission) string {
	// No model backend bound (unit-test servers): nothing to validate
	// against. Reads stay lenient and the resolver is authoritative at
	// request time, so an unresolvable id grants nothing either way.
	if s.modelsConfig == nil {
		return ""
	}
	if perm.AllowedGroups.IsSet() {
		for _, id := range perm.AllowedGroups.Value() {
			row := s.tokenGrantRow(id)
			if row == nil {
				return fmt.Sprintf("allowed_groups: unknown model id %q (a group grant must name an existing model row)", id)
			}
			if !row.IsGroup() {
				return fmt.Sprintf("allowed_groups: id %q is not a group (kind=%q) — model ids belong in allowed_models", id, row.Kind)
			}
		}
	}
	if perm.AllowedModels.IsSet() {
		for _, id := range perm.AllowedModels.Value() {
			if s.tokenGrantRow(id) == nil {
				return fmt.Sprintf("allowed_models: unknown model id %q", id)
			}
		}
	}
	return ""
}

// maskAPIKey masks the API key for display, showing first 8 chars + "***"
// if the key is longer than 8 characters, otherwise just "***"
func maskAPIKey(apiKey string) string {
	if len(apiKey) > 8 {
		return apiKey[:8] + "***"
	}
	return "***"
}

// handleCredentials handles GET and POST /fe/api/credentials
func (s *Server) handleCredentials(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		credConfigs := s.modelsConfig.GetCredentials()
		credentials := make([]Credential, len(credConfigs))
		for i, cc := range credConfigs {
			credentials[i] = Credential{
				ID:       cc.ID,
				Provider: cc.Provider,
				APIKey:   maskAPIKey(cc.APIKey),
				BaseURL:  cc.BaseURL,
			}
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(credentials)

	case http.MethodPost:
		// Limit request body to 64KB to prevent memory exhaustion attacks
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

		var newCred Credential
		if err := json.NewDecoder(r.Body).Decode(&newCred); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Validate credential
		if newCred.ID == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "credential id is required"})
			return
		}
		if newCred.Provider == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "provider is required"})
			return
		}
		if newCred.APIKey == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "api_key is required"})
			return
		}

		// Convert to models.CredentialConfig
		credConfig := models.CredentialConfig{
			ID:       newCred.ID,
			Provider: newCred.Provider,
			APIKey:   newCred.APIKey,
			BaseURL:  newCred.BaseURL,
		}

		if err := s.modelsConfig.AddCredential(credConfig); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Persist changes to disk
		if err := s.modelsConfig.Save(); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Return with masked API key
		response := Credential{
			ID:       newCred.ID,
			Provider: newCred.Provider,
			APIKey:   maskAPIKey(newCred.APIKey),
			BaseURL:  newCred.BaseURL,
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(response)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleCredentialDetail handles GET, PUT, and DELETE /fe/api/credentials/{id}
func (s *Server) handleCredentialDetail(w http.ResponseWriter, r *http.Request) {
	// /fe/api/credentials/{id}
	id := r.URL.Path[len("/fe/api/credentials/"):]
	if id == "" {
		http.Error(w, "Missing ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		cred := s.modelsConfig.GetCredential(id)
		if cred == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": "credential not found"})
			return
		}

		credential := Credential{
			ID:       cred.ID,
			Provider: cred.Provider,
			APIKey:   maskAPIKey(cred.APIKey),
			BaseURL:  cred.BaseURL,
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(credential)

	case http.MethodPut:
		// Limit request body to 64KB to prevent memory exhaustion attacks
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

		var updatedCred Credential
		if err := json.NewDecoder(r.Body).Decode(&updatedCred); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Validate credential
		if updatedCred.Provider == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "provider is required"})
			return
		}

		// Keep the same ID
		updatedCred.ID = id

		// If api_key is empty, preserve the existing one
		if updatedCred.APIKey == "" {
			existingCred := s.modelsConfig.GetCredential(id)
			if existingCred == nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(map[string]string{"error": "credential not found"})
				return
			}
			updatedCred.APIKey = existingCred.APIKey
		}

		// Convert to models.CredentialConfig
		credConfig := models.CredentialConfig{
			ID:       updatedCred.ID,
			Provider: updatedCred.Provider,
			APIKey:   updatedCred.APIKey,
			BaseURL:  updatedCred.BaseURL,
		}

		if err := s.modelsConfig.UpdateCredential(id, credConfig); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Persist changes to disk
		if err := s.modelsConfig.Save(); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Return with masked API key
		response := Credential{
			ID:       updatedCred.ID,
			Provider: updatedCred.Provider,
			APIKey:   maskAPIKey(updatedCred.APIKey),
			BaseURL:  updatedCred.BaseURL,
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(response)

	case http.MethodDelete:
		if err := s.modelsConfig.RemoveCredential(id); err != nil {
			w.Header().Set("Content-Type", "application/json")
			// In-use ⇒ 409. The store wraps models.ErrCredentialInUse
			// (A-9 — errors.Is, never a string match on the message).
			// Everything else keeps the legacy 404.
			if errors.Is(err, models.ErrCredentialInUse) {
				w.WriteHeader(http.StatusConflict)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Persist changes to disk
		if err := s.modelsConfig.Save(); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		w.WriteHeader(http.StatusNoContent)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// guardGroupMemberKindChange rejects a KIND CHANGE for a model that is
// a member of any group (ADR-1 — the decision-groups commission).
//
// This is the API-side mirror of the canonical write-path guard
// (pkg/store/database/store_kind_guard.go); the two are parity-pinned
// (kind_rules_parity_test.go). The rejection names BOTH the member and
// the group and rides the group-save rejection family (400 + the bare
// {"error":"…"} envelope).
//
// The membership is derived from the live model set (the already
// forwarded GetModels — no new manager method is spent here).
func guardGroupMemberKindChange(all []models.ModelConfig, modelID, newKind string) error {
	currentKind := ""
	found := false
	for _, row := range all {
		if row.ID == modelID {
			currentKind = row.Kind
			found = true
			break
		}
	}
	if !found {
		return nil // unknown row — the store reports it
	}
	if models.EffectiveKind(currentKind) == models.EffectiveKind(newKind) {
		return nil
	}
	for _, group := range all {
		if !group.IsGroup() {
			continue
		}
		for _, member := range group.Members {
			if member.ModelID == modelID {
				return errors.New(models.KindChangeGroupMemberMessage(modelID, group.ID))
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// CREDENTIAL GROUPS (credential-groups / T-27, T-28)
// ---------------------------------------------------------------------------

// writeJSONError writes the /fe/api bare-JSON error envelope
// {"error": "<string>"} with the given status.
//
// A-9 (binding): EVERY error site of the credential-group endpoints
// goes through this helper — including 405 (wrong method) and a
// missing/empty {id}. The legacy credentials handlers use http.Error
// (text/plain) in places; that MUST NOT be copied here, because the
// frontend calls res.json() and a text/plain body throws a
// SyntaxError instead of surfacing the message.
func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// credentialGroupStatus maps a credential-group error to its HTTP
// status BY SENTINEL (A-9 — errors.Is, never a string match).
//
//   - not found                → 404
//   - in use (referenced)      → 409
//   - validation rejections    → 400
//   - anything else            → 500 (a genuine store/DB failure)
//
// The four group-level FIELD errors the store returns are plain
// fmt.Errorf (no sentinel): "credential group id cannot be empty",
// "credential group name cannot be empty", "credential group provider
// %q is not valid" and "credential group members exceed max of %d".
// Those are caught AT THE HANDLER LEVEL (see
// validateCredentialGroupPayload) so they answer 400 and never reach
// this mapper as a 500.
func credentialGroupStatus(err error) int {
	switch {
	case err == nil:
		return http.StatusOK
	case errors.Is(err, models.ErrCredentialGroupNotFound):
		return http.StatusNotFound
	case errors.Is(err, models.ErrCredentialGroupInUse):
		return http.StatusConflict
	case errors.Is(err, models.ErrCredentialGroupDuplicate),
		errors.Is(err, models.ErrCredentialGroupMemberNotFound),
		errors.Is(err, models.ErrCredentialGroupProviderMismatch),
		errors.Is(err, models.ErrCredentialGroupMemberDuplicate),
		errors.Is(err, models.ErrCredentialGroupMemberEmpty),
		errors.Is(err, models.ErrCredentialGroupSharesInvalid),
		errors.Is(err, models.ErrCannotChangeCredentialID):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

// credentialGroupUsedByMap returns groupID → referencing model ids
// (A-10: the used_by surface is computed SERVER-SIDE, on the LIST as
// well as on the detail, so the frontend's badges never derive from
// its own — possibly stale — model list).
//
// ONE pass, never one scan per group.
//
// The AUTHORITATIVE path is the interface method
// ModelsUsingCredentialGroupsAll() — the store's ONE-pass DB scan over
// the model table. It is part of models.ModelsConfigInterface, so
// PRODUCTION (the modelscache decorator binds it) reads the DB
// directly: the used_by surface never lags a model written straight to
// the DB behind the decorator's reconciled model-list snapshot.
//
// The fallback below is a NIL/EMPTY guard ONLY: the JSON twin and the
// test mocks return nil (they have no credential groups at all), so the
// map is derived in ONE pass over the model list instead. It never
// becomes one full-table scan per group.
func (s *Server) credentialGroupUsedByMap() map[string][]string {
	out := make(map[string][]string)
	if s.modelsConfig == nil {
		return out
	}
	if batched := s.modelsConfig.ModelsUsingCredentialGroupsAll(); len(batched) > 0 {
		for id, modelIDs := range batched {
			out[id] = modelIDs
		}
		return out
	}
	// Fallback: ONE pass over the model list (the raw credential refs
	// of every model carry the group references).
	for _, mc := range s.modelsConfig.GetModels() {
		for _, ref := range mc.Credentials {
			if !ref.IsGroupRef() {
				continue
			}
			out[ref.GroupID] = append(out[ref.GroupID], mc.ID)
		}
	}
	return out
}

// newCredentialGroupDTO projects a stored group onto the wire DTO.
//
// MemberShares is DEEP-COPIED into the DTO (a map is a reference
// type — handing out the stored map would let a caller mutate cache
// state) and omitted when empty: nil and empty both produce no
// `member_shares` key, so a legacy group echoes exactly the day-1
// shape {id,name,provider,members,used_by}.
func newCredentialGroupDTO(g models.CredentialGroupConfig, usedBy []string) CredentialGroup {
	members := g.Members
	if members == nil {
		members = []string{}
	}
	usage := usedBy
	if usage == nil {
		usage = []string{}
	}
	var shares map[string]int
	if c := models.CloneMemberShares(g.MemberShares); c != nil && len(*c) > 0 {
		shares = *c
	}
	return CredentialGroup{
		ID:           g.ID,
		Name:         g.Name,
		Provider:     g.Provider,
		Members:      members,
		MemberShares: shares,
		UsedBy:       usage,
	}
}

// validateCredentialGroupPayload applies the group-level FIELD rules
// AT THE HANDLER LEVEL, so a rejection answers 400 and not 500.
//
// The rules mirror the store's ValidateCredentialGroup exactly:
//   - G-1 id non-empty
//   - G-2 name non-empty
//   - G-3 provider ∈ models.ValidProviderNames() — the store compares
//     case-INSensitively (strings.EqualFold), so the mirror does too
//   - G-4 len(members) <= models.MaxCredentialGroupMembers
//   - SIBLING share contract (ValidateCredentialGroupShares) — a
//     sibling, NEVER a reuse of the weight rules (§2.5: the two
//     contracts stay distinct); nil requests pass and are merged
//     in-store, populated maps must range-cover and sum > 0
//
// The member-level rules (existence, provider match, duplicates) are
// sentinel-backed in the store and are mapped by credentialGroupStatus.
func validateCredentialGroupPayload(g models.CredentialGroupConfig) error {
	if g.ID == "" {
		return fmt.Errorf("credential group id cannot be empty")
	}
	if g.Name == "" {
		return fmt.Errorf("credential group name cannot be empty")
	}
	valid := false
	for _, p := range models.ValidProviderNames() {
		if strings.EqualFold(p, g.Provider) {
			valid = true
			break
		}
	}
	if !valid {
		return fmt.Errorf("credential group provider %q is not valid", g.Provider)
	}
	if len(g.Members) > models.MaxCredentialGroupMembers {
		return fmt.Errorf("credential group members exceed max of %d", models.MaxCredentialGroupMembers)
	}
	// SIBLING share check — its errors wrap
	// models.ErrCredentialGroupSharesInvalid so the exact strings ride
	// the 400 body verbatim (and credentialGroupStatus would map them
	// too, belt-and-braces).
	if err := models.ValidateCredentialGroupShares(g); err != nil {
		return err
	}
	return nil
}

// handleCredentialGroups handles GET and POST /fe/api/credential-groups
// (credential-groups / T-27, T-28).
func (s *Server) handleCredentialGroups(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.listCredentialGroups(w)
	case http.MethodPost:
		s.createCredentialGroup(w, r)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// listCredentialGroups answers GET /fe/api/credential-groups with a
// bare JSON ARRAY of groups (NOT an envelope object), each element
// carrying its own server-side used_by.
func (s *Server) listCredentialGroups(w http.ResponseWriter) {
	groups := s.modelsConfig.GetCredentialGroups()
	usedBy := s.credentialGroupUsedByMap()
	out := make([]CredentialGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, newCredentialGroupDTO(g, usedBy[g.ID]))
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// createCredentialGroup answers POST /fe/api/credential-groups.
//
// 201 + the created group on success. The body is capped at 64KB
// (the credentials precedent).
func (s *Server) createCredentialGroup(w http.ResponseWriter, r *http.Request) {
	// Limit request body to 64KB to prevent memory exhaustion attacks
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

	var req credentialGroupRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}

	group := models.CredentialGroupConfig{
		ID:           req.ID,
		Name:         req.Name,
		Provider:     req.Provider,
		Members:      req.Members,
		MemberShares: req.MemberShares, // nil stays nil — NO pre-read; create has nothing to preserve
	}
	if err := validateCredentialGroupPayload(group); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := s.modelsConfig.AddCredentialGroup(group); err != nil {
		writeJSONError(w, credentialGroupStatus(err), err.Error())
		return
	}

	// Persist changes to disk
	if err := s.modelsConfig.Save(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Echo the RE-READ stored row (plan C-5: create and update return
	// identical canonical shapes) — never the request-built struct, so
	// the response carries the DB's canonical timestamps and share map.
	stored := s.modelsConfig.GetCredentialGroup(group.ID)
	if stored == nil {
		writeJSONError(w, http.StatusInternalServerError, "credential group not found after create")
		return
	}

	usedBy := s.credentialGroupUsedByMap()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(newCredentialGroupDTO(*stored, usedBy[stored.ID]))
}

// handleCredentialGroupDetail handles GET, PUT and DELETE
// /fe/api/credential-groups/{id} (credential-groups / T-27, T-28).
//
// The route is registered with the LITERAL TRAILING SLASH (A-12vi) —
// the stdlib ServeMux matches it as a prefix subtree.
func (s *Server) handleCredentialGroupDetail(w http.ResponseWriter, r *http.Request) {
	// /fe/api/credential-groups/{id}
	id := strings.TrimPrefix(r.URL.Path, "/fe/api/credential-groups/")
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "credential group id is required")
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.getCredentialGroup(w, id)
	case http.MethodPut:
		s.updateCredentialGroup(w, r, id)
	case http.MethodDelete:
		s.deleteCredentialGroup(w, id)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// getCredentialGroup answers GET /fe/api/credential-groups/{id} —
// 200 + the group WITH its server-side used_by, 404 when absent.
func (s *Server) getCredentialGroup(w http.ResponseWriter, id string) {
	group := s.modelsConfig.GetCredentialGroup(id)
	if group == nil {
		writeJSONError(w, http.StatusNotFound, "credential group not found")
		return
	}
	usedBy := s.credentialGroupUsedByMap()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(newCredentialGroupDTO(*group, usedBy[group.ID]))
}

// updateCredentialGroup answers PUT /fe/api/credential-groups/{id}.
//
// The id is IMMUTABLE — the path id wins; a payload carrying a
// different id is a 400.
func (s *Server) updateCredentialGroup(w http.ResponseWriter, r *http.Request, id string) {
	// Limit request body to 64KB to prevent memory exhaustion attacks
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

	var req credentialGroupRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if req.ID != "" && req.ID != id {
		writeJSONError(w, http.StatusBadRequest, "credential group id is immutable")
		return
	}

	group := models.CredentialGroupConfig{
		ID:           id,
		Name:         req.Name,
		Provider:     req.Provider,
		Members:      req.Members,
		MemberShares: req.MemberShares, // nil stays nil — NO handler-side merge/pre-read; the preserve lives IN-STORE (UpdateCredentialGroup, inside the locked span)
	}
	if err := validateCredentialGroupPayload(group); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := s.modelsConfig.UpdateCredentialGroup(id, group); err != nil {
		writeJSONError(w, credentialGroupStatus(err), err.Error())
		return
	}

	// Persist changes to disk
	if err := s.modelsConfig.Save(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// Echo the RE-READ stored row (arch §2.4 step 5) — never the
	// request struct, so an omitted/null member_shares echoes the
	// PRESERVED stored values, and a cleared one echoes nothing.
	stored := s.modelsConfig.GetCredentialGroup(id)
	if stored == nil {
		writeJSONError(w, http.StatusInternalServerError, "credential group not found after update")
		return
	}

	usedBy := s.credentialGroupUsedByMap()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(newCredentialGroupDTO(*stored, usedBy[stored.ID]))
}

// deleteCredentialGroup answers DELETE /fe/api/credential-groups/{id}.
//
// 204 on success; 409 when the group is still referenced by a model
// (the error names the referencing models — the frontend renders the
// "inline the members, then delete" recovery from the status code and
// the used_by surface).
func (s *Server) deleteCredentialGroup(w http.ResponseWriter, id string) {
	if err := s.modelsConfig.RemoveCredentialGroup(id); err != nil {
		writeJSONError(w, credentialGroupStatus(err), err.Error())
		return
	}

	// Persist changes to disk
	if err := s.modelsConfig.Save(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
