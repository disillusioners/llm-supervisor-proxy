package credentiallb

// Phase-3 gate leg LSELc — AC-04 (fractional safety) and plan §6 proof.
//
// §6 PROOF (comments only — the assertions below are its executable
// form): a shares group with W_ref ∈ [1,50] must satisfy
//   (a) aggregate preservation: totalF == Σ effective_i == W_ref
//       (unit semantics — a group's share of the model's weight is the
//       ref's W_ref, independent of member count);
//   (b) prefix exactness: prefixF[i] is the running Σ within 1e-9 (no
//       truncation, no renormalisation drift);
//   (c) no starvation: the smallest legal member stays strictly
//       positive. With shares {1, 1e9} and W_ref = 1 the tiny member's
//       effective is 1/1000000001 ≈ 1e-9. The float path consumes
//       r = rng.Float64()*totalF whose granularity is 2^-53 ≈ 1.1e-16,
//       i.e. ~7 orders of magnitude FINER than the tiny interval, so a
//       pick with r inside that interval MUST return the tiny member.
//       An int basis cannot represent this at all — this is the exact
//       failure class AC-04 exists to exclude.

import (
	"fmt"
	"math"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

// selcGroupOnlyRefs flattens a model whose ONLY ref is a shares group.
func selcGroupOnlyRefs(t *testing.T, members []string, shares map[string]int, wRef int) []models.CredentialRef {
	t.Helper()
	group := &models.CredentialGroupConfig{
		ID:           "grp-frac",
		Name:         "frac group",
		Provider:     "openai",
		Members:      members,
		MemberShares: &shares,
	}
	model := &models.ModelConfig{
		ID:       "frac-model",
		Name:     "frac-model",
		Enabled:  true,
		Internal: true,
		Credentials: []models.CredentialRef{
			{GroupID: "grp-frac", Weight: wRef, Position: 0},
		},
	}
	refs := models.FlattenModelCredentials(model,
		func(id string) (*models.CredentialGroupConfig, bool) {
			if id == group.ID {
				return group, true
			}
			return nil, false
		},
		func(string) (string, bool) { return "openai", true },
	)
	if len(refs) != len(members) {
		t.Fatalf("flatten returned %d refs for %d members (shares=%v W_ref=%d): %+v",
			len(refs), len(members), shares, wRef, refs)
	}
	return refs
}

func TestFractionalSafetyTotals(t *testing.T) {
	sixteen := make([]string, 16)
	sixteenShares := make(map[string]int, 16)
	for i := 0; i < 16; i++ {
		sixteen[i] = fmt.Sprintf("m%02d", i)
		sixteenShares[sixteen[i]] = i + 1 // 1..16: deliberately unequal
	}

	vectors := []struct {
		name    string
		members []string
		shares  map[string]int
	}{
		{"tiny-huge", []string{"tiny", "huge"}, map[string]int{"tiny": 1, "huge": 1000000000}},
		{"sixteen", sixteen, sixteenShares},
	}

	for _, v := range vectors {
		totalShare := 0
		for _, m := range v.members {
			totalShare += v.shares[m]
		}
		for wRef := 1; wRef <= 50; wRef++ {
			refs := selcGroupOnlyRefs(t, v.members, v.shares, wRef)
			sel := newWeightedSelector(refs)
			if sel == nil {
				t.Fatalf("%s W_ref=%d: selector nil", v.name, wRef)
			}
			if !sel.floatMode {
				t.Fatalf("%s W_ref=%d: floatMode false — a shares group must take the float path", v.name, wRef)
			}

			// (a) aggregate preservation.
			sum := 0.0
			for _, r := range refs {
				sum += effectiveOf(r)
			}
			if math.Abs(sel.totalF-float64(wRef)) > 1e-9 {
				t.Errorf("%s W_ref=%d: totalF = %.17g, want %d (Δ %.3g)", v.name, wRef, sel.totalF, wRef, sel.totalF-float64(wRef))
			}
			if math.Abs(sum-sel.totalF) > 1e-9 {
				t.Errorf("%s W_ref=%d: Σ effective = %.17g != totalF = %.17g", v.name, wRef, sum, sel.totalF)
			}

			// (b) prefix exactness within 1e-9.
			cum := 0.0
			for i, r := range refs {
				cum += float64(wRef) * float64(v.shares[r.CredentialID]) / float64(totalShare)
				if math.Abs(sel.prefixF[i]-cum) > 1e-9 {
					t.Errorf("%s W_ref=%d: prefixF[%d] = %.17g, want %.17g (Δ %.3g)", v.name, wRef, i, sel.prefixF[i], cum, sel.prefixF[i]-cum)
				}
				// (c) every effective strictly positive — never 0.
				if effectiveOf(r) <= 0 {
					t.Errorf("%s W_ref=%d: member %s carries effective %v (<= 0) — starved", v.name, wRef, r.CredentialID, effectiveOf(r))
				}
			}
		}
	}
	t.Logf("AC-04 totals/prefix: 2 vectors × W_ref 1..50 all within 1e-9")
}

func TestFractionalSafetyTinyNeverZero(t *testing.T) {
	shares := map[string]int{"tiny": 1, "huge": 1000000000}
	refs := selcGroupOnlyRefs(t, []string{"tiny", "huge"}, shares, 1)
	sel := newWeightedSelector(refs)
	if sel == nil {
		t.Fatal("selector nil")
	}

	var tinyEff float64
	for _, r := range refs {
		if r.CredentialID == "tiny" {
			tinyEff = effectiveOf(r)
		}
	}
	if tinyEff <= 0 {
		t.Fatalf("tiny effective = %v — never selectable (the exact AC-04 failure)", tinyEff)
	}
	t.Logf("tiny effective = %.17g (1/1000000001), totalF = %.17g, granularity 2^-53 = %.3g", tinyEff, sel.totalF, math.Pow(2, -53))

	// r inside the tiny interval ⇒ the FLOAT pick must return the tiny
	// member (it is the first interval: [0, tinyEff)).
	if got := sel.pickFloat(tinyEff * 0.5); got != "tiny" {
		t.Errorf("pickFloat(tinyEff/2) = %q, want \"tiny\"", got)
	}
	if got := sel.pickFloat(0); got != "tiny" {
		t.Errorf("pickFloat(0) = %q, want \"tiny\"", got)
	}
	// The terminal interval belongs to the huge member.
	if got := sel.pickFloat(sel.totalF - 1e-12); got != "huge" {
		t.Errorf("pickFloat(totalF-1e-12) = %q, want \"huge\"", got)
	}
}
