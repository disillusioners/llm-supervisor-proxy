package database

// ─────────────────────────────────────────────────────────────────────────────
// store.go — the database-backed configuration manager (config.ManagerInterface)
// ─────────────────────────────────────────────────────────────────────────────
//
// What this file owns:
//
//   - ConfigManager ................... the DB twin of pkg/config.Manager:
//                                         Get / Save / Load / validation and
//                                         the event-bus publishes on change.
//   - Partial-PUT merging ............. mergeConfig + the isXProvided family
//                                         probes. The FE/API decodes into a
//                                         FRESH zero-filled config.Config, so
//                                         a bool false is indistinguishable
//                                         from "not sent" — that asymmetry is
//                                         the whole reason these probes exist.
//   - Getters ......................... the ManagerInterface accessor set, one
//                                         RLock-guarded read each.
//
// Companion files:
//
//   - init.go / migrate.go / sqlc/: schema + migration registry.
//   - models_manager.go, store_group*.go: the models + group engines (the
//     ConfigManager itself never resolves credentials or members).
//   - mock_store.go: the MockConfigManager twin used by tests.
//
// Size rationale: this file sits in the 2000-line band because the config
// surface is ONE contract: every accessor, every merge probe, and every
// validation rule has to agree on the same field semantics, and the merge
// probes are only correct in relation to each other (a new bool that joins
// the wrong probe silently clobbers its siblings). Splitting by field family
// would put those mutually-dependent probes in different files and make the
// clobber reasoning much weaker than the line count saves.
// TRIPWIRE: if this file passes ~3200 lines, split the GETTER block out
// FIRST — it is mechanical and carries no merge semantics.
// ─────────────────────────────────────────────────────────────────────────────

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/config"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/credentiallb"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/crypto"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/events"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/grouplb"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/toolrepair"
)

// ConfigManager implements config.ManagerInterface using database storage
type ConfigManager struct {
	store    *Store
	qb       *QueryBuilder
	mu       sync.RWMutex
	cfg      config.Config
	readOnly bool
	eventBus *events.Bus
}

// NewConfigManager creates a new database-backed config manager
func NewConfigManager(store *Store, eventBus *events.Bus) (*ConfigManager, error) {
	cm := &ConfigManager{
		store:    store,
		qb:       NewQueryBuilder(store.Dialect),
		eventBus: eventBus,
	}
	if err := cm.Load(); err != nil {
		return nil, err
	}
	return cm, nil
}

// Load initializes configuration from database
func (m *ConfigManager) Load() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Start with defaults
	cfg := config.Defaults

	// Try to load from database using the new config_json column
	var configJSON string
	err := m.store.DB.QueryRowContext(context.Background(), m.qb.SelectConfig()).Scan(&configJSON)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// No config in DB, use defaults with ENV overrides
			cfg = config.ApplyEnvOverrides(cfg)
			m.cfg = cfg
			return nil
		}
		return fmt.Errorf("failed to query config: %w", err)
	}

	// Unmarshal JSON into config
	if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil {
		// Corrupted JSON - use defaults
		log.Printf("Warning: failed to unmarshal config JSON: %v, using defaults", err)
		cfg = config.Defaults
	}

	// Apply environment variable overrides (env > database > defaults)
	cfg = config.ApplyEnvOverrides(cfg)

	m.cfg = cfg
	return nil
}

// mergeConfig merges incoming config with existing config, preserving values
// for fields that weren't sent by the frontend. The frontend sends either:
// - Proxy settings only (no loop_detection)
// - Loop detection settings only (no proxy settings)
// We detect which case by checking for non-zero values.
func mergeConfig(existing, incoming config.Config) config.Config {
	result := existing // Start with existing config

	// Proxy settings: update if incoming has non-zero values
	// (remove-external-upstream P1 task 8 / approver B3: the
	// retired upstream-URL / upstream-credential merge rows are GONE with the
	// retired config fields.)
	// Port: 0 means not sent (0 is invalid anyway)
	if incoming.Port != 0 {
		result.Port = incoming.Port
	}
	// IdleTimeout: 0 means not sent (0 is invalid per validation)
	if incoming.IdleTimeout != 0 {
		result.IdleTimeout = incoming.IdleTimeout
	}
	// StreamDeadline: 0 means not sent
	if incoming.StreamDeadline != 0 {
		result.StreamDeadline = incoming.StreamDeadline
	}
	// MaxGenerationTime: 0 means not sent
	if incoming.MaxGenerationTime != 0 {
		result.MaxGenerationTime = incoming.MaxGenerationTime
	}

	// MaxStreamBufferSize: update if incoming differs from existing (it's always sent with proxy settings)
	if incoming.MaxStreamBufferSize != 0 {
		result.MaxStreamBufferSize = incoming.MaxStreamBufferSize
	}

	// Race retry
	// Check if any race retry field was provided (not just RaceMaxParallel)
	// We check multiple fields to detect if race_retry was intentionally sent
	if isRaceRetryProvided(incoming) {
		result.RaceRetryEnabled = incoming.RaceRetryEnabled
		// Sticky last-success rides the FAMILY block: a family-bearing
		// PUT (the FE proxy-Apply payload, which is mandatory-complete
		// since the sticky FE delta) is authoritative for BOTH setting
		// and clearing sticky, exactly like its race siblings.
		result.StickyLastSuccessEnabled = incoming.StickyLastSuccessEnabled
		result.RaceParallelOnIdle = incoming.RaceParallelOnIdle
		result.RaceMaxParallel = incoming.RaceMaxParallel
		result.RaceMaxBufferBytes = incoming.RaceMaxBufferBytes
	}

	// Sticky last-success STANDALONE true-only enable, DELIBERATELY
	// OUTSIDE the family block (B1 clobber guard): an API-only PUT of
	// {"sticky_last_success_enabled": true} turns the flag ON without
	// firing the family merge, so the zero-filled incoming config can
	// never zero RaceMaxParallel / RaceMaxBufferBytes or clear
	// RaceRetryEnabled / RaceParallelOnIdle as a side effect.
	// isRaceRetryProvided stays untouched: a false value is
	// indistinguishable from "not sent" for booleans, so a
	// sticky-only false is dropped (documented residual, identical to
	// {"race_retry_enabled": false}-alone today; the FE path is the
	// supported clear).
	if incoming.StickyLastSuccessEnabled {
		result.StickyLastSuccessEnabled = true
	}

	// Idle termination: check if idle termination config was provided
	if isIdleTerminationProvided(incoming) {
		result.IdleTerminationEnabled = incoming.IdleTerminationEnabled
		if incoming.IdleTerminationTimeout != 0 {
			result.IdleTerminationTimeout = incoming.IdleTerminationTimeout
		}
	}

	// Loop detection: check if any loop detection field was set
	// We check multiple fields to detect if loop_detection was intentionally sent
	if isLoopDetectionProvided(incoming.LoopDetection) {
		result.LoopDetection = mergeLoopDetectionConfig(existing.LoopDetection, incoming.LoopDetection)
	}

	// Tool repair: check if any tool repair field was set
	if isToolRepairProvided(incoming.ToolRepair) {
		result.ToolRepair = mergeToolRepairConfig(existing.ToolRepair, incoming.ToolRepair)
	}

	// Raw upstream response logging: check if any field was set
	if incoming.LogRawUpstreamResponse || incoming.LogRawUpstreamOnError || incoming.LogRawUpstreamMaxKB != 0 {
		result.LogRawUpstreamResponse = incoming.LogRawUpstreamResponse
		result.LogRawUpstreamOnError = incoming.LogRawUpstreamOnError
		if incoming.LogRawUpstreamMaxKB != 0 {
			result.LogRawUpstreamMaxKB = incoming.LogRawUpstreamMaxKB
		}
	}

	// wi-7769a812 part 2 / USER RULING D3: skip-cache TTL. 0 means
	// not sent (same 0-means-not-sent shape as StreamDeadline /
	// IdleTimeout — a zero-clearing PUT cannot disable the skip cache,
	// it would only fall back to the 60s default at the Clone seam).
	if incoming.UpstreamSkipCacheTTL != 0 {
		result.UpstreamSkipCacheTTL = incoming.UpstreamSkipCacheTTL
	}
	// wi-4d2c8e17 / ruling 2: model-layer TTL — same 0-means-not-sent
	// shape (a zero-clearing PUT falls back to the 30m default at the
	// Clone seam rather than disabling the model layer).
	if incoming.ModelSkipCacheTTL != 0 {
		result.ModelSkipCacheTTL = incoming.ModelSkipCacheTTL
	}

	// Hash-sticky conversation bindings: same 0-means-not-sent shape
	// (a zero-clearing PUT preserves the existing TTL rather than
	// disabling the layer; if BOTH sides are zero — a stored config
	// predating the knob — the boot seam's SetBindingTTL ignores the
	// zero and the engine keeps its 30m constructor default).
	if incoming.GroupBindingTTL != 0 {
		result.GroupBindingTTL = incoming.GroupBindingTTL
	}
	if incoming.ModelBindingTTL != 0 {
		result.ModelBindingTTL = incoming.ModelBindingTTL
	}

	return result
}

// isLoopDetectionProvided checks if loop detection config was explicitly provided
// by looking for any non-zero field values (excluding booleans which default to false)
func isLoopDetectionProvided(ld config.LoopDetectionConfig) bool {
	// Check if any non-boolean field has a non-zero value
	// We don't check Enabled/ShadowMode because false is a valid value but also the zero value
	return ld.MessageWindow != 0 ||
		ld.ActionWindow != 0 ||
		ld.ExactMatchCount != 0 ||
		ld.SimilarityThreshold != 0 ||
		ld.MinTokensForSimHash != 0 ||
		ld.ActionRepeatCount != 0 ||
		ld.OscillationCount != 0 ||
		ld.MinTokensForAnalysis != 0 ||
		ld.ThinkingMinTokens != 0 ||
		ld.TrigramThreshold != 0 ||
		ld.MaxCycleLength != 0 ||
		ld.ReasoningTrigramThreshold != 0 ||
		len(ld.ReasoningModelPatterns) > 0
}

// mergeLoopDetectionConfig merges loop detection settings
// All fields from incoming are copied (frontend sends complete loop_detection object)
func mergeLoopDetectionConfig(existing, incoming config.LoopDetectionConfig) config.LoopDetectionConfig {
	return incoming
}

// isToolRepairProvided checks if tool repair config was explicitly provided
// by looking for any non-zero field values (excluding booleans which default to false)
func isToolRepairProvided(tr toolrepair.Config) bool {
	// Check if any non-boolean field has a non-zero value
	// We don't check Enabled/LogOriginal/LogRepaired because false is valid but also zero value
	return len(tr.Strategies) > 0 ||
		tr.MaxArgumentsSize != 0 ||
		tr.MaxToolCallsPerResponse != 0 ||
		tr.FixerModel != "" ||
		tr.FixerTimeout != 0
}

// mergeToolRepairConfig merges tool repair settings
// All fields from incoming are copied (frontend sends complete tool_repair object)
func mergeToolRepairConfig(existing, incoming toolrepair.Config) toolrepair.Config {
	return incoming
}

// isRaceRetryProvided checks if race retry config was explicitly provided
// by looking for any non-zero field values (excluding booleans which default to false)
// This is similar to isLoopDetectionProvided and isToolRepairProvided patterns
func isRaceRetryProvided(cfg config.Config) bool {
	return cfg.RaceMaxParallel != 0 ||
		cfg.RaceMaxBufferBytes != 0 ||
		cfg.RaceRetryEnabled || // booleans are also checked since true is a valid intentional value
		cfg.RaceParallelOnIdle
}

// isIdleTerminationProvided checks if idle termination config was explicitly provided
func isIdleTerminationProvided(cfg config.Config) bool {
	return cfg.IdleTerminationEnabled || cfg.IdleTerminationTimeout != 0
}

// Get returns current configuration
func (m *ConfigManager) Get() config.Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

// GetPort returns the port
func (m *ConfigManager) GetPort() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.Port
}

// GetIdleTimeout returns the idle timeout
func (m *ConfigManager) GetIdleTimeout() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return time.Duration(m.cfg.IdleTimeout)
}

// GetStreamDeadline returns the stream deadline for race retry buffer caching
func (m *ConfigManager) GetStreamDeadline() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return time.Duration(m.cfg.StreamDeadline)
}

// GetMaxGenerationTime returns the max generation time
func (m *ConfigManager) GetMaxGenerationTime() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return time.Duration(m.cfg.MaxGenerationTime)
}

// GetImageGenTimeout returns the configured per-request deadline
// for /v1/image_generation (ImgGen Models commission / BE-T1).
// 0 means "use the package default" (the imggen handler's own
// default, applied at the handler seam).
func (m *ConfigManager) GetImageGenTimeout() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return time.Duration(m.cfg.ImageGenTimeout)
}

// GetImageGenGroupWalkTimeout returns the TOTAL walk budget of an
// image-gen GROUP request (imggen-groups commission / F-1 / D-17).
// 0 means "use the package default" (the imggen handler's own
// default, applied at the handler seam). HOT: the value is read per
// request — PUT /fe/api/config applies it without a restart.
func (m *ConfigManager) GetImageGenGroupWalkTimeout() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return time.Duration(m.cfg.ImageGenGroupWalkTimeout)
}

// GetDecisionTimeout returns the configured per-request deadline
// for /v1/decisions (Decision Models commission / §3.7 / §8.1).
// 0 means "use the package default" (the decision handler's own
// default, applied at the handler seam — config.Defaults sets
// 30s).
func (m *ConfigManager) GetDecisionTimeout() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return time.Duration(m.cfg.DecisionTimeout)
}

// GetMaxStreamBufferSize returns the max stream buffer size in bytes
func (m *ConfigManager) GetMaxStreamBufferSize() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.MaxStreamBufferSize
}

// GetBufferStorageDir returns the buffer storage directory
func (m *ConfigManager) GetBufferStorageDir() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.BufferStorageDir
}

// GetBufferMaxStorageMB returns the max buffer storage in MB
func (m *ConfigManager) GetBufferMaxStorageMB() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.BufferMaxStorageMB
}

// GetLoopDetection returns the loop detection configuration
func (m *ConfigManager) GetLoopDetection() config.LoopDetectionConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.LoopDetection
}

// GetRaceRetryEnabled returns whether race retry is enabled
func (m *ConfigManager) GetRaceRetryEnabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.RaceRetryEnabled
}

// GetStickyLastSuccessEnabled returns whether sticky last-success race
// ordering is enabled
func (m *ConfigManager) GetStickyLastSuccessEnabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.StickyLastSuccessEnabled
}

// GetRaceParallelOnIdle returns whether to spawn parallel requests on idle timeout
func (m *ConfigManager) GetRaceParallelOnIdle() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.RaceParallelOnIdle
}

// GetRaceMaxParallel returns the max parallel requests
func (m *ConfigManager) GetRaceMaxParallel() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.RaceMaxParallel
}

// GetRaceMaxBufferBytes returns the max bytes per request buffer
func (m *ConfigManager) GetRaceMaxBufferBytes() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.RaceMaxBufferBytes
}

