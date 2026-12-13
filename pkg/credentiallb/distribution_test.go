package credentiallb

// Phase-3 gate leg LSELc — plan §2 #1-#3, §7. AC-02 (two-layer
// distribution), AC-02b (mode flip), Δ1 cooldown-walk renormalisation.
// Production code is FROZEN: every fixture below reaches the selector
// through the REAL flatten helper (models.FlattenModelCredentials) and
// every pick is driven through the REAL hot path
// (modelState.pickHealthyLocked) — no test-only weight arithmetic.

import (
	"fmt"
	"math"
	"math/rand"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

// selcN is the pick count per seed (200k ⇒ 1 pp == 2k picks; the
// tolerance below is 1.0 pp, ~5 sd at the smallest p=0.20).
const selcN = 200000

// selcCountingSource counts raw rng reads. It implements ONLY
// rand.Source (not Source64) so math/rand keeps Float64 on the
// Int63 path: one Float64() == exactly one Int63() read.
type selcCountingSource struct {
	inner rand.Source
	draws int
}

func (c *selcCountingSource) Int63() int64 { c.draws++; return c.inner.Int63() }
func (c *selcCountingSource) Seed(s int64) { c.inner.Seed(s) }

// selcSharesModel: one group ref (W_ref = 50) over cred-a:60 /
// cred-b:40, plus a direct cred-c at weight 50.
//
//	shares configured  ⇒ 30 / 20 / 50 (aggregate 100)
//	MemberShares nil   ⇒ legacy 50 / 50 / 50 (aggregate 150)
func selcSharesModel() *models.ModelConfig {
	return &models.ModelConfig{
		ID:       "selc-model",
		Name:     "selc-model",
		Enabled:  true,
		Internal: true,
		Credentials: []models.CredentialRef{
			{GroupID: "grp-selc", Weight: 50, Position: 0},
			{CredentialID: "cred-c", Weight: 50, Position: 1},
		},
	}
}

// selcFlattenRefs flattens the fixture through the production seam.
func selcFlattenRefs(t *testing.T, shares *map[string]int) []models.CredentialRef {
	t.Helper()
	groups := map[string]*models.CredentialGroupConfig{
		"grp-selc": {
			ID:           "grp-selc",
			Name:         "selc group",
			Provider:     "openai",
			Members:      []string{"cred-a", "cred-b"},
			MemberShares: shares,
		},
	}
	refs := models.FlattenModelCredentials(selcSharesModel(),
		func(id string) (*models.CredentialGroupConfig, bool) { g, ok := groups[id]; return g, ok },
		func(string) (string, bool) { return "openai", true },
	)
	if len(refs) != 3 {
		t.Fatalf("flatten returned %d refs, want 3: %+v", len(refs), refs)
	}
	return refs
}

// selcDrive builds a real modelState around the real selector and
// calls pickHealthyLocked n times (the production hot path, write-lock
// held because the per-model RNG is consumed).
func selcDrive(t *testing.T, refs []models.CredentialRef, seed int64, n int, cooldown map[string]time.Time) (map[string]int, *selcCountingSource) {
	t.Helper()
	sel := newWeightedSelector(refs)
	if sel == nil {
		t.Fatalf("newWeightedSelector returned nil for %+v", refs)
	}
	src := &selcCountingSource{inner: rand.NewSource(seed)}
	st := &modelState{
		credentials: refs,
		selector:    sel,
		bindings:    make(map[string]*binding),
		cooldowns:   cooldown,
		rng:         rand.New(src),
	}
	if st.cooldowns == nil {
		st.cooldowns = make(map[string]time.Time)
	}
	now := time.Now()
	counts := make(map[string]int, len(refs))
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := 0; i < n; i++ {
		got := st.pickHealthyLocked(now)
		if got == "" {
			t.Fatalf("pickHealthyLocked returned empty at iteration %d", i)
		}
		counts[got]++
	}
	return counts, src
}

// selcAssertShares logs and asserts each observed share within 1.0 pp.
func selcAssertShares(t *testing.T, label string, counts map[string]int, n int, want map[string]float64) {
	t.Helper()
	for id, w := range want {
		got := float64(counts[id]) / float64(n)
		devPP := math.Abs(got-w) * 100
		t.Logf("%s: %s = %.4f (want %.4f, dev %.3f pp, n=%d)", label, id, got, w, devPP, n)
		if devPP > 1.0 {
			t.Errorf("%s: %s observed %.4f, deviates %.3f pp from %.4f (> 1.0 pp)", label, id, got, devPP, w)
		}
	}
}

// TestTwoLayerDistribution — AC-02: W_ref=50 over 60/40 plus a direct
// 50 must land at 30/20/50 on TWO independent seeds, with exactly one
// rng draw per float pick.
func TestTwoLayerDistribution(t *testing.T) {
	shares := map[string]int{"cred-a": 60, "cred-b": 40}
	refs := selcFlattenRefs(t, &shares)

	sel := newWeightedSelector(refs)
	if sel == nil || !sel.floatMode {
		t.Fatalf("shares fixture must build a float selector (nil=%v)", sel == nil)
	}
	if math.Abs(sel.totalF-100.0) > 1e-9 {
		t.Errorf("totalF = %v, want 100 (W_ref 50 + direct 50)", sel.totalF)
	}

	want := map[string]float64{"cred-a": 0.30, "cred-b": 0.20, "cred-c": 0.50}
	for _, seed := range []int64{42, 1337} {
		counts, src := selcDrive(t, refs, seed, selcN, nil)
		selcAssertShares(t, fmt.Sprintf("shares/seed=%d", seed), counts, selcN, want)
		if src.draws != selcN {
			t.Errorf("seed %d: rng draws = %d, want exactly %d (one Float64 per pick)", seed, src.draws, selcN)
		}
	}
}

// TestModeFlipReversal — AC-02b: identical fixture, MemberShares
// cleared (nil ⇒ legacy W_ref per member, the `{}`→NULL handler seam
// is proven by the live leg) must flip floatMode false and re-flatten
// to 50/50/50 ⇒ .333/.333/.333 at the SAME seed.
func TestModeFlipReversal(t *testing.T) {
	shares := map[string]int{"cred-a": 60, "cred-b": 40}

	sharesRefs := selcFlattenRefs(t, &shares)
	sharesSel := newWeightedSelector(sharesRefs)
	if sharesSel == nil || !sharesSel.floatMode {
		t.Fatalf("shares side: floatMode = %v, want true", sharesSel != nil && sharesSel.floatMode)
	}
	t.Logf("shares phase: floatMode=%v totalF=%.4f", sharesSel.floatMode, sharesSel.totalF)
	counts, _ := selcDrive(t, sharesRefs, 42, selcN, nil)
	selcAssertShares(t, "shares/seed=42", counts, selcN,
		map[string]float64{"cred-a": 0.30, "cred-b": 0.20, "cred-c": 0.50})

	legacyRefs := selcFlattenRefs(t, nil)
	legacySel := newWeightedSelector(legacyRefs)
	if legacySel == nil {
		t.Fatal("legacy side: selector nil")
	}
	if legacySel.floatMode {
		t.Fatalf("legacy side: floatMode = true, want false (cleared shares must take the int path)")
	}
	t.Logf("cleared phase: floatMode=%v totalWeight=%d", legacySel.floatMode, legacySel.totalWeight)
	if legacySel.totalWeight != 150 {
		t.Errorf("legacy totalWeight = %d, want 150 (50+50+50)", legacySel.totalWeight)
	}
	counts2, _ := selcDrive(t, legacyRefs, 42, selcN, nil)
	selcAssertShares(t, "cleared/seed=42", counts2, selcN,
		map[string]float64{"cred-a": 1.0 / 3.0, "cred-b": 1.0 / 3.0, "cred-c": 1.0 / 3.0})
}

// TestSEL3_CooldownWalkRenormalise — Δ1: the cooldown walk is a SECOND
// weight-consumption site and must run on the SAME effective basis.
// a=30 cooling, b=20, c=50 ⇒ b = 20/70 = 28.57%, c = 50/70 = 71.43%.
// INT-BASIS COUNTERFACTUAL (excluded by Δ1): a walk over the legacy
// int Weight fields (both 50) would give b = 50% during failover and
// the sticky layer would re-bind conversations onto the mis-weighted
// credential for up to 30 min. The assertion below rejects that.
func TestSEL3_CooldownWalkRenormalise(t *testing.T) {
	shares := map[string]int{"cred-a": 60, "cred-b": 40}
	refs := selcFlattenRefs(t, &shares)
	cool := map[string]time.Time{"cred-a": time.Now().Add(time.Hour)}

	counts, _ := selcDrive(t, refs, 42, selcN, cool)
	if counts["cred-a"] != 0 {
		t.Errorf("cooling cred-a was selected %d times, want 0", counts["cred-a"])
	}
	bShare := float64(counts["cred-b"]) / float64(selcN)
	t.Logf("cooldown walk: cred-b = %.4f (want %.4f) cred-c = %.4f (want %.4f)",
		bShare, 20.0/70.0, float64(counts["cred-c"])/float64(selcN), 50.0/70.0)
	if math.Abs(bShare-0.50) < 0.05 {
		t.Errorf("cred-b = %.4f: int-basis regression (b would be 50%%) — the walk is not on the effective basis", bShare)
	}
	selcAssertShares(t, "cooldown/seed=42", counts, selcN,
		map[string]float64{"cred-b": 20.0 / 70.0, "cred-c": 50.0 / 70.0})
}
