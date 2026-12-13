package models

// credential_group_shares_test.go — Phase-3 gate leg LFLAT
// (credential-group internal shares): the SIBLING shares validator
// ValidateCredentialGroupShares (pkg/models/credential_group.go).
//
// OWNS the validator-arm gate row AC-05c: the FIVE exact error
// strings (architecture-recommendation.md :101-105), the sentinel
// wrap (errors.Is → 400), the DETERMINISTIC evaluation order
// ((1) range/ceiling → (2) unknown member → (3) exact cover →
// (4) sum zero), sorted-key determinism for the unknown-member
// message, and the range/member-count boundaries (0 and 1e9 legal,
// 1e9+1 refused; 16 members legal, 17 refused by the EXISTING
// ValidateCredentialGroup member cap — the shares validator is a
// sibling and carries no member cap of its own).
//
// Naming: Phase 1 already pinned TestValidateCredentialGroupShares_*
// in phase1_backend_test.go — every test here carries the unique
// TestLFLAT_ prefix; no name is redeclared.
//
// PRODUCTION CODE IS FROZEN: this file adds tests only.

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// lflatShareGroup builds a group config with a shares pointer.
func lflatShareGroup(members []string, shares map[string]int) CredentialGroupConfig {
	return CredentialGroupConfig{ID: "g1", Name: "G1", Provider: "openai", Members: members, MemberShares: &shares}
}

// TestLFLAT_Validator_NilAndEmptyPass pins the two PASS shapes:
// nil = legacy (no shares configured), non-nil empty = explicitly
// cleared — both return nil.
func TestLFLAT_Validator_NilAndEmptyPass(t *testing.T) {
	legacy := CredentialGroupConfig{ID: "g1", Name: "G1", Provider: "openai", Members: []string{"a", "b"}, MemberShares: nil}
	if err := ValidateCredentialGroupShares(legacy); err != nil {
		t.Fatalf("nil shares: err = %v, want nil (legacy)", err)
	}
	cleared := lflatShareGroup([]string{"a", "b"}, map[string]int{})
	if err := ValidateCredentialGroupShares(cleared); err != nil {
		t.Fatalf("empty shares: err = %v, want nil (explicitly cleared)", err)
	}
}

// TestLFLAT_Validator_FiveExactStrings_WrapSentinel pins each of the
// FIVE exact strings from architecture-recommendation.md :101-105
// (byte-exact, lowercase house style) and that every error wraps
// ErrCredentialGroupSharesInvalid so errors.Is maps it to 400.
func TestLFLAT_Validator_FiveExactStrings_WrapSentinel(t *testing.T) {
	const sentinel = "credential group shares invalid"
	cases := []struct {
		name    string
		members []string
		shares  map[string]int
		exact   string // the exact arch string with values resolved
	}{
		{
			name:    "negative",
			members: []string{"a", "b"},
			shares:  map[string]int{"a": -1, "b": 2},
			exact:   `credential group share for member "a" must be >= 0, got -1`,
		},
		{
			name:    "ceiling",
			members: []string{"a", "b"},
			shares:  map[string]int{"a": 1_000_000_001, "b": 2},
			exact:   `credential group share for member "a" must be <= 1000000000, got 1000000001`,
		},
		{
			name:    "unknown-member",
			members: []string{"a", "b"},
			shares:  map[string]int{"a": 60, "b": 40, "ghost": 1},
			exact:   `credential group shares reference unknown member "ghost"`,
		},
		{
			name:    "missing-share",
			members: []string{"a", "b"},
			shares:  map[string]int{"a": 60},
			exact:   `credential group member "b" is missing a share (shares must cover exactly the current members)`,
		},
		{
			name:    "sum-zero",
			members: []string{"a", "b"},
			shares:  map[string]int{"a": 0, "b": 0},
			exact:   `credential group shares sum to zero — at least one member must have a share > 0`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCredentialGroupShares(lflatShareGroup(tc.members, tc.shares))
			if err == nil {
				t.Fatalf("want an error containing %q, got nil", tc.exact)
			}
			if !strings.Contains(err.Error(), tc.exact) {
				t.Fatalf("err = %v, want it to CONTAIN the exact string %q", err, tc.exact)
			}
			if !errors.Is(err, ErrCredentialGroupSharesInvalid) {
				t.Fatalf("err = %v, want errors.Is(err, ErrCredentialGroupSharesInvalid) — the 400 mapping depends on it", err)
			}
			t.Logf("observed: %q (errors.Is sentinel: true)", err.Error())
		})
	}
}