// GetLogRawUpstreamResponse returns whether to log successful upstream responses
func (m *ConfigManager) GetLogRawUpstreamResponse() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.LogRawUpstreamResponse
}

// GetLogRawUpstreamOnError returns whether to log failed/error upstream responses
func (m *ConfigManager) GetLogRawUpstreamOnError() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.LogRawUpstreamOnError
}

// GetLogRawUpstreamMaxKB returns the max KB per response to log
func (m *ConfigManager) GetLogRawUpstreamMaxKB() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.LogRawUpstreamMaxKB
}

// Save persists configuration to database and updates in-memory state
func (m *ConfigManager) Save(cfg config.Config) (*config.SaveResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.readOnly {
		return nil, errors.New("config is read-only")
	}

	// Merge incoming config with existing config to preserve fields not sent by frontend
	merged := mergeConfig(m.cfg, cfg)

	// Validate the merged config, not the partial incoming config
	if err := merged.Validate(); err != nil {
		return nil, fmt.Errorf("validation failed: %w", err)
	}

	// Detect changes that require restart
	result := &config.SaveResult{}
	if m.cfg.Port != merged.Port {
		result.RestartRequired = true
		result.ChangedFields = append(result.ChangedFields, "port")
	}

	// Set metadata
	merged.Version = config.ConfigVersion
	merged.UpdatedAt = time.Now().Format(time.RFC3339)

	// Marshal entire config to JSON
	configJSON, err := json.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal config: %w", err)
	}

	// Upsert config to database using the new config_json column
	_, err = m.store.DB.ExecContext(context.Background(), m.qb.UpsertConfig(), string(configJSON))
	if err != nil {
		return nil, fmt.Errorf("failed to save config to database: %w", err)
	}

	// Apply environment variable overrides (env always wins)
	merged = config.ApplyEnvOverrides(merged)

	// Update in-memory config
	m.cfg = merged

	// Publish config update event if event bus is wired
	if m.eventBus != nil {
		m.eventBus.Publish(events.Event{
			Type:      "config.updated",
			Timestamp: time.Now().Unix(),
			Data:      merged,
		})
	}

	return result, nil
}

// IsReadOnly returns true if the config cannot be written
func (m *ConfigManager) IsReadOnly() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.readOnly
}

// GetFilePath returns a description of the database connection
func (m *ConfigManager) GetFilePath() string {
	if m.store.Dialect == PostgreSQL {
		return "postgresql://[credentials-hidden]"
	}
	return "sqlite://" + m.store.dbPath
}

// dbModelRow represents a row from the models table
type dbModelRow struct {
	ID                         string
	Name                       string
	Enabled                    interface{} // Can be int64 (SQLite) or bool (PostgreSQL)
	FallbackChainJSON          string
	TruncateParamsJSON         string
	CreatedAt                  string
	UpdatedAt                  string
	ReleaseStreamChunkDeadline int64 // Deadline in milliseconds for releasing stream chunks
	// Internal upstream fields
	Internal        interface{} // Can be int64 (SQLite) or bool (PostgreSQL)
	CredentialsJSON string      // JSON array of CredentialRef; column = credentials_json (M-1)
	InternalBaseURL string      // Base URL override (optional)
	InternalModel   string
	// Peak hour configuration
	PeakHourEnabled  interface{} // Can be int64 (SQLite) or bool (PostgreSQL)
	PeakHourStart    string
	PeakHourEnd      string
	PeakHourTimezone string
	PeakHourModel    string
	// Secondary upstream model for retry logic
	SecondaryUpstreamModel string
	// Kind discriminator (migration 030): "" = chat (legacy rows carry
	// NULL, normalized to '' by coalesce(kind, '') in every SELECT),
	// "image-gen" = image (pkg/models.KindImageGen).
	Kind string
	// Group membership + ID-space claim (migration 031,
	// load-balance-groups): members_json = JSON []GroupMember
	// (empty for non-group rows); shadow_model_id = the optional
	// single claim ("" = none). Both normalized by coalesce on
	// read.
	MembersJSON   string
	ShadowModelID string
	// Model-level upstream wire protocol (migration 036,
	// responses-api-adapter; api-type-01: a MODEL-LEVEL property, NOT a
	// property of the secondary binding): "" = chat_completions, "responses"
	// = /v1/responses. Stored RAW (no normalization in the store — the
	// admin GET returns the persisted value; NormalizeAPIType is the
	// serve-path reader).
	APIType string
}

// dbCredentialRow represents a row from the credentials table
type dbCredentialRow struct {
	ID        string
	Provider  string
	APIKey    string
	BaseURL   string
	CreatedAt string
	UpdatedAt string
}

// isEnabled converts the Enabled field to bool (handles both SQLite int64 and PostgreSQL bool)
func (r *dbModelRow) isEnabled() bool {
	switch v := r.Enabled.(type) {
	case bool:
		return v
	case int64:
		return v != 0
	default:
		return false
	}
}

// isInternal converts the Internal field to bool
func (r *dbModelRow) isInternal() bool {
	switch v := r.Internal.(type) {
	case bool:
		return v
	case int64:
		return v != 0
	default:
		return false
	}
}

// isPeakHourEnabled converts the PeakHourEnabled field to bool
func (r *dbModelRow) isPeakHourEnabled() bool {
	switch v := r.PeakHourEnabled.(type) {
	case bool:
		return v
	case int64:
		return v != 0
	default:
		return false
	}
}

// RETIRED: the former ultimate-switching exclusion reader went away
// with the ultimate model subsystem (wi-7769a812 part 3); the
// former dbModelRow helper is gone. The retired column stays in the
// DB, inert (NOT NULL DEFAULT, migration 027 untouched); it is no
// longer SELECTed, INSERTed, or mapped.

// parseCredentialsJSON parses the credentials_json column into a
// []models.CredentialRef. House precedent (FallbackChainJSON /
// TruncateParamsJSON at 607-615 in the pre-Phase-1 file):
// unparseable / empty input yields an empty slice with no error
// — the column is app-level, not DB-enforced.
//
// The shadow `credential_id` column is NOT consulted here. Per the
// Phase 1 M-1 contract (technical-analysis.md §API Contract
// store-layer read-path), the application reads `credentials_json`
// only — the shadow exists for legacy binaries and external tooling.
func parseCredentialsJSON(raw string) []models.CredentialRef {
	if raw == "" || raw == "[]" {
		return []models.CredentialRef{}
	}
	var refs []models.CredentialRef
	if err := json.Unmarshal([]byte(raw), &refs); err != nil {
		// House precedent: treat unparseable as empty (no error).
		return []models.CredentialRef{}
	}
	if refs == nil {
		return []models.CredentialRef{}
	}
	return refs
}

// marshalCredentialsJSON serializes []models.CredentialRef into the
// JSON text stored in models.credentials_json. nil/empty slice
// yields `'[]'` (the column default; never NULL), matching the
// migration's NOT NULL DEFAULT '[]' invariant. Marshal failure
// falls back to `'[]'` so AddModel does not surface a JSON error
// to the caller — pre-Phase-1 models would write empty strings
// via the legacy field, which is the same effective shape.
// parseGroupMembersJSON parses the members_json column (migration
// 031) into a []models.GroupMember. House precedent
// (parseCredentialsJSON): unparseable / empty input yields nil
// with no error — the column is app-level, not DB-enforced. nil
// (not an empty slice) keeps the ModelConfig.Members omitempty
// wire shape clean for non-group rows.
func parseGroupMembersJSON(raw string) []models.GroupMember {
	if raw == "" || raw == "[]" {
		return nil
	}
	var members []models.GroupMember
	if err := json.Unmarshal([]byte(raw), &members); err != nil {
		return nil
	}
	return members
}

