package models

// credflatten_test.go — Phase-3 gate leg LFLAT (credential-group
// internal shares): gate tests over the REAL shared flatten helper
// FlattenModelCredentials (pkg/models/credflatten.go).
//
// OWNS the flatten-arm gate rows: AC-05a (park member, zero-log
// evidence shift), AC-05e (all-zero empty-participants degrade),
// AC-05g (all-negative), AC-05h (int64 Σ overflow), AC-04
// (arithmetic arm — fractional-safety property), AC-13 (no
// effective_weight key on the wire).
//
// EVIDENCE SHIFT (fix pass, 2026-12-13): the parked-member skip now
// logs at DEBUG ONLY (gated logger, once per flatten walk); the
// operator-facing WARN fires ONCE at the STORE WRITE seam. Therefore:
//   - at the DEFAULT log level a parked member produces ZERO flatten
//     log lines (TestLFLAT_Parked_Absent_NoLogAtDefaultLevel — skipped
//     under LOG_LEVEL=debug, where the DEBUG line legitimately fires);
//   - with LOG_LEVEL=debug the parked DEBUG line appears
//     (TestLFLAT_Parked_DebugLineUnderLogLevelDebug — skipped unless
//     LOG_LEVEL=debug; the logger caches its level via sync.Once, so
//     the two runs MUST be separate test-binary invocations).
// The three DEGRADE WARNs (non-cover, empty participants, overflow)
// are unchanged — still emitted at the default level.
//
// Naming: Phase 1 already pinned TestFlattenModelCredentials_* /
// TestValidateCredentialGroupShares_* in phase1_backend_test.go —
// every test here carries the unique TestLFLAT_ prefix (leg LFLAT),
// no name is redeclared.
//
// PRODUCTION CODE IS FROZEN: this file adds tests only.

import (
	"bytes"
	"encoding/json"
	"log"
	"math"
	"os"
	"strings"
	"testing"
)

// --- leg-local fixtures (phase1 helpers are NOT reused by name) -----

func lflatShares(m map[string]int) *map[string]int { return &m }

func lflatResolve(groups map[string]*CredentialGroupConfig) func(string) (*CredentialGroupConfig, bool) {
	return func(id string) (*CredentialGroupConfig, bool) {
		g, ok := groups[id]
		return g, ok
	}
}

func lflatProviders(providers map[string]string) func(string) (string, bool) {
	return func(id string) (string, bool) {
		p, ok := providers[id]
		return p, ok
	}
}

func lflatGroup(id string, members []string, shares *map[string]int) *CredentialGroupConfig {
	return &CredentialGroupConfig{ID: id, Name: "G " + id, Provider: "openai", Members: members, MemberShares: shares}
}

func lflatGroupRef(groupID string, weight int) CredentialRef {
	return CredentialRef{GroupID: groupID, Weight: weight, Position: 0}
}

// lflatCaptureLog redirects the stdlib logger (BOTH the WARN path's
// log.Printf and logger.Debugf → log.Printf) into a buffer.
// Sequential only — no t.Parallel anywhere in this file (the writer
// is process-global).
func lflatCaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(orig) })
	return &buf
}

// lflatLogLevelDebug mirrors pkg/logger's own env gate (lowercased
// comparison; the logger itself caches via sync.Once, which a test
// cannot reset — hence the two-invocation evidence protocol above).
func lflatLogLevelDebug() bool {
	v, ok := os.LookupEnv("LOG_LEVEL")
	return ok && strings.EqualFold(v, "debug")
}

// lflatAssertNoBadEffective: no emitted ref may carry a Weight <= 0,
// a computed EffectiveWeight <= 0, or a non-finite EffectiveWeight
// (Δ2 — the reject contract).
func lflatAssertNoBadEffective(t *testing.T, flat []CredentialRef, where string) {
	t.Helper()
	for i, r := range flat {
		if r.Weight <= 0 {
			t.Fatalf("%s: flat[%d] carries Weight %d <= 0: %+v", where, i, r.Weight, r)
		}
		if r.EffectiveWeight != 0 && (!(r.EffectiveWeight > 0) || math.IsNaN(r.EffectiveWeight) || math.IsInf(r.EffectiveWeight, 0)) {
			t.Fatalf("%s: flat[%d] carries a computed effective that is <= 0 or non-finite: %v (%+v)", where, i, r.EffectiveWeight, r)
		}
	}
}

// ---------------------------------------------------------------------------
// Legacy mode (no shares)
// ---------------------------------------------------------------------------

