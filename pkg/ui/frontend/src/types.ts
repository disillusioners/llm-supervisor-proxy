// API Types - matching Go backend structures

export interface Provider {
  type: string;
  name: string;
  base_url: string;
  color: string;
  description?: string;
}

export interface Credential {
  id: string;
  provider: string;
  api_key?: string; // Masked key from server (e.g., "sk-abc123***") or actual key when creating/updating
  base_url?: string;
}

// Reference to a credential attached to a model (Phase 4 multi-credential load balancing).
// position is server-managed (slice index); weight is integer >= 1; all entries on a
// single model must share the same provider.
export interface CredentialRef {
  credential_id: string;
  // credential-groups commission (2026-11-16): set ⇒ this ref points at a
  // CREDENTIAL GROUP, not at a credential. A group ref carries
  // `credential_id: ""` plus the group's id here; a plain ref leaves it
  // undefined (⇒ plain lists round-trip byte-identically).
  group_id?: string;
  weight: number;
  position: number;
}

// credential-groups commission (2026-11-16): a named bundle of
// same-provider credentials. Management-only — flattened at model
// resolution (groups expand in place, dedup keep-first). Wire mirror of
// the Go CredentialGroup struct (snake_case verbatim). `members` is the
// ORDERED list of credential ids.
export interface CredentialGroup {
  id: string;
  name: string;
  provider: string;
  members: string[];
  // A-10: server-side on list+detail (cheap at N-group scale). Model ids
  // referencing this group. FE never derives this from the models cache.
  used_by?: string[];
  // The API contract (phase1 §f) carries NO timestamps — declared
  // optional so the wire shape stays truthful; the FE never renders them.
  created_at?: string;
  updated_at?: string;
  // credential-group internal shares commission (2026-12-13): optional
  // integer share map keyed by CREDENTIAL ID (0..1e9, 0 = parked). Omitted
  // / null = legacy (each member gets the group ref weight, aggregate
  // ref x N); `{}` = explicit clear back to legacy; populated = split the
  // group's ref weight by S_i / sum(S). This is NOT CredentialRef.weight
  // and NOT GroupMember.Weight — never alias or unify the two lanes.
  member_shares?: Record<string, number> | null;
}

// FE view model enriching a member id with its credential metadata for
// rendering (derived client-side from the credentials list; NOT a wire
// type). Exists so the picker/list never re-derives labels inline.
export interface CredentialGroupMember {
  credential_id: string;
  provider: string;
  label: string;
}

export interface LoopDetectionConfig {
  enabled: boolean;
  shadow_mode: boolean;
  message_window: number;
  action_window: number;
  exact_match_count: number;
  similarity_threshold: number;
  min_tokens_for_simhash: number;
  action_repeat_count: number;
  oscillation_count: number;
  min_tokens_for_analysis: number;
  // Phase 3
  thinking_min_tokens: number;
  trigram_threshold: number;
  max_cycle_length: number;
  reasoning_model_patterns: string[];
  reasoning_trigram_threshold: number;
}

export interface ToolRepairConfig {
  enabled: boolean;
  strategies: string[];
  max_arguments_size: number;       // in bytes
  max_tool_calls_per_response: number;
  log_original: boolean;
  log_repaired: boolean;
  fixer_model: string;
  fixer_timeout: number;            // in seconds
}

export interface AppConfig {
  version: string;
  port: number;
  idle_timeout: string;
  stream_deadline: string;
  max_generation_time: string;
  // Race retry configuration (new)
  race_retry_enabled: boolean;
  race_parallel_on_idle: boolean;
  race_max_parallel: number;
  race_max_buffer_bytes: number;
  // Sticky last-success race ordering (default OFF)
  sticky_last_success_enabled: boolean;
  loop_detection: LoopDetectionConfig;
  tool_repair: ToolRepairConfig;
  updated_at: string;
  // Raw upstream response logging
  log_raw_upstream_response?: boolean;
  log_raw_upstream_on_error?: boolean;
  log_raw_upstream_max_kb?: number;
  // Stream buffer configuration
  max_stream_buffer_size?: number;
  buffer_storage_dir?: string;
  buffer_max_storage_mb?: number;
  // SSE configuration
  sse_heartbeat_enabled?: boolean;
  // Idle termination configuration
  idle_termination_enabled?: boolean;
  idle_termination_timeout?: string;
  // wi-7769a812 part 2 / USER RULING D3: upstream skip-cache TTL —
  // how long a limit-class upstream failure (429/402 family) benches
  // its (credential|provider, model) pair. Duration string, default
  // "60s"; never applied to 5xx.
  upstream_skip_cache_ttl?: string;
  // Deprecated - kept for backward compatibility with older backend versions
  max_idle_retries?: number;
  max_generation_retries?: number;
  shadow_retry_enabled?: boolean;
}