// marshalGroupMembersJSON serializes []models.GroupMember into the
// JSON text stored in models.members_json. nil/empty yields '[]'
// (never NULL — same invariant as credentials_json); marshal
// failure falls back to '[]' so AddModel does not surface a JSON
// error to the caller.
func marshalGroupMembersJSON(members []models.GroupMember) string {
	if len(members) == 0 {
		return "[]"
	}
	b, err := json.Marshal(members)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func marshalCredentialsJSON(refs []models.CredentialRef) string {
	if len(refs) == 0 {
		return "[]"
	}
	b, err := json.Marshal(refs)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// ModelsManager implements models.ModelsConfigInterface using database storage
//
// M-1 shadow-write contract (per technical-analysis.md §API Contract
// store-layer write-path, lines 905-934, and Round-2 reviewer punch-list #12):
//
// Every write that updates `credentials_json` MUST also write
// `credential_id = model.Credentials[0].CredentialID` (Go-evaluated
// shadow) in the same statement. The shadow is computed in Go, NOT
// extracted from JSON in SQL — the application binds
// `model.Credentials[0].CredentialID` to the `credential_id`
// placeholder, then writes both columns in one INSERT/UPDATE.
// The `json_extract(credentials_json, '$[0].credential_id')` form
// (PG: `credentials_json::JSONB -> 0 ->> 'credential_id'`) appears
// ONLY in the down-migration (`028_add_model_credentials.down.sql`)
// when re-deriving the shadow during rollback.
//
// The shadow is read ONLY by legacy binaries and external tooling;
// this application reads `credentials_json` only.
//
// When migration 029 lands (DROP INDEX + DROP COLUMN `credential_id`),
// the shadow write is removed in the same commit, the engine field
// thread, and the comments above (this contract and the Task 13
// test are deleted together).
//
// Phase 2 wiring: ModelsManager OWNS the credentiallb.Engine —
// constructed in NewModelsManager (30m absolute-lifetime TTL / 5m
// sweep / time-seeded RNG / 60s default cooldown), seeded via
// RebindFromStore for every persisted model at startup, invalidated
// after every successful credentials write, and exposed to Phase 3 via
// the typed Engine()
// accessor (for the proxy.NewHandler 7th constructor arg). The
// engine itself never imports pkg/events: ModelsManager subscribes
// to model.credentials.changed ON BEHALF of the engine (P2-3) and
// forwards events into engine method calls by re-reading the model.
type ModelsManager struct {
	store     *Store
	qb        *QueryBuilder
	mu        sync.RWMutex
	engine    *credentiallb.Engine
	eventBus  *events.Bus
	subCh     chan events.Event // nil when constructed without a bus
	closeOnce sync.Once

	// groupEngine is the load-balance-groups sticky picker over
	// member MODEL IDs (pkg/grouplb, plan §3.5). Lifecycle is owned
	// HERE beside the credential engine (plan §8): constructed in
	// NewModelsManager with the production defaults, stopped in
	// Close; cmd/main.go is unchanged. Per-group state is seeded
	// LAZILY on first rewrite (Am15 — no boot walk) and refreshed
	// on every group write via OnGroupChanged (survivor filter).
	groupEngine *grouplb.Engine

	// claims is the ID-space shadow-claim index (§3.4):
	// shadowed model ID → owning ENABLED group ID. Rebuilt from
	// the models table at construction and after every successful
	// model write (the DB is the source of truth — the same
	// rebuild-points posture as the JSON twin). Guarded by m.mu.
	// Disabled groups contribute NO entries (a disabled group
	// must not hijack traffic it isn't serving).
	claims map[string]string

	// wi-4d2c8e17 / D2: the upstream skip cache is deliberately NOT
	// held here. The group pick cannot read any health cache, and the
	// manager holds no reference to one — cross-layer reads are
	// impossible by construction (package-level import pin), not by a
	// remembered rule.
	//
	// credential-groups commission (phase1 WU-3 / A-3): the credential
	// group cache. m.groups is the FLATTEN AUTHORITY — the in-memory
	// group set every resolution path expands against (zero-DB by
	// contract). It is guarded by a DEDICATED groupsMu, NOT by m.mu:
	// the flatten is called from sites that already hold m.mu.Lock()
	// (the AddModel / UpdateModel engine-notify, the group-write
	// fan-out, RemoveCredential) and Go's RWMutex is non-reentrant — an
	// m.mu.RLock() inside the flatten would self-deadlock, while a
	// lock-free map read on the resolve-hot path is a fatal
	// concurrent-map read (a process crash on the critical substrate).
	//
	// Lock order is strictly m.mu → groupsMu; the reverse never occurs.
	// groupMemberProviders is the member-credential → provider snapshot
	// used by the A-8 fail-closed expand (a member whose provider
	// diverges from the group's is skipped, never expanded).
	groupsMu             sync.RWMutex
	groups               map[string]models.CredentialGroupConfig
	groupMemberProviders map[string]string
}

// Engine returns the underlying *credentiallb.Engine. It is non-nil
// for every ModelsManager built via NewModelsManager; it returns nil
// only for hand-constructed instances (legacy tests). Callers must
// still handle the nil case — the engine's own methods are nil-safe
// no-ops, and ResolveInternalConfigWithAffinity delegates to the
// legacy single-credential resolution when the engine is nil.
func (m *ModelsManager) Engine() *credentiallb.Engine {
	return m.engine
}

// GroupEngine returns the load-balance-groups sticky-picker engine
// (pkg/grouplb). Non-nil for every ModelsManager built via
// NewModelsManager; nil-safe no-op methods on a nil receiver.
func (m *ModelsManager) GroupEngine() *grouplb.Engine {
	return m.groupEngine
}

// NewModelsManager creates a new database-backed models manager with
// an owned credential-LB engine (Phase 2).
//
// The engine is constructed with the production defaults (30m
// absolute-lifetime TTL, 5m janitor sweep, time-based RNG seed, 60s
// default cooldown) and seeded from the persisted models via
// RebindFromStore (startup rebind — last call wins, no bindings
// exist yet).
//
// eventBus may be nil: the engine then runs with direct-call
// invalidation only (AddModel/UpdateModel/RemoveModel/
// RemoveCredential still notify it synchronously) and a WARN is
// logged — the defensive still-in-config lookup check inside
// GetOrSelect bounds the damage of any missed invalidation to one
// request (P2-8). When non-nil, ModelsManager subscribes to
// model.credentials.changed on the engine's behalf; the drain
// goroutine exits when Close unsubscribes (the bus closes the
// channel) — call Close to release it.
func NewModelsManager(store *Store, eventBus *events.Bus) (*ModelsManager, error) {
	m := &ModelsManager{
		store:    store,
		qb:       NewQueryBuilder(store.Dialect),
		eventBus: eventBus,
		engine:   credentiallb.NewEngine(credentiallb.DefaultBindingTTL, credentiallb.DefaultSweepInterval, credentiallb.DefaultCredentialSeed, credentiallb.DefaultCooldown),
		groupEngine: grouplb.NewEngine(
			grouplb.DefaultBindingTTL,
			grouplb.DefaultSweepInterval,
			grouplb.DefaultMemberSeed,
			grouplb.DefaultCooldown,
		),
		groups:               make(map[string]models.CredentialGroupConfig),
		groupMemberProviders: make(map[string]string),
	}

	// load-balance-groups / P2.10 — restart cold-start documentation
	// (plan §3.5, USER-DECIDED in-memory affinity, Q4): sticky
	// bindings are lost on restart; in-flight conversations re-roll
	// to a fresh member on their next request. ONE log line — the
	// behavior is documented, not engineered around.
	log.Printf("[grouplb] sticky group bindings are in-memory only — a restart clears all conversation affinity; in-flight conversations re-roll to a fresh member on their next request")

	// credential-groups (phase1 WU-3 / T-11): rebuild the in-memory
	// group cache from the DB BEFORE the startup rebind — the engine
	// must be seeded with the FLATTENED credential lists (a group ref
	// expands in place at its reference position). A failure here
	// degrades to "group refs fail closed" (WARN + no members expanded)
	// — never to a silent wrong list.
	if err := m.rebuildCredentialGroupsCache(context.Background()); err != nil {
		log.Printf("[WARN] [credential-groups] credential group cache rebuild failed at startup (%v) — credential group refs fail closed until the next rebuild", err)
	}

	// Startup rebind: seed engine state for every persisted model so
	// the first request after boot resolves without a cold miss.
	for _, mc := range m.GetModels() {
		mcCopy := mc
		m.engine.RebindFromStore(mcCopy.ID, m.FlattenCredentialRefs(&mcCopy))
	}

	// load-balance-groups §3.4: build the ID-space claim index at
	// startup (the DB twin's "wherever in-memory state is rebuilt"
	// point). Later rebuilds ride every successful model write.
	m.mu.Lock()
	m.rebuildClaimsLocked()
	m.mu.Unlock()

	if eventBus == nil {
		log.Printf("[WARN] [credentiallb] ModelsManager constructed without an event bus — engine invalidation limited to direct write-path calls")
		return m, nil
	}

	ch, err := eventBus.Subscribe()
	if err != nil {
		// Non-fatal: subscription is belt-and-braces on top of the
		// synchronous write-path invalidation.
		log.Printf("[WARN] [credentiallb] credentials-changed subscription failed (%v) — engine invalidation limited to direct write-path calls", err)
		return m, nil
	}
	m.subCh = ch
	go m.drainCredentialsChanged(ch)
	return m, nil
}

// drainCredentialsChanged is the on-behalf-of-the-engine subscription
// loop (P2-3). The engine must not import pkg/events, so this loop
// lives here: it receives model.credentials.changed events published
// by AddModel/UpdateModel (and any future same-process writer) and
// refreshes the engine state by RE-READING the model — the DB is the
// source of truth, so a replayed or racing event converges to the
// committed state. OnModelChanged is idempotent (filter-survivors),
// making the direct write-path call plus this bus refresh a safe
// double-apply.
//
// The loop exits when the channel closes (Close → bus.Unsubscribe
// closes it). It must never call back into ModelsManager write
// paths: GetModelNative takes m.mu.RLock only, and Bus.Publish sends
// are non-blocking, so a publisher holding m.mu cannot deadlock with a
// drain iteration waiting on that RLock.
//
// P0 shadowfix — the re-read is ROW IDENTITY (GetModelNative), not
// the client-facing claims-first GetModel. The drain refreshes the
// ENGINE state of the model the event names; for a member ID that its
// own group claims (the day-1 self-shadow shape coding-group[coding])
// the claims-first read returned the GROUP row — whose credential
// list is EMPTY — so the refresh called OnModelChanged(id, nil), which
// DELETES the member's engine state. The member's next multi-
// credential resolution then hit ErrNoCredentials and failed with
// "failed to resolve internal config for model coding" (502) — and
// because the drain always fed it the group row, the state was never
// restored (a permanent failure for that member until a reboot).
func (m *ModelsManager) drainCredentialsChanged(ch chan events.Event) {
	for evt := range ch {
		if evt.Type != credentiallb.EventCredentialsChanged {
			continue
		}
		data, ok := evt.Data.(map[string]interface{})
		if !ok {
			// Malformed payload (nil or non-map Data) must not panic
			// this goroutine: a dead drain loop would silently kill
			// bus-driven invalidation for the process lifetime.
			log.Printf("[WARN] [credentiallb] credentials-changed event with malformed Data (type %T) — skipping engine refresh", evt.Data)
			continue
		}
		modelID, _ := data["model_id"].(string)
		if modelID == "" {
			continue
		}
		mc := m.GetModelNative(modelID)
		if mc == nil {
			// Model removed between publish and drain (or removed by
			// another writer): drop the engine state entirely.
			m.engine.OnModelChanged(modelID, nil)
			continue
		}
		m.engine.OnModelChanged(modelID, m.FlattenCredentialRefs(mc))
	}
}

// Close releases the ModelsManager's engine resources: it
// unsubscribes the credentials-changed listener (the bus closes the
// channel, terminating the drain goroutine — P2-3) and stops the
// engine janitor. Idempotent. Engine reads (GetOrSelect) keep
// working after Close (lazy expiry only). Skipping Close leaks only
// the janitor + drain goroutines for the remaining process lifetime.
func (m *ModelsManager) Close() {
	m.closeOnce.Do(func() {
		if m.eventBus != nil && m.subCh != nil {
			m.eventBus.Unsubscribe(m.subCh) // closes subCh → drain loop exits
		}
		m.engine.Stop()      // nil-safe
		m.groupEngine.Stop() // nil-safe (load-balance-groups lifecycle twin)
	})
}

// Load is a no-op for database-backed models (data is always fresh)
func (m *ModelsManager) Load(_ string) error {
	return nil
}

// Save is a no-op for database-backed models (changes are saved immediately)
func (m *ModelsManager) Save() error {
	return nil
}

// rebuildClaimsLocked rebuilds the ID-space shadow-claim index
// (§3.4) from the models table: shadowed ID → owning group ID,
// for ENABLED kind="group" rows with a non-empty shadow_model_id
// only. Caller must hold m.mu (write). Called at construction and
// after every successful AddModel / UpdateModel / RemoveModel —
// the DB is the source of truth, so a rebuild converges to the
// committed state (idempotent). On query error the index degrades
// to empty (claim-free resolution — the safe direction: no
// hijack) with a WARN.
func (m *ModelsManager) rebuildClaimsLocked() {
	claims := make(map[string]string)
	query := `SELECT coalesce(shadow_model_id, ''), id FROM models WHERE kind = 'group' AND enabled = 1`
	if m.store.Dialect == PostgreSQL {
		query = `SELECT coalesce(shadow_model_id, ''), id FROM models WHERE kind = 'group' AND enabled = true`
	}
	rows, err := m.store.DB.QueryContext(context.Background(), query)
	if err != nil {
		log.Printf("[WARN] [models] claim-index rebuild failed (%v) — shadow resolution degraded to claim-free until the next write", err)
		m.claims = claims
		return
	}
	defer rows.Close()
	for rows.Next() {
		var shadow, groupID string
		if err := rows.Scan(&shadow, &groupID); err != nil {
			continue
		}
		if shadow != "" {
			claims[shadow] = groupID
		}
	}
	m.claims = claims
}

// scanModels executes a query and scans the results into model configs
func (m *ModelsManager) scanModels(query string, args ...interface{}) ([]models.ModelConfig, error) {
	return m.scanModelsContext(context.Background(), query, args...)
}

// scanModelsContext is the ctx-aware core of scanModels (Phase 1A —
// consumed by the strict list reads so the cache decorator can bound
// every strict fill with a 5s timeout; the legacy GetModels/
// GetEnabledModels keep their byte-identical behavior by delegating
// here with context.Background()).
func (m *ModelsManager) scanModelsContext(ctx context.Context, query string, args ...interface{}) ([]models.ModelConfig, error) {
	rows, err := m.store.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return []models.ModelConfig{}, err
	}
	defer rows.Close()

	result := make([]models.ModelConfig, 0)
	for rows.Next() {
		var dbModel dbModelRow
		err := rows.Scan(
			&dbModel.ID,
			&dbModel.Name,
			&dbModel.Enabled,
			&dbModel.FallbackChainJSON,
			&dbModel.TruncateParamsJSON,
			&dbModel.CreatedAt,
			&dbModel.UpdatedAt,
			&dbModel.ReleaseStreamChunkDeadline,
			&dbModel.Internal,
			&dbModel.CredentialsJSON,
			&dbModel.InternalBaseURL,
			&dbModel.InternalModel,
			&dbModel.PeakHourEnabled,
			&dbModel.PeakHourStart,
			&dbModel.PeakHourEnd,
			&dbModel.PeakHourTimezone,
			&dbModel.PeakHourModel,
			&dbModel.SecondaryUpstreamModel,
			&dbModel.Kind,
			&dbModel.MembersJSON,
			&dbModel.ShadowModelID,
			&dbModel.APIType,
		)
		if err != nil {
			return nil, fmt.Errorf("scan error: %w", err)
		}

		model := models.ModelConfig{
			ID:                         dbModel.ID,
			Name:                       dbModel.Name,
			Enabled:                    dbModel.isEnabled(),
			ReleaseStreamChunkDeadline: models.Duration(time.Duration(dbModel.ReleaseStreamChunkDeadline) * time.Millisecond),
			Internal:                   dbModel.isInternal(),
			Credentials:                parseCredentialsJSON(dbModel.CredentialsJSON),
			InternalBaseURL:            dbModel.InternalBaseURL,
			InternalModel:              dbModel.InternalModel,
			PeakHourEnabled:            dbModel.isPeakHourEnabled(),
			PeakHourStart:              dbModel.PeakHourStart,
			PeakHourEnd:                dbModel.PeakHourEnd,
			PeakHourTimezone:           dbModel.PeakHourTimezone,
			PeakHourModel:              dbModel.PeakHourModel,
			SecondaryUpstreamModel:     dbModel.SecondaryUpstreamModel,
			Kind:                       dbModel.Kind,
			Members:                    parseGroupMembersJSON(dbModel.MembersJSON),
			ShadowModelID:              dbModel.ShadowModelID,
			APIType:                    dbModel.APIType,
		}

		// Parse fallback chain
		if dbModel.FallbackChainJSON != "" {
			json.Unmarshal([]byte(dbModel.FallbackChainJSON), &model.FallbackChain)
		}

		// Parse truncate params
		if dbModel.TruncateParamsJSON != "" {
			json.Unmarshal([]byte(dbModel.TruncateParamsJSON), &model.TruncateParams)
		}

		result = append(result, model)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows error: %w", err)
	}

	return result, nil
}

// GetModel returns a single model configuration by ID, including internal fields.
//
// load-balance-groups §3.4 — CLAIM-FIRST resolution: if the ID is
// claimed by an ENABLED group (claims index), the GROUP row is
// returned — the client-facing virtualization seam every chat-path
// site funnels through. The claim activates only while the owning
// group exists and is enabled (a disabled group ⇒ inactive claim ⇒
// normal lookup). Admin surfaces use the strict twins or
// GetModelNative; GetModelByName is untouched (claims are
// ID-space only).
func (m *ModelsManager) GetModel(modelID string) *models.ModelConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if groupID, ok := m.claims[modelID]; ok && groupID != "" {
		if g := m.getModelRowByID(groupID); g != nil && g.Enabled {
			return g
		}
		// Owning group missing/disabled (index drift — e.g. a
		// hand-edited DB): claim inactive, fall through to the
		// normal lookup.
	}
	return m.getModelRowByID(modelID)
}

// GetModelNative returns the row for modelID by DIRECT ID lookup,
// BYPASSING the shadow-claim index (§3.4 / Am22 L1 hard rule:
// "member refs resolve by direct ID (row identity); claims apply
// to client-facing resolution only"). This is the lookup the
// group member machinery (P2 rewrite) must use — a claims-first
// lookup here would infinite-loop the day-1 self-shadow group
// (`coding[coding]`).
func (m *ModelsManager) GetModelNative(modelID string) *models.ModelConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.getModelRowByID(modelID)
}

// getModelRowByID is the direct-ID single-row fetch (the
// pre-claims GetModel body). Caller holds m.mu (read or write).
func (m *ModelsManager) getModelRowByID(modelID string) *models.ModelConfig {
	query := `SELECT id, name, enabled, fallback_chain_json, truncate_params_json, created_at, updated_at,
		coalesce(release_stream_chunk_deadline, 0), coalesce(internal, 0), coalesce(credentials_json, '[]'),
		coalesce(internal_base_url, ''), coalesce(internal_model, ''),
		peak_hour_enabled, peak_hour_start, peak_hour_end,
		coalesce(peak_hour_timezone, ''), coalesce(peak_hour_model, ''),
		coalesce(secondary_upstream_model, ''), coalesce(kind, ''), coalesce(members_json, '[]'), coalesce(shadow_model_id, ''), coalesce(api_type, '')
		FROM models WHERE id = ?`

	if m.store.Dialect == "postgres" {
		query = `SELECT id, name, enabled, fallback_chain_json, truncate_params_json, created_at, updated_at,
			coalesce(release_stream_chunk_deadline, 0), coalesce(internal, false), coalesce(credentials_json, '[]'),
			coalesce(internal_base_url, ''), coalesce(internal_model, ''),
			peak_hour_enabled, peak_hour_start, peak_hour_end,
			coalesce(peak_hour_timezone, ''), coalesce(peak_hour_model, ''),
			coalesce(secondary_upstream_model, ''), coalesce(kind, ''), coalesce(members_json, '[]'), coalesce(shadow_model_id, ''), coalesce(api_type, '')
			FROM models WHERE id = $1`
	}

	var dbModel dbModelRow
	err := m.store.DB.QueryRowContext(context.Background(), query, modelID).Scan(
		&dbModel.ID,
		&dbModel.Name,
		&dbModel.Enabled,
		&dbModel.FallbackChainJSON,
		&dbModel.TruncateParamsJSON,
		&dbModel.CreatedAt,
		&dbModel.UpdatedAt,
		&dbModel.ReleaseStreamChunkDeadline,
		&dbModel.Internal,
		&dbModel.CredentialsJSON,
		&dbModel.InternalBaseURL,
		&dbModel.InternalModel,
		&dbModel.PeakHourEnabled,
		&dbModel.PeakHourStart,
		&dbModel.PeakHourEnd,
		&dbModel.PeakHourTimezone,
		&dbModel.PeakHourModel,
		&dbModel.SecondaryUpstreamModel,
		&dbModel.Kind,
		&dbModel.MembersJSON,
		&dbModel.ShadowModelID,
		&dbModel.APIType,
	)
	if err != nil {
		return nil
	}

	model := &models.ModelConfig{
		ID:                         dbModel.ID,
		Name:                       dbModel.Name,
		Enabled:                    dbModel.isEnabled(),
		ReleaseStreamChunkDeadline: models.Duration(time.Duration(dbModel.ReleaseStreamChunkDeadline) * time.Millisecond),
		Internal:                   dbModel.isInternal(),
		Credentials:                parseCredentialsJSON(dbModel.CredentialsJSON),
		InternalBaseURL:            dbModel.InternalBaseURL,
		InternalModel:              dbModel.InternalModel,
		PeakHourEnabled:            dbModel.isPeakHourEnabled(),
		PeakHourStart:              dbModel.PeakHourStart,
		PeakHourEnd:                dbModel.PeakHourEnd,
		PeakHourTimezone:           dbModel.PeakHourTimezone,
		PeakHourModel:              dbModel.PeakHourModel,
		SecondaryUpstreamModel:     dbModel.SecondaryUpstreamModel,
		Kind:                       dbModel.Kind,
		Members:                    parseGroupMembersJSON(dbModel.MembersJSON),
		ShadowModelID:              dbModel.ShadowModelID,
		APIType:                    dbModel.APIType,
	}

	// Parse fallback chain
	if dbModel.FallbackChainJSON != "" {
		json.Unmarshal([]byte(dbModel.FallbackChainJSON), &model.FallbackChain)
	}

	// Parse truncate params
	if dbModel.TruncateParamsJSON != "" {
		json.Unmarshal([]byte(dbModel.TruncateParamsJSON), &model.TruncateParams)
	}

	return model
}

