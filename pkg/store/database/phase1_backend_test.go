package database

// Phase 1 (backend) focused correctness tests — credential-group
// internal shares, STORE layer: the round-trip through the canonical
// JSON bytes, the in-store atomic nil-preserve, the parse-seam
// malformed degrade, the snapshotsEqual shares comparison, and the
// mutate-isolation contract at the store's copy sites. The tester owns
// the full AC matrix (mixed-version, reconcile pin extension, PG tag).

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

func phase1SharesPtr(m map[string]int) *map[string]int { return &m }

// TestCredentialGroupSharesStoreRoundTrip pins the full store
// round-trip: create with shares → read back → update → read back →
// clear → NULL. The raw column bytes must be CANONICAL (Go's map
// marshal sorts keys) so snapshot comparisons are byte-stable.
func TestCredentialGroupSharesStoreRoundTrip(t *testing.T) {
	mgr, store, cleanup := setupCredGroupManager(t)
	defer cleanup()

	g := models.CredentialGroupConfig{
		ID: "g1", Name: "Pool", Provider: "openai",
		Members:      []string{"cred-A", "cred-B"},
		MemberShares: phase1SharesPtr(map[string]int{"cred-B": 40, "cred-A": 60}),
	}
	if err := mgr.AddCredentialGroup(g); err != nil {
		t.Fatalf("AddCredentialGroup: %v", err)
	}

	got := mgr.GetCredentialGroup("g1")
	if got == nil || got.MemberShares == nil {
		t.Fatalf("GetCredentialGroup = %+v, want shares preserved", got)
	}
	if (*got.MemberShares)["cred-A"] != 60 || (*got.MemberShares)["cred-B"] != 40 {
		t.Fatalf("shares = %v, want {cred-A:60 cred-B:40}", *got.MemberShares)
	}

	// Canonical bytes: the stored JSON is sorted-key regardless of the
	// insert order.
	var raw string
	if err := store.DB.QueryRowContext(context.Background(),
		`SELECT member_shares_json FROM credential_groups WHERE id = ?`, "g1").Scan(&raw); err != nil {
		t.Fatalf("raw read: %v", err)
	}
	if raw != `{"cred-A":60,"cred-B":40}` {
		t.Fatalf("raw member_shares_json = %q, want the canonical sorted-key bytes", raw)
	}

	// Update with a populated map replaces.
	g2 := models.CredentialGroupConfig{
		ID: "g1", Name: "Pool", Provider: "openai",
		Members:      []string{"cred-A", "cred-B"},
		MemberShares: phase1SharesPtr(map[string]int{"cred-A": 25, "cred-B": 75}),
	}
	if err := mgr.UpdateCredentialGroup("g1", g2); err != nil {
		t.Fatalf("UpdateCredentialGroup: %v", err)
	}
	if got := mgr.GetCredentialGroup("g1"); got == nil || (*got.MemberShares)["cred-B"] != 75 {
		t.Fatalf("shares after replace = %+v, want {cred-A:25 cred-B:75}", got)
	}

	// Update with an EXPLICIT empty map clears (column → NULL).
	g3 := g2
	g3.MemberShares = phase1SharesPtr(map[string]int{})
	if err := mgr.UpdateCredentialGroup("g1", g3); err != nil {
		t.Fatalf("UpdateCredentialGroup(clear): %v", err)
	}
	var nullRaw sql.Null[string]
	if err := store.DB.QueryRowContext(context.Background(),
		`SELECT member_shares_json FROM credential_groups WHERE id = ?`, "g1").Scan(&nullRaw); err != nil {
		t.Fatalf("raw read after clear: %v", err)
	}
	if nullRaw.Valid {
		t.Fatalf("raw member_shares_json after clear = %v, want NULL (empty)", nullRaw)
	}
	if got := mgr.GetCredentialGroup("g1"); got == nil || got.MemberShares != nil {
		t.Fatalf("shares after clear = %+v, want nil", got)
	}

	// Add validates the share contract too (S3 symmetry).
	bad := models.CredentialGroupConfig{
		ID: "g-bad", Name: "Bad", Provider: "openai",
		Members:      []string{"cred-A", "cred-B"},
		MemberShares: phase1SharesPtr(map[string]int{"cred-A": 0, "cred-B": 0}),
	}
	if err := mgr.AddCredentialGroup(bad); !errors.Is(err, models.ErrCredentialGroupSharesInvalid) {
		t.Fatalf("AddCredentialGroup(all-zero) = %v, want ErrCredentialGroupSharesInvalid", err)
	}
	if mgr.GetCredentialGroup("g-bad") != nil {
		t.Fatal("all-zero group was persisted — must be refused")
	}
}

