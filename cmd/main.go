package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/auth"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/bufferstore"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/config"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/crypto"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/decision"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/events"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/identity"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/imggen"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/mcp"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/memlimit"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/middleware/gzipmw"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/modelcache"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/modelscache"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/oauth2"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/proxy"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/skipcache"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/stickyorder"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store/database"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/ui"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/usage"
)

// Version is set at build time via -ldflags (-X main.Version=<CI run
// number>). The committed VERSION file this previously read is
// deleted — a mutable version file and CI-injected versions cannot
// coexist (the file would silently freeze the badge).
var Version = "dev"

// resolvedVersion guards the UI badge against an empty build-time
// injection: an ldflags build whose -X value is empty or whitespace
// (e.g. a CI variable that failed to populate) must degrade to "dev",
// never render a bare "v". It lives at the hand-offs where the build-time
// value enters the runtime (the ui.SetVersion call and the startup log below);
// the ldflags-target var itself stays unmodified so tests can pin the
// true no-ldflags default.
func resolvedVersion() string {
	if strings.TrimSpace(Version) == "" {
		return "dev"
	}
	return Version
}

// buildOAuth2FromEnv goes env -> config -> guard and returns (nil, nil) when
// dormant, (guard, error) when enabled-but-misconfigured, and an error for a
// real misconfiguration of an ENABLED deployment. This is the single wiring
// path used by main() and by cmd/oauth2_boot_test.go.
func buildOAuth2FromEnv() (*oauth2.Guard, error) {
	cfg, err := oauth2.ConfigFromEnv()
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		log.Printf("[oauth2] internal OAuth2 DISABLED (set OAUTH2_ENABLED=true to enable)")
		return nil, nil
	}
	guard, err := oauth2.NewGuard(cfg)
	if err != nil {
		return nil, err
	}
	log.Printf("[oauth2] internal OAuth2 ENABLED mode=internal issuer=%s client_id=%s cookie=%s ttl=%s secret_mode=%s",
		cfg.IssuerURL, cfg.ClientID, cfg.CookieName, cfg.SessionTTL, cfg.SecretMode)
	return guard, nil
}

