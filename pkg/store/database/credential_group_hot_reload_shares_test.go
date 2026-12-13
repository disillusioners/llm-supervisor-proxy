package database

// Phase-3 gate leg LSTORE2 — credential-group internal shares:
// HOT-RELOAD IN-PROCESS PROOF (store half of AC-08a / AC-08b).
//
// Rows covered (plan.md §5 write fan-out / §7 selector rebuild / §9):
//   AC-08a — UpdateCredentialGroup 60/40 -> 40/60 fans out IN-PROCESS
//            (no restart, same PID): the refs handed to
//            engine.OnModelChanged carry the NEW effective basis
//            (cred-A=20, cred-B=30 for W_ref=50) and the REAL
//            credentiallb engine's seeded pick distribution shifts in
//            the SAME process — only a rebuilt selector
//            (OnModelChanged -> applyRefsLocked -> newWeightedSelector)
//            can produce that shift.
//   AC-08b — UpdateCredentialGroup to {cred-A:0, cred-B:100} hands
//            OnModelChanged refs that contain NO cred-A, so the
//            engine.go survivor filter (OnModelChanged) drops the
//            cred-A binding; the surviving cred-B binding is untouched.
//
// NO test seam fires on the PUT path (plan §Phase-3 item 7): the
// package-level hooks are reconcile-path only. The "delivered refs" are
// therefore captured as the EXACT expression fanOutCredentialGroupLocked
// evaluates (credential_group.go:1062 — m.FlattenCredentialRefs(mc)), and
// the delivery itself is proven by its OBSERVABLE EFFECT on the engine
// (pick shift / binding drop) — never by a hook.
//
// Import-cycle note: pkg/credentiallb does NOT import pkg/store/database
// (its only mention is a comment, doc.go:64), so a package-database test
// may drive a real *credentiallb.Engine directly — no split needed.
// Production code is FROZEN.

import (
	"fmt"
	"math"
	"os"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/credentiallb"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

const (
	store2GroupID = "pool-s2"
	store2ModelID = "ac-model-s2"
	// store2WRef is the model's group-ref weight (W_ref in the share
	// arithmetic: w_i = W_ref x S_i / sum(S)).
	store2WRef = 50
	// store2Seed pins the engine RNG: every pick sequence below is
	// reproducible run-to-run (modelRNGSeed(seed, modelID)).
	store2Seed = int64(20261213)
	// store2Samples = distinct conversation keys drawn per distribution
	// sample (each fresh key = exactly one selector pick).
	store2Samples = 2000
	// store2Band admits a smooth-weighted selector (lands exactly on the
	// target) and a random one (~3sigma = 0.01 at n=2000) alike, and
	// rejects an unweighted 50/50 selector.
	store2Band = 0.05
)

// installSeededEngineStore2 swaps the manager's credential engine for a
// SEEDED one (deterministic picks) and returns it. Must run BEFORE any
// model is added (refs are pushed to the engine on AddModel). The swap
// happens under m.mu — the lock the write paths hold while touching
// m.engine.
func installSeededEngineStore2(t *testing.T, mgr *ModelsManager) *credentiallb.Engine {
	t.Helper()
	eng := credentiallb.NewEngine(time.Hour, time.Hour, store2Seed, time.Minute)
	t.Cleanup(eng.Stop)
	mgr.mu.Lock()
	mgr.engine = eng
	mgr.mu.Unlock()
	return eng
}

// addSharedGroupStore2 creates the group with the given shares and a
// model referencing it with W_ref=store2WRef, returning the model config
// (the same shape fanOutCredentialGroupLocked scans back from the DB).
func addSharedGroupStore2(t *testing.T, mgr *ModelsManager, shares map[string]int) models.ModelConfig {
	t.Helper()
	if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
		ID: store2GroupID, Name: "S2 pool", Provider: "openai",
		Members: []string{"cred-A", "cred-B"}, MemberShares: &shares,
	}); err != nil {
		t.Fatalf("AddCredentialGroup(%s): %v", store2GroupID, err)
	}
	model := models.ModelConfig{
		ID: store2ModelID, Name: "S2 model", Enabled: true, Internal: true, InternalModel: "gpt-x",
		Credentials: []models.CredentialRef{{GroupID: store2GroupID, Weight: store2WRef, Position: 0}},
	}
	if err := mgr.AddModel(model); err != nil {
		t.Fatalf("AddModel(%s): %v", store2ModelID, err)
	}
	return model
}