// GetModelByName returns a single model configuration by name, including internal fields
func (m *ModelsManager) GetModelByName(modelName string) *models.ModelConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()

	query := `SELECT id, name, enabled, fallback_chain_json, truncate_params_json, created_at, updated_at,
		coalesce(release_stream_chunk_deadline, 0), coalesce(internal, 0), coalesce(credentials_json, '[]'),
		coalesce(internal_base_url, ''), coalesce(internal_model, ''),
		peak_hour_enabled, peak_hour_start, peak_hour_end,
		coalesce(peak_hour_timezone, ''), coalesce(peak_hour_model, ''),
		coalesce(secondary_upstream_model, ''), coalesce(kind, ''), coalesce(members_json, '[]'), coalesce(shadow_model_id, ''), coalesce(api_type, '')
		FROM models WHERE name = ?`

	if m.store.Dialect == "postgres" {
		query = `SELECT id, name, enabled, fallback_chain_json, truncate_params_json, created_at, updated_at,
			coalesce(release_stream_chunk_deadline, 0), coalesce(internal, false), coalesce(credentials_json, '[]'),
			coalesce(internal_base_url, ''), coalesce(internal_model, ''),
			peak_hour_enabled, peak_hour_start, peak_hour_end,
			coalesce(peak_hour_timezone, ''), coalesce(peak_hour_model, ''),
			coalesce(secondary_upstream_model, ''), coalesce(kind, ''), coalesce(members_json, '[]'), coalesce(shadow_model_id, ''), coalesce(api_type, '')
			FROM models WHERE name = $1`
	}

	var dbModel dbModelRow
	err := m.store.DB.QueryRowContext(context.Background(), query, modelName).Scan(
		&dbModel.ID,
		&dbModel.Name,
		&dbModel.Enabled,
		&dbModel.FallbackChainJSON,
		&dbModel.TruncateParamsJSON,
		&dbModel.CreatedAt,
		&dbModel.UpdatedAt,
		&dbModel.ReleaseStreamChunkDeadline,
		&dbModel.Internal,
		&dbModel.CredentialsJSON,
		&dbModel.InternalBaseURL,
		&dbModel.InternalModel,
		&dbModel.PeakHourEnabled,
		&dbModel.PeakHourStart,
		&dbModel.PeakHourEnd,
		&dbModel.PeakHourTimezone,
		&dbModel.PeakHourModel,
		&dbModel.SecondaryUpstreamModel,
		&dbModel.Kind,
		&dbModel.MembersJSON,
		&dbModel.ShadowModelID,
		&dbModel.APIType,
	)
	if err != nil {
		return nil
	}

	model := &models.ModelConfig{
		ID:                         dbModel.ID,
		Name:                       dbModel.Name,
		Enabled:                    dbModel.isEnabled(),
		ReleaseStreamChunkDeadline: models.Duration(time.Duration(dbModel.ReleaseStreamChunkDeadline) * time.Millisecond),
		Internal:                   dbModel.isInternal(),
		Credentials:                parseCredentialsJSON(dbModel.CredentialsJSON),
		InternalBaseURL:            dbModel.InternalBaseURL,
		InternalModel:              dbModel.InternalModel,
		PeakHourEnabled:            dbModel.isPeakHourEnabled(),
		PeakHourStart:              dbModel.PeakHourStart,
		PeakHourEnd:                dbModel.PeakHourEnd,
		PeakHourTimezone:           dbModel.PeakHourTimezone,
		PeakHourModel:              dbModel.PeakHourModel,
		SecondaryUpstreamModel:     dbModel.SecondaryUpstreamModel,
		Kind:                       dbModel.Kind,
		Members:                    parseGroupMembersJSON(dbModel.MembersJSON),
		ShadowModelID:              dbModel.ShadowModelID,
		APIType:                    dbModel.APIType,
	}

	// Parse fallback chain
	if dbModel.FallbackChainJSON != "" {
		json.Unmarshal([]byte(dbModel.FallbackChainJSON), &model.FallbackChain)
	}

	// Parse truncate params
	if dbModel.TruncateParamsJSON != "" {
		json.Unmarshal([]byte(dbModel.TruncateParamsJSON), &model.TruncateParams)
	}

	return model
}

// GetModels returns all model configurations
func (m *ModelsManager) GetModels() []models.ModelConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result, err := m.scanModels(m.qb.GetAllModels())
	if err != nil {
		return []models.ModelConfig{}
	}
	return result
}

// GetEnabledModels returns only enabled model configurations
func (m *ModelsManager) GetEnabledModels() []models.ModelConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result, err := m.scanModels(m.qb.GetEnabledModels())
	if err != nil {
		return []models.ModelConfig{}
	}
	return result
}

// ─────────────────────────────────────────────────────────────────────────────
// Phase 1A (db-cache-layer) — strict, error-propagating read methods.
//
// These are ADDITIVE ONLY (planner ruling C1): every legacy signature
// above is byte-identical; the strict twins exist so the pkg/modelscache
// decorator can distinguish row-not-found from infrastructure errors
// and never mistake a DB outage for an empty configuration (the
// 2026-08-27 conflated-nil misroute class). The decorator is the sole
// consumer; no production caller reaches the legacy silent-nil paths
// once the decorator is wired at cmd/main.go.
// ─────────────────────────────────────────────────────────────────────────────

// Strict-read sentinel errors (Phase 1A). ErrModelNotFound and
// ErrCredentialNotFound WRAP sql.ErrNoRows so consumers can use either
// errors.Is(err, ErrModelNotFound) or errors.Is(err, sql.ErrNoRows).
var (
	// ErrModelNotFound — the queried model row does not exist. Wraps
	// sql.ErrNoRows (satisfies errors.Is(err, sql.ErrNoRows)).
	ErrModelNotFound = fmt.Errorf("model not found: %w", sql.ErrNoRows)
	// ErrCredentialNotFound — the queried credential row does not exist.
	// Wraps sql.ErrNoRows.
	ErrCredentialNotFound = fmt.Errorf("credential not found: %w", sql.ErrNoRows)
	// ErrDecryptionFailed — the stored credential API key could not be
	// decrypted (GetCredentialStrict hardening: the legacy GetCredential
	// WARNs and serves ciphertext as the APIKey; the strict twin NEVER
	// serves ciphertext — arch §5 / matrix row 5).
	ErrDecryptionFailed = errors.New("credential decryption failed")
	// ErrDecryptionFailureInScan — a bulk credential scan hit a row whose
	// stored API key could not be decrypted; the whole scan aborts
	// (planner ruling J: a partial swap would mask configuration
	// corruption). The partial slice returned alongside this error must
	// be treated as unusable by callers (boot priming / reconciler
	// abort on ANY non-nil error).
	ErrDecryptionFailureInScan = errors.New("credential scan aborted: decryption failure")
)

// modelSelectColumnsPG and modelSelectColumnsSQLite are the shared
// column lists of the single-model strict SELECTs, one per dialect
// (PostgreSQL spells the boolean coalesce literals false/true; SQLite
// uses 0/1). The embedded continuation-line indentation is
// load-bearing: modelSelectQuery composes these with the FROM/WHERE
// tail so the emitted query text stays byte-identical to the former
// per-site literals (same columns, same order, same placeholder
// semantics).
const modelSelectColumnsPG = `id, name, enabled, fallback_chain_json, truncate_params_json, created_at, updated_at,
			coalesce(release_stream_chunk_deadline, 0), coalesce(internal, false), coalesce(credentials_json, '[]'),
			coalesce(internal_base_url, ''), coalesce(internal_model, ''),
			peak_hour_enabled, peak_hour_start, peak_hour_end,
			coalesce(peak_hour_timezone, ''), coalesce(peak_hour_model, ''),
			coalesce(secondary_upstream_model, ''), coalesce(kind, ''), coalesce(members_json, '[]'), coalesce(shadow_model_id, ''), coalesce(api_type, '')`

const modelSelectColumnsSQLite = `id, name, enabled, fallback_chain_json, truncate_params_json, created_at, updated_at,
		coalesce(release_stream_chunk_deadline, 0), coalesce(internal, 0), coalesce(credentials_json, '[]'),
		coalesce(internal_base_url, ''), coalesce(internal_model, ''),
		peak_hour_enabled, peak_hour_start, peak_hour_end,
		coalesce(peak_hour_timezone, ''), coalesce(peak_hour_model, ''),
		coalesce(secondary_upstream_model, ''), coalesce(kind, ''), coalesce(members_json, '[]'), coalesce(shadow_model_id, ''), coalesce(api_type, '')`

// modelSelectQuery returns the dialect-appropriate single-model
// SELECT used by the strict reads (same shape the legacy GetModel /
// GetModelByName build inline). where is the column the caller keys
// on ("id" or "name").
func (m *ModelsManager) modelSelectQuery(where string) string {
	if m.store.Dialect == PostgreSQL {
		return "SELECT " + modelSelectColumnsPG + "\n\t\t\tFROM models WHERE " + where + " = $1"
	}
	return "SELECT " + modelSelectColumnsSQLite + "\n\t\tFROM models WHERE " + where + " = ?"
}

// dbModelRowToConfig converts a scanned dbModelRow into the public
// models.ModelConfig shape (shared by the strict single-row reads).
func dbModelRowToConfig(dbModel *dbModelRow) *models.ModelConfig {
	model := &models.ModelConfig{
		ID:                         dbModel.ID,
		Name:                       dbModel.Name,
		Enabled:                    dbModel.isEnabled(),
		ReleaseStreamChunkDeadline: models.Duration(time.Duration(dbModel.ReleaseStreamChunkDeadline) * time.Millisecond),
		Internal:                   dbModel.isInternal(),
		Credentials:                parseCredentialsJSON(dbModel.CredentialsJSON),
		InternalBaseURL:            dbModel.InternalBaseURL,
		InternalModel:              dbModel.InternalModel,
		PeakHourEnabled:            dbModel.isPeakHourEnabled(),
		PeakHourStart:              dbModel.PeakHourStart,
		PeakHourEnd:                dbModel.PeakHourEnd,
		PeakHourTimezone:           dbModel.PeakHourTimezone,
		PeakHourModel:              dbModel.PeakHourModel,
		SecondaryUpstreamModel:     dbModel.SecondaryUpstreamModel,
		Kind:                       dbModel.Kind,
		Members:                    parseGroupMembersJSON(dbModel.MembersJSON),
		ShadowModelID:              dbModel.ShadowModelID,
		APIType:                    dbModel.APIType,
	}

	// Parse fallback chain
	if dbModel.FallbackChainJSON != "" {
		json.Unmarshal([]byte(dbModel.FallbackChainJSON), &model.FallbackChain)
	}

	// Parse truncate params
	if dbModel.TruncateParamsJSON != "" {
		json.Unmarshal([]byte(dbModel.TruncateParamsJSON), &model.TruncateParams)
	}

	return model
}

// getModelStrict is the shared core of GetModelStrict /
// GetModelByNameStrict: run the single-row query, discriminate
// not-found (→ ErrModelNotFound, which wraps sql.ErrNoRows) from
// infrastructure errors (→ propagate unchanged).
func (m *ModelsManager) getModelStrict(ctx context.Context, query, arg string) (*models.ModelConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var dbModel dbModelRow
	err := m.store.DB.QueryRowContext(ctx, query, arg).Scan(
		&dbModel.ID,
		&dbModel.Name,
		&dbModel.Enabled,
		&dbModel.FallbackChainJSON,
		&dbModel.TruncateParamsJSON,
		&dbModel.CreatedAt,
		&dbModel.UpdatedAt,
		&dbModel.ReleaseStreamChunkDeadline,
		&dbModel.Internal,
		&dbModel.CredentialsJSON,
		&dbModel.InternalBaseURL,
		&dbModel.InternalModel,
		&dbModel.PeakHourEnabled,
		&dbModel.PeakHourStart,
		&dbModel.PeakHourEnd,
		&dbModel.PeakHourTimezone,
		&dbModel.PeakHourModel,
		&dbModel.SecondaryUpstreamModel,
		&dbModel.Kind,
		&dbModel.MembersJSON,
		&dbModel.ShadowModelID,
		&dbModel.APIType,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrModelNotFound
		}
		return nil, err
	}
	return dbModelRowToConfig(&dbModel), nil
}

// GetModelStrict is the error-propagating twin of GetModel: returns
// (nil, ErrModelNotFound) when the row does not exist — an error that
// satisfies errors.Is(err, sql.ErrNoRows) — and (nil, err) with the
// driver's error unchanged on infrastructure failure. Never conflates
// the two (the legacy GetModel returns nil for both — the 2026-08-27
// incident crux).
func (m *ModelsManager) GetModelStrict(ctx context.Context, modelID string) (*models.ModelConfig, error) {
	return m.getModelStrict(ctx, m.modelSelectQuery("id"), modelID)
}

// GetModelByNameStrict is the error-propagating twin of GetModelByName
// with the same error discrimination as GetModelStrict.
func (m *ModelsManager) GetModelByNameStrict(ctx context.Context, modelName string) (*models.ModelConfig, error) {
	return m.getModelStrict(ctx, m.modelSelectQuery("name"), modelName)
}

// GetModelsStrict is the error-propagating twin of GetModels: a
// transient infrastructure error returns (nil, err); a legitimate
// empty table returns ([], nil). Consumers (boot priming / reconciler)
// treat ANY non-nil error as "snapshot unusable — do not swap".
func (m *ModelsManager) GetModelsStrict(ctx context.Context) ([]models.ModelConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result, err := m.scanModelsContext(ctx, m.qb.GetAllModels())
	if err != nil {
		return nil, err
	}
	return result, nil
}

// GetEnabledModelsStrict is the error-propagating twin of
// GetEnabledModels (same contract as GetModelsStrict).
func (m *ModelsManager) GetEnabledModelsStrict(ctx context.Context) ([]models.ModelConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result, err := m.scanModelsContext(ctx, m.qb.GetEnabledModels())
	if err != nil {
		return nil, err
	}
	return result, nil
}