func main() {
	ctx := context.Background()

	// Soft memory limit (RAM-incident residual R7). k8s pods get
	// GOMEMLIMIT from the helm chart (k8s/templates/deployment.yaml,
	// "1Gi" default in k8s/values.yaml); bare binaries, systemd units,
	// and dev runs otherwise start unbounded. Precedence: when
	// GOMEMLIMIT is present the Go runtime has ALREADY applied it
	// natively before main() runs ("" and "off" mean disabled;
	// malformed values are fatal at runtime startup) — memlimit.Resolve
	// then returns Apply=false and we never call SetMemoryLimit, so the
	// limit is never double-applied or overridden. The in-code default
	// is 1 GiB (k8s convention) rather than a no-op because a soft
	// limit only paces the GC toward it — the process may still exceed
	// it under real pressure — so it cannot OOM a workload that would
	// otherwise survive, and non-k8s runs stop being unbounded by
	// default. Override with SOFT_MEMORY_LIMIT (same value grammar as
	// GOMEMLIMIT, plus "off"); see pkg/memlimit.
	memLimit := memlimit.Resolve(os.Getenv(memlimit.EnvGOMEMLIMIT), os.Getenv(memlimit.EnvSoftMemoryLimit))
	if memLimit.Apply {
		debug.SetMemoryLimit(memLimit.Limit)
	}
	log.Printf("[memory] %s", memLimit.Source)

	// Initialize Shared Components
	bus := events.NewBus()
	// 100-entry count cap + 256 MiB cumulative byte cap (P2-5b from
	// docs/2026-09-22-fe-api-payload-ram-incident.md §5). The byte
	// budget bounds the heap pinned by the ring buffer independent of
	// GOMEMLIMIT — a single large FE API payload (~256 MiB) would
	// otherwise fit under the 100-entry count cap yet still OOM the
	// process on a busy proxy.
	reqStore := store.NewRequestStore(100, store.WithMaxBytes(256<<20))

	var configMgr config.ManagerInterface
	// Phase 3 — main.go now binds modelsMgr at the concrete
	// *database.ModelsManager type so credLB := modelsMgr.Engine() can
	// run (Dispatcher Ruling #2: ModelsManager owns the engine). The
	// proxyConfig still consumes the interface (proxy.Config
	// ModelsConfig field is unchanged).
	var modelsMgr *database.ModelsManager
	var modelsConfig models.ModelsConfigInterface
	var dbStore *database.Store

	// Always use database storage
	// - If DATABASE_URL is set with postgres://, uses PostgreSQL
	// - Otherwise uses SQLite at ~/.config/llm-supervisor-proxy/config.db
	var err error
	dbStore, configMgr, modelsMgr, err = database.InitializeAll(ctx, bus)
	if err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	// Phase 3 / Round 3g — graceful shutdown teardown ordering:
	//   srv.Shutdown (drains HTTP)
	//   → errorCounter.Stop (graceful final error-meter flush)
	//   → credLB.Stop (engine janitor stop)
	//   → modelsMgr.Close (event-bus unsubscribe + per-instance cleanup)
	//   → dbStore.Close (closes DB)
	// Implementation: register defers in this order so LIFO fires the
	// reverse. Existing `defer dbStore.Close()` at the original site stays;
	// we ADD modelsMgr.Close() RIGHT BELOW it (so it runs before dbStore.Close
	// at LIFO) and credLB.Stop() RIGHT BELOW that.
	defer dbStore.Close()
	if modelsMgr != nil {
		defer modelsMgr.Close()
	}

	// Phase 3 / Task 10 + 12 — obtain the engine (Dispatcher Ruling #2
	// — ModelsManager owns the engine; main.go only OBTAINS it). The
	// local variable name `credLB` per the plan cross-reference.
	//
	// Phase 3 / Task 11 — EventCredentialsChanged subscription: the
	// plan's original text placed the bus subscription here, but the
	// Phase-2 ModelsManager ALREADY owns it (store.go wires a bus
	// subscription that forwards EventCredentialsChanged →
	// Engine.OnModelChanged with E-2 filter-survivors semantics, and
	// ModelsManager.Close() unsubscribes it). A second subscription in
	// main.go would double-deliver every event — the single
	// ModelsManager loop IS the production-path handler the task's
	// acceptance describes. main.go deliberately does NOT subscribe.
	credLB := modelsMgr.Engine()

	// Sticky last-success race ORDER registry — in-memory only
	// (restart = cold start), sliding 30m idle TTL, 5m janitor. The
	// feature gate (config.StickyLastSuccessEnabled, default OFF) is
	// evaluated per request from the config snapshot; the engine is
	// always constructed so a runtime config flip needs no restart.
	stickyEngine := stickyorder.NewEngine(stickyorder.DefaultStickyTTL, stickyorder.DefaultSweepInterval)

	// Layered credential fallback (Fix 1) — push the configured
	// quota-class cooldown into the engine. The engine owns the
	// cooldown POLICY (it already owns the 60s rate-limit default); the
	// config owns the VALUE (config.json credential_quota_cooldown /
	// env CREDENTIAL_QUOTA_COOLDOWN, 0 ⇒ engine default 15m). Both
	// failover call sites (race coordinator + non-race hook) inherit
	// the value through the engine — no second plumbing path.
	// The knob is captured at BOOT — restart to apply.
	if credLB != nil {
		credLB.SetQuotaCooldown(configMgr.Get().CredentialQuotaCooldown.Duration())
		// Hash-sticky conversation bindings: absolute lifetime per
		// layer (createdAt + TTL). Boot-captured — restart to
		// apply. Model layer lives on the credential engine.
		credLB.SetBindingTTL(configMgr.Get().ModelBindingTTL.Duration())
	}
	// Group layer is independent of the credential engine (per-layer
	// independence contract): apply even when credLB is nil.
	if ge := modelsMgr.GroupEngine(); ge != nil {
		ge.SetBindingTTL(configMgr.Get().GroupBindingTTL.Duration())
	}

	// Phase 3 — the interface-typed modelsConfig used by proxyConfig +
	// uiServer points at the same concrete *ModelsManager.
	//
	// db-cache-layer 1C — CACHE_LAYER_ENABLED env flag (leader
	// decision 5: default ON; explicit "false" disables — the instant
	// rollback lever, no rebuild needed). With the cache enabled the
	// decorator wraps the manager at this seam: boot priming is
	// synchronous (DB-down at boot keeps today's log.Fatalf fail-fast
	// posture, leader decision 4); a 60s reconciler keeps the cache
	// fresh; the boundary sites 503 config_store_unavailable when the
	// store is unhealthy (1D).
	cacheLayerEnabled := os.Getenv("CACHE_LAYER_ENABLED") != "false"
	log.Printf("[cache] CACHE_LAYER_ENABLED=%v", cacheLayerEnabled)

	var wrappedModels *modelscache.CachedModelsConfig
	var wrappedTokens *modelscache.CachedTokenStore

	if cacheLayerEnabled {
		// Options: only genuinely runtime-specific values — every
		// default (TTLs, caps, fill timeout) is owned by
		// Options.withDefaults (tidy finding 7), never duplicated at
		// the call site. (remove-external-upstream P1 task 8 / R3: the
		// Options upstream-URL dead-default WARN tripwire input is GONE
		// with the retired config field.)
		wrappedModels, err = modelscache.NewCachedModelsConfig(modelsMgr, modelscache.Options{})
		if err != nil {
			log.Fatalf("Failed to prime models cache: %v", err)
		}
		modelsConfig = wrappedModels
	} else {
		modelsConfig = modelsMgr
	}

	// Phase 3 / Round 3g — engine stop is the LAST defer registered
	// before srv.Shutdown, so LIFO fires it first after srv.Shutdown
	// returns (and the srv.Shutdown itself happens implicitly when
	// the signal handler triggers — see below).
	if credLB != nil {
		defer credLB.Stop()
	}
	// NewEngine never returns nil; Stop is nil- and zero-value-safe, so no
	// guard is needed here.
	defer stickyEngine.Stop()

	// Initialize encryption (required for internal upstream API key storage)
	if err := crypto.InitEncryption(); err != nil {
		log.Fatalf("Encryption initialization failed: %v", err)
	}
	log.Printf("Encryption initialized")

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL != "" {
		log.Printf("Using PostgreSQL database (DATABASE_URL is set)")
	} else {
		log.Printf("Using SQLite database for local development")
	}

	cfg := configMgr.Get()

	// Initialize Buffer Store for persisting stream error buffers
	bufferStorageDir := cfg.BufferStorageDir
	if bufferStorageDir == "" {
		// Use default data directory
		userConfigDir, err := os.UserConfigDir()
		if err != nil {
			log.Fatalf("Failed to get user config directory: %v", err)
		}
		bufferStorageDir = filepath.Join(userConfigDir, "llm-supervisor-proxy", "buffers")
	}
	bufferStore, err := bufferstore.New(bufferStorageDir, int64(cfg.BufferMaxStorageMB)*1024*1024)
	if err != nil {
		log.Fatalf("Failed to initialize buffer store: %v", err)
	}
	log.Printf("Buffer storage initialized at: %s (max %d MB)", bufferStorageDir, cfg.BufferMaxStorageMB)

	// Initialize Proxy Config (interface consumers see modelsConfig).
	// wi-7769a812 part 2 / USER RULING D3 — the global upstream skip
	// cache: ONE process-wide instance, written by the proxy on
	// limit-class failures and read by the attempt path (credential
	// reordering) + win-clear. It is NOT wired into the models manager:
	// the group pick never reads it (wi-4d2c8e17 / D2). Nil-safe
	// everywhere; constructed unconditionally so a runtime config flip
	// needs no restart (the TTL rides the hot ConfigSnapshot).
	upstreamSkipCache := skipcache.New()

	// wi-4d2c8e17 / ruling 2 — the MODEL-layer cache: ONE
	// process-wide instance, written by model-attributable walls and
	// read by attempt suppression (both protocol lanes). It is
	// deliberately NOT wired into the models manager: the group pick
	// must never read it (layer isolation by construction).
	modelSkipCache := modelcache.New()

	proxyConfig := &proxy.Config{
		ConfigMgr:         configMgr,
		ModelsConfig:      modelsConfig,
		EventBus:          bus,
		UpstreamSkipCache: upstreamSkipCache,
		ModelSkipCache:    modelSkipCache,
	}

	// Initialize Token Store
	// db-cache-layer 1C — the same CACHE_LAYER_ENABLED seam wraps the
	// token store: three-tier cache (positive 60s / stale-positive
	// served only on infra-class errors / negative 60s, LRU 10k) so
	// known tokens stay authorized through a DB outage (criterion C).
	// The same tokenStore variable flows to ui.NewServer, proxy.
	// NewHandler, and mcp.NewServer unchanged.
	var tokenStore auth.TokenStoreInterface
	if cacheLayerEnabled {
		// Bare Options: withDefaults owns every default (tidy finding
		// 7) — no duplicated literal TTLs/caps at the call site.
		wrappedTokens = modelscache.NewCachedTokenStore(auth.NewTokenStore(dbStore.DB, dbStore.Dialect), modelscache.Options{})
		tokenStore = wrappedTokens
	} else {
		tokenStore = auth.NewTokenStore(dbStore.DB, dbStore.Dialect)
	}

	// Initialize Usage Counter
	var usageCounter *usage.Counter
	if dbStore != nil {
		usageCounter = usage.NewCounter(dbStore.DB, dbStore.Dialect)
		log.Printf("Usage counter initialized")
	}

	// Initialize the ASYNC ERROR METER (2026-11-23 upstream-error
	// observability).
	//
	// WHY: the usage tables are SUCCESS-only (token_hourly_usage /
	// model_hourly_usage carry no status column), so an upstream
	// OUTAGE is invisible in the usage data — the 2026-11-23 incident
	// (a deterministic upstream HTTP 400 on one group member for ~12
	// minutes) left no trace in any table. Upstream failures are
	// aggregated per (member model, hour bucket, status, fingerprint)
	// and flushed to model_error_hourly_usage.
	//
	// THE REQUEST PATH NEVER TOUCHES THE DATABASE: the counter does an
	// in-memory increment under a small mutex and its background
	// flusher (60s cadence) owns every write.
	//
	// LIFECYCLE ORDERING: this defer is registered AFTER the
	// `defer dbStore.Close()` in the teardown block above, so LIFO runs
	// errorCounter.Stop() BEFORE dbStore.Close() — the graceful final
	// flush still has a live database.
	var errorCounter *usage.ErrorCounter
	if dbStore != nil {
		errorCounter = usage.NewErrorCounter(dbStore.DB, dbStore.Dialect)
		defer errorCounter.Stop()
		log.Printf("Error counter initialized")
	}

	// Initialize UI Server
	uiServer := ui.NewServer(bus, configMgr, proxyConfig, modelsConfig, reqStore, bufferStore, tokenStore, dbStore)
	ui.SetVersion(resolvedVersion())

	oauth2Guard, err := buildOAuth2FromEnv()
	if err != nil {
		log.Fatalf("[oauth2] configuration error: %v", err)
	}

	// Initialize Proxy Handler (Phase 3 / Task 12) — the credential
	// engine is the 7th positional arg and the ERROR COUNTER is the 9th
	// (the last one):
	//   proxy.NewHandler(config, bus, store, bufferStore, tokenStore,
	//                    counter, credEngine, stickyEngine, errorCounter)
	// Pass nil for legacy / test paths; the seam is
	// nil-safe and degrades to single-credential resolution via
	// ResolveInternalConfigWithAffinity's nil-engine branch.
	proxyHandler := proxy.NewHandler(proxyConfig, bus, reqStore, bufferStore, tokenStore, usageCounter, credLB, stickyEngine, errorCounter)

	// Initialize ImgGen Handler (ImgGen Models commission / BE-R3 +
	// T1.4.8). Constructed next to proxyHandler; production wiring
	// installed via SetModelResolver / SetCredentialResolver so
	// pkg/imggen never imports pkg/proxy (the import guard at
	// task 1.8.2 audits this). The model + credential lookups go
	// through the same modelsConfig + ResolveInternalConfigWithAffinity
	// seam the chat path uses (single source of truth for model
	// resolution).
	imggenHandler := imggen.NewHandler(configMgr, bus, tokenStore, usageCounter)
	imggenHandler.SetModelResolver(imggen.NewModelResolverFromConfig(func(modelID string) *models.ModelConfig {
		return modelsConfig.GetModel(modelID)
	}))
	imggenHandler.SetCredentialResolver(imggen.NewCredentialResolverFromConfig(func(modelID string) (models.ResolvedCredential, bool) {
		// Stable key (modelID, modelID) per BE-A3 + Amendment 18.
		// The chat-side helper participates in the affinity engine
		// when wired (Phase 3 / pkg/credentiallb) and degrades to
		// single-credential resolution on the nil-engine branch.
		return modelsConfig.ResolveInternalConfigWithAffinity(modelID, modelID)
	}))
	// The AUTH COMMISSION's group-membership seam: the image-gen lane's
	// scope resolution needs the CURRENT members of a granted group.
	// The membership is read from the IN-MEMORY models snapshot (the
	// decorator's non-copying accessor) — NEVER a live DB read (the
	// raw manager's GetModelNative issues a SELECT under m.mu.RLock and
	// stalls every reader). Mirrors the decision lane's SetModelsConfig
	// wiring below.
	imggenHandler.SetModelsConfig(modelsConfig)

	// Initialize Decision Handler (Decision Models commission /
	// §3.2 + §3.3 + §10 P1.7). Constructed next to imggenHandler
	// following the same imggen template (production wiring via
	// SetModelResolver / SetCredentialResolver so pkg/decision
	// never imports pkg/proxy or pkg/imggen — the import guard
	// at P1.8 audits this). The model + credential lookups go
	// through the SAME modelsConfig + ResolveInternalConfigWithAffinity
	// seam the chat + imggen paths use (single source of truth
	// for model resolution).
	//
	// P2 (Decision Models commission / §3.3 + §10 P2):
	// provider registry is now POPULATED (init() in
	// pkg/decision/registry.go registers both openai +
	// typesafe adapters). The route is live and the handler
	// routes to the right adapter by cred.Provider at
	// step 9.
	decisionHandler := decision.NewHandler(configMgr, bus, tokenStore, usageCounter)
	decisionHandler.SetModelResolver(decision.NewModelResolverFromConfig(func(modelID string) *models.ModelConfig {
		return modelsConfig.GetModel(modelID)
	}))
	decisionHandler.SetCredentialResolver(decision.NewCredentialResolverFromConfig(func(modelID string) (models.ResolvedCredential, bool) {
		// Stable key (modelID, modelID) per BE-A3 + Amendment 18 —
		// mirrors imggen above.
		return modelsConfig.ResolveInternalConfigWithAffinity(modelID, modelID)
	}))

	// Decision GROUPS (the decision-groups commission) — the group's
	// seams:
	//
	//   SetModelsConfig — the models manager (the group-lane query +
	//   the live model set). The production binding is the CACHED
	//   decorator, so the lane query must be forwarded by it (the
	//   decorator-forward trap).
	//   SetCredentialEngine — the credential engine (the
	//   per-credential rotation + the cooling reader). The engine
	//   keeps owning the per-class cooldown policy.
	//   SetUpstreamSkipCache / SetModelSkipCache — the PROCESS-WIDE
	//   health layers (one answer about one credential; the fence is
	//   LAYER separation, not instance separation).
	//   SetSkipCacheTTL — the config-owned mark window (the same
	//   config key the text lane reads; hot — read per mark).
	decisionHandler.SetModelsConfig(modelsConfig)
	decisionHandler.SetCredentialEngine(credLB)
	decisionHandler.SetUpstreamSkipCache(upstreamSkipCache)
	decisionHandler.SetModelSkipCache(modelSkipCache)
	decisionHandler.SetSkipCacheTTL(func() time.Duration {
		ttl := configMgr.Get().UpstreamSkipCacheTTL.Duration()
		if ttl <= 0 {
			ttl = skipcache.DefaultTTL
		}
		return ttl
	})

	// Setup Server
	mux := http.NewServeMux()

	// Check for deprecated MCP_PROXY_PORT env var
	if os.Getenv("MCP_PROXY_PORT") != "" {
		log.Printf("[MCP] WARNING: MCP_PROXY_PORT is deprecated, use MCP_ENABLED=true instead. MCP now runs on the main port.")
	}

	// Initialize MCP Proxy Server (optional — only if MCP_ENABLED is set)
	var mcpServer *mcp.Server
	if os.Getenv("MCP_ENABLED") == "true" {
		mcpStore := mcp.NewMCPStore(dbStore.DB, dbStore.Dialect)
		mcpServer = mcp.NewServer(mcpStore, bus, tokenStore)

		// Register MCP management API routes on the main mux (for frontend access)
		mcpServer.RegisterAPIHandlers(mux)

		// Register MCP proxy routes on the main mux (for client access)
		mcpServer.RegisterProxyHandlers(mux)

		log.Printf("[MCP] MCP proxy enabled")
	} else {
		log.Printf("[MCP] MCP proxy disabled (set MCP_ENABLED=true to enable)")
	}

	// Internal OAuth2 identity wiring (dormant by default).
	var identityProvider identity.Provider
	if oauth2Guard != nil {
		identityProvider = oauth2Guard
	}
	uiServer.SetIdentityProvider(identityProvider)
	if oauth2Guard != nil {
		oauth2Guard.RegisterRoutes(mux)
	}

	// Register UI handlers (root /, /api/...)
	uiServer.RegisterHandlers(mux)

	// Register Proxy handlers
	mux.HandleFunc("/v1/chat/completions", proxyHandler.HandleChatCompletions)
	mux.HandleFunc("/v1/messages", proxyHandler.HandleAnthropicMessages) // Anthropic Messages API endpoint
	mux.HandleFunc("/v1/models", proxyHandler.HandleModels)              // OpenAI-compatible models list
	// ImgGen Models commission / BE-R3 / T1.4.8: image-generation
	// route registered as a sibling of the chat routes. POST-only
	// is enforced inside HandleImageGeneration (in-handler
	// method guard; matches the HandleModels house style at
	// handler.go:239-242, NOT Go 1.22 method-pattern mux syntax
	// used nowhere else in the codebase).
	mux.HandleFunc("/v1/image_generation", imggenHandler.HandleImageGeneration)

	// Decision Models commission / §3.3 + §10 P1.7: decision
	// route registered as a sibling of the chat routes. POST-only
	// is enforced inside HandleDecision (in-handler method
	// guard; matches the imggen + chat house style — no Go 1.22
	// method-pattern mux syntax anywhere). At P1 the route is
	// live but returns 502 at the provider-lookup step until
	// P2 registers openai + typesafe adapters.
	mux.HandleFunc("/v1/decisions", decisionHandler.HandleDecision)

	// Health check endpoint
	mux.HandleFunc("/healthz", handleHealthz)

	// Calculate server timeouts
	// ReadTimeout: Time limit for reading entire request (headers + body)
	// This prevents slowloris attacks where client sends headers byte-by-byte
	readTimeout := 30 * time.Second

	// WriteTimeout: Time limit for writing response
	// Set to MaxGenerationTime + buffer for retries + processing overhead
	// This ensures connections can't hang indefinitely
	writeTimeout := cfg.MaxGenerationTime.Duration() * 3 // 3x for retries + overhead
	if writeTimeout < 5*time.Minute {
		writeTimeout = 5 * time.Minute // Minimum 5 minutes
	}
	if writeTimeout > 30*time.Minute {
		writeTimeout = 30 * time.Minute // Maximum 30 minutes
	}

	// IdleTimeout: Time to keep keep-alive connections alive between requests
	// This prevents connection pool exhaustion
	idleTimeout := 300 * time.Second

	// Middleware ordering (innermost → outermost): mux →
	//   gzipmw.CompressResponse → gzipmw.DecompressRequest →
	//   recoveryMiddleware.
	//
	// CompressResponse (P1-4, response-side gzip) is the INNERMOST
	// wrapper so it sees every response from every handler (mux,
	// proxy /v1/*, /fe/api/*, MCP). The middleware is self-scoped:
	// it only touches /fe/api/* paths (excluding /fe/api/events which
	// is SSE — compressing it broke clients before, see
	// docs/cloudflare-drop-hang-bug.md), so the proxy paths, healthz,
	// static files, and other routes pass through verbatim. Bodies
	// below 1 KiB are also passed through uncompressed (small JSON
	// rarely benefits from gzip and the CPU cost is wasted work on
	// the hot path).
	//
	// DecompressRequest is the next layer; it runs FIRST on the
	// request side so every handler — proxy, UI, MCP — sees a
	// decompressed body. CompressResponse's response-side
	// work is independent of DecompressRequest's request-side work;
	// they never share state.
	//
	// recoveryMiddleware is the OUTER wrapper so a panic inside
	// either gzipmw layer (e.g. on a pathological gzip header) still
	// gets a 500 instead of crashing the process. Gzip errors are
	// handled explicitly inside gzipmw and emit OpenAI-shape 4xx
	// envelopes; recoveryMiddleware only catches the unexpected.
	//
	// Compression scope: DecompressRequest is conditional on
	// Content-Encoding: gzip and ONLY gzip; requests without that
	// header (or with "identity") pass through untouched so
	// uncompressed clients experience zero behavior change.
	// CompressResponse is conditional on Accept-Encoding: gzip AND
	// path scope (/fe/api/* only). See pkg/middleware/gzipmw for the
	// contract and cap story.
	// db-cache-layer 1C (W2) — cache teardown ordering. The final
	// shutdown sequence on signal must be:
	//   srv.Shutdown (drains HTTP; called explicitly below)
	//   → wrappedModels.Stop (cancels the reconciler + in-flight scan)
	//   → wrappedTokens.Stop (no-op by contract, kept for symmetry)
	//   → credLB.Stop (engine janitor)
	//   → modelsMgr.Close (event-bus unsubscribe)
	//   → dbStore.Close (closes the DB)
	// Defers register in source order and fire LIFO, so these two are
	// registered LAST (right before the listen block, after the
	// credLB/modelsMgr/dbStore defers above) with nil guards for the
	// CACHE_LAYER_ENABLED=false path. Registration order here is
	// tokens-then-models so LIFO fires models-then-tokens.
	if wrappedTokens != nil {
		defer wrappedTokens.Stop()
	}
	if wrappedModels != nil {
		defer wrappedModels.Stop()
	}

	srv := &http.Server{
		Addr:           ":" + strconv.Itoa(cfg.Port),
		Handler:        buildHandlerChain(mux, oauth2Guard),
		ReadTimeout:    readTimeout,
		WriteTimeout:   writeTimeout,
		IdleTimeout:    idleTimeout,
		MaxHeaderBytes: 1 << 20, // 1MB max header size (prevents memory exhaustion)
	}

	// Graceful Shutdown
	go func() {
		log.Printf("LLM Supervisor Proxy (build %s) starting on port %d", resolvedVersion(), cfg.Port)
		configJSON, _ := json.MarshalIndent(cfg, "", "  ")
		log.Printf("Current Configuration:\n%s", string(configJSON))

		allModels := modelsConfig.GetModels()
		modelsJSON, _ := json.MarshalIndent(allModels, "", "  ")
		log.Printf("Loaded Models:\n%s", string(modelsJSON))

		log.Printf("Dashboard available at http://localhost:%d", cfg.Port)
		log.Printf("OpenAI endpoint: http://localhost:%d/v1/chat/completions", cfg.Port)
		log.Printf("Anthropic endpoint: http://localhost:%d/v1/messages", cfg.Port)
		log.Printf("Models endpoint: http://localhost:%d/v1/models", cfg.Port)
		log.Printf("Image generation endpoint: http://localhost:%d/v1/image_generation", cfg.Port)

		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %s\n", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("Shutting down server...")

	// Shutdown MCP server (connection cleanup only)
	if mcpServer != nil {
		if err := mcpServer.Shutdown(context.Background()); err != nil {
			log.Printf("[MCP] MCP shutdown error: %v", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		// Round 3j S3 — was `log.Fatal`, which SKIPPED the deferred
		// teardown (engine stop → modelsMgr close → dbStore close) and
		// terminated the process. We log and fall through; the LIFO
		// defers below still fire so the engine janitor stops cleanly
		// and the DB connection is released. A force-shutdown is a
		// warning, not a reason to leak goroutines or DB handles.
		log.Printf("Server forced to shutdown (continuing with deferred teardown): %v", err)
	}

	log.Println("Server exiting")
}

// recoveryMiddleware catches panics in HTTP handlers, logs the stack trace,
// returns HTTP 500 to the client, and prevents the process from crashing.
func recoveryMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := recover(); err != nil {
				log.Printf("panic recovered: %v\n%s", err, debug.Stack())
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// buildHandlerChain composes the outer middleware chain around the request
// mux — the single construction site for the server's Handler (review item
// S9, internal-oauth2 round 1). The gzip pair is built ONCE; the OAuth2
// guard wraps that inner chain only when enabled, so the dormant branch
// no longer constructs a duplicate gzip chain only to discard it.
//
//   - dormant: recoveryMiddleware(gzipmw.DecompressRequest(gzipmw.CompressResponse(mux)))
//   - enabled: recoveryMiddleware(guard.Wrap(gzipmw.DecompressRequest(gzipmw.CompressResponse(mux))))
//
// Ordering contract (unchanged — see the middleware-ordering comment in
// main()): recoveryMiddleware is the outermost wrapper, DecompressRequest
// the request-side layer, CompressResponse the innermost response-side
// layer. A nil guard is the D1 dormant shape: NO OAuth2 layer exists in
// the chain at all.
func buildHandlerChain(mux http.Handler, oauth2Guard *oauth2.Guard) http.Handler {
	inner := gzipmw.DecompressRequest(gzipmw.CompressResponse(mux))
	if oauth2Guard == nil {
		return recoveryMiddleware(inner)
	}
	return recoveryMiddleware(oauth2Guard.Wrap(inner))
}

// handleHealthz is the liveness probe body. Hoisted from an inline closure
// in main() (review item W4, internal-oauth2 round 1) so
// cmd/oauth2_boot_test.go drives the REAL handler over the real wiring path
// instead of a re-implemented copy — the D1 dormancy surface is asserted
// against the same handlers production registers.
func handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("ok"))
}
