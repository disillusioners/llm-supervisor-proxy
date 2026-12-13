package models

// Phase 1 (backend) focused correctness tests — credential-group
// internal shares. The tester owns the full AC matrix (distribution,
// golden stream, mixed-version); these pin the algorithm's contracts
// at the shared-helper + validator seam.

import (
	"bytes"
	"encoding/json"
	"log"
	"math"
	"strings"
	"testing"
)

// phase1Shares returns a pointer to a share map (the domain field is a
// pointer so nil/empty/populated stay distinct).
func phase1Shares(m map[string]int) *map[string]int { return &m }

// phase1Resolve builds a resolveGroup closure over a group map.
func phase1Resolve(groups map[string]*CredentialGroupConfig) func(string) (*CredentialGroupConfig, bool) {
	return func(id string) (*CredentialGroupConfig, bool) {
		g, ok := groups[id]
		return g, ok
	}
}

// phase1Providers builds a memberProvider closure over a provider map.
func phase1Providers(providers map[string]string) func(string) (string, bool) {
	return func(id string) (string, bool) {
		p, ok := providers[id]
		return p, ok
	}
}

// phase1CaptureLog redirects the standard logger into a buffer (tests
// here are sequential — no t.Parallel).
func phase1CaptureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(orig) })
	return &buf
}

func phase1Group(members []string, shares *map[string]int) *CredentialGroupConfig {
	return &CredentialGroupConfig{ID: "g1", Name: "G1", Provider: "openai", Members: members, MemberShares: shares}
}

func phase1Model(id string, refs ...CredentialRef) *ModelConfig {
	return &ModelConfig{ID: id, Credentials: refs}
}

func phase1GroupRef(weight int) CredentialRef {
	return CredentialRef{GroupID: "g1", Weight: weight, Position: 0}
}

// TestFlattenModelCredentials_Legacy pins byte-identical legacy
// semantics: no shares ⇒ W_ref copied to EACH member (aggregate N·W_ref),
// EffectiveWeight stays zero on every emitted ref.
func TestFlattenModelCredentials_Legacy(t *testing.T) {
	g := phase1Group([]string{"a", "b"}, nil)
	groups := map[string]*CredentialGroupConfig{"g1": g}
	providers := map[string]string{"a": "openai", "b": "OpenAI"}

	flat := FlattenModelCredentials(phase1Model("m", phase1GroupRef(50)),
		phase1Resolve(groups), phase1Providers(providers))
	if len(flat) != 2 {
		t.Fatalf("flat len = %d, want 2: %+v", len(flat), flat)
	}
	for i, id := range []string{"a", "b"} {
		if flat[i].CredentialID != id || flat[i].Weight != 50 || flat[i].EffectiveWeight != 0 {
			t.Fatalf("flat[%d] = %+v, want {%s weight 50 effective 0}", i, flat[i], id)
		}
	}
}

// TestFlattenModelCredentials_Shares pins the ruled arithmetic:
// W_ref = 50, shares 60/40 ⇒ effective 30/20, Weight stays 50.
func TestFlattenModelCredentials_Shares(t *testing.T) {
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{"a": 60, "b": 40}))
	flat := FlattenModelCredentials(phase1Model("m", phase1GroupRef(50)),
		phase1Resolve(map[string]*CredentialGroupConfig{"g1": g}),
		phase1Providers(map[string]string{"a": "openai", "b": "openai"}))
	if len(flat) != 2 {
		t.Fatalf("flat len = %d, want 2: %+v", len(flat), flat)
	}
	for i, want := range []struct {
		id        string
		effective float64
	}{{"a", 30}, {"b", 20}} {
		if flat[i].CredentialID != want.id || flat[i].Weight != 50 || flat[i].EffectiveWeight != want.effective {
			t.Fatalf("flat[%d] = %+v, want %s weight 50 effective %v", i, flat[i], want.id, want.effective)
		}
	}
}