export interface ConfigUpdateResponse extends AppConfig {
  restart_required: boolean;
  changed_fields?: string[];
}

// Legacy alias for backward compatibility
export type ProxyConfig = AppConfig;

export type InternalProvider = 'openai' | 'zhipu' | 'azure' | 'zai' | 'minimax' | '9router' | 'grok' | 'deepseek' | 'opencode' | 'opencode-go' | 'typesafe' | 'lightllm' | 'openrouter';

/** ApiType is the upstream wire protocol of a model — a MODEL-LEVEL property
 *  (dual-wire ruling, wi-2ff031d4): it applies to this row on EVERY leg — the
 *  primary upstream and the secondary model share it. Main =
 *  normalizeApiType(api_type) ALWAYS (secondary present or not); the
 *  secondary leg INHERITS the row's api_type; a fallback hop uses the LANDED
 *  row's api_type (not a property of this row). */
export type ApiType = 'chat_completions' | 'responses';

export interface Model {
  id: string;
  name: string;
  enabled: boolean;
  fallback_chain: string[];
  truncate_params?: string[];
  // Additive kind discriminator (Phase 4 / ImgGen Commission — 2026-10-05;
  // extended with 'decision' in the Decision Commission 2026-10-15;
  // extended with 'group' in the load-balance-groups commission 2026-10-16).
  // "image-gen" pins the model to the /v1/image_generation route and the
  // MiniMax-only validator. "decision" pins the model to /v1/decisions
  // and the openai/typesafe validator. "group" marks a virtual
  // load-balancing group (members + optional ID-space claim; plan §6.5).
  // Absent / "chat" is the legacy default.
  // Optional so existing chat models keep working without a migration.
  kind?: 'chat' | 'image-gen' | 'decision' | 'group';
  // Additive internal_provider typing drift fix (R10 from phase2-plan.md).
  // The chat tab already renders this value via ModelsTab.tsx:175 but the
  // FE interface did not declare it. Optional because not every model has
  // an internal upstream and the BE may omit the field for chat-shaped rows.
  internal_provider?: InternalProvider;
  // Internal upstream fields
  internal?: boolean;
  // Multi-credential load balancing (Phase 4). The first entry is the primary
  // credential; all entries must share a provider. Server stamps `position`
  // from the slice index, so the client may include it or omit it.
  credentials?: CredentialRef[];
  internal_api_key?: string;   // Display only, write-only
  internal_base_url?: string; // Base URL override (optional)
  internal_model?: string;     // Actual model name at provider
  secondary_upstream_model?: string; // Alternative upstream model for retries
  // Upstream wire protocol — MODEL-LEVEL (dual-wire ruling, wi-2ff031d4).
  // Applies to this row on EVERY leg — the primary upstream and the secondary
  // model share it: main = normalizeApiType(api_type) ALWAYS (secondary
  // present or not), the secondary leg INHERITS the row's api_type, and a
  // fallback hop uses the LANDED row's api_type.
  // 'chat_completions' (default) = /v1/chat/completions; 'responses' = /v1/responses.
  // Absent/null/empty resolves to 'chat_completions' (legacy default, no migration).
  api_type?: ApiType;
  // Release stream chunk deadline
  release_stream_chunk_deadline?: string; // Duration string (e.g., "1m50s", "2m30s")
  // Peak hour configuration
  peak_hour_enabled?: boolean;
  peak_hour_start?: string;        // 'HH:MM' format
  peak_hour_end?: string;          // 'HH:MM' format
  peak_hour_timezone?: string;     // UTC offset string like '+7', '-5', '+5.5'
  peak_hour_model?: string;        // Alternative upstream model name
  // Group membership + ID-space claim (load-balance-groups commission /
  // migration 031): kind=='group' rows only, mirroring the Go
  // Model.Members / ShadowModelID wire tags (both omitempty). Members
  // are PROXY MODEL IDs of existing models OF THE GROUP'S LANE
  // (chat-kind, decision-kind or image-gen-kind — the lane is inferred
  // from the members, never persisted; flat — no group-as-member);
  // shadow_model_id optionally claims one existing lane model's ID so
  // requests for it route to the group (plan §3.4).
  members?: GroupMember[];
  shadow_model_id?: string;
}