// GetTruncateParams returns truncate params for a model
func (m *ModelsManager) GetTruncateParams(modelID string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	query := m.qb.GetModelByID()
	row := m.store.DB.QueryRowContext(context.Background(), query, modelID)

	var dbModel dbModelRow
	err := row.Scan(
		&dbModel.ID,
		&dbModel.Name,
		&dbModel.Enabled,
		&dbModel.FallbackChainJSON,
		&dbModel.TruncateParamsJSON,
		&dbModel.CreatedAt,
		&dbModel.UpdatedAt,
		&dbModel.ReleaseStreamChunkDeadline,
		&dbModel.Internal,
		&dbModel.CredentialsJSON,
		&dbModel.InternalBaseURL,
		&dbModel.InternalModel,
		&dbModel.PeakHourEnabled,
		&dbModel.PeakHourStart,
		&dbModel.PeakHourEnd,
		&dbModel.PeakHourTimezone,
		&dbModel.PeakHourModel,
		&dbModel.SecondaryUpstreamModel,
		&dbModel.Kind,
		&dbModel.MembersJSON,
		&dbModel.ShadowModelID,
		&dbModel.APIType,
	)
	if err != nil {
		return nil
	}

	var params []string
	if dbModel.TruncateParamsJSON != "" {
		json.Unmarshal([]byte(dbModel.TruncateParamsJSON), &params)
	}

	if len(params) == 0 {
		return nil
	}

	result := make([]string, len(params))
	copy(result, params)
	return result
}

// GetFallbackChain returns the fallback chain for a model
func (m *ModelsManager) GetFallbackChain(modelID string) []string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	query := m.qb.GetModelByID()
	row := m.store.DB.QueryRowContext(context.Background(), query, modelID)

	var dbModel dbModelRow
	err := row.Scan(
		&dbModel.ID,
		&dbModel.Name,
		&dbModel.Enabled,
		&dbModel.FallbackChainJSON,
		&dbModel.TruncateParamsJSON,
		&dbModel.CreatedAt,
		&dbModel.UpdatedAt,
		&dbModel.ReleaseStreamChunkDeadline,
		&dbModel.Internal,
		&dbModel.CredentialsJSON,
		&dbModel.InternalBaseURL,
		&dbModel.InternalModel,
		&dbModel.PeakHourEnabled,
		&dbModel.PeakHourStart,
		&dbModel.PeakHourEnd,
		&dbModel.PeakHourTimezone,
		&dbModel.PeakHourModel,
		&dbModel.SecondaryUpstreamModel,
		&dbModel.Kind,
		&dbModel.MembersJSON,
		&dbModel.ShadowModelID,
		&dbModel.APIType,
	)
	if err != nil {
		return nil
	}

	var chain []string
	if dbModel.FallbackChainJSON != "" {
		json.Unmarshal([]byte(dbModel.FallbackChainJSON), &chain)
	}

	result := make([]string, 0, len(chain)+1)
	result = append(result, dbModel.ID)
	result = append(result, chain...)
	return result
}

// AddModel adds a new model configuration.
//
// M-1 shadow-write contract (see ModelsManager doc):
// Every write that updates `credentials_json` MUST also write
// `credential_id = model.Credentials[0].CredentialID` (Go-evaluated
// shadow) in the same INSERT. The shadow is computed in Go, NOT
// extracted from JSON in SQL — see InsertModel() doc for the full
// shape. The `json_extract` form lives ONLY in the down-migration.
//
// Phase-1 W4 hardening: per-model validation (weight>0, dup IDs,
// 16-cap, provider-match, internal+creds consistency) runs BEFORE
// the write lock — see validateBeforeWrite. This brings the DB
// write path to parity with ModelsConfig.Validate() so any model
// saved via the store manager is enforcement-equivalent to one
// saved via the JSON-backed manager. Pre-Phase-1 store tests that
// relied on AddModel accepting an invalid shape (e.g.
// TestModelsManager_AddModel_SecondaryWithNonInternal) are updated
// to assert the new reject behavior; the rule is preserved verbatim.
func (m *ModelsManager) AddModel(model models.ModelConfig) error {
	if model.ID == "" {
		return models.ErrInvalidModelID
	}
	if model.Name == "" {
		return models.ErrInvalidModelName
	}

	// remove-external-upstream P1 (task 7, layer ii/iii): the
	// Internal=true WRITE-STAMP. Order is a MANDATE (approver NB7):
	// stamp BEFORE validateBeforeWrite so the credential gates run on
	// the stamped value — an AddModel without credentials for a
	// stamped-internal row is REJECTED here, not silently stored
	// non-internal. Never place this inside validateBeforeWrite: it
	// takes the model by value, so a stamp there cannot propagate.
	model.Internal = true

	// Phase-1 W4 hardening — validate before write (cheap guards
	// above already passed; per-ref rules + secondary + peak-hour
	// rules live in validateBeforeWrite → validateModelAgainstCredentials).
	if err := m.validateBeforeWrite(model); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// Check for duplicate
	query := m.qb.GetModelByID()
	row := m.store.DB.QueryRowContext(context.Background(), query, model.ID)
	var dummy string
	err := row.Scan(&dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy)
	if err == nil {
		return models.ErrDuplicateModelID
	}

	fallbackJSON, _ := json.Marshal(model.FallbackChain)
	truncateJSON, _ := json.Marshal(model.TruncateParams)

	// M-1 (Go-computed shadow): marshal Credentials → credentials_json,
	// and derive the credential_id shadow from Credentials[0] in Go.
	// The QueryBuilder writes BOTH columns in the same INSERT.
	credentialsJSON := marshalCredentialsJSON(model.Credentials)
	shadowCredentialID := model.PrimaryCredentialID() // "" when no refs

	// load-balance-groups / migration 031: group columns.
	membersJSON := marshalGroupMembersJSON(model.Members)

	// Convert Duration (nanoseconds) to milliseconds for storage
	releaseStreamChunkDeadlineMs := int64(time.Duration(model.ReleaseStreamChunkDeadline).Milliseconds())

	insertQuery := m.qb.InsertModel()
	_, err = m.store.DB.ExecContext(context.Background(), insertQuery,
		model.ID,
		model.Name,
		m.qb.BooleanLiteral(model.Enabled),
		string(fallbackJSON),
		string(truncateJSON),
		m.qb.BooleanLiteral(model.Internal),
		credentialsJSON,    // credentials_json (JSON text)
		shadowCredentialID, // credential_id (Go-computed shadow, see ModelsManager doc)
		model.InternalBaseURL,
		model.InternalModel,
		releaseStreamChunkDeadlineMs,
		m.qb.BooleanLiteral(model.PeakHourEnabled),
		model.PeakHourStart,
		model.PeakHourEnd,
		model.PeakHourTimezone,
		model.PeakHourModel,
		model.SecondaryUpstreamModel,
		model.Kind,
		membersJSON,         // members_json (JSON text, migration 031)
		model.ShadowModelID, // shadow_model_id (ID-space claim, migration 031)
		model.APIType,       // api_type (model-level upstream wire protocol, migration 036)
	)
	if err != nil {
		return err // no engine invalidation on write failure (P2-4)
	}

	// Phase 2: engine invalidation strictly AFTER the successful DB
	// write (E-2 filter-survivors semantics — not clear-all), plus the
	// bus broadcast for the on-behalf-of-the-engine drain loop.
	// Engine methods are nil-safe, so a hand-constructed manager
	// without an engine is fine here.
	m.engine.OnModelChanged(model.ID, m.FlattenCredentialRefs(&model))
	m.publishCredentialsChanged(model.ID)

	// load-balance-groups §3.4 + §3.5: refresh the claim index after
	// every successful model write (a group write may add/move/drop a
	// claim; non-group writes rebuild to the same content — the
	// targeted query is cheap and idempotent), and refresh the
	// grouplb engine's per-group state on group writes (P2.2 — ONE
	// mechanism: the same post-write extension that rebuilds the
	// claim index feeds the survivor filter, keeping engine selector
	// + bindings coherent with the committed row).
	m.rebuildClaimsLocked()
	m.notifyGroupEngineLocked(model.Kind, model.ID, model.Members)
	return nil
}

// notifyGroupEngineLocked feeds the grouplb engine's survivor filter
// after a successful group write (AddModel / UpdateModel): selector
// rebuilt over the new member list; bindings whose member was
// removed are dropped; createdAt of surviving bindings is preserved
// (E-2 semantics — weight nudges keep affinity). Nil/empty members on
// a group row deletes the group's engine state. Non-group rows are a
// no-op. The engine methods are nil-safe, so hand-constructed
// managers without an engine are fine. Caller holds m.mu (write);
// the engine takes NO ModelsManager locks (deadlock-free).
func (m *ModelsManager) notifyGroupEngineLocked(kind, modelID string, members []models.GroupMember) {
	if kind != models.KindGroup {
		return
	}
	m.groupEngine.OnGroupChanged(modelID, GroupMemberRefs(members))
}

// GroupMemberRefs converts config member entries to engine refs
// (positions = slice order). group-backup-members / D1: the
// BackupOnly flag is preserved verbatim so the engine can split
// the pool.
func GroupMemberRefs(members []models.GroupMember) []grouplb.MemberRef {
	if len(members) == 0 {
		return nil
	}
	refs := make([]grouplb.MemberRef, len(members))
	for i, mm := range members {
		refs[i] = grouplb.MemberRef{ModelID: mm.ModelID, Weight: mm.Weight, Position: i, BackupOnly: mm.BackupOnly}
	}
	return refs
}

// UpdateModel updates an existing model configuration.
//
// M-1 shadow-write contract (see ModelsManager doc): every UPDATE
// that touches `credentials_json` MUST also rewrite
// `credential_id = model.Credentials[0].CredentialID` (Go-evaluated
// shadow) in the same statement. Both columns are bound in the
// UPDATE; the shadow is NOT SQL-extracted.
//
// Phase-1 W4 hardening: per-model validation runs BEFORE the write
// lock (see validateBeforeWrite). The cheap guards (empty ID /
// Name, ID-changed, not-found) stay inline and run first.
func (m *ModelsManager) UpdateModel(modelID string, model models.ModelConfig) error {
	if model.ID == "" {
		return models.ErrInvalidModelID
	}
	if model.Name == "" {
		return models.ErrInvalidModelName
	}
	if model.ID != modelID {
		return models.ErrCannotChangeModelID
	}

	// remove-external-upstream P1 (task 7, layer ii/iii): the
	// Internal=true WRITE-STAMP, BEFORE validate (ordering mandate,
	// same rationale as AddModel above).
	model.Internal = true

	// ADR-1 — the kind-immutability guard for group members: a model
	// that is a member of ANY group has an immutable kind (the lane of
	// a group is inferred from its members, so a retyping member
	// could silently re-lane the group). The rejection names both the
	// member and the group. Scoped: a model that is in no group still
	// retypes freely.
	if err := m.validateKindChange(modelID, model.Kind); err != nil {
		return err
	}

	// Phase-1 W4 hardening — validate before write.
	if err := m.validateBeforeWrite(model); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// Check model exists
	query := m.qb.GetModelByID()
	row := m.store.DB.QueryRowContext(context.Background(), query, modelID)
	var dummy string
	err := row.Scan(&dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy)
	if err != nil {
		return models.ErrModelNotFound
	}

	fallbackJSON, _ := json.Marshal(model.FallbackChain)
	truncateJSON, _ := json.Marshal(model.TruncateParams)

	// M-1 (Go-computed shadow): marshal Credentials → credentials_json,
	// derive the credential_id shadow from Credentials[0] in Go.
	credentialsJSON := marshalCredentialsJSON(model.Credentials)
	shadowCredentialID := model.PrimaryCredentialID() // "" when no refs

	// load-balance-groups / migration 031: group columns.
	membersJSON := marshalGroupMembersJSON(model.Members)

	// Convert Duration (nanoseconds) to milliseconds for storage
	releaseStreamChunkDeadlineMs := int64(time.Duration(model.ReleaseStreamChunkDeadline).Milliseconds())

	updateQuery := m.qb.UpdateModel()
	_, err = m.store.DB.ExecContext(context.Background(), updateQuery,
		model.Name,
		m.qb.BooleanLiteral(model.Enabled),
		string(fallbackJSON),
		string(truncateJSON),
		m.qb.BooleanLiteral(model.Internal),
		credentialsJSON,    // credentials_json (JSON text)
		shadowCredentialID, // credential_id (Go-computed shadow, see ModelsManager doc)
		model.InternalBaseURL,
		model.InternalModel,
		releaseStreamChunkDeadlineMs,
		m.qb.BooleanLiteral(model.PeakHourEnabled),
		model.PeakHourStart,
		model.PeakHourEnd,
		model.PeakHourTimezone,
		model.PeakHourModel,
		model.SecondaryUpstreamModel,
		model.Kind,
		membersJSON,         // members_json (JSON text, migration 031)
		model.ShadowModelID, // shadow_model_id (ID-space claim, migration 031)
		model.APIType,       // api_type (model-level upstream wire protocol, migration 036)
		modelID,
	)
	if err != nil {
		return err // no engine invalidation on write failure (P2-4)
	}

	// Phase 2: engine invalidation strictly AFTER the successful DB
	// write (E-2 filter-survivors) + bus broadcast. Holding m.mu here
	// is safe: Bus.Publish sends are non-blocking and the drain loop
	// only takes m.mu.RLock (no publish→drain cycle).
	m.engine.OnModelChanged(model.ID, m.FlattenCredentialRefs(&model))
	m.publishCredentialsChanged(model.ID)

	// load-balance-groups §3.4: refresh the claim index (claim
	// edits take effect immediately — Q12 group-edits semantics) and
	// the grouplb engine state (member edits ride the same write
	// path — live-edit safety: new picks see the new membership).
	m.rebuildClaimsLocked()
	m.notifyGroupEngineLocked(model.Kind, model.ID, model.Members)
	return nil
}

// RemoveModel removes a model configuration
//
// load-balance-groups / Am27: refuses while the model ID is a
// member of any group (the error names the group) — the operator
// removes the member from the group first (Q11 block-at-delete
// recommended default). Groups carry no credentials, so there is
// no credential-side scan. A failing member-scan blocks the delete
// (fail-closed: a broken scan must not orphan group members).
func (m *ModelsManager) RemoveModel(modelID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Check model exists
	query := m.qb.GetModelByID()
	row := m.store.DB.QueryRowContext(context.Background(), query, modelID)
	var dummy string
	err := row.Scan(&dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy, &dummy)
	if err != nil {
		return models.ErrModelNotFound
	}

	// Am27 member-scan: refuse while any group references this
	// model as a member. scanModels is lock-free (locking lives at
	// the public-method level) so this is safe under the held
	// write lock.
	allModels, err := m.scanModels(m.qb.GetAllModels())
	if err != nil {
		return fmt.Errorf("model %s: delete blocked — group member scan failed: %w", modelID, err)
	}
	removedKind := ""
	for _, g := range allModels {
		if g.Kind != models.KindGroup {
			continue
		}
		if g.ID == modelID {
			removedKind = g.Kind // the row being deleted is itself a group
		}
		for _, member := range g.Members {
			if member.ModelID == modelID {
				return fmt.Errorf("model '%s' is a member of group '%s' — remove it from the group before deleting the model", modelID, g.ID)
			}
		}
	}

	deleteQuery := m.qb.DeleteModel()
	_, err = m.store.DB.ExecContext(context.Background(), deleteQuery, modelID)
	if err != nil {
		return err // no engine invalidation on delete failure (P2-4)
	}

	// Phase 2: engine invalidation strictly AFTER the successful DB
	// delete (Task 8) — nil refs drop the model's engine state
	// (bindings, cooldowns, the e.models entry) so nothing lingers
	// past removal. A failed delete above leaves engine state intact.
	m.engine.OnModelChanged(modelID, nil)

	// load-balance-groups: a deleted group's claim dies with the row
	// (the shadowed model reappears); a deleted member row rebuilds
	// to the same claims. The grouplb engine state for a deleted
	// GROUP is dropped wholesale (OnGroupChanged nil).
	m.rebuildClaimsLocked()
	if removedKind == models.KindGroup {
		m.groupEngine.OnGroupChanged(modelID, nil)
	}
	return nil
}