// TestCredentialGroupShares_NilPreservesInStore pins AC-06c: a nil
// MemberShares on a DIRECT store call preserves the stored shares —
// the preserve lives inside the store's locked span, no handler read
// involved. A membership-preserving rename must not touch shares.
func TestCredentialGroupShares_NilPreservesInStore(t *testing.T) {
	mgr, store, cleanup := setupCredGroupManager(t)
	defer cleanup()

	if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
		ID: "g1", Name: "Pool", Provider: "openai",
		Members:      []string{"cred-A", "cred-B"},
		MemberShares: phase1SharesPtr(map[string]int{"cred-A": 60, "cred-B": 40}),
	}); err != nil {
		t.Fatalf("AddCredentialGroup: %v", err)
	}

	// Old-client shape: full-row replace with NO shares key.
	if err := mgr.UpdateCredentialGroup("g1", models.CredentialGroupConfig{
		ID: "g1", Name: "Renamed", Provider: "openai",
		Members: []string{"cred-A", "cred-B"},
	}); err != nil {
		t.Fatalf("UpdateCredentialGroup(omit): %v", err)
	}
	var raw string
	if err := store.DB.QueryRowContext(context.Background(),
		`SELECT member_shares_json FROM credential_groups WHERE id = ?`, "g1").Scan(&raw); err != nil {
		t.Fatalf("raw read: %v", err)
	}
	if raw != `{"cred-A":60,"cred-B":40}` {
		t.Fatalf("raw member_shares_json = %q, want the stored shares PRESERVED by the nil-preserve merge", raw)
	}

	// The exact-cover refusal: an old-client MEMBERSHIP edit that
	// changes the member set without resending the map is refused
	// (fail-closed by design) — the merged struct is validated.
	if err := mgr.UpdateCredentialGroup("g1", models.CredentialGroupConfig{
		ID: "g1", Name: "Pool", Provider: "openai",
		Members: []string{"cred-A", "cred-C"}, // share map covers A/B, not C
	}); !errors.Is(err, models.ErrCredentialGroupSharesInvalid) {
		t.Fatalf("UpdateCredentialGroup(membership drift) = %v, want ErrCredentialGroupSharesInvalid (400 exact-cover)", err)
	}
}