// Narrowed Model alias for image-gen rows. The FE consumes this in
// ImgGenModelsTab and ImgGenModelForm so a chat row can never leak
// into the image-gen surface. Server-side filter (?kind=image-gen) is
// the source of truth; the narrow type is a belt-and-suspenders check.
export type ImgGenModel = Model & { kind: 'image-gen' };

// Narrowed Model alias for decision rows (Decision Commission — 2026-10-15).
// Server-side filter (?kind=decision) is the source of truth; the narrow type
// is a belt-and-suspenders check so a chat row can never leak into the
// DecisionModelsTab / DecisionModelForm surface.
export type DecisionModel = Model & { kind: 'decision' };

// GroupLane — which lane a group (and therefore each of its members)
// belongs to. 'chat' is the legacy default lane: a model row with an
// absent / "" kind IS chat (the server's legacy-kind normalisation).
// 'decision' is the decision-model lane. 'image-gen' is the
// image-generation lane (the imggen-groups commission — the lane
// vocabulary mirrors the server's models.GroupLane constants
// literally, so the lane VALUE equals the model-kind value).
//
// Additive only — no existing type changes. The lane is NEVER
// persisted and NEVER travels on the wire (ruling D-2): it is
// INFERRED at display time from the group's current member rows (see
// components/config/groupLane.ts), and the server stays authoritative
// on every write.
export type GroupLane = 'chat' | 'decision' | 'image-gen';

// GroupMember — one (model, weight) entry of a group's flat member list
// (load-balance-groups / Round-2 membership pivot). JSON tags mirror the
// Go GroupMember struct verbatim: `model_id` references models.id of an
// EXISTING model OF THIS GROUP'S LANE (chat-kind or decision-kind — an
// absent / "" kind counts as chat; app-level FK, G3; groups carry no
// credentials); `weight` is a positive float driving the sticky weighted
// picker (higher = picked more often; G3: weight > 0).
//
// group-backup-members: `backup_only` (optional, defaults to false)
// flags the member as a recourse-tier candidate picked ONLY after
// every default member in the request's exclusion set has failed
// (D1). Two-tier member pools per group: defaults always served
// first, backups consulted only when defaults exhaust. Absent
// ⇒ default member (D7 backward compat — pre-existing groups with
// no flag round-trip identically).
export interface GroupMember {
  model_id: string;
  weight: number;
  backup_only?: boolean;
}

// Narrowed Model alias for group rows (load-balance-groups — 2026-10-16 /
// plan §6.5). Server-side filter (?kind=group) is the source of truth; the
// narrow type is a belt-and-suspenders check so a chat row can never leak
// into the GroupModelsTab / GroupModelForm surface.
export type GroupModel = Model & { kind: 'group' };