// putSharesStore2 performs THE hot reload under test: a plain
// UpdateCredentialGroup (the PUT write path) — nothing else is touched.
func putSharesStore2(t *testing.T, mgr *ModelsManager, a, b int) {
	t.Helper()
	shares := map[string]int{"cred-A": a, "cred-B": b}
	if err := mgr.UpdateCredentialGroup(store2GroupID, models.CredentialGroupConfig{
		ID: store2GroupID, Name: "S2 pool", Provider: "openai",
		Members: []string{"cred-A", "cred-B"}, MemberShares: &shares,
	}); err != nil {
		t.Fatalf("UpdateCredentialGroup(%s -> %v): %v", store2GroupID, shares, err)
	}
}

// effectiveBasisStore2 evaluates the EXACT expression the fan-out hands
// to engine.OnModelChanged (credential_group.go:1062) and reduces it to
// credential id -> EffectiveWeight.
func effectiveBasisStore2(t *testing.T, mgr *ModelsManager, model models.ModelConfig) map[string]float64 {
	t.Helper()
	refs := mgr.FlattenCredentialRefs(&model)
	out := make(map[string]float64, len(refs))
	for _, r := range refs {
		out[r.CredentialID] = r.EffectiveWeight
	}
	return out
}

func approxStore2(got, want float64) bool { return math.Abs(got-want) <= 1e-9 }

// wantBasisStore2 asserts the basis is EXACTLY the wanted id->weight set.
func wantBasisStore2(t *testing.T, label string, basis map[string]float64, want map[string]float64) {
	t.Helper()
	if len(basis) != len(want) {
		t.Fatalf("%s: basis has %d entries (%v), want %d (%v)", label, len(basis), basis, len(want), want)
	}
	for id, w := range want {
		if !approxStore2(basis[id], w) {
			t.Fatalf("%s: effective weight %s=%v, want %v (full basis %v)", label, id, basis[id], w, basis)
		}
	}
}

// samplePicksStore2 draws store2Samples FRESH conversation keys (one
// selector pick each) and tallies the picked credential ids.
func samplePicksStore2(t *testing.T, eng *credentiallb.Engine, salt string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for i := 0; i < store2Samples; i++ {
		id, _, err := eng.GetOrSelect(store2ModelID, fmt.Sprintf("s2-%s-%d", salt, i))
		if err != nil {
			t.Fatalf("GetOrSelect(%s #%d): %v", salt, i, err)
		}
		counts[id]++
	}
	return counts
}

func inBandStore2(n int, want float64) bool {
	got := float64(n) / float64(store2Samples)
	return got >= want-store2Band && got <= want+store2Band
}

// TestSTORE2_08a_HotReload_FanOutRebuildsSelectorInProcess — AC-08a.
func TestSTORE2_08a_HotReload_FanOutRebuildsSelectorInProcess(t *testing.T) {
	mgr, _, cleanup := setupCredGroupManager(t)
	defer cleanup()
	pidBefore := os.Getpid()
	eng := installSeededEngineStore2(t, mgr)
	model := addSharedGroupStore2(t, mgr, map[string]int{"cred-A": 60, "cred-B": 40})

	// Baseline: refs delivered at AddModel time carry 30/20 (W_ref=50).
	wantBasisStore2(t, "basis delivered at AddModel (60/40)",
		effectiveBasisStore2(t, mgr, model), map[string]float64{"cred-A": 30, "cred-B": 20})
	before := samplePicksStore2(t, eng, "before")

	// THE HOT RELOAD — a plain PUT-path write; no AddModel, no
	// RebindFromStore, no restart.
	putSharesStore2(t, mgr, 40, 60)

	if pidAfter := os.Getpid(); pidAfter != pidBefore {
		t.Fatalf("PID changed %d -> %d across UpdateCredentialGroup: reload must be in-process", pidBefore, pidAfter)
	}

	// (1) The refs the fan-out hands to OnModelChanged now carry the NEW basis.
	wantBasisStore2(t, "basis delivered by the PUT fan-out (40/60)",
		effectiveBasisStore2(t, mgr, model), map[string]float64{"cred-A": 20, "cred-B": 30})

	// (2) Observable effect on the ENGINE: the seeded pick distribution
	//     shifted from 60/40 to 40/60 in the SAME process (fresh keys, so
	//     no pre-existing binding can pin the sample).
	after := samplePicksStore2(t, eng, "after")
	nA0, nA1 := before["cred-A"], after["cred-A"]
	t.Logf("AC-08a seeded picks n=%d seed=%d: before cred-A=%d cred-B=%d | after cred-A=%d cred-B=%d",
		store2Samples, store2Seed, nA0, before["cred-B"], nA1, after["cred-B"])
	if !inBandStore2(nA0, 0.60) {
		t.Fatalf("before-update cred-A picks = %d/%d, want ~60%%", nA0, store2Samples)
	}
	if !inBandStore2(nA1, 0.40) {
		t.Fatalf("after-update cred-A picks = %d/%d, want ~40%%: the selector was NOT rebuilt in-process", nA1, store2Samples)
	}
	if nA1 >= nA0 {
		t.Fatalf("seeded pick shift not observed: cred-A before=%d after=%d", nA0, nA1)
	}
}