// Validate validates the model configuration
func (m *ModelsManager) Validate() error {
	modelList := m.GetModels()

	modelIDs := make(map[string]bool)
	for _, model := range modelList {
		modelIDs[model.ID] = true
	}

	// Build set of valid credential IDs (and the credential snapshot the
	// group-aware validator needs for its provider-parity rule).
	credentials := m.GetCredentials()
	credentialIDs := make(map[string]bool)
	for _, cred := range credentials {
		credentialIDs[cred.ID] = true
	}

	for _, model := range modelList {
		if model.ID == "" {
			return models.ErrInvalidModelID
		}

		// load-balance-groups / Am23: bulk twin of the
		// validateBeforeWrite routing — group rows run the group
		// validators INSTEAD of validateModelAgainstCredentials
		// (whose Internal gate rejects the group-row shape
		// Internal=true + Credentials=[]). Zero non-test callers
		// today; routed anyway so a future wiring inherits the
		// correct semantics.
		if model.Kind == models.KindGroup {
			if err := m.validateGroupWrite(model); err != nil {
				return err
			}
			continue
		}

		if len(model.FallbackChain) > 1 {
			return fmt.Errorf("fallback chain is limited to maximum 1 fallback model")
		}

		for _, fallbackID := range model.FallbackChain {
			if fallbackID != "" && !modelIDs[fallbackID] {
				// Unknown model reference - warn but allow for forward compatibility
			}
		}

		// Phase-1 W4 hardening: per-model rules are shared with the
		// single-write AddModel/UpdateModel path via
		// validateModelAgainstCredentials (see below).
		if err := m.validateModelAgainstCredentials(model, credentialIDs, credentials); err != nil {
			return err
		}
	}

	// Validate all credentials
	for _, cred := range m.GetCredentials() {
		if err := cred.Validate(); err != nil {
			return err
		}
	}

	return nil
}

// validateModelAgainstCredentials runs the per-model rules used by
// both the bulk ModelsManager.Validate() and the single-write paths
// AddModel/UpdateModel (Phase-1 W4 hardening — wire Validate() into
// the DB write path so per-ref rules — weight>0, dup IDs, 16-cap,
// provider-match, internal+creds consistency — are enforced on every
// store write, not only at Validate() time).
//
// `credentialIDs` is a precomputed set built by the caller (snapshot
// from GetCredentials before the write lock; under read-lock during
// Validate). The provider-match invariant resolves per-ref via
// m.GetCredential — the canonical lookup against the persisted
// credential row.
//
// `credentials` is the same snapshot as full configs (id + provider) —
// the group-aware validator (models.ValidateCredentialRefs) needs the
// PROVIDER of every referenced credential to enforce the same-provider
// invariant across a mixed direct/group list.
//
// Cheap guards (empty ID / Name, duplicate / not-found) are NOT
// re-run here — those live in AddModel / UpdateModel (write path) and
// Validate (bulk path iterates `modelList` from the same source).
//
// Returns the same error texts the JSON-backed ModelsConfig.Validate
// path emits, so downstream callers (pkg/ui/server.go surfaces, the
// ModelsConfigInterface.Save callers, the existing 9-case validation
// matrix test) keep matching.
func (m *ModelsManager) validateModelAgainstCredentials(model models.ModelConfig, credentialIDs map[string]bool, credentials []models.CredentialConfig) error {
	if model.Internal {
		// Phase 1: internal models must carry at least one credential ref.
		// Empty Credentials ⇒ keep the legacy error text verbatim so
		// downstream callers that grep the message keep working.
		if len(model.Credentials) == 0 {
			return fmt.Errorf("model %s: credential_id is required when internal is true", model.ID)
		}

		// Per-ref validation (Task 6 validation matrix).
		seen := make(map[string]bool, len(model.Credentials))
		for idx, ref := range model.Credentials {
			// credential-groups: a GROUP ref carries no credential id
			// (the locked representation) — the legacy per-ref checks
			// below apply to DIRECT refs only; the group ref is
			// validated by the group-aware validator further down
			// (R-1/R-3/R-4/R-5 + the provider-parity rule).
			if ref.IsGroupRef() {
				continue
			}
			if ref.CredentialID == "" {
				return fmt.Errorf("model %s: credentials[%d].credential_id is empty", model.ID, idx)
			}
			if !credentialIDs[ref.CredentialID] {
				return fmt.Errorf("model %s: credential_id '%s' references non-existent credential", model.ID, ref.CredentialID)
			}
			if ref.Weight <= 0 {
				return fmt.Errorf("model %s: credentials[%d] (credential_id=%q): weight must be > 0, got %d", model.ID, idx, ref.CredentialID, ref.Weight)
			}
			if seen[ref.CredentialID] {
				return fmt.Errorf("model %s: duplicate credential_id '%s' in credentials list", model.ID, ref.CredentialID)
			}
			seen[ref.CredentialID] = true
		}
		if len(model.Credentials) > models.MaxCredentialRefs {
			return fmt.Errorf("model %s: credentials list exceeds max of %d refs", model.ID, models.MaxCredentialRefs)
		}

		// Provider-match invariant: every ref's credential must share
		// Credentials[0]'s provider (case-insensitive). Looks up via
		// GetCredential so the comparison reflects the actual stored
		// credential row.
		primaryCred := m.GetCredential(model.Credentials[0].CredentialID)
		if primaryCred != nil {
			primaryProvider := strings.ToLower(primaryCred.Provider)
			for idx, ref := range model.Credentials[1:] {
				refCred := m.GetCredential(ref.CredentialID)
				if refCred == nil {
					continue // already caught by the existence check above
				}
				if strings.ToLower(refCred.Provider) != primaryProvider {
					return fmt.Errorf("model %s: credentials[%d] (credential_id=%q) provider %q does not match primary provider %q",
						model.ID, idx+1, ref.CredentialID, refCred.Provider, primaryCred.Provider)
				}
			}
		}

		if model.InternalModel == "" {
			return fmt.Errorf("model %s: internal_model is required when internal is true", model.ID)
		}

		// credential-groups (phase1 §b / T-9): the group-aware
		// model-ref rules (R-1..R-7) — the group-aware twin of the
		// legacy per-ref checks above. It runs LAST so every legacy
		// error text keeps its priority (the 9-case validation matrix
		// asserts on those texts verbatim).
		//
		// The group set is the FLATTEN AUTHORITY (m.groups) — what
		// validates is what resolves. The model kind is passed
		// explicitly: the R-5 rule (non-chat kinds forbid group refs)
		// only fires when the kind is known.
		if err := m.validateGroupAwareCredentialRefs(model, credentials); err != nil {
			return err
		}
	}
	// DEAD-POST-P1 (remove-external-upstream): the non-internal
	// credentials carve-out below existed ONLY for the
	// ultimate-external D3 provider probe, whose sole reader
	// (the retired raw-passthrough handler) was deleted with the
	// external upstream path. With every write stamping internal=true
	// (P1 task 7) and legacy internal=0 rows disabled by migration 032,
	// no non-internal model can carry credentials through this
	// validator anymore. The tolerate-credentials-when-not-internal
	// behavior is kept verbatim (it is now vacuous) — removing it is a
	// schema-adjacent behavior change this commission does not bundle.

	// Validate secondary upstream model
	if model.SecondaryUpstreamModel != "" {
		if !model.Internal {
			return fmt.Errorf("model %s: secondary_upstream_model requires internal to be true", model.ID)
		}
	}

	// responses-api-adapter / wi-ac82df5d — the WRITE-surface api_type
	// gate (store mirror of ModelsConfig.Validate; the SAME shared helper
	// the admin POST/PUT gates call, so the three sites cannot drift).
	// Strict: unknown ⇒ reject; non-chat kinds carry no upstream wire to
	// name ⇒ any non-empty api_type is rejected. Group rows never reach
	// here (validateBeforeWrite routes them to validateGroupWrite, whose
	// ValidateKindRules group arm carries the same api_type rejection).
	if err := models.ValidateAPIType(&model); err != nil {
		return err
	}

	// Validate peak hour configuration
	if model.PeakHourEnabled {
		// Peak hours require internal upstream
		if !model.Internal {
			return fmt.Errorf("model %s: peak_hour_enabled requires internal to be true", model.ID)
		}

		// All peak hour fields must be provided
		if model.PeakHourStart == "" {
			return fmt.Errorf("model %s: peak_hour_start is required when peak_hour_enabled is true", model.ID)
		}
		if model.PeakHourEnd == "" {
			return fmt.Errorf("model %s: peak_hour_end is required when peak_hour_enabled is true", model.ID)
		}
		if model.PeakHourTimezone == "" {
			return fmt.Errorf("model %s: peak_hour_timezone is required when peak_hour_enabled is true", model.ID)
		}
		if model.PeakHourModel == "" {
			return fmt.Errorf("model %s: peak_hour_model is required when peak_hour_enabled is true", model.ID)
		}

		// Validate HH:MM format for start and end
		if err := models.ValidateTimeFormat(model.PeakHourStart); err != nil {
			return fmt.Errorf("model %s: invalid peak_hour_start: %w", model.ID, err)
		}
		if err := models.ValidateTimeFormat(model.PeakHourEnd); err != nil {
			return fmt.Errorf("model %s: invalid peak_hour_end: %w", model.ID, err)
		}

		// Validate UTC offset
		if err := models.ValidateUTCOffset(model.PeakHourTimezone); err != nil {
			return fmt.Errorf("model %s: invalid peak_hour_timezone: %w", model.ID, err)
		}

		// Reject same start and end times (would create empty or full-day window)
		if model.PeakHourStart == model.PeakHourEnd {
			return fmt.Errorf("model %s: peak_hour_start and peak_hour_end cannot be the same", model.ID)
		}
	}

	// ImgGen Models commission / BE-D2 + Architect Amendment 2:
	// call the shared kind-rule validator. primaryProvider is
	// the lowercased provider of Credentials[0] (best effort —
	// unknown primary ⇒ "" so the image-gen provider gate
	// degrades gracefully). An image-gen row with zero
	// credentials will be rejected by the image-gen rule
	// "Credentials non-empty" regardless.
	var primaryProvider string
	if len(model.Credentials) > 0 {
		if pcred := m.GetCredential(model.Credentials[0].CredentialID); pcred != nil {
			primaryProvider = strings.ToLower(pcred.Provider)
		}
	}
	if err := models.ValidateKindRules(&model, primaryProvider); err != nil {
		return err
	}

	return nil
}

// validateGroupAwareCredentialRefs runs the credential-group model-ref
// rules (R-1..R-7 of phase1 §b) against the in-memory group map (the
// FLATTEN AUTHORITY — what validates is what resolves) and the
// credential snapshot.
//
// The rules it enforces:
// R-1 — a ref is exactly one of direct / group (both-set and
// neither-set are rejected);
// R-3 — a group ref must name an existing group and carry weight > 0;
// R-4 — the EXPANDED list (direct refs + group members) must not
// exceed models.MaxCredentialRefs — the raw cap is checked separately;
// R-5 — non-chat kinds forbid group refs;
// plus the same-provider invariant across a mixed direct/group list.
//
// The kind is passed EXPLICITLY: without it the R-5 rule can never fire
// (an empty kind defaults to "chat", where groups are allowed).
func (m *ModelsManager) validateGroupAwareCredentialRefs(model models.ModelConfig, credentials []models.CredentialConfig) error {
	groups := m.credentialGroupSnapshot()

	// R-5 — enforced HERE, against the real kind constants. The shared
	// validator's own non-chat check is a redundant backstop; the
	// authoritative check must name the real kind ("image-gen"), so it
	// lives on this side of the seam.
	for idx, ref := range model.Credentials {
		if !ref.IsGroupRef() {
			continue
		}
		switch model.Kind {
		case models.KindDecision, models.KindImageGen, models.KindGroup:
			return fmt.Errorf("model %s: credentials[%d]: credential group refs are not allowed for kind %q", model.ID, idx, model.Kind)
		}
	}

	if err := models.ValidateCredentialRefs(model.Credentials, groups, credentials, model.Kind); err != nil {
		return fmt.Errorf("model %s: %w", model.ID, err)
	}
	return nil
}

// validateBeforeWrite runs the per-model validation rules from
// validateModelAgainstCredentials against a fresh credential-IDs
// snapshot, BEFORE acquiring the write lock. The snapshot is built
// outside the write lock (GetCredentials takes RLock; a write Lock
// would deadlock on the re-entrant read).
//
// Phase-1 W4 hardening — AddModel / UpdateModel call this so the
// store write path enforces the same per-ref rules Validate() does.
// The cheap guards (empty ID / Name, duplicate / not-found) stay in
// AddModel / UpdateModel and run before this helper.
//
// load-balance-groups / Am23 (🔴 ship-gate pin): kind=="group"
// rows route to the GROUP validators HERE — BEFORE
// validateModelAgainstCredentials' Internal gate, which rejects
// Internal=true + Credentials=[] — exactly the group-row shape.
// Branching lower (e.g. at the ValidateKindRules call at the
// bottom of validateModelAgainstCredentials) would leave that gate
// reachable and make groups unsavable. Both production write sites
// (AddModel + UpdateModel) funnel through this one chokepoint.
func (m *ModelsManager) validateBeforeWrite(model models.ModelConfig) error {
	// credential-groups (phase1 §b R-5): group refs are forbidden on
	// non-chat kinds. The gate sits BEFORE the kind routing so a
	// group-kind row is covered too (kind=="group" routes to the
	// load-balance-group validators and never reaches the credential
	// validator).
	for idx, ref := range model.Credentials {
		if !ref.IsGroupRef() {
			continue
		}
		switch model.Kind {
		case models.KindDecision, models.KindImageGen, models.KindGroup:
			return fmt.Errorf("model %s: credentials[%d]: credential group refs are not allowed for kind %q", model.ID, idx, model.Kind)
		}
	}

	// Am23 kind-routing — the branch precedes the Internal gate.
	if model.Kind == models.KindGroup {
		return m.validateGroupWrite(model)
	}
	creds := m.GetCredentials() // RLock — OK, no write Lock held yet
	credentialIDs := make(map[string]bool, len(creds))
	for _, c := range creds {
		credentialIDs[c.ID] = true
	}
	if err := m.validateModelAgainstCredentials(model, credentialIDs, creds); err != nil {
		return err
	}
	// The write-time half of the rewrite-boundary lane check: a chat
	// model's fallback chain must not name a DECISION-lane group (the
	// chat lane would carry the decision member into its race list).
	return models.ValidateFallbackChainLanes(&model, m.GetModels())
}