// TestLFLAT_Validator_DeterministicOrder pins the FIXED evaluation
// order for multi-violation inputs — the message must be the FIRST
// rule in (1) range/ceiling, (2) unknown member, (3) exact cover,
// (4) sum zero:
//
//	{a:-1, ghost:1}            → negative (rule 1 beats rule 2)
//	{a:1e9+1, ghost:1}         → ceiling (rule 1 beats rule 2)
//	{ghost:1, a:60}, member b missing → unknown member (rule 2 beats rule 3)
//	{b:0}, member a missing    → missing share (rule 3 beats rule 4)
//	{a:0, b:0}                 → sum zero (all earlier rules pass)
func TestLFLAT_Validator_DeterministicOrder(t *testing.T) {
	cases := []struct {
		name    string
		members []string
		shares  map[string]int
		exact   string
	}{
		{
			name:    "negative-beats-unknown",
			members: []string{"a", "b"},
			shares:  map[string]int{"a": -1, "ghost": 1},
			exact:   `credential group share for member "a" must be >= 0, got -1`,
		},
		{
			name:    "ceiling-beats-unknown",
			members: []string{"a", "b"},
			shares:  map[string]int{"a": 1_000_000_001, "ghost": 1},
			exact:   `credential group share for member "a" must be <= 1000000000, got 1000000001`,
		},
		{
			name:    "unknown-beats-missing",
			members: []string{"a", "b"},
			shares:  map[string]int{"ghost": 1, "a": 60}, // b missing AND ghost unknown
			exact:   `credential group shares reference unknown member "ghost"`,
		},
		{
			name:    "missing-beats-sum-zero",
			members: []string{"a", "b"},
			shares:  map[string]int{"b": 0}, // a missing AND Σ=0
			exact:   `credential group member "a" is missing a share (shares must cover exactly the current members)`,
		},
		{
			name:    "sum-zero-last",
			members: []string{"a", "b"},
			shares:  map[string]int{"a": 0, "b": 0},
			exact:   `credential group shares sum to zero — at least one member must have a share > 0`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCredentialGroupShares(lflatShareGroup(tc.members, tc.shares))
			if err == nil || !strings.Contains(err.Error(), tc.exact) {
				t.Fatalf("err = %v, want the message of the FIRST rule in the fixed order: %q", err, tc.exact)
			}
			t.Logf("observed: %q", err.Error())
		})
	}
}

// TestLFLAT_Validator_UnknownMember_SortedKeyDeterminism pins that the
// unknown-member message names a DETERMINISTIC key: the implementation
// sorts the unknown share-map keys before reporting (Go map iteration
// order is random — with 2+ unknown keys an unsorted implementation
// would flip between messages run to run). 500 iterations shake the
// map order hard; "aa" must win EVERY time over "zz".
func TestLFLAT_Validator_UnknownMember_SortedKeyDeterminism(t *testing.T) {
	const want = `credential group shares reference unknown member "aa"`
	for i := 0; i < 500; i++ {
		err := ValidateCredentialGroupShares(lflatShareGroup(
			[]string{"a", "b"},
			map[string]int{"a": 60, "b": 40, "zz": 1, "aa": 2},
		))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("iteration %d: err = %v, want %q EVERY time (sorted-key determinism)", i, err, want)
		}
	}
	t.Logf("observed: 500/500 iterations named the lexicographically-first unknown key %q", "aa")
}

// TestLFLAT_Validator_Boundaries pins the range and member-count
// boundaries:
//   - S=0 is LEGAL (parked member alongside a participant);
//   - S=1e9 is LEGAL (the ceiling itself);
//   - S=1e9+1 is REFUSED with the exact ceiling string;
//   - a 16-member group with a valid full cover passes BOTH validators;
//   - a 17-member group is refused by the EXISTING member cap in
//     ValidateCredentialGroup ("credential group members exceed max of
//     16") — the shares validator is a SIBLING (arch §2.5) and carries
//     no member cap of its own, so it does not duplicate that check.
func TestLFLAT_Validator_Boundaries(t *testing.T) {
	t.Run("share-0-legal-park", func(t *testing.T) {
		if err := ValidateCredentialGroupShares(lflatShareGroup([]string{"a", "b"}, map[string]int{"a": 0, "b": 100})); err != nil {
			t.Fatalf("err = %v, want nil (S=0 is a legal parked member)", err)
		}
	})
	t.Run("share-1e9-legal-ceiling", func(t *testing.T) {
		if err := ValidateCredentialGroupShares(lflatShareGroup([]string{"a", "b"}, map[string]int{"a": 1_000_000_000, "b": 1})); err != nil {
			t.Fatalf("err = %v, want nil (S=1e9 is the legal ceiling)", err)
		}
	})
	t.Run("share-1e9-plus-1-refused", func(t *testing.T) {
		err := ValidateCredentialGroupShares(lflatShareGroup([]string{"a", "b"}, map[string]int{"a": 1_000_000_001, "b": 1}))
		if err == nil || !strings.Contains(err.Error(), `credential group share for member "a" must be <= 1000000000, got 1000000001`) {
			t.Fatalf("err = %v, want the exact ceiling string", err)
		}
	})
	t.Run("16-members-legal", func(t *testing.T) {
		ms := make([]string, MaxCredentialGroupMembers)
		shares := make(map[string]int, MaxCredentialGroupMembers)
		for i := range ms {
			ms[i] = fmt.Sprintf("m%02d", i)
			shares[ms[i]] = 1_000_000_000 // Σ = 16e9 — the max legal aggregate
		}
		g := lflatShareGroup(ms, shares)
		if err := ValidateCredentialGroup(g, nil); err != nil {
			t.Fatalf("ValidateCredentialGroup: err = %v, want nil (16 members at the cap)", err)
		}
		if err := ValidateCredentialGroupShares(g); err != nil {
			t.Fatalf("ValidateCredentialGroupShares: err = %v, want nil (Σ=16e9 legal)", err)
		}
	})
	t.Run("17-members-refused-by-existing-cap", func(t *testing.T) {
		ms := make([]string, MaxCredentialGroupMembers+1)
		for i := range ms {
			ms[i] = fmt.Sprintf("m%02d", i)
		}
		g := CredentialGroupConfig{ID: "g1", Name: "G1", Provider: "openai", Members: ms}
		err := ValidateCredentialGroup(g, nil)
		if err == nil || !strings.Contains(err.Error(), "credential group members exceed max of 16") {
			t.Fatalf("err = %v, want the existing member-cap error", err)
		}
		t.Logf("observed: %q (the cap lives in ValidateCredentialGroup, NOT in the shares sibling)", err.Error())
	})
}