// TestFlattenModelCredentials_Parked pins Δ2: a share of 0 is a legal
// PARK — the member is ABSENT from the flattened list, never emitted
// with Weight 0 or resurrected at full W_ref. Fix pass 1: the
// per-request skip logs at DEBUG only (gated logger), so at the
// DEFAULT log level a parked member produces ZERO log lines from the
// flatten — this is the regression pin for the WARN-flood fix. The
// operator-facing WARN lives on the store write seam (once per write).
func TestFlattenModelCredentials_Parked(t *testing.T) {
	buf := phase1CaptureLog(t)
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{"a": 0, "b": 100}))
	flat := FlattenModelCredentials(phase1Model("m", phase1GroupRef(1)),
		phase1Resolve(map[string]*CredentialGroupConfig{"g1": g}),
		phase1Providers(map[string]string{"a": "openai", "b": "openai"}))
	if len(flat) != 1 || flat[0].CredentialID != "b" || flat[0].EffectiveWeight != 1 {
		t.Fatalf("flat = %+v, want exactly [b effective 1] (a parked)", flat)
	}
	if buf.Len() != 0 {
		t.Fatalf("log = %q, want ZERO lines at the default level — the parked skip logs at DEBUG only (no per-request WARN flood)", buf.String())
	}
}

// TestFlattenModelCredentials_NonCover pins the read-time degrade:
// shares that do not exactly cover the members ⇒ whole-group legacy
// (W_ref per member) + ONE WARN, group still serves.
func TestFlattenModelCredentials_NonCover(t *testing.T) {
	buf := phase1CaptureLog(t)
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{"a": 60}))
	flat := FlattenModelCredentials(phase1Model("m", phase1GroupRef(5)),
		phase1Resolve(map[string]*CredentialGroupConfig{"g1": g}),
		phase1Providers(map[string]string{"a": "openai", "b": "openai"}))
	if len(flat) != 2 || flat[0].EffectiveWeight != 0 || flat[1].EffectiveWeight != 0 ||
		flat[0].Weight != 5 || flat[1].Weight != 5 {
		t.Fatalf("flat = %+v, want whole-group legacy (W_ref=5 each, effective 0)", flat)
	}
	if n := strings.Count(buf.String(), "degrading the whole group"); n != 1 {
		t.Fatalf("log = %q, want exactly ONE degrade WARN, got %d", buf.String(), n)
	}
}

// TestFlattenModelCredentials_Delta2 pins fractional safety: the
// smallest legal effective (W_ref=1, S_i=1, Σ=1e9) stays strictly > 0
// and finite — no computed zero can ever be emitted from a shares
// group, and the float path never truncates to int.
func TestFlattenModelCredentials_Delta2(t *testing.T) {
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{"a": 1, "b": 999999999}))
	flat := FlattenModelCredentials(phase1Model("m", phase1GroupRef(1)),
		phase1Resolve(map[string]*CredentialGroupConfig{"g1": g}),
		phase1Providers(map[string]string{"a": "openai", "b": "openai"}))
	if len(flat) != 2 {
		t.Fatalf("flat len = %d, want 2: %+v", len(flat), flat)
	}
	for _, r := range flat {
		if !(r.EffectiveWeight > 0) || math.IsNaN(r.EffectiveWeight) || math.IsInf(r.EffectiveWeight, 0) {
			t.Fatalf("ref %+v: effective must be > 0 and finite", r)
		}
	}
	if math.Abs(flat[0].EffectiveWeight-1e-9) > 1e-20 || math.Abs(flat[1].EffectiveWeight-0.999999999) > 1e-12 {
		t.Fatalf("effective weights = %v/%v, want 1e-9 / 0.999999999", flat[0].EffectiveWeight, flat[1].EffectiveWeight)
	}
}

// TestFlattenModelCredentials_Dedup pins keep-first dedup across a
// direct ref and a group expansion: the first occurrence wins, and
// the group's Σ is NOT renormalised for the deduped member (C-7).
func TestFlattenModelCredentials_Dedup(t *testing.T) {
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{"a": 60, "b": 40}))
	model := phase1Model("m",
		CredentialRef{CredentialID: "a", Weight: 9, Position: 0},
		phase1GroupRef(50))
	flat := FlattenModelCredentials(model,
		phase1Resolve(map[string]*CredentialGroupConfig{"g1": g}),
		phase1Providers(map[string]string{"a": "openai", "b": "openai"}))
	if len(flat) != 2 {
		t.Fatalf("flat len = %d, want 2: %+v", len(flat), flat)
	}
	if flat[0].CredentialID != "a" || flat[0].Weight != 9 || flat[0].EffectiveWeight != 0 {
		t.Fatalf("flat[0] = %+v, want the direct ref (weight 9, effective 0)", flat[0])
	}
	if flat[1].CredentialID != "b" || flat[1].EffectiveWeight != 20 {
		t.Fatalf("flat[1] = %+v, want b effective 20 (Σ stayed 100, no renormalisation)", flat[1])
	}
}

