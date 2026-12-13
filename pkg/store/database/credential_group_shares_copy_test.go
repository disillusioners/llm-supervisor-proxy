package database

// Phase-3 gate leg LCOPY — AC-14b deep-copy isolation at the STORE write
// path. Phase-1 already pins the store DTO READ copies (GetCredentialGroup /
// GetCredentialGroups), the credentialGroupSnapshot() handed-out copy, and
// the flatten read (pkg/store/database/phase1_backend_test.go). This file
// covers ONLY the sites phase-1 does NOT prove:
//
//   * AddCredentialGroup → applyCredentialGroupToCache: the CALLER's
//     MemberShares map + Members slice must NOT be aliased into the cache
//     ("mutate the source ⇒ cached copy unchanged", the reverse direction).
//   * UpdateCredentialGroup (explicit shares): same caller-map isolation.
//   * UpdateCredentialGroup nil-preserve: stored shares survive, and the
//     merged map is cloned (reads stay independent).
//   * GetCredentialGroupStrict / GetCredentialGroupsStrict return
//     independent copies like their legacy twins.
//
// Every scenario runs TWICE (map iteration-order determinism).

import (
	"context"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

func copyFindGroup(list []models.CredentialGroupConfig, id string) *models.CredentialGroupConfig {
	for i := range list {
		if list[i].ID == id {
			return &list[i]
		}
	}
	return nil
}

func copyAssertShares(t *testing.T, run int, where string, g *models.CredentialGroupConfig, want map[string]int) {
	t.Helper()
	if g == nil || g.MemberShares == nil {
		t.Fatalf("run %d: %s: group/shares nil: %+v", run, where, g)
	}
	if len(*g.MemberShares) != len(want) {
		t.Fatalf("run %d: %s: shares len=%d want %d: %v", run, where, len(*g.MemberShares), len(want), *g.MemberShares)
	}
	for k, v := range want {
		if (*g.MemberShares)[k] != v {
			t.Fatalf("run %d: %s: shares[%s]=%d want %d: %v", run, where, k, (*g.MemberShares)[k], v, *g.MemberShares)
		}
	}
}

// TestCOPY_AddWritePath_CallerMapNotAliased: mutating the caller's map/slice
// after Add must never corrupt the cache-backed reads, the snapshot, or the
// flatten authority (applyCredentialGroupToCache path).
func TestCOPY_AddWritePath_CallerMapNotAliased(t *testing.T) {
	for run := 0; run < 2; run++ {
		mgr, _, cleanup := setupCredGroupManager(t)

		caller := models.CredentialGroupConfig{
			ID: "g1", Name: "Pool", Provider: "openai",
			Members:      []string{"cred-A", "cred-B"},
			MemberShares: phase1SharesPtr(map[string]int{"cred-A": 60, "cred-B": 40}),
		}
		if err := mgr.AddCredentialGroup(caller); err != nil {
			cleanup()
			t.Fatalf("run %d: AddCredentialGroup: %v", run, err)
		}

		// Mutate the SOURCE (caller) AFTER the write.
		(*caller.MemberShares)["cred-A"] = 1
		delete(*caller.MemberShares, "cred-B")
		caller.Members[0] = "HACK"

		want := map[string]int{"cred-A": 60, "cred-B": 40}

		// Detail DTO read.
		copyAssertShares(t, run, "GetCredentialGroup", mgr.GetCredentialGroup("g1"), want)
		// List DTO read.
		copyAssertShares(t, run, "GetCredentialGroups", copyFindGroup(mgr.GetCredentialGroups(), "g1"), want)
		// Snapshot (flatten authority) — the cache copy.
		snap := mgr.credentialGroupSnapshot()
		sg, ok := snap["g1"]
		if !ok {
			cleanup()
			t.Fatalf("run %d: snapshot missing g1", run)
		}
		copyAssertShares(t, run, "credentialGroupSnapshot", &sg, want)
		if len(sg.Members) != 2 || sg.Members[0] != "cred-A" || sg.Members[1] != "cred-B" {
			cleanup()
			t.Fatalf("run %d: snapshot Members aliased caller slice: %v", run, sg.Members)
		}
		// Flatten authority: effective weights still derive from 60/40.
		model := &models.ModelConfig{ID: "m1", Credentials: []models.CredentialRef{
			{GroupID: "g1", Weight: 50, Position: 0},
		}}
		flat := mgr.FlattenCredentialRefs(model)
		eff := map[float64]int{}
		for _, r := range flat {
			eff[r.EffectiveWeight]++
		}
		if len(flat) != 2 || eff[30] != 1 || eff[20] != 1 {
			cleanup()
			t.Fatalf("run %d: flatten = %+v, want effective 30 & 20 (caller mutation leaked)", run, flat)
		}

		cleanup()
	}
}

// TestCOPY_UpdateWritePath_CallerMapNotAliased: Update with an explicit share
// map must not alias the caller's map into the cache.
func TestCOPY_UpdateWritePath_CallerMapNotAliased(t *testing.T) {
	for run := 0; run < 2; run++ {
		mgr, _, cleanup := setupCredGroupManager(t)

		if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
			ID: "g1", Name: "Pool", Provider: "openai",
			Members:      []string{"cred-A", "cred-B"},
			MemberShares: phase1SharesPtr(map[string]int{"cred-A": 60, "cred-B": 40}),
		}); err != nil {
			cleanup()
			t.Fatalf("run %d: AddCredentialGroup: %v", run, err)
		}

		upd := models.CredentialGroupConfig{
			ID: "g1", Name: "Pool v2", Provider: "openai",
			Members:      []string{"cred-A", "cred-B"},
			MemberShares: phase1SharesPtr(map[string]int{"cred-A": 20, "cred-B": 80}),
		}
		if err := mgr.UpdateCredentialGroup("g1", upd); err != nil {
			cleanup()
			t.Fatalf("run %d: UpdateCredentialGroup: %v", run, err)
		}
		(*upd.MemberShares)["cred-A"] = 5
		delete(*upd.MemberShares, "cred-B")

		want := map[string]int{"cred-A": 20, "cred-B": 80}
		copyAssertShares(t, run, "GetCredentialGroup(after update)", mgr.GetCredentialGroup("g1"), want)
		copyAssertShares(t, run, "GetCredentialGroups(after update)", copyFindGroup(mgr.GetCredentialGroups(), "g1"), want)
		snap := mgr.credentialGroupSnapshot()
		sg := snap["g1"]
		copyAssertShares(t, run, "credentialGroupSnapshot(after update)", &sg, want)

		cleanup()
	}
}