export interface ApiToken {
  id: string;
  name: string;
  token?: string;         // Only returned once on creation
  prefix: string;        // e.g., "sk-proxy-***"
  expires_at?: string;    // ISO date or null
  created_at: string;
  last_used_at?: string;
  // MODEL grant axis — TRI-STATE on the wire (token-scope contract, plan
  // §2.8 / BE pkg/ui/server.go:2490-2506):
  //   key MISSING or explicit `null` => ABSENT => no allow-list on this axis
  //                                     => UNRESTRICTED (wildcard)
  //   []                             => PRESENT-EMPTY => grants NOTHING on
  //                                     this axis (NEVER wildcard)
  //   [ids...]                       => PRESENT with exactly those ids
  //
  // `null` is NOT "denied" and `[]` is NOT "unrestricted" — they are
  // opposites. The BE always populates the axis with a NON-NIL *[]string,
  // so Go's `omitempty` never drops the key: an ABSENT axis arrives as an
  // explicit `null`, never as a missing key. Read it defensively anyway
  // (`?? null`) so an older BE that omits the key reads as ABSENT.
  allowed_models: string[] | null;
  // GROUP grant axis — same tri-state and same reading rules as
  // allowed_models above: missing/null = ABSENT (unrestricted),
  // [] = PRESENT-empty (grants nothing), ids = PRESENT.
  // Optional because a pre-token-scope BE payload simply has no such key.
  allowed_groups?: string[] | null;
  // Defensive, read-only fail-closed flags.
  //
  // The BE's auth layer carries ModelsInvalid / GroupsInvalid on the
  // AuthToken struct (pkg/auth/token.go:48-49): a grant column that exists
  // but cannot be read (malformed JSON, unknown driver type, empty string)
  // is INVALID => DENY-ALL on that axis, never wildcard. The admin DTO
  // `TokenResponse` (pkg/ui/server.go) emits BOTH flags on every token
  // echo (list + create), so `false` is explicit. They are still read
  // defensively (`=== true`) so an older BE that omits the keys behaves
  // as "no information", never as "valid".
  allowed_models_invalid?: boolean;
  allowed_groups_invalid?: boolean;
}

export interface Message {
  role: 'user' | 'assistant' | 'system';
  content: string;
  thinking?: string;
  tool_calls?: ToolCall[];
}

export interface ToolCall {
  id: string;
  type: 'function';
  function: {
    name: string;
    arguments: string;
  };
}

export interface UpstreamRequestStatus {
  main: 'success' | 'failed' | 'not_started';
  second: 'success' | 'failed' | 'not_started';
  fallback: 'success' | 'failed' | 'not_started';
}

// Lightweight metadata projection of a request, as returned by the
// default `GET /fe/api/requests` list endpoint. Designed to be cheap to
// serialize/parse so the list can be polled frequently. Full conversation
// bodies live on `RequestDetail` and require the `?include=messages`
// variant (`GET /fe/api/requests?include=messages`) or the
// `GET /fe/api/requests/{id}` detail endpoint.
export interface RequestListItem {
  id: string;
  model: string;
  status: 'running' | 'completed' | 'failed' | 'retrying';
  startTime: string;
  duration: string;
  retries: number;
  error?: string;
  // Original request metadata
  original_model?: string;
  is_stream?: boolean;
  fallback_used?: string[];
  // Tool call / thinking are NOT included in the list projection.
  // Application tag for grouping/filtering
  app_tag?: string;
  // Upstream request status tracking (for race retry)
  upstream_requests?: UpstreamRequestStatus;
  // Conversation size metadata (list projection only — no message bodies)
  message_count?: number;
  total_size_bytes?: number;
}

// Full request shape including conversation bodies. Returned by:
//   * `GET /fe/api/requests/{id}`  (always includes messages)
//   * `GET /fe/api/requests?include=messages`  (legacy / opt-in full list)
export interface Request extends RequestListItem {
  // Optional in list context (omitted by default), required in detail context.
  messages?: Message[];
  // Full request parameters (only present with include=messages or /{id}).
  parameters?: Record<string, unknown>;
  // Tool call / thinking surfaces on the full shape (kept for back-compat
  // with consumers that still expect them inline). New code should read
  // them out of `messages[*].tool_calls` / `messages[*].thinking`.
  tool_calls?: ToolCall[];
  thinking?: string;
}

export interface RequestDetail extends Request {
  // Detail is the only shape that always carries the full conversation.
  messages: Message[];
  parameters?: Record<string, unknown>;
}

