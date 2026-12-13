package models

// credflatten.go — THE one shared flatten walk (credential-group
// internal shares, 2026-12-13; arch §2.6).
//
// Both historical "flatten twins" — the store walker
// (pkg/store/database/credential_group.go flattenCredentialRefsLocked)
// and the cache twin (pkg/modelscache/models.go
// flattenCredentialRefsCacheSide) — delegate to THIS helper. The
// twins differ ONLY in how they resolve a group and how they look a
// member's provider up (the known undecryptable-member divergence:
// the store keeps the DB-snapshot provider, the cache skips on
// !decryptOK); both differences are injected via the two closures, so
// the algorithm here is written exactly once.
//
// SEMANTICS (arch §1/§2.1, the ruling verbatim):
//
//	No shares configured  →  w_i = W_ref       group aggregate = N · W_ref   (byte-identical to v213)
//	Shares configured     →  w_i = W_ref × S_i / Σ   aggregate = W_ref   (unit semantics)
//
// The walk owns: keep-first dedup, the four fail-closed skips (missing
// group, empty group, unknown provider, provider divergence) with
// BYTE-IDENTICAL WARN strings, participant scoping (S_i > 0), Σ over
// participants, and the effective-weight assignment.
//
// PARTICIPANTS ARE PRE-SKIP / PRE-DEDUP (plan C-7, leader-accepted):
// participants/Σ are evaluated over the CONFIGURED members with
// S_i > 0 BEFORE any fail-closed skip or dedup removes a member. A
// member removed later by a skip or by dedup vanishes WITHOUT
// renormalising Σ — the group under-delivers its ref weight and the
// WARN is the signal (documented in the operator note).
//
// SAFETY CONTRACTS (plan §6 — these bite):
//
//   - NEVER emit a computed zero. Any computed effective <= 0 or
//     non-finite degrades the WHOLE group to legacy (W_ref per
//     member) + ONE WARN. A naive ">0 else Weight" would resurrect a
//     parked member at FULL W_ref — that is a defect, not a rounding
//     edge (Δ2).
//   - GROUP-LEVEL precondition, NOT a per-member rule: shares
//     non-nil AND participants ∅ (every CONFIGURED member has
//     S_i <= 0 — the all-zero or all-negative direct-SQL hole)
//     ⇒ whole-group legacy + ONE WARN. The trigger is the EMPTY
//     PARTICIPANT SET, never a sum (an all-negative covering map has
//     a non-zero Σ but zero participants and must reach the same
//     degrade).
//   - Non-cover (the map does not exactly cover the current members,
//     both directions) ⇒ whole-group legacy + ONE WARN. Availability
//     first: the group STILL SERVES, the traffic change is never
//     silent.
//   - Σ is accumulated with int64 overflow detection (AC-05h: 5e18 +
//     5e18 direct-SQL shares must degrade, never produce a negative
//     effective).
//
// All degrades are the SAME class: legacy W_ref per member + ONE WARN
// + the group still serves.

import (
	"log"
	"math"
	"strings"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/logger"
)

// shareDegrade* constants — reasons embedded in the single degrade WARN.
const (
	shareDegradeNoParticipants = "no participating member has a share > 0"
	shareDegradeNonCover       = "shares do not exactly cover the current members"
	shareDegradeBadEffective   = "a computed effective weight is <= 0 or non-finite (share sum overflow)"
)

