package credentiallb

// Phase-3 gate leg LSELc — AC-03d (dual-path selection): the legacy
// shape must stay on the byte-identical INT path, a shares model must
// take the FLOAT path, and the float reject guard must be the ONLY
// added rejection (int guard unchanged). S1 is pinned by a reflect
// walk: float state lives on weightedSelector ONLY — no modelState
// mirror field exists (a mirror would go stale the moment testhooks
// rebuilds the selector).

import (
	"math"
	"reflect"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

func TestSEL3DualPathLegacyInt(t *testing.T) {
	refs := []models.CredentialRef{
		{CredentialID: "cred-a", Weight: 50, Position: 0},
		{CredentialID: "cred-b", Weight: 50, Position: 1},
		{CredentialID: "cred-c", Weight: 50, Position: 2},
	}
	sel := newWeightedSelector(refs)
	if sel == nil {
		t.Fatal("legacy fixture: selector nil")
	}
	if sel.floatMode {
		t.Fatalf("legacy fixture took the FLOAT path (floatMode=true) — byte-identical int path required")
	}
	if sel.totalWeight != 150 {
		t.Errorf("totalWeight = %d, want 150", sel.totalWeight)
	}
	wantPrefix := []int{50, 100, 150}
	for i, w := range wantPrefix {
		if sel.prefixSum[i] != w {
			t.Errorf("prefixSum[%d] = %d, want %d", i, sel.prefixSum[i], w)
		}
	}
	if sel.prefixF != nil {
		t.Errorf("prefixF = %v, want nil on the int path", sel.prefixF)
	}
	if sel.totalF != 0 {
		t.Errorf("totalF = %v, want 0 on the int path", sel.totalF)
	}

	// Exact int interval boundaries.
	for r, wantID := range map[int]string{0: "cred-a", 49: "cred-a", 50: "cred-b", 99: "cred-b", 100: "cred-c", 149: "cred-c"} {
		if got := sel.pick(r); got != wantID {
			t.Errorf("pick(%d) = %q, want %q", r, got, wantID)
		}
	}

	// The hot path consumes the int selector: every pick is a live draw
	// (Intn ⇒ >= 1 draw each) and all three credentials are reachable.
	counts, src := selcDrive(t, refs, 42, 20000, nil)
	if src.draws < 20000 {
		t.Errorf("int hot path made %d rng draws for 20000 picks — fewer than one per pick", src.draws)
	}
	for _, id := range []string{"cred-a", "cred-b", "cred-c"} {
		if counts[id] == 0 {
			t.Errorf("%s never selected on the int path (counts=%v)", id, counts)
		}
	}
}

// TestSEL3NoModelStateFloatMirror — S1: exactly one source of truth.
func TestSEL3NoModelStateFloatMirror(t *testing.T) {
	typ := reflect.TypeOf(modelState{})
	selectorType := reflect.TypeOf((*weightedSelector)(nil))
	sawSelector := false
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if f.Name == "floatMode" || f.Name == "totalF" || f.Name == "prefixF" {
			t.Errorf("modelState carries float-mirror field %q — S1 violation", f.Name)
		}
		if f.Type.Kind() == reflect.Float64 ||
			(f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() == reflect.Float64) {
			t.Errorf("modelState field %q has float type %s — float state must live on weightedSelector only (S1)", f.Name, f.Type)
		}
		if f.Name == "selector" {
			sawSelector = true
			if f.Type != selectorType {
				t.Errorf("modelState.selector type = %s, want *weightedSelector", f.Type)
			}
		}
	}
	if !sawSelector {
		t.Fatal("modelState has no selector field")
	}
}

// TestSEL3MixedModelFloatMode — a mixed model (shares group + direct
// ref) is floatMode true, and the DIRECT ref is counted at its int
// Weight (30 of 40 total ⇒ 75%), not at any shares value.
func TestSEL3MixedModelFloatMode(t *testing.T) {
	refs := []models.CredentialRef{
		{CredentialID: "cred-a", Weight: 10, Position: 0, EffectiveWeight: 5},
		{CredentialID: "cred-b", Weight: 10, Position: 1, EffectiveWeight: 5},
		{CredentialID: "cred-c", Weight: 30, Position: 2},
	}
	sel := newWeightedSelector(refs)
	if sel == nil {
		t.Fatal("mixed fixture: selector nil")
	}
	if !sel.floatMode {
		t.Fatal("mixed fixture took the INT path (floatMode=false) — any EffectiveWeight != 0 must flip floatMode")
	}
	if math.Abs(sel.totalF-40.0) > 1e-9 {
		t.Errorf("totalF = %v, want 40 (5 + 5 + direct Weight 30)", sel.totalF)
	}
	wantPrefix := []float64{5, 10, 40}
	for i, w := range wantPrefix {
		if math.Abs(sel.prefixF[i]-w) > 1e-9 {
			t.Errorf("prefixF[%d] = %v, want %v", i, sel.prefixF[i], w)
		}
	}
	if sel.totalWeight != 0 || sel.prefixSum != nil {
		t.Errorf("float build must not populate the int fields (totalWeight=%d prefixSum=%v)", sel.totalWeight, sel.prefixSum)
	}

	counts, _ := selcDrive(t, refs, 42, 100000, nil)
	selcAssertShares(t, "mixed/seed=42", counts, 100000,
		map[string]float64{"cred-a": 0.125, "cred-b": 0.125, "cred-c": 0.75})
}

// TestSEL3GuardFloatOnly — the float guard rejects ONLY true
// invalids (w <= 0, NaN, ±Inf); the int guard is unchanged.
func TestSEL3GuardFloatOnly(t *testing.T) {
	floatRejects := []struct {
		name string
		w    float64
	}{
		{"negative", -1},
		{"nan", math.NaN()},
		{"pos-inf", math.Inf(1)},
		{"neg-inf", math.Inf(-1)},
	}
	for _, c := range floatRejects {
		refs := []models.CredentialRef{{CredentialID: "cred-x", Weight: 10, EffectiveWeight: c.w}}
		if sel := newWeightedSelector(refs); sel != nil {
			t.Errorf("%s effective weight %v: selector built (want nil)", c.name, c.w)
		}
	}

	// A legal fractional effective (1e-9) must BUILD — the guard is not
	// a magnitude threshold.
	if sel := newWeightedSelector([]models.CredentialRef{{CredentialID: "cred-x", Weight: 10, EffectiveWeight: 1e-9}}); sel == nil {
		t.Error("legal 1e-9 effective weight was rejected (float guard too strict)")
	}

	// INT guard unchanged: Weight <= 0 with a zero EffectiveWeight still
	// rejects; a legal positive int still builds.
	for _, w := range []int{0, -5} {
		refs := []models.CredentialRef{{CredentialID: "cred-x", Weight: w}}
		if sel := newWeightedSelector(refs); sel != nil {
			t.Errorf("int Weight %d: selector built (want nil)", w)
		}
	}
	if sel := newWeightedSelector([]models.CredentialRef{{CredentialID: "cred-x", Weight: 1}}); sel == nil {
		t.Error("legal int Weight 1 was rejected")
	}
	// EffectiveWeight == 0 falls back to Weight (effectiveOf) — a zero
	// effective on a positive weight is NOT a float-mode ref.
	if sel := newWeightedSelector([]models.CredentialRef{{CredentialID: "cred-x", Weight: 7}}); sel == nil || sel.floatMode {
		t.Error("EffectiveWeight 0 on Weight 7 must build on the INT path")
	}
}