export type EventType =
  | 'request_started'
  | 'request_completed'
  | 'response_logged'
  | 'retry_attempt'
  | 'error_max_upstream_error_retries'
  | 'timeout_idle'
  | 'error'
  | 'upstream_error'
  | 'upstream_error_status'
  | 'upstream_error_status_retry'
  | 'stream_error'
  | 'stream_error_chunk'
  | 'stream_error_after_headers'
  | 'error_deadline_exceeded'
  | 'stream_ended_unexpectedly'
  | 'fallback_triggered'
  | 'all_models_failed'
  | 'auth_failed'
  | 'loop_detected'
  | 'loop_interrupted'
  | 'tool_repair'
  | 'stream_chunk_deadline'
  // Stream normalize events (new)
  | 'stream_normalize'
  | 'client_disconnected'
  | 'client_disconnected_during_retry'
  | 'client_disconnected_during_scan'
  | 'client_disconnected_during_buffering'
  | 'client_disconnected_during_stream'
  | 'client_disconnected_during_internal'
  // Race retry events (new)
  | 'race_started'
  | 'race_spawn'
  | 'race_winner_selected'
  | 'race_all_failed'
  | 'race_request_failed'
  | 'race_secondary_model_used'
  // Model credential failover (multi-credential load balancing + layered credential fallback)
  | 'model_credential_failover'
  // Shadow retry events (deprecated - kept for backward compatibility)
  | 'shadow_retry_started'
  | 'shadow_retry_won'
  | 'shadow_retry_failed'
  | 'shadow_retry_lost'
  // Load-balance group fallback / member failure observability
  | 'group_fallback_attempted'
  | 'group_fallback_advanced'
  | 'group_fallback_exhausted'
  | 'group_member_failed'
  // Model-layer chain-fallback observability (wi-4d2c8e17 LABELS)
  | 'model_failed'
  | 'model_fallback_attempted'
  | 'model_fallback_advanced'
  | 'model_fallback_exhausted'
  | 'internal_error';

export interface EventData {
  id?: string;
  timeout?: string;
  attempt?: number;
  error?: string;
  status?: number;
  // Fallback fields
  from_model?: string;
  to_model?: string;
  // Error/failure reason. On model_credential_failover events (layered
  // credential fallback) this carries the failure CLASS vocabulary:
  // 'rate_limit' (429-style) | 'quota_exceeded' (402 / insufficient
  // credit); on race_spawn cred_failover rows see `trigger` instead.
  reason?: string;
  // Loop detection fields
  request_id?: string;
  strategy?: string;
  severity?: string;
  evidence?: string;
  confidence?: number;
  pattern?: string[];
  repeat_count?: number;
  shadow_mode?: boolean;
  // Stream error debug fields
  raw_data?: string;
  buffer_size?: number;
  buffer_id?: string;  // Link to buffer file instead of inline preview
  // Stream chunk deadline fields
  deadline?: string;
  elapsed?: string;
  // Stream normalize fields
  normalizer?: string;
  provider?: string;
  description?: string;
  // Tool repair fields
  total_tool_calls?: number;
  repaired?: number;
  failed?: number;
  strategies_used?: string[];
  duration?: string;
  details?: RepairDetail[];
  // Shadow retry fields (deprecated)
  model?: string;
  main_model?: string;
  internal?: boolean;
  // Load-balance group fallback fields
  group_id?: string;       // Owning group (group_fallback_* / group_member_failed)
  member_id?: string;      // The group member the event is about
  from_member?: string;    // Member that failed / was advanced past
  to_member?: string;      // Member the fallback advanced to
  // Response logging fields
  request_body_id?: string; // Correlation ID for request body
  size_bytes?: number;      // Size of logged response
  // Race retry fields (new)
  models?: string[];           // For race_started
  request_index?: number;      // For race_spawn
  type?: string;               // Request type: main, second, fallback
  trigger?: string;            // Spawn trigger: 'main_error' | 'idle_timeout' | 'rate_limit' | 'quota_exceeded' (the last two on cred_failover rows)
  reason_class?: string;       // Classification token (race-error-reason-classification)
  reason_status?: number;      // Upstream HTTP status when attributable
  winner_index?: number;       // For race_winner_selected
  winner_type?: string;        // main, second, fallback
  winner_model?: string;       // Model ID of winner
  duration_ms?: number;        // Race duration in milliseconds
  buffer_bytes?: number;       // Winner's buffer size
  total_attempts?: number;     // For race_all_failed
  // Model credential failover fields (layered credential fallback)
  model_id?: string;           // The model whose credential pool rotated
  from_credential_id?: string; // The credential that failed
  to_credential_id?: string;   // The reselected credential
  retry_after_ms?: number;     // Upstream Retry-After (0 when absent)
  cooldown_ms?: number;        // Seeded cooldown for the class
  attempt_index?: number;      // GLOBAL attempt count across the whole request (all models + credential rotations, 1-based) — not a per-model rotation index
  credential_id?: string;      // For race_spawn cred_failover rows: the pre-resolved reselected credential (rate_limit AND quota_exceeded rows)
}

