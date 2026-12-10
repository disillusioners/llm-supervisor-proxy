package database_test

// database_api_type_cache_test.go — responses-api-adapter / wi-ac82df5d
// (T1.8, the cache-decorated leg of the 22-column matrix).
//
// EXTERNAL test package (database_test) on purpose: pkg/modelscache
// imports pkg/store/database, so an in-package test file could not
// import the decorator (import cycle). The decorator itself needs NO
// change (whole-ModelConfig values; its copy is `cp := *m`) — this file
// only PROVES that against the real store:
//
//   - boot priming (the strict LIST reads → scanModelsContext) carries
//     api_type into the snapshot;
//   - a post-boot row read for the first time takes the SINGLE-ROW
//     strict fill (GetModelStrict / GetModelByNameStrict — the
//     modelSelectColumns* consts, the outage path) and comes back with
//     api_type while the decorator stays Healthy() (a consts omission
//     is "expected 21 destination arguments in Scan, not 22" →
//     markUnhealthy → 503 config_store_unavailable in production);
//   - the write-through mutator (AddModel) persists and serves the flag;
//   - an unknown value persisted OUTSIDE the write gate is served RAW by
//     the decorator (no normalization in the store/cache layer).

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/modelscache"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/store/database"
)

func TestStore_APIType_CacheDecoratedReadsRoundTrip(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "api-type-cache.db")
	t.Setenv("DATABASE_URL", "sqlite:"+dbPath)

	store, err := database.NewConnection(ctx)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.RunMigrations(ctx); err != nil {
		t.Fatalf("migrations: %v", err)
	}
	mgr, err := database.NewModelsManager(store, nil)
	if err != nil {
		t.Fatalf("NewModelsManager: %v", err)
	}
	t.Cleanup(mgr.Close)
	if err := mgr.AddCredential(models.CredentialConfig{ID: "api-type-cred", Provider: "openai", APIKey: "k"}); err != nil {
		t.Fatalf("AddCredential: %v", err)
	}

	newRow := func(id, apiType string) models.ModelConfig {
		return models.ModelConfig{
			ID: id, Name: id + "-name", Enabled: true, Internal: true,
			Credentials:            models.TestRefs("api-type-cred"),
			InternalModel:          "glm-5.0",
			SecondaryUpstreamModel: "glm-4-flash",
			APIType:                apiType,
		}
	}

	// Pre-boot row → carried by boot priming (the strict list reads).
	primed := newRow("api-type-primed", models.APITypeResponses)
	if err := mgr.AddModel(primed); err != nil {
		t.Fatalf("seed pre-boot row: %v", err)
	}

	cached, err := modelscache.NewCachedModelsConfig(mgr, modelscache.Options{ReconcileInterval: time.Hour})
	if err != nil {
		t.Fatalf("boot priming: %v", err)
	}
	t.Cleanup(cached.Stop)

	// 1) Snapshot read (boot priming).
	if m := cached.GetModel(primed.ID); m == nil || m.APIType != models.APITypeResponses {
		t.Fatalf("boot-primed row api_type = %+v, want %q", m, models.APITypeResponses)
	}
	for _, list := range [][]models.ModelConfig{cached.GetModels(), cached.GetEnabledModels()} {
		if len(list) != 1 || list[0].APIType != models.APITypeResponses {
			t.Errorf("boot-primed list carry: got %+v", list)
		}
	}

	// 2) A row written straight to the store AFTER boot — unknown to the
	// cache, so the next read takes the single-row STRICT fill (consts).
	late := newRow("api-type-late", models.APITypeChatCompletions)
	if err := mgr.AddModel(late); err != nil {
		t.Fatalf("seed post-boot row: %v", err)
	}
	m := cached.GetModel(late.ID)
	if m == nil {
		t.Fatalf("strict-fill GetModel(%s) returned nil — healthy=%v (a consts omission marks the decorator unhealthy = the 503 outage)", late.ID, cached.Healthy())
	}
	if m.APIType != models.APITypeChatCompletions {
		t.Errorf("strict-filled api_type = %q, want %q", m.APIType, models.APITypeChatCompletions)
	}
	// Name-keyed strict fill (GetModelByNameStrict — the second const
	// consumer): a DIFFERENT post-boot row, read FIRST by name so the
	// decorator's name index holds no entry for it.
	lateByName := newRow("api-type-late-by-name", models.APITypeResponses)
	if err := mgr.AddModel(lateByName); err != nil {
		t.Fatalf("seed post-boot by-name row: %v", err)
	}
	m = cached.GetModelByName(lateByName.Name)
	if m == nil {
		t.Fatalf("strict-fill GetModelByName(%s) returned nil — healthy=%v", lateByName.Name, cached.Healthy())
	}
	if m.ID != lateByName.ID || m.APIType != models.APITypeResponses {
		t.Errorf("name-keyed strict fill = (%s, %q), want (%s, %q)", m.ID, m.APIType, lateByName.ID, models.APITypeResponses)
	}

	// 3) Both single-row strict fills left the decorator HEALTHY — the
	// observable difference between a correct consts pair and the outage.
	if !cached.Healthy() {
		t.Fatal("the decorator is unhealthy after the strict fills — a modelSelectColumns* omission (scan 22 vs SELECT 21) is exactly the 503 config_store_unavailable outage")
	}

	// 4) Write-through mutator: AddModel through the decorator persists
	// the flag and serves it.
	through := newRow("api-type-through", models.APITypeChatCompletions)
	if err := cached.AddModel(through); err != nil {
		t.Fatalf("cached.AddModel: %v", err)
	}
	if m := cached.GetModel(through.ID); m == nil || m.APIType != models.APITypeChatCompletions {
		t.Fatalf("write-through read-back: %+v", m)
	}
	var raw string
	if err := store.DB.QueryRow("SELECT api_type FROM models WHERE id = ?", through.ID).Scan(&raw); err != nil {
		t.Fatalf("read stored api_type: %v", err)
	}
	if raw != models.APITypeChatCompletions {
		t.Errorf("stored api_type after the write-through = %q, want %q", raw, models.APITypeChatCompletions)
	}

	// 5) RAW passthrough: a value persisted OUTSIDE the write gate is
	// served verbatim by the decorator (the store/cache layer never
	// normalizes — NormalizeAPIType is the serve-path reader).
	if _, err := store.DB.ExecContext(ctx,
		`INSERT INTO models (id, name, enabled, fallback_chain_json, truncate_params_json, internal, credentials_json, credential_id, internal_base_url, internal_model, secondary_upstream_model, api_type)
		 VALUES ('api-type-weird', 'api-type-weird-name', 1, '[]', '[]', 1, '[]', '', '', 'glm-5.0', 'glm-4-flash', 'weird')`); err != nil {
		t.Fatalf("seed hand-written unknown row: %v", err)
	}
	m = cached.GetModel("api-type-weird")
	if m == nil {
		t.Fatalf("strict-fill of the hand-written row returned nil — healthy=%v", cached.Healthy())
	}
	if m.APIType != "weird" {
		t.Errorf("the decorator rewrote the stored value: api_type = %q, want %q (raw)", m.APIType, "weird")
	}
	if got := models.NormalizeAPIType(m.APIType); got != models.APITypeChatCompletions {
		t.Errorf("NormalizeAPIType(hand-written unknown) = %q, want %q", got, models.APITypeChatCompletions)
	}
	if !cached.Healthy() {
		t.Error("the decorator must stay healthy across every leg of this test")
	}
}
