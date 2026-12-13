package credentiallb

// Phase 1 (backend) focused correctness tests — credential-group
// internal shares, SELECTION layer: the dual-path build contract, the
// reject guards, the float pick boundaries, and the Δ1 cooldown-walk
// renormalisation. The tester owns the 200k-draw distribution proof
// and the legacy golden-stream bit-identity replay.

import (
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

func phase1Refs(refs ...models.CredentialRef) []models.CredentialRef { return refs }

func phase1Direct(id string, weight int) models.CredentialRef {
	return models.CredentialRef{CredentialID: id, Weight: weight}
}

func phase1ShareRef(id string, weight int, effective float64) models.CredentialRef {
	return models.CredentialRef{CredentialID: id, Weight: weight, EffectiveWeight: effective}
}

// TestNewWeightedSelector_FloatMode pins the float build: any ref with
// EffectiveWeight != 0 flips the selector to floatMode, prefixF is the
// cumulative EFFECTIVE basis (a direct ref counts as its Weight in the
// same float draw), and totalF is the effective total.
func TestNewWeightedSelector_FloatMode(t *testing.T) {
	refs := phase1Refs(
		phase1ShareRef("a", 50, 30),
		phase1ShareRef("b", 50, 20),
		phase1Direct("c", 50),
	)
	s := newWeightedSelector(refs)
	if s == nil {
		t.Fatal("selector = nil, want a float-mode build")
	}
	if !s.floatMode {
		t.Fatal("floatMode = false, want true (a ref carries EffectiveWeight != 0)")
	}
	if s.totalF != 100 {
		t.Fatalf("totalF = %v, want 100", s.totalF)
	}
	if len(s.prefixF) != 3 || s.prefixF[0] != 30 || s.prefixF[1] != 50 || s.prefixF[2] != 100 {
		t.Fatalf("prefixF = %v, want [30 50 100] (direct c counts as its Weight)", s.prefixF)
	}

	// Boundary picks: r below 30 → a; r in [30,50) → b; r >= 50 → c.
	if got := s.pickFloat(0); got != "a" {
		t.Fatalf("pickFloat(0) = %q, want a", got)
	}
	if got := s.pickFloat(29.999); got != "a" {
		t.Fatalf("pickFloat(29.999) = %q, want a", got)
	}
	if got := s.pickFloat(30); got != "b" {
		t.Fatalf("pickFloat(30) = %q, want b", got)
	}
	if got := s.pickFloat(99.999); got != "c" {
		t.Fatalf("pickFloat(99.999) = %q, want c", got)
	}
	// Defensive last index on the float edge: r lands exactly on the
	// final prefix (rng.Float64() * totalF can reach it) → the last id.
	if got := s.pickFloat(100); got != "c" {
		t.Fatalf("pickFloat(100) = %q, want c (defensive last index)", got)
	}
}

// TestNewWeightedSelector_IntPath pins the legacy build: no ref carries
// an EffectiveWeight ⇒ floatMode false, the int prefix/total are built
// EXACTLY as v213 built them, the float fields stay zero/nil, and the
// pick boundaries are identical.
func TestNewWeightedSelector_IntPath(t *testing.T) {
	refs := phase1Refs(phase1Direct("a", 50), phase1Direct("b", 30), phase1Direct("c", 20))
	s := newWeightedSelector(refs)
	if s == nil || s.floatMode {
		t.Fatalf("selector = %+v, want floatMode=false", s)
	}
	if s.totalWeight != 100 {
		t.Fatalf("totalWeight = %d, want 100", s.totalWeight)
	}
	if s.prefixSum[0] != 50 || s.prefixSum[1] != 80 || s.prefixSum[2] != 100 {
		t.Fatalf("prefixSum = %v, want [50 80 100]", s.prefixSum)
	}
	if s.prefixF != nil || s.totalF != 0 {
		t.Fatalf("float fields = %v/%v, want nil/0 on the int path", s.prefixF, s.totalF)
	}
	if got := s.pick(0); got != "a" {
		t.Fatalf("pick(0) = %q, want a", got)
	}
	if got := s.pick(49); got != "a" {
		t.Fatalf("pick(49) = %q, want a", got)
	}
	if got := s.pick(50); got != "b" {
		t.Fatalf("pick(50) = %q, want b", got)
	}
	if got := s.pick(99); got != "c" {
		t.Fatalf("pick(99) = %q, want c", got)
	}
}

// TestNewWeightedSelector_Reject pins the dual reject guards: the int
// path rejects any Weight <= 0 (unchanged), the float path rejects
// true invalids only — <= 0, NaN, ±Inf — and never int-truncates.
func TestNewWeightedSelector_Reject(t *testing.T) {
	cases := []struct {
		name string
		refs []models.CredentialRef
	}{
		{"int non-positive weight", phase1Refs(phase1Direct("a", 50), phase1Direct("b", 0))},
		// EffectiveWeight == 0 is NOT a zero effective — it is the
		// direct-ref marker and falls back to Weight (the mixed-model
		// case). A true float-path zero is a direct ref with Weight 0
		// beside a shares ref: effectiveOf = 0 ⇒ reject.
		{"float non-positive effective", phase1Refs(phase1ShareRef("a", 50, 30), phase1Direct("b", 0))},
		{"float negative effective", phase1Refs(phase1ShareRef("a", 50, -5))},
		{"float NaN effective", phase1Refs(phase1ShareRef("a", 50, math.NaN()))},
		{"float Inf effective", phase1Refs(phase1ShareRef("a", 50, math.Inf(1)))},
		{"empty refs", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if s := newWeightedSelector(tc.refs); s != nil {
				t.Fatalf("selector = %+v, want nil (defensive reject)", s)
			}
		})
	}
}