// TestFlattenModelCredentials_ProviderSkip pins the C-7 divergence
// family: a member removed by a fail-closed provider skip vanishes
// WITHOUT renormalising Σ — the group silently under-delivers its ref
// weight, and the WARN is the signal.
func TestFlattenModelCredentials_ProviderSkip(t *testing.T) {
	buf := phase1CaptureLog(t)
	g := phase1Group([]string{"a", "b", "c"}, phase1Shares(map[string]int{"a": 60, "b": 40, "c": 100}))
	flat := FlattenModelCredentials(phase1Model("m", phase1GroupRef(50)),
		phase1Resolve(map[string]*CredentialGroupConfig{"g1": g}),
		phase1Providers(map[string]string{"a": "openai", "b": "openai"})) // c unknown
	if len(flat) != 2 {
		t.Fatalf("flat len = %d, want 2: %+v", len(flat), flat)
	}
	if math.Abs(flat[0].EffectiveWeight-15) > 1e-9 || math.Abs(flat[1].EffectiveWeight-10) > 1e-9 {
		t.Fatalf("effective = %v/%v, want 15/10 (Σ=200 over configured participants; c skipped WITHOUT renormalisation ⇒ the group under-delivers: 15+10=25 < W_ref 50)", flat[0].EffectiveWeight, flat[1].EffectiveWeight)
	}
	if !strings.Contains(buf.String(), "member 'c'") || !strings.Contains(buf.String(), "no known provider") {
		t.Fatalf("log = %q, want the byte-identical fail-closed skip WARN for member c", buf.String())
	}
}

// TestFlattenModelCredentials_AllZeroDegrades pins the empty-participant
// hole (AC-05e): a covering all-zero map (direct-SQL only — the API
// refuses it) ⇒ GROUP-LEVEL degrade, ONE WARN, whole-group legacy, the
// group still serves (never ErrNoCredentials).
func TestFlattenModelCredentials_AllZeroDegrades(t *testing.T) {
	buf := phase1CaptureLog(t)
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{"a": 0, "b": 0}))
	flat := FlattenModelCredentials(phase1Model("m", phase1GroupRef(7)),
		phase1Resolve(map[string]*CredentialGroupConfig{"g1": g}),
		phase1Providers(map[string]string{"a": "openai", "b": "openai"}))
	if len(flat) != 2 || flat[0].Weight != 7 || flat[1].Weight != 7 ||
		flat[0].EffectiveWeight != 0 || flat[1].EffectiveWeight != 0 {
		t.Fatalf("flat = %+v, want whole-group legacy (W_ref=7 each)", flat)
	}
	if n := strings.Count(buf.String(), "degrading the whole group"); n != 1 {
		t.Fatalf("log = %q, want exactly ONE group-level degrade WARN", buf.String())
	}
	if !strings.Contains(buf.String(), shareDegradeNoParticipants) {
		t.Fatalf("log = %q, want the empty-participant reason", buf.String())
	}
}

// TestFlattenModelCredentials_AllNegativeDegrades pins AC-05g: an
// all-negative COVERING map has a non-zero Σ but an EMPTY participant
// set — the trigger is the empty participant set, never a sum. Same
// degrade class as all-zero.
func TestFlattenModelCredentials_AllNegativeDegrades(t *testing.T) {
	buf := phase1CaptureLog(t)
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{"a": -5, "b": -9}))
	flat := FlattenModelCredentials(phase1Model("m", phase1GroupRef(7)),
		phase1Resolve(map[string]*CredentialGroupConfig{"g1": g}),
		phase1Providers(map[string]string{"a": "openai", "b": "openai"}))
	if len(flat) != 2 || flat[0].EffectiveWeight != 0 || flat[1].EffectiveWeight != 0 {
		t.Fatalf("flat = %+v, want whole-group legacy for an all-negative covering map", flat)
	}
	if !strings.Contains(buf.String(), shareDegradeNoParticipants) {
		t.Fatalf("log = %q, want the empty-participant degrade WARN", buf.String())
	}
}