// TestLFLAT_LegacyNoShares_WeightCopyAndAggregate pins byte-identical
// v213 semantics: each member inherits W_ref (aggregate N·W_ref),
// EffectiveWeight stays the zero value, Position is the group ref's.
func TestLFLAT_LegacyNoShares_WeightCopyAndAggregate(t *testing.T) {
	g := lflatGroup("g1", []string{"a", "b", "c"}, nil)
	flat := FlattenModelCredentials(
		&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g1", 50)}},
		lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
		lflatProviders(map[string]string{"a": "openai", "b": "OpenAI", "c": "OPENAI"}), // fold match
	)
	if len(flat) != 3 {
		t.Fatalf("flat len = %d, want 3: %+v", len(flat), flat)
	}
	agg := 0
	for i, id := range []string{"a", "b", "c"} {
		if flat[i].CredentialID != id {
			t.Fatalf("flat[%d].CredentialID = %q, want %q", i, flat[i].CredentialID, id)
		}
		if flat[i].Weight != 50 {
			t.Fatalf("flat[%d].Weight = %d, want 50 (W_ref copied to EVERY member)", i, flat[i].Weight)
		}
		if flat[i].EffectiveWeight != 0 {
			t.Fatalf("flat[%d].EffectiveWeight = %v, want 0 (legacy carries no overlay)", i, flat[i].EffectiveWeight)
		}
		if flat[i].Position != 0 {
			t.Fatalf("flat[%d].Position = %d, want the group ref's 0", i, flat[i].Position)
		}
		agg += flat[i].Weight
	}
	if agg != 150 {
		t.Fatalf("aggregate weight = %d, want 150 (N·W_ref = 3×50)", agg)
	}
}

// TestLFLAT_Shares6040_ExactEffectiveAndSum pins the ruled arithmetic:
// W_ref = 50, shares {a:60, b:40} ⇒ EffectiveWeight 30 / 20 exactly
// (1e-12), Weight STAYS 50 on each emitted ref, Σ effective == 50.
func TestLFLAT_Shares6040_ExactEffectiveAndSum(t *testing.T) {
	g := lflatGroup("g1", []string{"a", "b"}, lflatShares(map[string]int{"a": 60, "b": 40}))
	flat := FlattenModelCredentials(
		&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g1", 50)}},
		lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
		lflatProviders(map[string]string{"a": "openai", "b": "openai"}),
	)
	if len(flat) != 2 {
		t.Fatalf("flat len = %d, want 2: %+v", len(flat), flat)
	}
	want := []struct {
		id   string
		eff  float64
		want float64
	}{{"a", flat[0].EffectiveWeight, 30}, {"b", flat[1].EffectiveWeight, 20}}
	sum := 0.0
	for i, w := range want {
		if flat[i].CredentialID != w.id {
			t.Fatalf("flat[%d].CredentialID = %q, want %q", i, flat[i].CredentialID, w.id)
		}
		if flat[i].Weight != 50 {
			t.Fatalf("flat[%d].Weight = %d, want 50 (Weight stays W_ref in shares mode)", i, flat[i].Weight)
		}
		if math.Abs(w.want-w.eff) > 1e-12 {
			t.Fatalf("flat[%d].EffectiveWeight = %v, want %v exactly (1e-12)", i, w.eff, w.want)
		}
		sum += w.eff
	}
	if math.Abs(sum-50) > 1e-9 {
		t.Fatalf("Σ effective = %v, want 50 (the group counts as exactly its ref weight)", sum)
	}
	t.Logf("observed effective: a=%v b=%v Σ=%v (Weight kept 50/50)", flat[0].EffectiveWeight, flat[1].EffectiveWeight, sum)
}

// ---------------------------------------------------------------------------
// AC-05a — park: absence + the zero-log evidence shift
// ---------------------------------------------------------------------------

// TestLFLAT_Parked_Absent_NoLogAtDefaultLevel pins AC-05a's flatten arm
// at the DEFAULT log level: {a:0, b:100} ⇒ cred-a is ABSENT from the
// output (never Weight 0, never resurrected at full W_ref), and the
// flatten emits ZERO log lines — the parked skip logs at DEBUG only;
// the operator WARN lives once on the store write seam.
// SKIPPED under LOG_LEVEL=debug (the DEBUG line legitimately fires
// there — that run is TestLFLAT_Parked_DebugLineUnderLogLevelDebug).
func TestLFLAT_Parked_Absent_NoLogAtDefaultLevel(t *testing.T) {
	if lflatLogLevelDebug() {
		t.Skip("zero-log assertion is a DEFAULT-level contract; run without LOG_LEVEL=debug (see TestLFLAT_Parked_DebugLineUnderLogLevelDebug)")
	}
	buf := lflatCaptureLog(t)
	g := lflatGroup("g1", []string{"a", "b"}, lflatShares(map[string]int{"a": 0, "b": 100}))
	flat := FlattenModelCredentials(
		&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g1", 50)}},
		lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
		lflatProviders(map[string]string{"a": "openai", "b": "openai"}),
	)
	if len(flat) != 1 {
		t.Fatalf("flat len = %d, want 1 (a parked, absent): %+v", len(flat), flat)
	}
	if flat[0].CredentialID != "b" {
		t.Fatalf("flat[0].CredentialID = %q, want %q", flat[0].CredentialID, "b")
	}
	lflatAssertNoBadEffective(t, flat, "parked")
	if math.Abs(flat[0].EffectiveWeight-50) > 1e-12 {
		t.Fatalf("flat[0].EffectiveWeight = %v, want 50 (Σ=100, sole participant)", flat[0].EffectiveWeight)
	}
	if n := strings.Count(buf.String(), "[WARN]"); n != 0 {
		t.Fatalf("observed %d [WARN] lines at the default level, want 0 (parked skip is DEBUG-only; WARN lives at the store write seam): %q", n, buf.String())
	}
	if buf.Len() != 0 {
		t.Fatalf("flatten emitted log output at the default level, want ZERO lines: %q", buf.String())
	}
	t.Log("observed: flat=[b eff=50 w=50]; log lines at default level: 0")
}

