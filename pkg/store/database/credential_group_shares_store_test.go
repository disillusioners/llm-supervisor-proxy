package database

// Phase-3 gate leg LSTORE1c — credential-group internal shares:
// SHARED PERSISTENCE + SNAPSHOT/RECONCILE pins.
//
// Rows covered (plan.md §3 / §5 / §9):
//   AC-01c — shares round-trip through Add/Get/List/Update; nil and
//            non-nil-empty both persist as SQL NULL.
//   AC-05f — a malformed member_shares_json degrades to MemberShares=nil
//            with EXACTLY ONE WARN on the read path.
//   AC-06c — UpdateCredentialGroup with nil MemberShares PRESERVES the
//            stored shares (rename applied); non-nil-empty CLEARS.
//   AC-09a — credentialGroupSnapshotsEqual sees a shares-only delta.
//   AC-09b — the reconcile early-return: unchanged ⇒ 0 fan-outs;
//            a shares-only direct-SQL delta ⇒ the fan-out fires.
//
// Every assertion is concrete (value, SQL column state, log line,
// counter) — no zero-assert tests. Production code is FROZEN.

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

// readSharesJSONStore1c reads the RAW member_shares_json column (the
// persistence truth, not the cache) for the given group id.
func readSharesJSONStore1c(t *testing.T, store *Store, id string) sql.NullString {
	t.Helper()
	var raw sql.NullString
	if err := store.DB.QueryRowContext(context.Background(),
		`SELECT member_shares_json FROM credential_groups WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("read raw member_shares_json for %q: %v", id, err)
	}
	return raw
}

// sharesEqStore1c compares two share maps by value (nil and empty are
// treated as DISTINCT representations: nil != empty only when the other
// side is populated — callers pass expectations explicitly).
func sharesEqStore1c(a, b *map[string]int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if len(*a) != len(*b) {
		return false
	}
	for k, v := range *a {
		if bv, ok := (*b)[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// TestSTORE1C_01c_SharesRoundTrip covers AC-01c: the full
// Add -> Get -> List -> Update -> Get round-trip with {cred-A:60,
// cred-B:40}, plus the nil-on-create and non-nil-empty create shapes
// both persisting as a SQL NULL column.
func TestSTORE1C_01c_SharesRoundTrip(t *testing.T) {
	mgr, store, cleanup := setupCredGroupManager(t)
	defer cleanup()

	want := map[string]int{"cred-A": 60, "cred-B": 40}
	if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
		ID: "g1", Name: "G1", Provider: "openai",
		Members: []string{"cred-A", "cred-B"}, MemberShares: &want,
	}); err != nil {
		t.Fatalf("AddCredentialGroup(g1): %v", err)
	}

	// Get (DB read path).
	got, err := mgr.GetCredentialGroupStrict(context.Background(), "g1")
	if err != nil {
		t.Fatalf("GetCredentialGroupStrict(g1): %v", err)
	}
	if !sharesEqStore1c(got.MemberShares, &want) {
		t.Fatalf("Get after Add: MemberShares = %v, want %v", derefSharesStore1c(got.MemberShares), want)
	}
	if raw := readSharesJSONStore1c(t, store, "g1"); !raw.Valid || raw.String == "" {
		t.Fatalf("raw member_shares_json after Add = %+v, want a populated string", raw)
	}

	// List.
	listed := mgr.GetCredentialGroups()
	if len(listed) != 1 {
		t.Fatalf("GetCredentialGroups returned %d rows, want 1", len(listed))
	}
	if !sharesEqStore1c(listed[0].MemberShares, &want) {
		t.Fatalf("List: MemberShares = %v, want %v", derefSharesStore1c(listed[0].MemberShares), want)
	}

	// Update to a NEW map, then Get again.
	updated := map[string]int{"cred-A": 30, "cred-B": 70}
	if err := mgr.UpdateCredentialGroup("g1", models.CredentialGroupConfig{
		ID: "g1", Name: "G1", Provider: "openai",
		Members: []string{"cred-A", "cred-B"}, MemberShares: &updated,
	}); err != nil {
		t.Fatalf("UpdateCredentialGroup(g1): %v", err)
	}
	got, err = mgr.GetCredentialGroupStrict(context.Background(), "g1")
	if err != nil {
		t.Fatalf("GetCredentialGroupStrict after Update: %v", err)
	}
	if !sharesEqStore1c(got.MemberShares, &updated) {
		t.Fatalf("Get after Update: MemberShares = %v, want %v", derefSharesStore1c(got.MemberShares), updated)
	}

	// nil-on-create ⇒ SQL NULL.
	if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
		ID: "g-nil", Name: "GNil", Provider: "openai", Members: []string{"cred-A"},
	}); err != nil {
		t.Fatalf("AddCredentialGroup(g-nil): %v", err)
	}
	if raw := readSharesJSONStore1c(t, store, "g-nil"); raw.Valid {
		t.Fatalf("nil-on-create persisted %q, want SQL NULL", raw.String)
	}

	// non-nil-EMPTY on create ⇒ SQL NULL too (explicitly cleared shape).
	empty := map[string]int{}
	if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
		ID: "g-empty", Name: "GEmpty", Provider: "openai",
		Members: []string{"cred-A"}, MemberShares: &empty,
	}); err != nil {
		t.Fatalf("AddCredentialGroup(g-empty): %v", err)
	}
	if raw := readSharesJSONStore1c(t, store, "g-empty"); raw.Valid {
		t.Fatalf("non-nil-empty create persisted %q, want SQL NULL", raw.String)
	}
	gotNil, err := mgr.GetCredentialGroupStrict(context.Background(), "g-empty")
	if err != nil {
		t.Fatalf("GetCredentialGroupStrict(g-empty): %v", err)
	}
	if gotNil.MemberShares != nil {
		t.Fatalf("g-empty read back MemberShares = %v, want nil (NULL degrades to legacy)", derefSharesStore1c(gotNil.MemberShares))
	}
}

func derefSharesStore1c(m *map[string]int) map[string]int {
	if m == nil {
		return nil
	}
	return *m
}

// TestSTORE1C_06c_UpdateNilPreservesShares covers AC-06c: a DIRECT
// UpdateCredentialGroup call carrying a nil MemberShares (the old-client
// / omitted-field shape) renames the group and leaves the STORED shares
// untouched; the non-nil-empty twin clears them.
func TestSTORE1C_06c_UpdateNilPreservesShares(t *testing.T) {
	mgr, store, cleanup := setupCredGroupManager(t)
	defer cleanup()

	want := map[string]int{"cred-A": 60, "cred-B": 40}
	if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
		ID: "g1", Name: "G1", Provider: "openai",
		Members: []string{"cred-A", "cred-B"}, MemberShares: &want,
	}); err != nil {
		t.Fatalf("AddCredentialGroup: %v", err)
	}

	// nil MemberShares + rename.
	if err := mgr.UpdateCredentialGroup("g1", models.CredentialGroupConfig{
		ID: "g1", Name: "G1-renamed", Provider: "openai",
		Members: []string{"cred-A", "cred-B"}, // MemberShares omitted (nil)
	}); err != nil {
		t.Fatalf("UpdateCredentialGroup(nil shares, rename): %v", err)
	}

	got, err := mgr.GetCredentialGroupStrict(context.Background(), "g1")
	if err != nil {
		t.Fatalf("GetCredentialGroupStrict: %v", err)
	}
	if got.Name != "G1-renamed" {
		t.Fatalf("rename not applied: Name = %q, want %q", got.Name, "G1-renamed")
	}
	if !sharesEqStore1c(got.MemberShares, &want) {
		t.Fatalf("nil-share update did NOT preserve stored shares: got %v, want %v",
			derefSharesStore1c(got.MemberShares), want)
	}
	if raw := readSharesJSONStore1c(t, store, "g1"); !raw.Valid {
		t.Fatalf("nil-share update wrote SQL NULL — the preserve contract failed")
	}

	// Twin: non-nil-empty CLEARS (authoritative).
	empty := map[string]int{}
	if err := mgr.UpdateCredentialGroup("g1", models.CredentialGroupConfig{
		ID: "g1", Name: "G1-renamed", Provider: "openai",
		Members: []string{"cred-A", "cred-B"}, MemberShares: &empty,
	}); err != nil {
		t.Fatalf("UpdateCredentialGroup(empty shares): %v", err)
	}
	got, err = mgr.GetCredentialGroupStrict(context.Background(), "g1")
	if err != nil {
		t.Fatalf("GetCredentialGroupStrict after clear: %v", err)
	}
	if got.MemberShares != nil {
		t.Fatalf("non-nil-empty update did NOT clear shares: got %v, want nil",
			derefSharesStore1c(got.MemberShares))
	}
	if raw := readSharesJSONStore1c(t, store, "g1"); raw.Valid {
		t.Fatalf("cleared shares persisted %q, want SQL NULL after clear", raw.String)
	}
}

// TestSTORE1C_05f_MalformedSharesWarnOnce covers AC-05f: a direct-SQL
// row with unparseable member_shares_json reads back as MemberShares=nil
// (availability first) and emits EXACTLY ONE WARN naming the malformed
// column. The WARN is captured via the package's standard-logger buffer
// (captureLog, credential_group_test.go).
func TestSTORE1C_05f_MalformedSharesWarnOnce(t *testing.T) {
	mgr, store, cleanup := setupCredGroupManager(t)
	defer cleanup()

	if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
		ID: "g1", Name: "G1", Provider: "openai", Members: []string{"cred-A", "cred-B"},
	}); err != nil {
		t.Fatalf("AddCredentialGroup: %v", err)
	}
	if _, err := store.DB.Exec(
		`UPDATE credential_groups SET member_shares_json = 'not-json-at-all' WHERE id = 'g1'`,
	); err != nil {
		t.Fatalf("direct-sql malformed shares: %v", err)
	}

	buf := captureLog(t) // AFTER setup so only the read-path WARN lands here
	got, err := mgr.GetCredentialGroupStrict(context.Background(), "g1")
	if err != nil {
		t.Fatalf("read path REFUSED a malformed-shares row (availability-first violated): %v", err)
	}
	if got.MemberShares != nil {
		t.Fatalf("malformed row yielded MemberShares = %v, want nil (legacy degrade)",
			derefSharesStore1c(got.MemberShares))
	}
	if got.Members == nil || len(got.Members) != 2 {
		t.Fatalf("malformed shares clobbered members: got %v", got.Members)
	}
	warns := strings.Count(buf.String(), "member_shares_json malformed")
	if warns != 1 {
		t.Fatalf("WARN count = %d, want exactly 1; captured log: %q", warns, buf.String())
	}
}

// TestSTORE1C_09a_SnapshotsEqual_SharesTable covers AC-09a: the
// snapshot comparator must see a shares-only delta (and must NOT treat
// nil vs empty as a delta, nor report equal populated maps as different).
func TestSTORE1C_09a_SnapshotsEqual_SharesTable(t *testing.T) {
	providers := map[string]string{"cred-A": "openai", "cred-B": "openai"}
	mk := func(shares *map[string]int) map[string]models.CredentialGroupConfig {
		return map[string]models.CredentialGroupConfig{
			"g1": {
				ID: "g1", Name: "G1", Provider: "openai",
				Members: []string{"cred-A", "cred-B"}, MemberShares: shares,
			},
		}
	}
	p60 := map[string]int{"cred-A": 60, "cred-B": 40}
	p60b := map[string]int{"cred-A": 60, "cred-B": 40}
	p90 := map[string]int{"cred-A": 90, "cred-B": 10}
	empty := map[string]int{}

	cases := []struct {
		name   string
		cached *map[string]int
		fresh  *map[string]int
		want   bool
	}{
		{"shares-only-delta", &p60, &p90, false},
		{"nil-vs-empty-are-equal", nil, &empty, true},
		{"populated-equal", &p60, &p60b, true},
		{"populated-different", &p60, &p90, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := credentialGroupSnapshotsEqual(mk(tc.cached), providers, mk(tc.fresh), providers)
			if got != tc.want {
				t.Fatalf("credentialGroupSnapshotsEqual(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

// TestSTORE1C_09b_ReconcileSharesOnlyDelta covers AC-09b: the reconcile
// early-return. An unchanged snapshot runs ZERO fan-outs; a shares-only
// direct-SQL edit makes the snapshot differ and the fan-out MUST fire
// (credentialGroupRebuildFanOutHook — the same seam as
// credential_group_reconcile_concurrency_test.go).
func TestSTORE1C_09b_ReconcileSharesOnlyDelta(t *testing.T) {
	mgr, store, cleanup := setupCredGroupManager(t)
	defer cleanup()

	shares := map[string]int{"cred-A": 60, "cred-B": 40}
	if err := mgr.AddCredentialGroup(models.CredentialGroupConfig{
		ID: "g1", Name: "G1", Provider: "openai",
		Members: []string{"cred-A", "cred-B"}, MemberShares: &shares,
	}); err != nil {
		t.Fatalf("AddCredentialGroup: %v", err)
	}
	if err := mgr.AddModel(models.ModelConfig{
		ID: "m1", Name: "M1", Enabled: true, Internal: true, InternalModel: "gpt-x",
		Credentials: []models.CredentialRef{groupRef("g1", 1, 0)},
	}); err != nil {
		t.Fatalf("AddModel: %v", err)
	}

	fanOutCalls := 0
	credentialGroupRebuildFanOutHook = func() { fanOutCalls++ }
	defer func() { credentialGroupRebuildFanOutHook = nil }()

	// Unchanged reconcile ⇒ cache is in sync ⇒ early return, 0 fan-outs.
	if err := mgr.RebuildCredentialGroupsFromDB(); err != nil {
		t.Fatalf("Rebuild (unchanged): %v", err)
	}
	if fanOutCalls != 0 {
		t.Fatalf("unchanged reconcile ran the fan-out %d time(s), want 0 (early return)", fanOutCalls)
	}

	// Shares-ONLY direct-SQL delta (members and every other column stay
	// identical): the snapshot comparator must still see the change.
	if _, err := store.DB.Exec(
		`UPDATE credential_groups SET member_shares_json = '{"cred-A":90,"cred-B":10}' WHERE id = 'g1'`,
	); err != nil {
		t.Fatalf("direct-sql shares-only update: %v", err)
	}

	fanOutCalls = 0
	if err := mgr.RebuildCredentialGroupsFromDB(); err != nil {
		t.Fatalf("Rebuild (shares delta): %v", err)
	}
	if fanOutCalls == 0 {
		t.Fatal("shares-only delta did NOT fire the fan-out — snapshot comparison ignores MemberShares (AC-09a/09b broken)")
	}

	want := map[string]int{"cred-A": 90, "cred-B": 10}
	if got, err := mgr.GetCredentialGroupStrict(context.Background(), "g1"); err != nil {
		t.Fatalf("Get after reconcile: %v", err)
	} else if !sharesEqStore1c(got.MemberShares, &want) {
		t.Fatalf("reconciled read: MemberShares = %v, want %v",
			derefSharesStore1c(got.MemberShares), want)
	}
}