// TestFlattenModelCredentials_ShareOverflowDegrades pins AC-05h:
// 5e18 + 5e18 overflows int64 Σ. The overflow is detected and the
// whole group degrades — NEVER a negative / non-finite effective.
func TestFlattenModelCredentials_ShareOverflowDegrades(t *testing.T) {
	buf := phase1CaptureLog(t)
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{
		"a": 5_000_000_000_000_000_000,
		"b": 5_000_000_000_000_000_000,
	}))
	flat := FlattenModelCredentials(phase1Model("m", phase1GroupRef(3)),
		phase1Resolve(map[string]*CredentialGroupConfig{"g1": g}),
		phase1Providers(map[string]string{"a": "openai", "b": "openai"}))
	if len(flat) != 2 {
		t.Fatalf("flat len = %d, want 2: %+v", len(flat), flat)
	}
	for _, r := range flat {
		if r.EffectiveWeight != 0 || r.Weight != 3 {
			t.Fatalf("ref = %+v, want legacy W_ref=3, effective 0 (never a negative effective)", r)
		}
	}
	if n := strings.Count(buf.String(), "degrading the whole group"); n != 1 {
		t.Fatalf("log = %q, want exactly ONE degrade WARN", buf.String())
	}
}

// TestValidateCredentialGroupShares_* pins the five exact strings and
// the deterministic evaluation order. Every error wraps the sentinel.
func TestValidateCredentialGroupShares_Negative(t *testing.T) {
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{"a": -1, "b": 2}))
	err := ValidateCredentialGroupShares(*g)
	if err == nil || !strings.Contains(err.Error(), `credential group share for member "a" must be >= 0, got -1`) {
		t.Fatalf("err = %v, want the exact negative-share string", err)
	}
	if !strings.Contains(err.Error(), ErrCredentialGroupSharesInvalid.Error()) {
		t.Fatalf("err = %v, want the sentinel wrapped", err)
	}
}

func TestValidateCredentialGroupShares_Ceiling(t *testing.T) {
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{"a": 1_000_000_001, "b": 2}))
	err := ValidateCredentialGroupShares(*g)
	if err == nil || !strings.Contains(err.Error(), `credential group share for member "a" must be <= 1000000000, got 1000000001`) {
		t.Fatalf("err = %v, want the exact ceiling string", err)
	}
}

func TestValidateCredentialGroupShares_Unknown(t *testing.T) {
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{"a": 60, "zz": 1, "aa": 2}))
	err := ValidateCredentialGroupShares(*g)
	// Sorted keys: "aa" must win over "zz" regardless of map iteration.
	if err == nil || !strings.Contains(err.Error(), `credential group shares reference unknown member "aa"`) {
		t.Fatalf("err = %v, want the lexicographically-first unknown member (sorted-key determinism)", err)
	}
}

func TestValidateCredentialGroupShares_Missing(t *testing.T) {
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{"a": 60}))
	err := ValidateCredentialGroupShares(*g)
	if err == nil || !strings.Contains(err.Error(), `credential group member "b" is missing a share (shares must cover exactly the current members)`) {
		t.Fatalf("err = %v, want the exact missing-share string", err)
	}
}

func TestValidateCredentialGroupShares_AllZero(t *testing.T) {
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{"a": 0, "b": 0}))
	err := ValidateCredentialGroupShares(*g)
	if err == nil || !strings.Contains(err.Error(), "credential group shares sum to zero — at least one member must have a share > 0") {
		t.Fatalf("err = %v, want the exact sum-zero string", err)
	}
}

func TestValidateCredentialGroupShares_Nil(t *testing.T) {
	g := phase1Group([]string{"a", "b"}, nil)
	if err := ValidateCredentialGroupShares(*g); err != nil {
		t.Fatalf("nil shares: err = %v, want OK (legacy)", err)
	}
}

func TestValidateCredentialGroupShares_Empty(t *testing.T) {
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{}))
	if err := ValidateCredentialGroupShares(*g); err != nil {
		t.Fatalf("empty shares: err = %v, want OK (explicitly cleared)", err)
	}
}

// TestFlattenRefNoEffectiveWeightKey pins AC-13: EffectiveWeight is
// in-memory only (json:"-") — no float ever reaches a wire.
func TestFlattenRefNoEffectiveWeightKey(t *testing.T) {
	g := phase1Group([]string{"a", "b"}, phase1Shares(map[string]int{"a": 60, "b": 40}))
	flat := FlattenModelCredentials(phase1Model("m", phase1GroupRef(50)),
		phase1Resolve(map[string]*CredentialGroupConfig{"g1": g}),
		phase1Providers(map[string]string{"a": "openai", "b": "openai"}))
	b, err := json.Marshal(flat[0])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(b), "effective_weight") || strings.Contains(string(b), "EffectiveWeight") {
		t.Fatalf("wire leak: %s", b)
	}
	if string(b) != `{"credential_id":"a","weight":50,"position":0}` {
		t.Fatalf("wire shape = %s, want the exact legacy key set", b)
	}
}