// validateGroupWrite is the group-row counterpart of
// validateModelAgainstCredentials (Am23 routing target): the
// field-level G-rules via the shared ValidateKindRules seam plus
// the collection-aware ValidateGroupMembers (member existence /
// kind / weight / dup / cap and the G8 cross-group uniqueness
// scan) against a pre-lock snapshot of the model table. The
// snapshot matches the validateBeforeWrite credential-snapshot
// posture (built outside the write lock; the DB uniqueness
// constraints plus the duplicate-ID guards in AddModel/UpdateModel
// bound the TOCTOU window).
func (m *ModelsManager) validateGroupWrite(model models.ModelConfig) error {
	if err := models.ValidateKindRules(&model, ""); err != nil {
		return err
	}
	return models.ValidateGroupMembers(&model, m.GetModels())
}

// Credential management methods

// GetCredential returns the credential configuration for a given ID
func (m *ModelsManager) GetCredential(id string) *models.CredentialConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()

	query := `SELECT id, provider, api_key, coalesce(base_url, ''), created_at, updated_at FROM credentials WHERE id = ?`
	if m.store.Dialect == PostgreSQL {
		query = `SELECT id, provider, api_key, coalesce(base_url, ''), created_at, updated_at FROM credentials WHERE id = $1`
	}

	var dbCred dbCredentialRow
	err := m.store.DB.QueryRowContext(context.Background(), query, id).Scan(
		&dbCred.ID,
		&dbCred.Provider,
		&dbCred.APIKey,
		&dbCred.BaseURL,
		&dbCred.CreatedAt,
		&dbCred.UpdatedAt,
	)
	if err != nil {
		return nil
	}

	cred := &models.CredentialConfig{
		ID:       dbCred.ID,
		Provider: dbCred.Provider,
		APIKey:   dbCred.APIKey,
		BaseURL:  dbCred.BaseURL,
	}

	// Decrypt API key
	if dbCred.APIKey != "" {
		decrypted, err := crypto.Decrypt(dbCred.APIKey)
		if err != nil {
			log.Printf("Warning: failed to decrypt API key for credential %s: %v", dbCred.ID, err)
		} else {
			cred.APIKey = decrypted
		}
	}

	return cred
}

// GetCredentials returns all credential configurations
func (m *ModelsManager) GetCredentials() []models.CredentialConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()

	query := `SELECT id, provider, api_key, coalesce(base_url, ''), created_at, updated_at FROM credentials ORDER BY id`
	rows, err := m.store.DB.QueryContext(context.Background(), query)
	if err != nil {
		return []models.CredentialConfig{}
	}
	defer rows.Close()

	var result []models.CredentialConfig
	for rows.Next() {
		var dbCred dbCredentialRow
		if err := rows.Scan(&dbCred.ID, &dbCred.Provider, &dbCred.APIKey, &dbCred.BaseURL, &dbCred.CreatedAt, &dbCred.UpdatedAt); err != nil {
			continue
		}

		cred := models.CredentialConfig{
			ID:       dbCred.ID,
			Provider: dbCred.Provider,
			APIKey:   dbCred.APIKey,
			BaseURL:  dbCred.BaseURL,
		}

		// Decrypt API key
		if cred.APIKey != "" {
			decrypted, err := crypto.Decrypt(cred.APIKey)
			if err != nil {
				log.Printf("Warning: failed to decrypt API key for credential %s: %v", cred.ID, err)
			} else {
				cred.APIKey = decrypted
			}
		}

		result = append(result, cred)
	}
	return result
}

// GetCredentialStrict is the error-propagating twin of GetCredential:
// returns (nil, ErrCredentialNotFound) — wrapping sql.ErrNoRows — when
// the row does not exist, (nil, err) unchanged on infrastructure
// failure, and CRITICALLY (nil, ErrDecryptionFailed) when the stored
// API key cannot be decrypted. The legacy GetCredential WARNs and
// serves the raw ciphertext as the APIKey (the legacy GetCredential's
// ciphertext-serving hazard);
// the strict twin NEVER serves ciphertext (arch §5, matrix row 5).
func (m *ModelsManager) GetCredentialStrict(ctx context.Context, id string) (*models.CredentialConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	query := `SELECT id, provider, api_key, coalesce(base_url, ''), created_at, updated_at FROM credentials WHERE id = ?`
	if m.store.Dialect == PostgreSQL {
		query = `SELECT id, provider, api_key, coalesce(base_url, ''), created_at, updated_at FROM credentials WHERE id = $1`
	}

	var dbCred dbCredentialRow
	err := m.store.DB.QueryRowContext(ctx, query, id).Scan(
		&dbCred.ID,
		&dbCred.Provider,
		&dbCred.APIKey,
		&dbCred.BaseURL,
		&dbCred.CreatedAt,
		&dbCred.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrCredentialNotFound
		}
		return nil, err
	}

	cred := &models.CredentialConfig{
		ID:       dbCred.ID,
		Provider: dbCred.Provider,
		APIKey:   dbCred.APIKey,
		BaseURL:  dbCred.BaseURL,
	}

	// Decrypt API key — decrypt failure is a HARD error here (never
	// serve ciphertext).
	if dbCred.APIKey != "" {
		decrypted, err := crypto.Decrypt(dbCred.APIKey)
		if err != nil {
			return nil, ErrDecryptionFailed
		}
		cred.APIKey = decrypted
	}

	return cred, nil
}

// GetCredentialsStrict is the error-propagating twin of GetCredentials.
// Per planner ruling J: a per-row crypto.Decrypt failure ABORTS the
// whole scan and returns (partial, ErrDecryptionFailureInScan) — the
// row with the raw ciphertext MUST NOT appear in the partial slice,
// and consumers must treat any non-nil error as "do not swap" (a
// partial swap would risk masking configuration corruption such as a
// wrong encryption key or manual SQL edit). A legitimate empty
// credential table returns ([], nil); an infrastructure error returns
// (nil, err).
func (m *ModelsManager) GetCredentialsStrict(ctx context.Context) ([]models.CredentialConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	query := `SELECT id, provider, api_key, coalesce(base_url, ''), created_at, updated_at FROM credentials ORDER BY id`
	rows, err := m.store.DB.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []models.CredentialConfig
	for rows.Next() {
		var dbCred dbCredentialRow
		if err := rows.Scan(&dbCred.ID, &dbCred.Provider, &dbCred.APIKey, &dbCred.BaseURL, &dbCred.CreatedAt, &dbCred.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan error: %w", err)
		}

		cred := models.CredentialConfig{
			ID:       dbCred.ID,
			Provider: dbCred.Provider,
			APIKey:   dbCred.APIKey,
			BaseURL:  dbCred.BaseURL,
		}

		// Decrypt API key — per-row failure aborts the entire scan
		// ([PLANNER-J]); the offending row is never appended.
		if cred.APIKey != "" {
			decrypted, err := crypto.Decrypt(cred.APIKey)
			if err != nil {
				return result, ErrDecryptionFailureInScan
			}
			cred.APIKey = decrypted
		}

		result = append(result, cred)
	}
	if err := rows.Err(); err != nil {
		return result, fmt.Errorf("rows error: %w", err)
	}
	return result, nil
}