// TestLFLAT_Parked_DebugLineUnderLogLevelDebug is the second leg of the
// evidence shift: with LOG_LEVEL=debug the parked member's DEBUG line
// IS emitted (and still no [WARN] — the WARN lives at the store seam).
// SKIPPED unless LOG_LEVEL=debug. The logger resolves its level once
// per process (sync.Once), so the two runs are separate invocations of
// the test binary — recorded as two commands in the evidence artifact.
func TestLFLAT_Parked_DebugLineUnderLogLevelDebug(t *testing.T) {
	if !lflatLogLevelDebug() {
		t.Skip("evidence-shift run: re-invoke the test binary with LOG_LEVEL=debug to execute this assertion")
	}
	buf := lflatCaptureLog(t)
	g := lflatGroup("g1", []string{"a", "b"}, lflatShares(map[string]int{"a": 0, "b": 100}))
	flat := FlattenModelCredentials(
		&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g1", 50)}},
		lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
		lflatProviders(map[string]string{"a": "openai", "b": "openai"}),
	)
	if len(flat) != 1 || flat[0].CredentialID != "b" {
		t.Fatalf("flat = %+v, want exactly [b] (a parked)", flat)
	}
	const wantDebug = "[DEBUG] [credential-groups] member 'a' of credential group 'g1' has share 0 — parked (receives no traffic)"
	if !strings.Contains(buf.String(), wantDebug) {
		t.Fatalf("log = %q, want the exact DEBUG parked line %q", buf.String(), wantDebug)
	}
	if n := strings.Count(buf.String(), "[WARN]"); n != 0 {
		t.Fatalf("observed %d [WARN] lines, want 0 — the parked skip NEVER warns from the flatten path (WARN is the store-write seam's): %q", n, buf.String())
	}
	t.Logf("observed DEBUG line: %q", buf.String())
}

// ---------------------------------------------------------------------------
// Read-time degrades — the three unchanged default-level WARNs
// ---------------------------------------------------------------------------

// TestLFLAT_NonCover_Degrades_LegacyOneWarn pins the read-time
// non-cover degrade in BOTH directions of the key-set mismatch:
// a missing key AND an unknown extra key each degrade the WHOLE group
// to legacy W_ref per member with exactly ONE WARN (byte-identical
// reason string), and the group still serves.
func TestLFLAT_NonCover_Degrades_LegacyOneWarn(t *testing.T) {
	cases := []struct {
		name   string
		shares map[string]int
	}{
		{"missing-key", map[string]int{"a": 60}},
		{"unknown-extra-key", map[string]int{"a": 60, "b": 40, "ghost": 7}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := lflatCaptureLog(t)
			g := lflatGroup("g1", []string{"a", "b"}, lflatShares(tc.shares))
			flat := FlattenModelCredentials(
				&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g1", 9)}},
				lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
				lflatProviders(map[string]string{"a": "openai", "b": "openai"}),
			)
			if len(flat) != 2 {
				t.Fatalf("flat len = %d, want 2 (group still serves): %+v", len(flat), flat)
			}
			for i, r := range flat {
				if r.Weight != 9 || r.EffectiveWeight != 0 {
					t.Fatalf("flat[%d] = %+v, want legacy W_ref=9 with effective 0", i, r)
				}
			}
			want := "credential group 'g1' (model m): internal shares invalid (shares do not exactly cover the current members) — degrading the whole group to the legacy ref weight"
			if !strings.Contains(buf.String(), want) {
				t.Fatalf("log = %q, want the exact non-cover degrade WARN %q", buf.String(), want)
			}
			if n := strings.Count(buf.String(), "degrading the whole group"); n != 1 {
				t.Fatalf("degrade WARN count = %d, want exactly ONE: %q", n, buf.String())
			}
			t.Logf("observed WARN: %q", buf.String())
		})
	}
}