// FlattenModelCredentials expands a model's credential refs into the
// flat, deduplicated, weighted credential list the selection layer
// consumes.
//
//	resolveGroup(groupID) → the group config, or !ok when absent.
//	memberProvider(credID) → the member's provider, or !known when the
//	                       credential must be skipped (fail closed).
//
// The group expansion in shares mode sets EffectiveWeight on each
// emitted member (Weight stays the group ref's W_ref); legacy mode
// leaves EffectiveWeight at its zero value so the selector's int
// prefix path runs byte-identically.
func FlattenModelCredentials(
	model *ModelConfig,
	resolveGroup func(groupID string) (*CredentialGroupConfig, bool),
	memberProvider func(credentialID string) (provider string, known bool),
) []CredentialRef {
	if model == nil || len(model.Credentials) == 0 {
		return nil
	}

	out := make([]CredentialRef, 0, len(model.Credentials))
	seen := make(map[string]bool, len(model.Credentials))
	appendRef := func(ref CredentialRef) {
		if ref.CredentialID == "" {
			return
		}
		if seen[ref.CredentialID] {
			return // dedup keep-first: the first occurrence wins
		}
		seen[ref.CredentialID] = true
		out = append(out, ref)
	}

	for _, ref := range model.Credentials {
		if !ref.IsGroupRef() {
			appendRef(ref) // direct ref — verbatim (EffectiveWeight stays zero)
			continue
		}

		group, ok := resolveGroup(ref.GroupID)
		if !ok || group == nil {
			log.Printf("[WARN] [credential-groups] model %s references credential group '%s' which does not exist — the group contributes no credentials (fail closed)", model.ID, ref.GroupID)
			continue
		}
		if len(group.Members) == 0 {
			// An empty group is ALLOWED (G-8: create-then-populate) and
			// contributes nothing. If this leaves the model with zero
			// refs the resolver degrades to the legacy 502 path — the
			// WARN is what makes that observable.
			log.Printf("[WARN] [credential-groups] credential group '%s' (model %s) has no members — it contributes no credentials", group.ID, model.ID)
			continue
		}

		appendGroupMembers(model, ref, group, memberProvider, appendRef)
	}

	if len(out) == 0 {
		return nil
	}
	return out
}

// appendGroupMembers expands ONE group ref into the output via
// appendRef, applying the member shares (or the legacy W_ref copy) and
// the group-level degrade contracts. All fail-closed member skips keep
// their byte-identical WARN strings.
func appendGroupMembers(
	model *ModelConfig,
	ref CredentialRef,
	group *CredentialGroupConfig,
	memberProvider func(credentialID string) (provider string, known bool),
	appendRef func(CredentialRef),
) {
	sharesMode := group.MemberShares != nil && len(*group.MemberShares) > 0
	if !sharesMode {
		emitGroupMembersLegacy(ref, group, memberProvider, appendRef)
		return
	}

	// --- shares mode -----------------------------------------------------
	shares := *group.MemberShares

	// Participants are the CONFIGURED members with S_i > 0 — computed
	// PRE-skip / PRE-dedup (C-7). A missing key reads as 0 (not a
	// participant). Σ accumulates over participants with int64
	// overflow detection (AC-05h).
	participants := make([]string, 0, len(group.Members))
	sum := int64(0)
	sumOverflow := false
	for _, member := range group.Members {
		s := shares[member]
		if s <= 0 {
			continue
		}
		participants = append(participants, member)
		s64 := int64(s)
		if s64 > 0 && sum > math.MaxInt64-s64 {
			sumOverflow = true
			break
		}
		sum += s64
	}

	// GROUP-LEVEL DEGRADE PRECONDITIONS — evaluated BEFORE any member
	// is emitted; ONE degrade class (legacy W_ref per member + ONE
	// WARN, the group still serves).
	if len(participants) == 0 {
		// (i) every CONFIGURED member has S_i <= 0 — the all-zero or
		// all-negative direct-SQL hole. The trigger is the EMPTY
		// PARTICIPANT SET, never a sum.
		degradeGroupToLegacy(model, ref, group, memberProvider, appendRef, shareDegradeNoParticipants)
		return
	}
	if !shareMapCoversMembers(group.Members, shares) {
		// (ii) non-cover (either direction of the key-set mismatch).
		degradeGroupToLegacy(model, ref, group, memberProvider, appendRef, shareDegradeNonCover)
		return
	}
	if sumOverflow {
		// (iii) unconditional contract — int64 Σ overflow must never
		// reach the arithmetic (a negative Σ would flip the effective
		// sign).
		degradeGroupToLegacy(model, ref, group, memberProvider, appendRef, shareDegradeBadEffective)
		return
	}

	sumF := float64(sum)
	for _, memberID := range group.Members {
		s := shares[memberID]
		if s <= 0 {
			// A configured share of <= 0 never emits: 0 is the legal,
			// visible PARK (the member stays configured but receives
			// no traffic); a NEGATIVE value is direct-SQL garbage that
			// degrades to the same skip. Both log at DEBUG only: this
			// walk runs PER internal request attempt and S_i = 0 is a
			// legal steady state, so a per-request WARN would flood the
			// hot path — the operator-facing WARN lives on the store
			// write seam (once per write). Either way: NEVER emitted
			// as Weight 0 and never resurrected at full W_ref.
			logger.Debugf("[DEBUG] [credential-groups] member '%s' of credential group '%s' has share %d — parked (receives no traffic)", memberID, group.ID, s)
			continue
		}
		provider, known := memberProvider(memberID)
		if !known {
			log.Printf("[WARN] [credential-groups] member '%s' of credential group '%s' has no known provider — skipped (fail closed)", memberID, group.ID)
			continue
		}
		if !strings.EqualFold(provider, group.Provider) {
			log.Printf("[WARN] [credential-groups] member '%s' of credential group '%s' has provider %q which differs from the group provider %q — skipped (fail closed)", memberID, group.ID, provider, group.Provider)
			continue
		}

		// w_i = W_ref × S_i / Σ. Weight stays W_ref; EffectiveWeight
		// carries the split. The float path never converts to int, so
		// truncation cannot occur (arch §2.1 proof).
		effective := float64(ref.Weight) * float64(s) / sumF
		if !(effective > 0) || math.IsNaN(effective) || math.IsInf(effective, 0) {
			// (iii) UNCONDITIONAL: never emit a computed zero (or a
			// negative / non-finite). Degrade the WHOLE group — a
			// per-member fallback would resurrect this member at
			// full W_ref.
			degradeGroupToLegacy(model, ref, group, memberProvider, appendRef, shareDegradeBadEffective)
			return
		}
		appendRef(CredentialRef{
			CredentialID:    memberID,
			Weight:          ref.Weight,
			Position:        ref.Position,
			EffectiveWeight: effective,
		})
	}
}

