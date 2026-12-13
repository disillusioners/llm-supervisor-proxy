package credentiallb

import (
	"math"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
)

// weightedSelector implements cumulative-prefix-sum weighted random
// selection: O(k) build, O(log k) pick, zero allocation on the pick
// hot path.
//
// Ordering: the slice order of refs (== Position order, enforced by
// Phase 1 validation) defines the interval order, so equal weights
// occupy adjacent equal-width intervals and distribute evenly and
// deterministically — Position is the weight-tie breaker by
// construction (lower position wins the earlier interval).
//
// DUAL PATH (credential-group internal shares, 2026-12-13 — arch §2.1):
//
//   - floatMode == false (every ref carries EffectiveWeight == 0 —
//     the legacy / no-shares shape): the INT prefix path runs
//     BYTE-IDENTICAL to v213, including the single rng.Intn draw per
//     pick. The float fields stay nil/zero and are never touched.
//   - floatMode == true (ANY ref carries EffectiveWeight != 0 — a
//     shares-configured group member): the FLOAT prefix path runs on
//     the effective basis; no int conversion anywhere, so truncation
//     cannot occur.
//
// floatMode/totalF are BUILD-TIME fields on THIS struct — the single
// source of truth (S1). NO modelState mirror field exists anywhere: a
// mirror would go stale the moment testhooks.go rebuilds the selector
// without touching it, and an int-basis walk under a float pick is
// exactly the Δ1 divergence the design forbids.
type weightedSelector struct {
	credentialIDs []string
	prefixSum     []int // cumulative weights; prefixSum[i] = sum(weights[0..i])
	totalWeight   int

	// Float path (shares mode only):
	floatMode bool      // any ref carried EffectiveWeight != 0 at build
	prefixF   []float64 // cumulative EFFECTIVE weights (float path)
	totalF    float64   // sum of effective weights (float path)
}

// effectiveOf is the shared per-ref weight basis (arch §7): a ref in a
// shares-configured group carries its computed EffectiveWeight; a
// direct ref or a legacy group member counts as its int Weight. The
// `!= 0` predicate (plan C-3) is the safer future guard — a negative
// EffectiveWeight would take the FLOAT path and be rejected by the
// build guard below rather than silently riding the int path.
func effectiveOf(r models.CredentialRef) float64 {
	if r.EffectiveWeight != 0 {
		return r.EffectiveWeight
	}
	return float64(r.Weight)
}

// newWeightedSelector builds the prefix sums over refs.
//
// Defensive rejects (Phase 1 Validate is the primary gate; this is the
// belt-and-braces path): returns nil when refs is empty, or — on the
// INT path — when ANY weight is <= 0, or — on the FLOAT path — when
// any effective weight is <= 0, NaN or ±Inf (true invalids only; a
// legal shares effective is always > 0 — parked members are dropped
// by flatten BEFORE the selector ever sees them). Callers treat a nil
// selector as "no valid credentials" (GetOrSelect surfaces
// ErrNoCredentials).
func newWeightedSelector(refs []models.CredentialRef) *weightedSelector {
	if len(refs) == 0 {
		return nil
	}

	// Build-time floatMode (C-3: != 0, not > 0) — evaluated ONCE, never
	// scanned per pick.
	floatMode := false
	for _, r := range refs {
		if r.EffectiveWeight != 0 {
			floatMode = true
			break
		}
	}

	ids := make([]string, len(refs))
	if !floatMode {
		// INT path — byte-identical to the pre-shares build.
		prefix := make([]int, len(refs))
		total := 0
		for i, r := range refs {
			if r.Weight <= 0 {
				return nil
			}
			total += r.Weight
			prefix[i] = total
			ids[i] = r.CredentialID
		}
		return &weightedSelector{
			credentialIDs: ids,
			prefixSum:     prefix,
			totalWeight:   total,
		}
	}

	// FLOAT path — cumulative EFFECTIVE prefix; Weight fields stay
	// intact on the refs for the UI but are not relied on for picks.
	prefixF := make([]float64, len(refs))
	var totalF float64
	for i, r := range refs {
		w := effectiveOf(r)
		if w <= 0 || math.IsNaN(w) || math.IsInf(w, 0) {
			return nil
		}
		totalF += w
		prefixF[i] = totalF
		ids[i] = r.CredentialID
	}
	return &weightedSelector{
		credentialIDs: ids,
		floatMode:     true,
		prefixF:       prefixF,
		totalF:        totalF,
	}
}

// pick maps r ∈ [0, totalWeight) to the credential whose interval
// contains r: binary search for the FIRST prefix strictly greater
// than r. Callers generate r via rng.Intn(totalWeight); pick must not
// be called on a nil selector or with r outside the range.
// INT path only — never called in floatMode.
func (w *weightedSelector) pick(r int) string {
	lo, hi := 0, len(w.prefixSum)-1
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if w.prefixSum[mid] > r {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return w.credentialIDs[lo]
}

// pickFloat maps r ∈ [0, totalF) to the credential whose effective
// interval contains r — the exact mirror of pick over the float
// prefix. Callers generate r via rng.Float64() * totalF (one 53-bit
// draw; granularity 2^-53 is ~5.6e5× finer than the narrowest legal
// share interval). The binary search clamps to the LAST index on a
// float-edge overshoot — the defensive terminal.
func (w *weightedSelector) pickFloat(r float64) string {
	lo, hi := 0, len(w.prefixF)-1
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if w.prefixF[mid] > r {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return w.credentialIDs[lo]
}