// TestLFLAT_AllZeroDegrade_EmptyParticipants pins AC-05e: a covering
// all-zero map (direct-SQL only — the API refuses it with 400) has an
// EMPTY participant set ⇒ GROUP-LEVEL degrade: ONE WARN, whole-group
// legacy W_ref per member, the group STILL YIELDS REFS.
func TestLFLAT_AllZeroDegrade_EmptyParticipants(t *testing.T) {
	buf := lflatCaptureLog(t)
	g := lflatGroup("g1", []string{"a", "b"}, lflatShares(map[string]int{"a": 0, "b": 0}))
	flat := FlattenModelCredentials(
		&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g1", 7)}},
		lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
		lflatProviders(map[string]string{"a": "openai", "b": "openai"}),
	)
	if len(flat) != 2 {
		t.Fatalf("flat len = %d, want 2 (the group still yields refs): %+v", len(flat), flat)
	}
	for i, id := range []string{"a", "b"} {
		if flat[i].CredentialID != id || flat[i].Weight != 7 || flat[i].EffectiveWeight != 0 {
			t.Fatalf("flat[%d] = %+v, want {%s, W_ref=7, effective 0} (whole-group legacy)", i, flat[i], id)
		}
	}
	want := "credential group 'g1' (model m): internal shares invalid (no participating member has a share > 0) — degrading the whole group to the legacy ref weight"
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("log = %q, want the exact empty-participants degrade WARN %q", buf.String(), want)
	}
	if n := strings.Count(buf.String(), "degrading the whole group"); n != 1 {
		t.Fatalf("degrade WARN count = %d, want exactly ONE: %q", n, buf.String())
	}
	t.Logf("observed WARN: %q", buf.String())
}

// TestLFLAT_AllNegativeDegrade_EmptyParticipants pins AC-05g: an
// all-negative COVERING map ({-5,-9}) has a non-zero Σ but ZERO
// participants — the trigger is the empty participant set, never a
// sum — reaching the SAME degrade path as all-zero: ONE WARN,
// whole-group legacy.
func TestLFLAT_AllNegativeDegrade_EmptyParticipants(t *testing.T) {
	buf := lflatCaptureLog(t)
	g := lflatGroup("g1", []string{"a", "b"}, lflatShares(map[string]int{"a": -5, "b": -9}))
	flat := FlattenModelCredentials(
		&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g1", 7)}},
		lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
		lflatProviders(map[string]string{"a": "openai", "b": "openai"}),
	)
	if len(flat) != 2 {
		t.Fatalf("flat len = %d, want 2 (group still serves): %+v", len(flat), flat)
	}
	for i, r := range flat {
		if r.Weight != 7 || r.EffectiveWeight != 0 {
			t.Fatalf("flat[%d] = %+v, want legacy W_ref=7, effective 0", i, r)
		}
	}
	want := "internal shares invalid (no participating member has a share > 0) — degrading the whole group"
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("log = %q, want the empty-participants (NOT a sum-based) reason: %q", buf.String(), want)
	}
	if n := strings.Count(buf.String(), "degrading the whole group"); n != 1 {
		t.Fatalf("degrade WARN count = %d, want exactly ONE: %q", n, buf.String())
	}
	t.Logf("observed WARN: %q", buf.String())
}

// TestLFLAT_OverflowDegrade_NoBadEffective pins AC-05h: direct-SQL
// shares {5e18, 5e18} overflow the int64 Σ accumulation. The overflow
// is detected and the whole group degrades to legacy — NO emitted
// negative / NaN / Inf EffectiveWeight ever reaches a ref.
func TestLFLAT_OverflowDegrade_NoBadEffective(t *testing.T) {
	buf := lflatCaptureLog(t)
	g := lflatGroup("g1", []string{"a", "b"}, lflatShares(map[string]int{
		"a": 5_000_000_000_000_000_000,
		"b": 5_000_000_000_000_000_000,
	}))
	flat := FlattenModelCredentials(
		&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g1", 3)}},
		lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
		lflatProviders(map[string]string{"a": "openai", "b": "openai"}),
	)
	if len(flat) != 2 {
		t.Fatalf("flat len = %d, want 2 (group still serves): %+v", len(flat), flat)
	}
	for i, id := range []string{"a", "b"} {
		r := flat[i]
		if r.CredentialID != id {
			t.Fatalf("flat[%d].CredentialID = %q, want %q", i, r.CredentialID, id)
		}
		if r.Weight != 3 || r.EffectiveWeight != 0 {
			t.Fatalf("flat[%d] = %+v, want legacy W_ref=3 with effective 0 (degraded, never a negative effective)", i, r)
		}
		if r.EffectiveWeight < 0 || math.IsNaN(r.EffectiveWeight) || math.IsInf(r.EffectiveWeight, 0) {
			t.Fatalf("flat[%d].EffectiveWeight = %v: a negative/NaN/Inf effective must never be emitted", i, r.EffectiveWeight)
		}
	}
	want := "internal shares invalid (a computed effective weight is <= 0 or non-finite (share sum overflow)) — degrading the whole group"
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("log = %q, want the overflow degrade reason %q", buf.String(), want)
	}
	if n := strings.Count(buf.String(), "degrading the whole group"); n != 1 {
		t.Fatalf("degrade WARN count = %d, want exactly ONE: %q", n, buf.String())
	}
	t.Logf("observed WARN: %q", buf.String())
}