// seedBindingsStore2 binds one distinct conversation key to cred-A and
// one to cred-B (fresh keys; 60/40 weights make both show up quickly).
func seedBindingsStore2(t *testing.T, eng *credentiallb.Engine) (keyA, keyB string) {
	t.Helper()
	for i := 0; i < 400 && (keyA == "" || keyB == ""); i++ {
		k := fmt.Sprintf("s2-bind-%d", i)
		id, _, err := eng.GetOrSelect(store2ModelID, k)
		if err != nil {
			t.Fatalf("GetOrSelect(seed %s): %v", k, err)
		}
		switch {
		case id == "cred-A" && keyA == "":
			keyA = k
		case id == "cred-B" && keyB == "":
			keyB = k
		}
	}
	if keyA == "" || keyB == "" {
		t.Fatalf("could not seed one binding per credential in 400 keys (A=%q B=%q)", keyA, keyB)
	}
	return keyA, keyB
}

// TestSTORE2_08b_ShareZeroDrop_FanOutRefsExcludeCredA — AC-08b.
func TestSTORE2_08b_ShareZeroDrop_FanOutRefsExcludeCredA(t *testing.T) {
	mgr, _, cleanup := setupCredGroupManager(t)
	defer cleanup()
	eng := installSeededEngineStore2(t, mgr)
	model := addSharedGroupStore2(t, mgr, map[string]int{"cred-A": 60, "cred-B": 40})

	keyA, keyB := seedBindingsStore2(t, eng)

	// THE DROP — cred-A parked at share 0 via the PUT path.
	putSharesStore2(t, mgr, 0, 100)

	// (1) The refs handed to OnModelChanged contain NO cred-A.
	refs := mgr.FlattenCredentialRefs(&model)
	if len(refs) != 1 || refs[0].CredentialID != "cred-B" {
		t.Fatalf("refs handed to OnModelChanged after the cred-A share-0 park = %+v, want exactly [cred-B]", refs)
	}
	wantBasisStore2(t, "basis after cred-A parked (0/100)",
		effectiveBasisStore2(t, mgr, model), map[string]float64{"cred-B": 50})

	// (2) Engine-level consequence: the cred-A binding is gone, so the
	//     select lands on the survivor set => cred-B. `newly` is NOT a
	//     drop proxy: after an orphan drop the engine may answer newly=false.
	if id, newly, err := eng.GetOrSelect(store2ModelID, keyA); err != nil || id != "cred-B" {
		t.Fatalf("dropped binding %s: GetOrSelect = (%q, newly=%v, err=%v), want (cred-B, err=nil; newly not asserted)",
			keyA, id, newly, err)
	}
	// The surviving cred-B binding is untouched (same key, NOT re-bound).
	if id, newly, err := eng.GetOrSelect(store2ModelID, keyB); err != nil || newly || id != "cred-B" {
		t.Fatalf("surviving binding %s: GetOrSelect = (%q, newly=%v, err=%v), want (cred-B, newly=false, nil)",
			keyB, id, newly, err)
	}
	t.Logf("AC-08b: cred-A binding %s dropped (re-selected to cred-B); cred-B binding %s kept", keyA, keyB)
}