// emitGroupMembersLegacy is the LEGACY expansion: each member inherits
// the group ref's W_ref (aggregate W_ref × N). Byte-identical to the
// pre-shares walk — no float is touched anywhere on this path.
func emitGroupMembersLegacy(
	ref CredentialRef,
	group *CredentialGroupConfig,
	memberProvider func(credentialID string) (provider string, known bool),
	appendRef func(CredentialRef),
) {
	for _, memberID := range group.Members {
		provider, known := memberProvider(memberID)
		if !known {
			log.Printf("[WARN] [credential-groups] member '%s' of credential group '%s' has no known provider — skipped (fail closed)", memberID, group.ID)
			continue
		}
		if !strings.EqualFold(provider, group.Provider) {
			log.Printf("[WARN] [credential-groups] member '%s' of credential group '%s' has provider %q which differs from the group provider %q — skipped (fail closed)", memberID, group.ID, provider, group.Provider)
			continue
		}
		// Weight is inherited from the group ref (locked); Position
		// is the group ref's Position (cosmetic — the selector uses
		// Weight, the UI re-stamps Position). EffectiveWeight stays
		// zero — the selector's int prefix path runs unchanged.
		appendRef(CredentialRef{CredentialID: memberID, Weight: ref.Weight, Position: ref.Position})
	}
}

// degradeGroupToLegacy is the ONE whole-group degrade: every member
// (that survives the fail-closed skips) is emitted with the group
// ref's W_ref and a ZERO EffectiveWeight, and ONE WARN is logged. The
// group still serves — availability first; the traffic change is
// never silent.
func degradeGroupToLegacy(
	model *ModelConfig,
	ref CredentialRef,
	group *CredentialGroupConfig,
	memberProvider func(credentialID string) (provider string, known bool),
	appendRef func(CredentialRef),
	reason string,
) {
	log.Printf("[WARN] [credential-groups] credential group '%s' (model %s): internal shares invalid (%s) — degrading the whole group to the legacy ref weight", group.ID, model.ID, reason)
	emitGroupMembersLegacy(ref, group, memberProvider, appendRef)
}

// shareMapCoversMembers reports whether the share map EXACTLY covers
// the current members: every configured member has a key AND every
// key names a configured member (both directions; an unknown key is a
// non-cover, not an ignored extra).
func shareMapCoversMembers(members []string, shares map[string]int) bool {
	if len(shares) != len(members) {
		return false
	}
	seen := make(map[string]bool, len(members))
	for _, member := range members {
		if _, ok := shares[member]; !ok {
			return false
		}
		seen[member] = true
	}
	// The second loop only bites for direct-SQL duplicate members (the
	// API forbids duplicates): unique members + the length check +
	// the first loop's cover already imply the share keys ARE the members.
	for key := range shares {
		if !seen[key] {
			return false
		}
	}
	return true
}