// TestCredentialGroupShares_MalformedDegradesWithWarn pins AC-05f at
// the parse seam: a direct-SQL malformed member_shares_json yields
// (nil shares) + ONE visible WARN on the store read path — never a
// silent revert.
func TestCredentialGroupShares_MalformedDegradesWithWarn(t *testing.T) {
	mgr, store, cleanup := setupCredGroupManager(t)
	defer cleanup()

	if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
		ID: "g1", Name: "Pool", Provider: "openai",
		Members:      []string{"cred-A", "cred-B"},
		MemberShares: phase1SharesPtr(map[string]int{"cred-A": 60, "cred-B": 40}),
	}); err != nil {
		t.Fatalf("AddCredentialGroup: %v", err)
	}

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"unparseable", "not-json-at-all"},
		{"non-object", `["cred-A",60]`},
		{"json-null", `null`},
		{"non-int-value", `{"cred-A":"60","cred-B":40}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.DB.ExecContext(context.Background(),
				`UPDATE credential_groups SET member_shares_json = ? WHERE id = ?`, tc.raw, "g1"); err != nil {
				t.Fatalf("direct SQL: %v", err)
			}
			buf := captureLog(t)
			got := mgr.GetCredentialGroup("g1")
			if got == nil || got.MemberShares != nil {
				t.Fatalf("shares = %+v, want nil (degraded to legacy)", got)
			}
			if n := strings.Count(buf.String(), "member_shares_json malformed"); n != 1 {
				t.Fatalf("log = %q, want exactly ONE malformed WARN", buf.String())
			}
			if !strings.Contains(buf.String(), "group 'g1'") || !strings.Contains(buf.String(), "degrading to legacy") {
				t.Fatalf("log = %q, want the exact parse-seam WARN shape", buf.String())
			}
		})
	}
}

// TestCredentialGroupShares_ParkedWarnOncePerWrite pins the write-seam
// notice (fix pass 1): a parked member (share 0 — a legal steady
// state) surfaces exactly ONE operator-facing WARN on the admin write
// that parked it — on Add and on Update — with the SORTED member ids,
// and NO parked WARN when no member is parked. The per-request flatten
// skip is DEBUG-only (pkg/models/credflatten.go); this seam is the
// only WARN.
func TestCredentialGroupShares_ParkedWarnOncePerWrite(t *testing.T) {
	mgr, _, cleanup := setupCredGroupManager(t)
	defer cleanup()

	// (1) Add with TWO parked members (Members slice deliberately
	// unsorted) → exactly ONE parked WARN with the SORTED ids.
	buf := captureLog(t)
	if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
		ID: "g1", Name: "Pool", Provider: "openai",
		Members:      []string{"cred-C", "cred-B", "cred-A"},
		MemberShares: phase1SharesPtr(map[string]int{"cred-A": 0, "cred-B": 0, "cred-C": 100}),
	}); err != nil {
		t.Fatalf("AddCredentialGroup: %v", err)
	}
	if n := strings.Count(buf.String(), "member(s) parked at share 0"); n != 1 {
		t.Fatalf("Add log = %q, want exactly ONE parked WARN", buf.String())
	}
	if !strings.Contains(buf.String(), "group 'g1':") || !strings.Contains(buf.String(), "[cred-A cred-B]") {
		t.Fatalf("log = %q, want the parked-WARN shape with the sorted member ids", buf.String())
	}

	// (2) Update that keeps the park → exactly ONE parked WARN again.
	buf.Reset()
	if err := mgr.UpdateCredentialGroup("g1", models.CredentialGroupConfig{
		ID: "g1", Name: "Pool 2", Provider: "openai",
		Members:      []string{"cred-A", "cred-B", "cred-C"},
		MemberShares: phase1SharesPtr(map[string]int{"cred-A": 0, "cred-B": 50, "cred-C": 50}),
	}); err != nil {
		t.Fatalf("UpdateCredentialGroup: %v", err)
	}
	if n := strings.Count(buf.String(), "member(s) parked at share 0"); n != 1 {
		t.Fatalf("Update log = %q, want exactly ONE parked WARN", buf.String())
	}

	// (3) Update that un-parks (no member parked) → NO parked WARN.
	buf.Reset()
	if err := mgr.UpdateCredentialGroup("g1", models.CredentialGroupConfig{
		ID: "g1", Name: "Pool 3", Provider: "openai",
		Members:      []string{"cred-A", "cred-B", "cred-C"},
		MemberShares: phase1SharesPtr(map[string]int{"cred-A": 50, "cred-B": 25, "cred-C": 25}),
	}); err != nil {
		t.Fatalf("UpdateCredentialGroup(unpark): %v", err)
	}
	if strings.Contains(buf.String(), "member(s) parked at share 0") {
		t.Fatalf("unpark log = %q, want NO parked WARN when no member is parked", buf.String())
	}
}

// TestCredentialGroupSnapshotsEqualShares pins the reconcile
// comparison: a shares-only delta ⇒ NOT equal (the reconcile must
// observe a direct-SQL share edit); nil ≡ empty (both legacy — no
// NULL-vs-{} rewrite loop); populated maps compare by content.
func TestCredentialGroupSnapshotsEqualShares(t *testing.T) {
	mk := func(shares *map[string]int) models.CredentialGroupConfig {
		return models.CredentialGroupConfig{
			ID: "g1", Name: "Pool", Provider: "openai",
			Members: []string{"cred-A", "cred-B"}, MemberShares: shares,
		}
	}
	prov := map[string]string{"cred-A": "openai", "cred-B": "openai"}
	one := func(cache, fresh *map[string]int) bool {
		cacheMap := map[string]models.CredentialGroupConfig{"g1": mk(cache)}
		freshMap := map[string]models.CredentialGroupConfig{"g1": mk(fresh)}
		return credentialGroupSnapshotsEqual(cacheMap, prov, freshMap, prov)
	}
	sh6040 := phase1SharesPtr(map[string]int{"cred-A": 60, "cred-B": 40})
	sh2575 := phase1SharesPtr(map[string]int{"cred-A": 25, "cred-B": 75})
	empty := phase1SharesPtr(map[string]int{})

	cases := []struct {
		name        string
		cache, want *map[string]int
		equal       bool
	}{
		{"nil vs nil", nil, nil, true},
		{"nil vs empty (legacy normalisation)", nil, empty, true},
		{"empty vs nil (legacy normalisation)", empty, nil, true},
		{"empty vs empty", empty, empty, true},
		{"same populated", sh6040, sh6040, true},
		{"nil vs populated (shares delta)", nil, sh6040, false},
		{"populated vs nil (shares delta)", sh6040, nil, false},
		{"different values (shares delta)", sh6040, sh2575, false},
		{"different key set", sh6040, phase1SharesPtr(map[string]int{"cred-A": 60}), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := one(tc.cache, tc.want); got != tc.equal {
				t.Fatalf("credentialGroupSnapshotsEqual = %v, want %v", got, tc.equal)
			}
		})
	}
}

// TestCredentialGroupShares_DeepCopyIsolation pins AC-14b at the STORE
// copy sites: mutating a handed-out map never corrupts the store/cache
// and vice versa. Run TWICE (map iteration-order determinism).
// Sites covered here: GetCredentialGroup / GetCredentialGroups DTO
// reads, the in-memory groups cache (applyCredentialGroupToCache), the
// validator snapshot (credentialGroupSnapshot), and the flatten read
// (the helper must not retain or mutate the source).
func TestCredentialGroupShares_DeepCopyIsolation(t *testing.T) {
	for run := 0; run < 2; run++ {
		mgr, _, cleanup := setupCredGroupManager(t)

		if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
			ID: "g1", Name: "Pool", Provider: "openai",
			Members:      []string{"cred-A", "cred-B"},
			MemberShares: phase1SharesPtr(map[string]int{"cred-A": 60, "cred-B": 40}),
		}); err != nil {
			cleanup()
			t.Fatalf("AddCredentialGroup: %v", err)
		}

		// (a) detail DTO read — mutate the returned map.
		g := mgr.GetCredentialGroup("g1")
		(*g.MemberShares)["cred-A"] = 1
		delete(*g.MemberShares, "cred-B")
		if again := mgr.GetCredentialGroup("g1"); (*again.MemberShares)["cred-A"] != 60 || (*again.MemberShares)["cred-B"] != 40 {
			cleanup()
			t.Fatalf("run %d: detail DTO mutation leaked into the store: %v", run, *again.MemberShares)
		}

		// (b) list DTO read.
		list := mgr.GetCredentialGroups()
		for i := range list {
			if list[i].MemberShares != nil {
				(*list[i].MemberShares)["cred-A"] = 999
			}
		}
		if again := mgr.GetCredentialGroup("g1"); (*again.MemberShares)["cred-A"] != 60 {
			cleanup()
			t.Fatalf("run %d: list DTO mutation leaked into the store: %v", run, *again.MemberShares)
		}

		// (c) the in-memory cache map (the flatten authority) — reached
		// through the validator snapshot copy site.
		snap := mgr.credentialGroupSnapshot()
		for id, sg := range snap {
			if sg.MemberShares != nil {
				(*sg.MemberShares)["cred-A"] = -7
			}
			_ = id
		}
		if again := mgr.GetCredentialGroup("g1"); (*again.MemberShares)["cred-A"] != 60 {
			cleanup()
			t.Fatalf("run %d: snapshot mutation leaked into the cache: %v", run, *again.MemberShares)
		}

		// (d) the flatten read must not retain or mutate the source:
		// flatten a model, then verify the stored map is untouched.
		model := &models.ModelConfig{ID: "m1", Credentials: []models.CredentialRef{
			{GroupID: "g1", Weight: 50, Position: 0},
		}}
		flat := mgr.FlattenCredentialRefs(model)
		if len(flat) != 2 || flat[0].EffectiveWeight != 30 || flat[1].EffectiveWeight != 20 {
			cleanup()
			t.Fatalf("run %d: flatten = %+v, want effective 30/20", run, flat)
		}
		// Mutating the flattened refs must not touch the source map.
		flat[0].EffectiveWeight = -1
		flat[0].Weight = 12345
		if again := mgr.GetCredentialGroup("g1"); (*again.MemberShares)["cred-A"] != 60 {
			cleanup()
			t.Fatalf("run %d: flatten output mutation leaked into the store", run)
		}
		if model.Credentials[0].Weight != 50 {
			cleanup()
			t.Fatalf("run %d: flatten mutated the SOURCE model refs", run)
		}

		cleanup()
	}
}