// TestLFLAT_Delta2_NoComputedZeroOrNonFiniteEmitted pins the Δ2 reject
// contract on the REACHABLE overflow path (the per-member
// !(effective > 0) branch is defensive-only — the int64 Σ overflow
// guard fires first): whatever the arithmetic does, an emitted ref is
// EITHER a legacy-degraded ref (EffectiveWeight exactly 0, Weight =
// W_ref) OR a computed positive finite effective — never a computed
// zero / negative / non-finite, and never a naive per-member
// fallback that would resurrect a bad member at full W_ref.
func TestLFLAT_Delta2_NoComputedZeroOrNonFiniteEmitted(t *testing.T) {
	cases := []struct {
		name   string
		shares map[string]int
	}{
		{"int64-overflow", map[string]int{"a": 5_000_000_000_000_000_000, "b": 5_000_000_000_000_000_000}},
		{"max-int64-pair", map[string]int{"a": math.MaxInt64, "b": math.MaxInt64}},
		{"max-int64-plus-one", map[string]int{"a": math.MaxInt64, "b": 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := lflatCaptureLog(t)
			g := lflatGroup("g1", []string{"a", "b"}, lflatShares(tc.shares))
			flat := FlattenModelCredentials(
				&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g1", 5)}},
				lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
				lflatProviders(map[string]string{"a": "openai", "b": "openai"}),
			)
			if len(flat) == 0 {
				t.Fatal("flat is empty — availability-first means the group still serves")
			}
			for i, r := range flat {
				switch {
				case r.EffectiveWeight == 0:
					if r.Weight != 5 {
						t.Fatalf("flat[%d] degraded but Weight = %d, want W_ref 5: %+v", i, r.Weight, r)
					}
					if n := strings.Count(buf.String(), "degrading the whole group"); n != 1 {
						t.Fatalf("flat[%d] is legacy ⇒ a degrade WARN must exist exactly once, got %d: %q", i, n, buf.String())
					}
				case r.EffectiveWeight > 0 && !math.IsInf(r.EffectiveWeight, 0) && !math.IsNaN(r.EffectiveWeight):
					if r.Weight != 5 {
						t.Fatalf("flat[%d] computed but Weight = %d, want W_ref 5: %+v", i, r.Weight, r)
					}
				default:
					t.Fatalf("flat[%d] carries a computed zero/negative/Inf/NaN effective %v — the Δ2 contract forbids emitting it: %+v", i, r.EffectiveWeight, r)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// C-7 scoping: dedup / skip do not renormalise Σ
// ---------------------------------------------------------------------------

// TestLFLAT_DedupKeepFirst_NoRenormalise pins the C-7 ruling (leader-
// accepted): participants/Σ are evaluated over the CONFIGURED members
// PRE-skip / PRE-dedup. A member already emitted by an earlier ref is
// emitted ONCE (keep-first) and does NOT renormalise Σ: the group's
// split lands BELOW W_ref — documented under-delivery, not a defect.
func TestLFLAT_DedupKeepFirst_NoRenormalise(t *testing.T) {
	buf := lflatCaptureLog(t)
	// Direct ref "a" lands first; the group ref then expands [a, b] with
	// Σ=100 over CONFIGURED members (pre-dedup). The group's "a" is
	// deduped by appendRef — Σ is NOT recomputed over survivors.
	g := lflatGroup("g1", []string{"a", "b"}, lflatShares(map[string]int{"a": 60, "b": 40}))
	flat := FlattenModelCredentials(
		&ModelConfig{ID: "m", Credentials: []CredentialRef{
			{CredentialID: "a", Weight: 9, Position: 0},
			lflatGroupRef("g1", 50),
		}},
		lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
		lflatProviders(map[string]string{"a": "openai", "b": "openai"}),
	)
	if len(flat) != 2 {
		t.Fatalf("flat len = %d, want 2 (duplicate emitted ONCE, keep-first): %+v", len(flat), flat)
	}
	if flat[0].CredentialID != "a" || flat[0].Weight != 9 || flat[0].EffectiveWeight != 0 {
		t.Fatalf("flat[0] = %+v, want the direct ref {a, w=9, eff=0} — first occurrence wins", flat[0])
	}
	if flat[1].CredentialID != "b" {
		t.Fatalf("flat[1].CredentialID = %q, want b", flat[1].CredentialID)
	}
	if math.Abs(flat[1].EffectiveWeight-20) > 1e-12 {
		t.Fatalf("flat[1].EffectiveWeight = %v, want 20 (Σ stayed 100 over CONFIGURED members; the deduped 'a' does NOT renormalise)", flat[1].EffectiveWeight)
	}
	sum := flat[1].EffectiveWeight
	if math.Abs(sum-20) > 1e-9 {
		t.Fatalf("Σ emitted = %v, want 20 < W_ref 50 (C-7/O2 documented under-delivery)", sum)
	}
	if strings.Contains(buf.String(), "[WARN]") {
		t.Fatalf("dedup must not WARN from the flatten path: %q", buf.String())
	}
	t.Logf("observed: a once (direct w=9), b eff=20; Σ emitted=%v (Σ stayed 100, no renormalisation)", sum)
}

// TestLFLAT_ProviderSkip_NoRenormalise pins the C-7 skip family: a
// member removed by a fail-closed provider skip vanishes WITHOUT
// renormalising Σ — the group under-delivers its ref weight and the
// skip WARN is the signal.
func TestLFLAT_ProviderSkip_NoRenormalise(t *testing.T) {
	buf := lflatCaptureLog(t)
	g := lflatGroup("g1", []string{"a", "b"}, lflatShares(map[string]int{"a": 60, "b": 40}))
	flat := FlattenModelCredentials(
		&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g1", 50)}},
		lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
		lflatProviders(map[string]string{"a": "openai"}), // b unknown → fail closed
	)
	if len(flat) != 1 || flat[0].CredentialID != "a" {
		t.Fatalf("flat = %+v, want exactly [a] (b skipped)", flat)
	}
	if math.Abs(flat[0].EffectiveWeight-30) > 1e-12 {
		t.Fatalf("effective = %v, want 30 (Σ stayed 100 over CONFIGURED members; b skipped WITHOUT renormalising ⇒ group under-delivers 30 < 50)", flat[0].EffectiveWeight)
	}
	const wantSkip = "[WARN] [credential-groups] member 'b' of credential group 'g1' has no known provider — skipped (fail closed)"
	if !strings.Contains(buf.String(), wantSkip) {
		t.Fatalf("log = %q, want the byte-identical skip WARN %q", buf.String(), wantSkip)
	}
	t.Logf("observed: a=30 (Σ=100, no renormalise); WARN: %q", buf.String())
}

// ---------------------------------------------------------------------------
// Byte-identical legacy WARN strings (provider-skip / missing-group /
// empty-group)
// ---------------------------------------------------------------------------

// TestLFLAT_LegacyWarnStrings_ByteIdentical pins that the four legacy
// fail-closed WARN strings survive the helper extraction byte-identical
// (store walker + cache twin both delegate to this helper — any drift
// here breaks log-parsing consumers on the critical substrate).
func TestLFLAT_LegacyWarnStrings_ByteIdentical(t *testing.T) {
	t.Run("missing-group", func(t *testing.T) {
		buf := lflatCaptureLog(t)
		flat := FlattenModelCredentials(
			&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g-missing", 5)}},
			lflatResolve(map[string]*CredentialGroupConfig{}),
			lflatProviders(map[string]string{}),
		)
		if flat != nil {
			t.Fatalf("flat = %+v, want nil (the missing group contributes nothing)", flat)
		}
		want := "[WARN] [credential-groups] model m references credential group 'g-missing' which does not exist — the group contributes no credentials (fail closed)"
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("log = %q, want the byte-identical missing-group WARN %q", buf.String(), want)
		}
	})
	t.Run("empty-group", func(t *testing.T) {
		buf := lflatCaptureLog(t)
		g := lflatGroup("g-empty", nil, nil)
		flat := FlattenModelCredentials(
			&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g-empty", 5)}},
			lflatResolve(map[string]*CredentialGroupConfig{"g-empty": g}),
			lflatProviders(map[string]string{}),
		)
		if flat != nil {
			t.Fatalf("flat = %+v, want nil (the empty group contributes nothing)", flat)
		}
		want := "[WARN] [credential-groups] credential group 'g-empty' (model m) has no members — it contributes no credentials"
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("log = %q, want the byte-identical empty-group WARN %q", buf.String(), want)
		}
	})
	t.Run("provider-divergence", func(t *testing.T) {
		buf := lflatCaptureLog(t)
		g := lflatGroup("g1", []string{"a", "b"}, nil)
		flat := FlattenModelCredentials(
			&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g1", 5)}},
			lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
			lflatProviders(map[string]string{"a": "openai", "b": "anthropic"}),
		)
		if len(flat) != 1 || flat[0].CredentialID != "a" {
			t.Fatalf("flat = %+v, want exactly [a] (b diverges, fail closed)", flat)
		}
		want := `[WARN] [credential-groups] member 'b' of credential group 'g1' has provider "anthropic" which differs from the group provider "openai" — skipped (fail closed)`
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("log = %q, want the byte-identical provider-divergence WARN %q", buf.String(), want)
		}
	})
}

// ---------------------------------------------------------------------------
// Direct refs
// ---------------------------------------------------------------------------

// TestLFLAT_DirectRefs_Verbatim pins that direct credential refs pass
// through VERBATIM: Weight as authored, Position as authored,
// EffectiveWeight stays zero — shares never touch the direct lane.
func TestLFLAT_DirectRefs_Verbatim(t *testing.T) {
	direct := CredentialRef{CredentialID: "x", Weight: 3, Position: 2}
	g := lflatGroup("g1", []string{"a"}, lflatShares(map[string]int{"a": 100}))
	flat := FlattenModelCredentials(
		&ModelConfig{ID: "m", Credentials: []CredentialRef{direct, lflatGroupRef("g1", 50)}},
		lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
		lflatProviders(map[string]string{"x": "openai", "a": "openai"}),
	)
	if len(flat) != 2 {
		t.Fatalf("flat len = %d, want 2: %+v", len(flat), flat)
	}
	if flat[0] != (CredentialRef{CredentialID: "x", Weight: 3, Position: 2}) {
		t.Fatalf("flat[0] = %+v, want the direct ref VERBATIM (effective 0)", flat[0])
	}
	if flat[1].CredentialID != "a" || flat[1].EffectiveWeight != 50 || flat[1].Weight != 50 {
		t.Fatalf("flat[1] = %+v, want the shares member {a, w=50, eff=50}", flat[1])
	}
}

// ---------------------------------------------------------------------------
// AC-04 — fractional-safety property (the arithmetic arm)
// ---------------------------------------------------------------------------

// TestLFLAT_AC04_FractionalSafetyProperty — AC-04's flatten arm.
//
// THE §6 WRITTEN PROOF (plan §6, arch §2.1 :75-83), as required by the
// AC row:
//
//	Participants have integer S_i ≥ 1; Σ ≤ 16 × 1e9 = 1.6e10
//	(MaxCredentialGroupMembers = 16). Minimum ratio = 1/1.6e10 =
//	6.25e-11; minimum effective ≥ 6.25e-11 — roughly 200 orders of
//	magnitude above float64's smallest subnormal (≈ 4.94e-324),
//	comfortably in normal range. Exact zero requires S_i/Σ × W_ref <
//	4.94e-324, which cannot occur for any W_ref ≥ 1 and S_i ≥ 1.
//	Float64 relative error ≤ 2^-53 ≈ 1.1e-16 — far below any
//	acceptance band. Truncation cannot occur: the float path never
//	converts to int. A member reaches effective 0 only by S_i = 0,
//	i.e. by the operator parking it. ∎
//
// Method: DETERMINISTIC enumeration (no randomness) over share
// vectors of 1..16 members (incl. the extreme ratio {1, 1e9}, the
// all-equal {1,1,1,...,1}, 16×1e9, powers-of-two and prime ramps)
// crossed with W_ref ∈ {1, 2, 3, 5, 7, 13, 29, 50}, plus a FULL sweep
// of W_ref ∈ [1, 50] for the canonical {60,40} and extreme {1,1e9}
// vectors. Every participant must emit effective > 0 (finite), each
// ref keeps Weight == W_ref, and Σ effective == W_ref within 1e-9.
func TestLFLAT_AC04_FractionalSafetyProperty(t *testing.T) {
	vectors := [][]int{
		{1},
		{1, 1},
		{1, 2},
		{60, 40},
		{1, 1_000_000_000},            // extreme ratio
		{999_999_999, 1_000_000_000},  // near-extreme pair
		{500_000_000, 500_000_000, 1}, // near-max pair + 1
		{1, 1, 1},
		{2, 3, 5, 7, 11, 13},        // six primes
		{1, 2, 3, 5, 8, 13, 21, 34}, // fibonacci 8
		{1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024, 2048, 4096, 8192, 16384, 32768}, // 16 powers of two
		{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1},                              // 16 equal
		{1, 1, 2, 3, 5, 8, 13, 21, 34, 55, 89, 144, 233, 377, 610, 987},               // 16 fibonacci
		{17, 29, 43, 61, 83, 101, 137, 167, 199, 233, 281, 317, 367, 419, 461, 503},   // 16 primes
		{1_000_000_000, 1_000_000_000, 1_000_000_000, 1_000_000_000},                  // 4× ceiling
		{1_000_000_000, 1, 1_000_000_000, 1, 1_000_000_000, 1},                        // alternating max/min
	}
	wRefs := []int{1, 2, 3, 5, 7, 13, 29, 50}

	members := func(n int) []string {
		ms := make([]string, n)
		for i := range ms {
			ms[i] = string(rune('a' + i))
		}
		return ms
	}
	providers := func(n int) map[string]string {
		ps := make(map[string]string, n)
		for _, id := range members(n) {
			ps[id] = "openai"
		}
		return ps
	}

	runCase := func(t *testing.T, vec []int, wRef int) {
		t.Helper()
		n := len(vec)
		shares := make(map[string]int, n)
		for i, s := range vec {
			shares[members(n)[i]] = s
		}
		g := lflatGroup("g1", members(n), lflatShares(shares))
		flat := FlattenModelCredentials(
			&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g1", wRef)}},
			lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
			lflatProviders(providers(n)),
		)
		if len(flat) != n {
			t.Fatalf("vec=%v W_ref=%d: flat len = %d, want %d: %+v", vec, wRef, len(flat), n, flat)
		}
		total := int64(0)
		for _, s := range vec {
			total += int64(s)
		}
		sumEff := 0.0
		for i, r := range flat {
			if r.Weight != wRef {
				t.Fatalf("vec=%v W_ref=%d: flat[%d].Weight = %d, want %d", vec, wRef, i, r.Weight, wRef)
			}
			if !(r.EffectiveWeight > 0) || math.IsNaN(r.EffectiveWeight) || math.IsInf(r.EffectiveWeight, 0) {
				t.Fatalf("vec=%v W_ref=%d: flat[%d].EffectiveWeight = %v — every participant must stay > 0 and finite", vec, wRef, i, r.EffectiveWeight)
			}
			wantEff := float64(wRef) * float64(vec[i]) / float64(total)
			if math.Abs(r.EffectiveWeight-wantEff) > 1e-9*math.Max(1, wantEff) {
				t.Fatalf("vec=%v W_ref=%d: flat[%d].EffectiveWeight = %v, want %v (w_i = W_ref × S_i / Σ)", vec, wRef, i, r.EffectiveWeight, wantEff)
			}
			sumEff += r.EffectiveWeight
		}
		if math.Abs(sumEff-float64(wRef)) > 1e-9 {
			t.Fatalf("vec=%v W_ref=%d: Σ effective = %v, want %v within 1e-9", vec, wRef, sumEff, wRef)
		}
	}

	cases := 0
	for _, vec := range vectors {
		for _, wRef := range wRefs {
			t.Run("", func(t *testing.T) { runCase(t, vec, wRef) })
			cases++
		}
	}
	// Full deterministic sweep of W_ref ∈ [1, 50] for the canonical and
	// the extreme-ratio vectors.
	for _, vec := range [][]int{{60, 40}, {1, 1_000_000_000}} {
		for wRef := 1; wRef <= 50; wRef++ {
			runCase(t, vec, wRef)
			cases++
		}
	}
	t.Logf("observed: %d deterministic (vector × W_ref) cases, all participants > 0, Σ effective == W_ref ±1e-9", cases)
}

// ---------------------------------------------------------------------------
// AC-13 — no effective_weight on the wire
// ---------------------------------------------------------------------------

// TestLFLAT_AC13_MarshalNoEffectiveWeightKey pins AC-13:
// json.Marshal of a flattened ref in SHARES mode (EffectiveWeight
// populated) carries NO effective_weight key — the overlay is strictly
// in-memory (json:"-"); no float ever touches a wire.
func TestLFLAT_AC13_MarshalNoEffectiveWeightKey(t *testing.T) {
	g := lflatGroup("g1", []string{"a", "b"}, lflatShares(map[string]int{"a": 60, "b": 40}))
	flat := FlattenModelCredentials(
		&ModelConfig{ID: "m", Credentials: []CredentialRef{lflatGroupRef("g1", 50)}},
		lflatResolve(map[string]*CredentialGroupConfig{"g1": g}),
		lflatProviders(map[string]string{"a": "openai", "b": "openai"}),
	)
	if len(flat) != 2 || flat[0].EffectiveWeight != 30 {
		t.Fatalf("fixture flat = %+v, want the shares-mode 30/20 split (precondition for the marshal check)", flat)
	}
	single, err := json.Marshal(flat[0])
	if err != nil {
		t.Fatalf("marshal ref: %v", err)
	}
	all, err := json.Marshal(flat)
	if err != nil {
		t.Fatalf("marshal slice: %v", err)
	}
	for _, b := range [][]byte{single, all} {
		if strings.Contains(string(b), "effective_weight") || strings.Contains(string(b), "EffectiveWeight") {
			t.Fatalf("wire leak in %s", b)
		}
	}
	if string(single) != `{"credential_id":"a","weight":50,"position":0}` {
		t.Fatalf("wire shape = %s, want the exact key set without any float field", single)
	}
	t.Logf("observed ref wire: %s", single)
}
