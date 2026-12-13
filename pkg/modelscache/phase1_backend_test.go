package modelscache

// Phase 1 (backend) focused correctness tests — credential-group
// internal shares, CACHE layer: the every-copy-site mutate-isolation
// contract (AC-14b) and the twin-parity proof with the known
// undecryptable-member divergence pinned explicitly (AC-14).

import (
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

func phase1ShareMap(m map[string]int) *map[string]int { return &m }

// TestCredentialGroupShares_DeepCopyIsolation pins AC-14b at the cache
// copy sites: applySnapshot, GetCredentialGroup (detail),
// GetCredentialGroups (list), and the Add/Update write-through
// mirrors. Mutating a source map OR a handed-out map must never
// corrupt the cache state, and vice versa. Run TWICE for map
// iteration-order determinism.
func TestCredentialGroupShares_DeepCopyIsolation(t *testing.T) {
	for run := 0; run < 2; run++ {
		mgr, cache, cleanup := newCacheManager(t)

		// (a) applySnapshot copies the SOURCE map: mutating the input
		// after install must not change the cached map.
		srcShares := phase1ShareMap(map[string]int{"cred-openai": 60, "cred-zhipu": 40})
		groups := []models.CredentialGroupConfig{{
			ID: "g1", Name: "Pool", Provider: "openai",
			Members: []string{"cred-openai", "cred-zhipu"}, MemberShares: srcShares,
		}}
		cache.applySnapshot(nil, nil, nil, groups)
		(*srcShares)["cred-openai"] = 999
		delete(*srcShares, "cred-zhipu")
		if got := cache.groupsByID["g1"]; got == nil || (*got.MemberShares)["cred-openai"] != 60 || (*got.MemberShares)["cred-zhipu"] != 40 {
			cleanup()
			t.Fatalf("run %d: source mutation leaked through applySnapshot: %+v", run, got)
		}

		// (b) detail read hands out a COPY: mutating it must not
		// corrupt the cache.
		detail := cache.GetCredentialGroup("g1")
		if detail == nil || detail.MemberShares == nil {
			cleanup()
			t.Fatalf("run %d: cached group has no shares: %+v", run, detail)
		}
		(*detail.MemberShares)["cred-openai"] = -1
		if got := cache.groupsByID["g1"]; (*got.MemberShares)["cred-openai"] != 60 {
			cleanup()
			t.Fatalf("run %d: detail mutation leaked into the cache: %v", run, *got.MemberShares)
		}

		// (c) list snapshot hands out copies.
		list := cache.GetCredentialGroups()
		if len(list) != 1 || list[0].MemberShares == nil {
			cleanup()
			t.Fatalf("run %d: list = %+v, want one group with shares", run, list)
		}
		(*list[0].MemberShares)["cred-zhipu"] = -2
		if got := cache.groupsByID["g1"]; (*got.MemberShares)["cred-zhipu"] != 40 {
			cleanup()
			t.Fatalf("run %d: list mutation leaked into the cache: %v", run, *got.MemberShares)
		}

		// (d) write-through mirrors (Add/Update) deep-copy the domain
		// config: mutating the caller's map must not change the mirror.
		if err := mgr.AddCredential(models.CredentialConfig{ID: "cred-extra", Provider: "openai", APIKey: "k"}); err != nil {
			cleanup()
			t.Fatalf("seed cred-extra: %v", err)
		}
		callerShares := phase1ShareMap(map[string]int{"cred-openai": 70, "cred-extra": 30})
		callerGroup := models.CredentialGroupConfig{
			ID: "g2", Name: "Pool2", Provider: "openai",
			Members: []string{"cred-openai", "cred-extra"}, MemberShares: callerShares,
		}
		if err := cache.AddCredentialGroup(callerGroup); err != nil {
			cleanup()
			t.Fatalf("AddCredentialGroup: %v", err)
		}
		(*callerShares)["cred-openai"] = 1
		if got := cache.groupsByID["g2"]; got == nil || (*got.MemberShares)["cred-openai"] != 70 {
			cleanup()
			t.Fatalf("run %d: write-through aliased the caller's map: %+v", run, got)
		}
		// Update mirror too.
		updateShares := phase1ShareMap(map[string]int{"cred-openai": 20, "cred-extra": 80})
		callerGroup.MemberShares = updateShares
		callerGroup.Name = "Pool2 v2"
		if err := cache.UpdateCredentialGroup("g2", callerGroup); err != nil {
			cleanup()
			t.Fatalf("UpdateCredentialGroup: %v", err)
		}
		(*updateShares)["cred-extra"] = 2
		if got := cache.groupsByID["g2"]; got == nil || (*got.MemberShares)["cred-extra"] != 80 {
			cleanup()
			t.Fatalf("run %d: update mirror aliased the caller's map: %+v", run, got)
		}

		cleanup()
	}
}

// TestFlattenTwinsParity pins AC-14: the store twin and the cache twin
// produce the SAME flattened refs for normal cases (shares and
// legacy), and the known undecryptable-member divergence is pinned
// explicitly (the cache skips such a member; the store keeps its
// DB-snapshot provider). The divergence is disclosed, not fixed here.
func TestFlattenTwinsParity(t *testing.T) {
	mgr, cache, cleanup := newCacheManager(t)
	defer cleanup()

	if err := cache.AddCredential(models.CredentialConfig{ID: "cred-openai-2", Provider: "openai", APIKey: "k"}); err != nil {
		t.Fatalf("seed cred-openai-2: %v", err)
	}
	shares := phase1ShareMap(map[string]int{"cred-openai": 60, "cred-openai-2": 40})
	if err := cache.AddCredentialGroup(models.CredentialGroupConfig{
		ID: "g1", Name: "Pool", Provider: "openai",
		Members: []string{"cred-openai", "cred-openai-2"}, MemberShares: shares,
	}); err != nil {
		t.Fatalf("AddCredentialGroup: %v", err)
	}

	model := &models.ModelConfig{ID: "m1", Credentials: []models.CredentialRef{
		{GroupID: "g1", Weight: 50, Position: 0},
		{CredentialID: "cred-zhipu", Weight: 50, Position: 1},
	}}
	// The cache's strict-fill path must see the group; warm it.
	if got := cache.GetCredentialGroup("g1"); got == nil {
		t.Fatal("cache GetCredentialGroup(g1) = nil")
	}

	storeFlat := mgr.FlattenCredentialRefs(model)
	cacheFlat := cache.flattenCredentialRefsCacheSide(model)
	if len(storeFlat) != 3 || len(cacheFlat) != 3 {
		t.Fatalf("flat lengths store/cache = %d/%d, want 3/3", len(storeFlat), len(cacheFlat))
	}
	for i := range storeFlat {
		if storeFlat[i] != cacheFlat[i] {
			t.Fatalf("flat[%d] store = %+v, cache = %+v — twins diverged on a normal case", i, storeFlat[i], cacheFlat[i])
		}
	}

	// Legacy group parity (no shares): both twins copy W_ref to each
	// member with zero EffectiveWeight.
	if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
		ID: "g-legacy", Name: "Legacy", Provider: "openai",
		Members: []string{"cred-openai", "cred-openai-2"},
	}); err != nil {
		t.Fatalf("AddCredentialGroup(legacy): %v", err)
	}
	_ = cache.GetCredentialGroup("g-legacy")
	legacyModel := &models.ModelConfig{ID: "m2", Credentials: []models.CredentialRef{
		{GroupID: "g-legacy", Weight: 7, Position: 0},
	}}
	storeLegacy := mgr.FlattenCredentialRefs(legacyModel)
	cacheLegacy := cache.flattenCredentialRefsCacheSide(legacyModel)
	if len(storeLegacy) != 2 || len(cacheLegacy) != 2 {
		t.Fatalf("legacy flat lengths store/cache = %d/%d, want 2/2", len(storeLegacy), len(cacheLegacy))
	}
	for i := range storeLegacy {
		if storeLegacy[i] != cacheLegacy[i] || storeLegacy[i].EffectiveWeight != 0 {
			t.Fatalf("legacy flat[%d] store = %+v, cache = %+v — want byte-identical W_ref copy", i, storeLegacy[i], cacheLegacy[i])
		}
	}

	// PINNED DIVERGENCE: an undecryptable member is skipped by the
	// cache twin (decryptOK gate) but kept by the store twin (which
	// reads the DB-snapshot provider). Construct the two resolution
	// sources directly to isolate the edge.
	group := &models.CredentialGroupConfig{
		ID: "g-div", Name: "Div", Provider: "openai",
		Members:      []string{"a", "b"},
		MemberShares: phase1ShareMap(map[string]int{"a": 60, "b": 40}),
	}
	divModel := &models.ModelConfig{ID: "m-div", Credentials: []models.CredentialRef{
		{GroupID: "g-div", Weight: 50, Position: 0},
	}}
	cacheDiv := &CachedModelsConfig{
		groupsByID: map[string]*models.CredentialGroupConfig{"g-div": group},
		// a is known but UNDECRYPTABLE; b is fine.
		credsByID: map[string]credEntry{
			"a": {cred: &models.CredentialConfig{ID: "a", Provider: "openai"}, decryptOK: false, refreshedAt: time.Now()},
			"b": {cred: &models.CredentialConfig{ID: "b", Provider: "openai"}, decryptOK: true, refreshedAt: time.Now()},
		},
	}
	cacheOut := cacheDiv.flattenCredentialRefsCacheSide(divModel)
	if len(cacheOut) != 1 || cacheOut[0].CredentialID != "b" {
		t.Fatalf("cache divergence output = %+v, want exactly [b] (undecryptable a skipped)", cacheOut)
	}
	// The store-side equivalent keeps a's DB-snapshot provider.
	storeOut := flattenWithSources(divModel, group, func(id string) (string, bool) {
		if id == "a" {
			return "openai", true // DB-snapshot provider survives decryption failure
		}
		return "openai", true
	})
	if len(storeOut) != 2 || storeOut[0].CredentialID != "a" || storeOut[1].CredentialID != "b" {
		t.Fatalf("store divergence output = %+v, want [a b] (known divergence, pinned)", storeOut)
	}
}

// flattenWithSources drives the shared helper with explicit sources —
// the same closure shape the store twin injects — so the parity test
// can pin the undecryptable-member divergence without a DB fixture.
func flattenWithSources(model *models.ModelConfig, group *models.CredentialGroupConfig, provider func(string) (string, bool)) []models.CredentialRef {
	return models.FlattenModelCredentials(model,
		func(id string) (*models.CredentialGroupConfig, bool) {
			if id == group.ID {
				return group, true
			}
			return nil, false
		}, provider)
}