// TestCooldownWalkSharesRenormalise pins Δ1: with a shares group whose
// members cool, the survivors renormalise on the SAME effective basis
// as the selector — 60/30/10 with A cooling ⇒ B:C = 75:25, never
// 50:50 (the int-basis inversion the design forbids).
func TestCooldownWalkSharesRenormalise(t *testing.T) {
	refs := phase1Refs(
		phase1ShareRef("a", 50, 60),
		phase1ShareRef("b", 50, 30),
		phase1ShareRef("c", 50, 10),
	)
	st := newModelState("m-renorm", 42)
	st.credentials = append([]models.CredentialRef(nil), refs...)
	st.selector = newWeightedSelector(refs)
	if st.selector == nil || !st.selector.floatMode {
		t.Fatalf("selector = %+v, want float mode", st.selector)
	}
	// Cool member a — the walk must renormalise over {b, c} = 30/10.
	st.cooldowns["a"] = time.Now().Add(time.Hour)

	rng := rand.New(rand.NewSource(7))
	b, c := 0, 0
	for i := 0; i < 20000; i++ {
		// Consume the modelState's OWN rng via a mirror of the walk: the
		// walk is lock-internal, so drive it through pickHealthyLocked
		// with the same state (no bindings ⇒ the hot path is not taken
		// because cooldowns is non-empty).
		st.rng = rand.New(rand.NewSource(int64(i)*31 + 7))
		pick := st.pickHealthyLocked(time.Now())
		switch pick {
		case "b":
			b++
		case "c":
			c++
		case "a":
			t.Fatal("cooled member a was picked")
		default:
			t.Fatalf("pick = %q, want b or c", pick)
		}
	}
	_ = rng
	if b == 0 || c == 0 {
		t.Fatalf("b=%d c=%d — one survivor starved", b, c)
	}
	share := float64(b) / float64(b+c)
	// Expected 0.75; binomial σ at p=.75 over 20k ≈ 0.0031 → 8σ ≈ 2.4pp.
	if math.Abs(share-0.75) > 0.025 {
		t.Fatalf("b share = %.4f, want 0.75 (effective-basis renormalisation; int basis would give 0.50)", share)
	}
}

// TestPickHealthyLocked_FloatHotPathAndGuard pins the guard twin and
// the float hot path: no cooldowns + floatMode ⇒ one Float64 draw over
// totalF; totalF <= 0 ⇒ "" (same shape as the int totalWeight guard).
func TestPickHealthyLocked_FloatHotPathAndGuard(t *testing.T) {
	refs := phase1Refs(phase1ShareRef("a", 50, 60), phase1ShareRef("b", 50, 40))
	st := newModelState("m-hot", 42)
	st.credentials = append([]models.CredentialRef(nil), refs...)
	st.selector = newWeightedSelector(refs)

	counts := map[string]int{}
	for i := 0; i < 20000; i++ {
		st.rng = rand.New(rand.NewSource(int64(i)*17 + 3))
		pick := st.pickHealthyLocked(time.Now())
		counts[pick]++
	}
	share := float64(counts["a"]) / float64(counts["a"]+counts["b"])
	if math.Abs(share-0.60) > 0.02 {
		t.Fatalf("a share = %.4f, want 0.60 (float hot path honours the effective basis)", share)
	}

	// Guard twin: a degenerate float selector (totalF 0) yields "".
	st2 := newModelState("m-guard", 42)
	// A shares ref (floatMode on) plus a direct ref with Weight 0 is a
	// true zero effective on the float basis — the reject guard fires.
	badRefs := phase1Refs(phase1ShareRef("a", 50, 30), phase1Direct("x", 0))
	st2.credentials = append([]models.CredentialRef(nil), badRefs...)
	st2.selector = newWeightedSelector(badRefs)
	if st2.selector != nil {
		t.Fatal("selector built from a non-positive effective — the reject guard must have returned nil")
	}
	// A nil selector yields "" (the existing guard shape).
	st3 := newModelState("m-nil", 42)
	if got := st3.pickHealthyLocked(time.Now()); got != "" {
		t.Fatalf("pick on nil selector = %q, want \"\"", got)
	}
}