// AddCredential adds a new credential configuration
func (m *ModelsManager) AddCredential(cred models.CredentialConfig) error {
	if err := cred.Validate(); err != nil {
		return err
	}

	// Encrypt API key before storing
	encryptedAPIKey := cred.APIKey
	if encryptedAPIKey != "" {
		encrypted, err := crypto.Encrypt(cred.APIKey)
		if err != nil {
			return fmt.Errorf("failed to encrypt API key: %w", err)
		}
		encryptedAPIKey = encrypted
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var query string
	if m.store.Dialect == PostgreSQL {
		query = `INSERT INTO credentials (id, provider, api_key, base_url, created_at, updated_at) VALUES ($1, $2, $3, $4, NOW(), NOW())`
	} else {
		query = `INSERT INTO credentials (id, provider, api_key, base_url, created_at, updated_at) VALUES (?, ?, ?, ?, datetime('now'), datetime('now'))`
	}

	_, err := m.store.DB.ExecContext(context.Background(), query, cred.ID, cred.Provider, encryptedAPIKey, cred.BaseURL)
	return err
}

// UpdateCredential updates an existing credential configuration
func (m *ModelsManager) UpdateCredential(id string, cred models.CredentialConfig) error {
	if err := cred.Validate(); err != nil {
		return err
	}
	if cred.ID != id {
		return models.ErrCannotChangeCredentialID
	}

	// Encrypt API key before storing
	encryptedAPIKey := cred.APIKey
	if encryptedAPIKey != "" {
		encrypted, err := crypto.Encrypt(cred.APIKey)
		if err != nil {
			return fmt.Errorf("failed to encrypt API key: %w", err)
		}
		encryptedAPIKey = encrypted
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// credential-groups (phase1 §c.4 / T-17): a provider change on a
	// GROUPED credential breaks the same-provider invariant of every
	// group that lists it as a member — block it at the source (the
	// error names the group). The lookups take groupsMu only, so they
	// are safe inside this m.mu.Lock() span (lock order m.mu → groupsMu).
	if currentProvider := m.credentialProviderNoLock(id); currentProvider != "" && !strings.EqualFold(currentProvider, cred.Provider) {
		for _, g := range m.credentialGroupsContainingCredential(id) {
			if !strings.EqualFold(g.Provider, cred.Provider) {
				return fmt.Errorf("credential '%s' cannot change provider from %q to %q — it is a member of credential group '%s' whose provider is %q",
					id, currentProvider, cred.Provider, g.ID, g.Provider)
			}
		}
	}

	var query string
	if m.store.Dialect == PostgreSQL {
		query = `UPDATE credentials SET provider = $1, api_key = $2, base_url = $3, updated_at = NOW() WHERE id = $4`
	} else {
		query = `UPDATE credentials SET provider = ?, api_key = ?, base_url = ?, updated_at = datetime('now') WHERE id = ?`
	}

	result, err := m.store.DB.ExecContext(context.Background(), query, cred.Provider, encryptedAPIKey, cred.BaseURL, id)
	if err != nil {
		return err
	}

	rowsAffected, _ := result.RowsAffected()
	if rowsAffected == 0 {
		return models.ErrCredentialNotFound
	}
	return nil
}

// RemoveCredential removes a credential configuration
//
// In-use guard scans every model's Credentials slice (the new
// ordered, weighted list). When a single-credential model with the
// legacy CredentialID field would have been caught by `model.CredentialID
// == id`, the new guard catches it on `Credentials[i].CredentialID == id`
// (any ref). Phase 2's engine invalidation hook follows the same
// pattern.
//
// credential-groups (phase1 §c.4 / T-16): the guard ALSO covers the
// group-membership surface — a credential that is a member of any
// credential group cannot be deleted (the message names BOTH surfaces:
// the referencing models and the groups). Without this the guard has a
// hole: a group-only credential escapes the model scan and becomes a
// dangling group member.
func (m *ModelsManager) RemoveCredential(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Check if credential is in use by a model
	modelList, _ := m.scanModels(m.qb.GetAllModels())
	var usedByModels []string
	for _, model := range modelList {
		for _, ref := range model.Credentials {
			if ref.CredentialID == id {
				usedByModels = append(usedByModels, model.ID)
				break
			}
		}
	}

	// ... and by a credential group (lock-free with respect to m.mu —
	// this span holds m.mu.Lock()).
	usedByGroups := m.GroupsContainingCredential(id)

	if len(usedByModels) > 0 || len(usedByGroups) > 0 {
		surfaces := make([]string, 0, 2)
		if len(usedByModels) > 0 {
			surfaces = append(surfaces, fmt.Sprintf("model '%s'", strings.Join(usedByModels, "', '")))
		}
		if len(usedByGroups) > 0 {
			surfaces = append(surfaces, fmt.Sprintf("credential group '%s'", strings.Join(usedByGroups, "', '")))
		}
		return fmt.Errorf("credential '%s' is in use by %s: %w", id, strings.Join(surfaces, " and "), models.ErrCredentialInUse)
	}

	var query string
	if m.store.Dialect == PostgreSQL {
		query = `DELETE FROM credentials WHERE id = $1`
	} else {
		query = `DELETE FROM credentials WHERE id = ?`
	}

	result, err := m.store.DB.ExecContext(context.Background(), query, id)
	if err != nil {
		return err
	}

	rowsAffected, _ := result.RowsAffected()
	if rowsAffected == 0 {
		return models.ErrCredentialNotFound
	}

	// Phase 2: clear engine bindings AND cooldowns for the deleted
	// credential across all models (S6 combined pass). The in-use
	// guard above makes in-process deletion of a referenced
	// credential impossible; this hook is the defensive path for
	// direct external SQL deletes and mid-flight races. Nil-safe.
	m.engine.OnCredentialDeleted(id)
	return nil
}

// publishCredentialsChanged broadcasts model.credentials.changed on
// the bus (nil-bus tolerant). The on-behalf-of-the-engine drain loop
// refreshes engine state from these events; the synchronous
// OnModelChanged call in the write path remains the primary
// invalidation.
func (m *ModelsManager) publishCredentialsChanged(modelID string) {
	if m.eventBus == nil {
		return
	}
	m.eventBus.Publish(events.Event{
		Type:      credentiallb.EventCredentialsChanged,
		Timestamp: time.Now().Unix(),
		Data:      map[string]interface{}{"model_id": modelID},
	})
}

// ResolveInternalConfig resolves the full internal upstream configuration.
//
// Legacy single-credential resolution — always uses Credentials[0].
// The Phase 2 LB engine (pkg/credentiallb) introduces
// ResolveInternalConfigWithAffinity for multi-credential models with
// conversation-sticky affinity; this stays as the single-credential
// fast path (byte-identical to pre-change behavior) and as the
// nil-engine delegation target.
func (m *ModelsManager) ResolveInternalConfig(modelID string) (provider, apiKey, baseURL, model string, ok bool) {
	// P0 shadowfix — resolve by ROW IDENTITY (GetModelNative), like
	// ResolveInternalConfigWithAffinity above. This is an EXECUTION-
	// resolution seam (its only consumer is the normalizer's provider
	// detection, which runs per attempt): for a member ID claimed by
	// its own group (the day-1 self-shadow shape coding-group[coding])
	// the claims-first read returned the GROUP row (no credentials) and
	// the provider came back "unknown" for that member only.
	// Client-facing reads keep the claims-first GetModel.
	modelConfig := m.GetModelNative(modelID)
	if modelConfig == nil || !modelConfig.Internal {
		return "", "", "", "", false
	}

	// credential-groups (phase1 §d.2 site 8 / T-23b): flatten BEFORE
	// the PrimaryCredentialID() read. A group-primary model has an
	// EMPTY Credentials[0].CredentialID (the locked representation) —
	// reading it raw would resolve the GROUP id as a credential and
	// degrade the provider to "unknown" (a SILENT failure: the only
	// production consumer is normalizers.DetectProvider).
	flatRefs := m.FlattenCredentialRefs(modelConfig)
	primaryCredentialID := ""
	if len(flatRefs) > 0 {
		primaryCredentialID = flatRefs[0].CredentialID
	}
	if primaryCredentialID == "" {
		return "", "", "", "", false
	}

	cred := m.GetCredential(primaryCredentialID)
	if cred == nil {
		return "", "", "", "", false
	}

	provider, apiKey, baseURL, model = resolveWithCredential(modelConfig, cred)
	return provider, apiKey, baseURL, model, true
}

// resolveWithCredential resolves every resolution field that depends
// only on (modelConfig, credential): provider from the credential,
// baseURL with the model's InternalBaseURL override taking
// precedence, and InternalModel with peak-hour substitution
// (ResolvePeakHourModel + the [PEAK-HOUR] log line).
//
// SHARED by the legacy 5-tuple path and the affinity struct path
// (P2-5) so peak-hour substitution cannot drift between them.
func resolveWithCredential(modelConfig *models.ModelConfig, cred *models.CredentialConfig) (provider, apiKey, baseURL, actualModel string) {
	// The composition lives in pkg/models.ResolveCredentialFor — the
	// SINGLE source of truth shared with the image-gen group's in-request
	// credential-list seam (ResolveCredentialFor composes a SPECIFIC
	// credential ref exactly like this resolver does). Delegating here
	// keeps the two paths from drifting (peak-hour + baseURL override).
	resolved := models.ResolveCredentialFor(modelConfig, cred)
	return resolved.Provider, resolved.APIKey, resolved.BaseURL, resolved.InternalModel
}

// ResolvedCredential is the return shape of ResolveInternalConfigWithAffinity
// (reviewer pass #3, leader-ruled struct form). Field mapping vs the
// legacy 5-tuple: Provider/APIKey/BaseURL/InternalModel ↔ the legacy
// provider/apiKey/baseURL/model; the trailing ok bool of the method ↔
// the legacy ok. NEW fields: CredentialID (which credential in the
// model's list was selected — for #16f prompt-cache observability and
// the phase3 model_credential_selected event payload) and NewlyBound
// (W-1 signal: true ⇔ this call stored a new engine binding — the
// only way newlyBound flows from the engine's binding-store side
// effect through to the proxy call sites).
//
// Phase 3: this is now an alias of models.ResolvedCredential. The
// canonical declaration lives in pkg/models so the ModelsConfigInterface
// method signature can refer to it without an import cycle. The alias
// here is the SOLE assignment / read target — the dbStore
// implementation populates models.ResolvedCredential fields directly.
type ResolvedCredential = models.ResolvedCredential

// ResolveInternalConfigWithAffinity resolves a credential for modelID,
// applying the LB engine when the model has 2+ credentials.
//
// Branch table (contract Task 9):
//   - m.engine == nil            → mirror the legacy single-credential
//     resolution (struct form); ok=false on failure.
//   - model nil / non-internal   → (ResolvedCredential{}, false).
//   - len(Credentials) == 0      → legacy-equivalent: ok=false.
//   - len(Credentials) == 1      → E-3 fast path: resolve
//     Credentials[0] directly with NO engine call and NO map writes —
//     byte-identical to today, zero engine overhead. NewlyBound=false.
//   - len(Credentials) >= 2      → engine.GetOrSelect(modelID,
//     conversationKey); ErrNoCredentials → ok=false; the picked
//     credential's row missing (deleted mid-flight, e.g. direct SQL
//     delete) → defensive engine invalidation for that credential
//     (bindings + cooldowns dropped so the NEXT call re-selects a
//     live credential) and THIS call returns ok=false.
//
// W-2: conversationKey == "" ⇒ the engine performs a fresh weighted
// pick per call with NO binding stored; per C2 the returned
// NewlyBound is false for empty-key picks (newlyBound ⇔ a binding was
// stored on this call). DEBUG-log observability for empty-key fresh
// picks is phase3's responsibility (handler-side) — this layer stays
// silent for them.
func (m *ModelsManager) ResolveInternalConfigWithAffinity(modelID, conversationKey string) (ResolvedCredential, bool) {
	// remove-external-upstream P5 — resolve by ROW IDENTITY (claims
	// bypassed), NOT the client-facing claim-first GetModel. This seam
	// is an EXECUTION-resolution step: every caller already holds the
	// concrete member row (directGetModel / NewInternalHandler's
	// modelConfig), and the group member machinery is documented to
	// resolve by row identity (GetModelNative / §3.4 Am22-L1 — a
	// claims-first lookup here infinite-loops the day-1 self-shadow
	// group coding[coding]). The JSON backend's twin and the
	// modelscache decorator are ALREADY claim-blind (the decorator's
	// lookupCachedModel is the claim-blind fast path); this aligns the
	// raw DB manager with both. Pre-P1 the difference was invisible
	// (group members were external and never resolved); post-P1 every
	// member is internal, so the self-shadow member must resolve its
	// OWN credentials.
	modelConfig := m.GetModelNative(modelID)
	if modelConfig == nil || !modelConfig.Internal {
		return ResolvedCredential{}, false
	}

	// credential-groups (phase1 §d.2 site 6 / T-21 + §d.3): FLATTEN
	// BEFORE every len-branch. A model whose RAW list is a single group
	// ref would otherwise take the ==1 fast path and resolve the GROUP
	// id (an empty CredentialID under the locked representation) as a
	// credential → credentials-table miss → ok=false → 502 (the E-3
	// trap). The flattened slice is what the branches read.
	flatRefs := m.FlattenCredentialRefs(modelConfig)

	// Nil engine (hand-constructed instances) and empty credential
	// lists both degrade to the legacy single-credential shape:
	// PrimaryCredentialID → GetCredential → shared resolver. With no
	// primary configured this is ok=false, identical to today.
	if m.engine == nil || len(flatRefs) == 0 {
		primaryID := ""
		if len(flatRefs) > 0 {
			primaryID = flatRefs[0].CredentialID
		}
		if primaryID == "" {
			return ResolvedCredential{}, false
		}
		cred := m.GetCredential(primaryID)
		if cred == nil {
			return ResolvedCredential{}, false
		}
		provider, apiKey, baseURL, actualModel := resolveWithCredential(modelConfig, cred)
		return ResolvedCredential{
			Provider:      provider,
			APIKey:        apiKey,
			BaseURL:       baseURL,
			InternalModel: actualModel,
			CredentialID:  primaryID,
			NewlyBound:    false,
		}, true
	}

	// E-3 single-credential fast path: NO engine call, NO map writes.
	if len(flatRefs) == 1 {
		fastID := flatRefs[0].CredentialID
		cred := m.GetCredential(fastID)
		if cred == nil {
			return ResolvedCredential{}, false
		}
		provider, apiKey, baseURL, actualModel := resolveWithCredential(modelConfig, cred)
		return ResolvedCredential{
			Provider:      provider,
			APIKey:        apiKey,
			BaseURL:       baseURL,
			InternalModel: actualModel,
			CredentialID:  fastID,
			NewlyBound:    false, // fast path never stores a binding
		}, true
	}

	// 2+ credentials: engine path (affinity for non-empty keys, fresh
	// weighted pick without binding for empty keys).
	credID, newlyBound, err := m.engine.GetOrSelect(modelID, conversationKey)
	if err != nil || credID == "" {
		return ResolvedCredential{}, false
	}
	cred := m.GetCredential(credID)
	if cred == nil {
		// Deleted mid-flight (direct SQL delete raced the resolution —
		// the credentials_json still references the dead row).
		// Defensive healing: (1) OnCredentialDeleted clears every
		// binding + cooldown row for the dead credential (S6 hygiene —
		// it can never be selected again); (2) ExcludeAndReselect
		// seeds a default-length cooldown on it and rebinds THIS
		// conversation to a healthy credential, so the NEXT call
		// deterministically re-selects a live credential instead of
		// re-picking the dead one until the dangling ref is cleaned
		// up. Per the contract THIS call still fails with ok=false.
		//
		// DELIBERATE RE-SEED ASYMMETRY (Item 6a): OnCredentialDeleted
		// above clears st.cooldowns[credID] to zero; the very next
		// ExcludeAndReselect call re-seeds a fresh defaultCooldown
		// row on the SAME credential. The asymmetry is intentional:
		// if we left the cooldown slot empty after the S6 hygiene
		// clear, a subsequent GetOrSelect could pick the dead
		// credential before the dangling credentials_json ref is
		// cleaned up by an external writer — re-seeding the
		// cooldown deterministically blocks every future selection
		// of credID until the row expires (or OnCredentialDeleted
		// re-fires after another failed resolution). The Cooldowns
		// GAUGE is therefore >= 1 for the lifetime of the dangling
		// ref + the cooldown TTL — that is the heal's visible
		// side-effect, pinned by the Failovers==1 && Cooldowns==1
		// assertions in TestResolveInternalConfigWithAffinity_BranchTable.
		log.Printf("[WARN] [credentiallb] credential %s vanished mid-flight for model %s — clearing engine state, resolution fails this call", credID, modelID)
		m.engine.OnCredentialDeleted(credID)
		m.engine.ExcludeAndReselect(modelID, conversationKey, credID, 0)
		return ResolvedCredential{}, false
	}

	provider, apiKey, baseURL, actualModel := resolveWithCredential(modelConfig, cred)
	return ResolvedCredential{
		Provider:      provider,
		APIKey:        apiKey,
		BaseURL:       baseURL,
		InternalModel: actualModel,
		CredentialID:  credID,
		NewlyBound:    newlyBound,
	}, true
}

// ResolveInternalConfigWithAffinityCached is the resolver variant the
// pkg/modelscache decorator consumes on its hot path (planner
// correction 3 / council D3): identical branching to
// ResolveInternalConfigWithAffinity, but (a) it skips the m.GetModel
// re-read at the top — the caller supplies the CACHED model config —
// and (b) every m.GetCredential(...) call is replaced by the supplied
// credLookup closure, which the decorator backs with its in-memory
// credential map. The 2+-credentials engine path (GetOrSelect) and the
// dangling-reference defensive heal (OnCredentialDeleted +
// ExcludeAndReselect) are preserved verbatim, so multi-credential
// affinity and credFailover behave identically to the DB-backed
// resolver — with ZERO database reads on a warm cache.
//
// Callers hold the decorator's cache lock; this method takes no lock
// of its own — it touches only the supplied closures and the engine's
// own mutex (on the 2+-credentials path). It performs no I/O.
//
// CONFIRMED INTENT (leader ruling, 2026-08-28): the supplied
// credLookup does NOT strict-fill credentials that are missing from
// the cache — a credential added to the DB after boot becomes
// visible to resolution only via the next reconciler sweep (≤60s at
// the default interval). This is the accepted consistency window;
// do not "fix" it by strict-filling inside the resolver.
func (m *ModelsManager) ResolveInternalConfigWithAffinityCached(cached *models.ModelConfig, conversationKey string, credLookup func(credentialID string) (*models.CredentialConfig, bool)) (ResolvedCredential, bool) {
	if cached == nil || !cached.Internal {
		return ResolvedCredential{}, false
	}
	modelConfig := cached

	lookupCredential := func(id string) *models.CredentialConfig {
		if credLookup == nil {
			return nil
		}
		cred, ok := credLookup(id)
		if !ok {
			return nil
		}
		return cred
	}

	// resolveSingle is the shared tail of the two single-credential
	// paths below (the legacy PrimaryCredentialID shape and the E-3
	// fast path): resolve via exactly one credential ID or fail.
	// NewlyBound is always false — no engine call, no binding write
	// on either path.
	resolveSingle := func(credID string) (ResolvedCredential, bool) {
		cred := lookupCredential(credID)
		if cred == nil {
			return ResolvedCredential{}, false
		}
		provider, apiKey, baseURL, actualModel := resolveWithCredential(modelConfig, cred)
		return ResolvedCredential{
			Provider:      provider,
			APIKey:        apiKey,
			BaseURL:       baseURL,
			InternalModel: actualModel,
			CredentialID:  credID,
			NewlyBound:    false,
		}, true
	}

	// credential-groups (phase1 §d.2 site 7 / T-22 + §d.3): FLATTEN
	// BEFORE every len-branch (the E-3 trap: a single raw group ref
	// would otherwise resolve the GROUP id as a credential → 502).
	// The flatten reads the in-memory group map only — this resolver
	// stays ZERO-DB (phase1 §d.4).
	flatRefs := m.FlattenCredentialRefs(modelConfig)

	// Nil engine (hand-constructed instances) and empty credential
	// lists both degrade to the legacy single-credential shape —
	// identical to ResolveInternalConfigWithAffinity.
	if m.engine == nil || len(flatRefs) == 0 {
		primaryID := ""
		if len(flatRefs) > 0 {
			primaryID = flatRefs[0].CredentialID
		}
		if primaryID == "" {
			return ResolvedCredential{}, false
		}
		return resolveSingle(primaryID)
	}

	// E-3 single-credential fast path: NO engine call, NO map writes.
	if len(flatRefs) == 1 {
		return resolveSingle(flatRefs[0].CredentialID)
	}

	// 2+ credentials: engine path (affinity for non-empty keys, fresh
	// weighted pick without binding for empty keys). The engine is
	// already zero-DB-per-request (snapshot refreshed via
	// RebindFromStore / OnModelChanged), so this stays DB-free.
	credID, newlyBound, err := m.engine.GetOrSelect(modelConfig.ID, conversationKey)
	if err != nil || credID == "" {
		return ResolvedCredential{}, false
	}
	cred := lookupCredential(credID)
	if cred == nil {
		// Dangling reference (credential deleted while the model's
		// credentials_json still references it) — same defensive heal
		// as ResolveInternalConfigWithAffinity's dangling-reference
		// heal:
		// clear the engine state for the dead credential and rebind
		// this conversation to a live one; THIS call still fails.
		log.Printf("[WARN] [credentiallb] credential %s missing from cache for model %s — clearing engine state, resolution fails this call", credID, modelConfig.ID)
		m.engine.OnCredentialDeleted(credID)
		m.engine.ExcludeAndReselect(modelConfig.ID, conversationKey, credID, 0)
		return ResolvedCredential{}, false
	}

	provider, apiKey, baseURL, actualModel := resolveWithCredential(modelConfig, cred)
	return ResolvedCredential{
		Provider:      provider,
		APIKey:        apiKey,
		BaseURL:       baseURL,
		InternalModel: actualModel,
		CredentialID:  credID,
		NewlyBound:    newlyBound,
	}, true
}

// isDbBoolTrue converts a database value (bool or int64) to boolean
func isDbBoolTrue(v interface{}) bool {
	switch val := v.(type) {
	case bool:
		return val
	case int64:
		return val != 0
	case int:
		return val != 0
	default:
		return false
	}
}