// TestCOPY_NilPreserveAndStrictGetters_Isolated: (1) a nil MemberShares on
// Update PRESERVES stored shares and the merged map is cloned, so successive
// reads stay independent; (2) the Strict getters return independent copies.
func TestCOPY_NilPreserveAndStrictGetters_Isolated(t *testing.T) {
	for run := 0; run < 2; run++ {
		mgr, _, cleanup := setupCredGroupManager(t)
		ctx := context.Background()

		if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
			ID: "g1", Name: "Pool", Provider: "openai",
			Members:      []string{"cred-A", "cred-B"},
			MemberShares: phase1SharesPtr(map[string]int{"cred-A": 60, "cred-B": 40}),
		}); err != nil {
			cleanup()
			t.Fatalf("run %d: AddCredentialGroup: %v", run, err)
		}

		// Nil-preserve: omit shares on update.
		if err := mgr.UpdateCredentialGroup("g1", models.CredentialGroupConfig{
			ID: "g1", Name: "Pool v3", Provider: "openai",
			Members: []string{"cred-A", "cred-B"},
		}); err != nil {
			cleanup()
			t.Fatalf("run %d: UpdateCredentialGroup(nil-preserve): %v", run, err)
		}
		want := map[string]int{"cred-A": 60, "cred-B": 40}
		got := mgr.GetCredentialGroup("g1")
		copyAssertShares(t, run, "nil-preserve", got, want)
		// Mutating this read must not corrupt the next.
		(*got.MemberShares)["cred-A"] = 999
		copyAssertShares(t, run, "nil-preserve(after read mutation)", mgr.GetCredentialGroup("g1"), want)

		// Strict getters hand out independent copies.
		st, err := mgr.GetCredentialGroupStrict(ctx, "g1")
		if err != nil {
			cleanup()
			t.Fatalf("run %d: GetCredentialGroupStrict: %v", run, err)
		}
		copyAssertShares(t, run, "GetCredentialGroupStrict", st, want)
		(*st.MemberShares)["cred-B"] = 7

		listSt, err := mgr.GetCredentialGroupsStrict(ctx)
		if err != nil {
			cleanup()
			t.Fatalf("run %d: GetCredentialGroupsStrict: %v", run, err)
		}
		lg := copyFindGroup(listSt, "g1")
		copyAssertShares(t, run, "GetCredentialGroupsStrict", lg, want)
		if lg != nil && lg.MemberShares != nil {
			(*lg.MemberShares)["cred-B"] = 8
		}
		copyAssertShares(t, run, "GetCredentialGroupStrict(after strict-list mutation)", mustStrict(t, run, mgr, ctx), want)

		cleanup()
	}
}

func mustStrict(t *testing.T, run int, mgr *ModelsManager, ctx context.Context) *models.CredentialGroupConfig {
	t.Helper()
	g, err := mgr.GetCredentialGroupStrict(ctx, "g1")
	if err != nil {
		t.Fatalf("run %d: GetCredentialGroupStrict re-read: %v", run, err)
	}
	return g
}