// Repair detail for tool repair events
export interface RepairDetail {
  tool_name: string;
  success: boolean;
  strategies?: string;
  error?: string;
}

export interface Event {
  type: EventType;
  timestamp: number;
  data: EventData | null;
}

// UI State Types
export interface AppState {
  selectedRequestId: string | null;
  autoScroll: boolean;
  showConfig: boolean;
}

// UsageDataRow represents a single row of usage data.
// hour_bucket can be either "2026-03-30T14" (hourly) or "2026-03-30" (daily)
export interface UsageDataRow {
  token_name: string;
  token_id: string;
  hour_bucket: string;
  request_count: number;
  prompt_tokens: number;
  completion_tokens: number;
  total_tokens: number;
}

// Backward compatibility alias
export type HourlyUsageRow = UsageDataRow;

export interface UsageTotals {
  request_count: number;
  prompt_tokens: number;
  completion_tokens: number;
  total_tokens: number;
}

export interface UsageResponse {
  token_id?: string;
  from: string;
  to: string;
  view: 'hourly' | 'daily';
  data: UsageDataRow[];
  totals: UsageTotals;
}

export interface UsageToken {
  token_id: string;
  name: string;
  total_requests: number;
  total_tokens: number;
}

export interface UsageGrandTotal {
  total_requests: number;
  total_prompt_tokens: number;
  total_completion_tokens: number;
  total_tokens: number;
  peak_hour?: string;
  peak_hour_requests?: number;
}

export interface UsageSummary {
  from: string;
  to: string;
  tokens: {
    token_id: string;
    name: string;
    total_requests: number;
    total_prompt_tokens: number;
    total_completion_tokens: number;
    total_tokens: number;
  }[];
  grand_total: UsageGrandTotal;
}

// ModelUsageDataRow represents a single row of model usage data.
export interface ModelUsageDataRow {
  model_id: string;
  model_name: string;
  hour_bucket: string;
  request_count: number;
  prompt_tokens: number;
  completion_tokens: number;
  total_tokens: number;
}

export interface ModelUsageResponse {
  from: string;
  to: string;
  view: 'hourly' | 'daily';
  data: ModelUsageDataRow[];
  models: { model_id: string; model_name: string }[];
}

// MCP Server types
export interface MCPServer {
  id: string;
  name: string;
  description: string;
  upstream_url: string;
  transport_type: 'sse' | 'streamable_http';
  auth_type: 'none' | 'bearer' | 'basic' | 'api_key';
  auth_token?: string;
  headers: string;
  enabled: boolean;
  created_at: string;
  updated_at: string;
}

// Request payload for creating a new MCP server (requires user-provided id)
export interface CreateMCPServerRequest {
  id: string;
  name: string;
  description: string;
  upstream_url: string;
  transport_type: 'sse' | 'streamable_http';
  auth_type: 'none' | 'bearer' | 'basic' | 'api_key';
  auth_token?: string;
  headers: string;
  enabled: boolean;
}

export interface MCPServerStatus {
  enabled: boolean;
}

export interface MCPServerTestResult {
  success: boolean;
  latency_ms: number;
  transport: string;
  error?: string;
}

// ─────────────────────────────────────────────────────────────────────────────
// Decision-model TEST button (decision commission follow-up).
//
// The wire shape mirrors the Go DecisionTestResponse
// (pkg/ui/handlers_decision.go). ONE shape carries every outcome —
// the FE classifies a failure from `status` and never renders a raw
// upstream body.
// ─────────────────────────────────────────────────────────────────────────────

// DecisionTestAnswer is one answer of a decision test result. It
// mirrors the Go decision.Answer wire shape (pkg/decision/types.go):
// the `type` discriminator picks the populated fields — a predicate
// carries `probability`, while choice and score answers share the
// `probabilities` wire key (the choice entries carry `value`, the
// score entries carry `value` + `label`).
export interface DecisionTestAnswer {
  type: 'predicate' | 'choice' | 'score' | 'refusal';
  name?: string;
  // Predicate.
  probability?: number;
  // Choice.
  choice?: string;
  probabilities?: Array<{ value: unknown; probability: number; label?: string }>;
  confidence?: number;
  // Score.
  score?: number;
  // Refusal.
  refusal?: string;
}

// DecisionTestUsage is the typed usage block of a decision test.
export interface DecisionTestUsage {
  input_tokens: number;
  output_tokens: number;
  total_tokens: number;
}

// DecisionTestResult is the result of ONE decision-model test probe.
//
//   - success: the decision answered — `model` + `answers` (+ usage).
//   - failure: `status` is the classification status (the UPSTREAM
//     status when the upstream answered with an error status — 402
//     insufficient funds / 429 rate limited / 401 auth / 422 endpoint
//     unavailable), `error` carries the upstream's own short message
//     (never a raw body dump). `relay_status` preserves the decision
//     adapter's Outcome.RelayStatus verbatim and `upstream_status`
//     the raw upstream status.
export interface DecisionTestResult {
  success: boolean;
  model?: string;
  provider?: string;
  credential_id?: string;
  answers?: DecisionTestAnswer[];
  usage?: DecisionTestUsage;
  status: number;
  relay_status?: number;
  upstream_status?: number;
  error?: string;
  reason?: string;
}

// ImgGenTestResult is the result of ONE image-generation test probe.
//
//   - success: the upstream produced at least one image —
//     `image_urls` carries the upstream's CDN URLs verbatim (the FE
//     renders them directly: no second proxy hop, no base64) and
//     `image_count` carries the number of rendered images.
//   - failure: `status` is the classification status (the UPSTREAM
//     status when the upstream answered with an error status — 401
//     auth / 402 funds / 429 rate limited), `code` is the stable
//     machine-readable slug of the class (the FE prefers it over the
//     status label when it knows it), and `error` carries the
//     upstream's own short message (never a raw body dump).
//
// WIRE-ONLY / DIAGNOSTIC members (present on the wire, NOT rendered
// by the image-gen tab): `credential_id`, `success_count`,
// `failed_count`, `relay_status`, `upstream_status` and `reason`.
// `success_count` / `failed_count` carry the upstream's counters — the
// tab renders only `image_count`.
export interface ImgGenTestResult {
  success: boolean;
  model?: string;
  provider?: string;
  /** WIRE-ONLY / diagnostic — not rendered by the tab. */
  credential_id?: string;
  image_urls?: string[];
  /** The operator-visible counter (the tab renders this one). */
  image_count?: number;
  /** WIRE-ONLY / diagnostic — the upstream's counter, not rendered. */
  success_count?: number;
  /** WIRE-ONLY / diagnostic — the upstream's counter, not rendered. */
  failed_count?: number;
  status: number;
  /** WIRE-ONLY / diagnostic — the adapter's relay status, not rendered. */
  relay_status?: number;
  /** WIRE-ONLY / diagnostic — the raw upstream status, not rendered. */
  upstream_status?: number;
  code?: string;
  error?: string;
  /** WIRE-ONLY / diagnostic — the adapter's reason, not rendered. */
  reason?: string;
  duration_ms?: number;
}
