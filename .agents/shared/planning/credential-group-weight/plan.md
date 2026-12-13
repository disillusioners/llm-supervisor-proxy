# Implementation Plan — Credential-Group Internal Shares

**Feature:** `credential-group-weight` (credential-group internal shares)
**Scope tier:** BIG — full stack: domain + store + migration 037 + cache twin + selection dual-path + admin API + FE editors + test pack + operator docs.
**Base / branch / worktree:** base `58fbbcba` (= origin/latest), HEAD `d85b283` (docs-only commit "credential-group internal shares — architecture + implementation plan", 2026-12-13 14:11:59Z; legacy anchors verified at `3a71ae3`, re-verified drift-free at `d85b283` — §3) · `feature/credential-group-weight` · `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight`
**Authority order (never silently override):**
1. Emperor's commission (fixed decisions, acceptance list, phasing, constraints) — scope + acceptance authority.
2. `.agents/shared/planning/credential-group-weight/architecture-recommendation.md` (373 lines, amended, implementation-ready) — design authority (RULING, §2 decisions, §3 file list, §4 test spec, §5 FE detail, §6 operator note, §7 risks).
3. Verified research reports in Task Context, keys `research_backend` (A1–A10) and `research_frontend` (B1–B10) — drift-corrected anchors verified at `3a71ae3`, re-verified drift-free at `d85b283` (`git diff --name-only 3a71ae3..d85b283` over pkg/, cmd/, go.mod, go.sum, Makefile = ONLY `pkg/providers/responses.go` + `pkg/providers/responses_request_test.go`).
**Date:** 2026-12-13 · **Status:** DRAFT — for leader review
**Writer roles:** Phase 1 = one Go writer; Phase 2 = one FE writer (parallel, disjoint files); Phase 3 = tester; Phase 4 = docs. Files are disjoint per writer.
**Live/posture note:** `origin/latest` = `58fbbcba` (4 commits past the original branch point `3a71ae3`: `94b6ace`, `dae4b0a`, `11e794f`, `58fbbcb`; diffstat touches ONLY `pkg/providers/responses.go` + `responses_request_test.go` — the forbidden lane); `origin/master` = `e7ec4ce`; worktree HEAD = `d85b283` (docs-only on top of `58fbbcba`, merge-base(HEAD, origin/latest) = `58fbbcba`; tree clean; plan + architecture doc tracked). Pre-landing merge-forward is mandatory (§10) — `latest` may move again before landing. Rollback anchor = the image actually live at ship time — re-verify; v213 may no longer be live.

---

## 1. Objective

Operators can split a credential group's traffic internally by integer shares, while a group with no configured shares remains byte-identical to v213 in storage, selection and RNG stream. The feature is complete when a 2-member group at 60/40 under a group ref of weight 50 beside a direct credential of weight 50 yields 30% / 20% / 50% over seeded draws, and a legacy group produces the exact v213 pick sequence.

### The ruled feature, verbatim (architecture doc §RULING :17-19)

> A credential group can be split internally: a group of two credentials set 60/40 sends 60% of that group's traffic to the first and 40% to the second — and the group as a whole still counts as exactly its model weight, not its weight multiplied by the number of members. If you never set an internal split, the group behaves exactly as it does today.

### Formula (architecture doc :23-30)

```
W_ref = model-level group-ref weight (int, unchanged, >= 1)
S_i   = member i share (int, 0 <= S_i <= 1e9); P = participants (S_i > 0); Σ = Σ_{i∈P} S_i

No shares configured  →  w_i = W_ref                     group aggregate = N · W_ref   ← byte-identical to v213
Shares configured     →  w_i = W_ref × S_i / Σ           group aggregate = W_ref       ← unit semantics
```

Two layers, exactly as ruled: the group ref is ONE weighted entry at the model layer (ref 50 vs direct 50 ⇒ 50/50), then split inside the group (60/40 ⇒ 30/20/50). Q2 is moot — no implicit `1/N`, shares are explicit integers. Never reintroduce `1/N`.

**Dormant-by-default guarantee:** `member_shares_json IS NULL` ⇒ `MemberShares == nil` ⇒ no `EffectiveWeight` on any ref ⇒ `floatMode == false` ⇒ the int prefix path and the int cooldown walk run byte-untouched, including the single `rng.Intn(totalWeight)` draw per pick (`selector.go:28-65`, `binding.go:117-149`). No config, no UI payload key, no migration backfill, no stream change for any existing group.

---

## 2. Fixed decisions checklist (do not reopen)

| # | Fixed decision | Design authority | Implementation consequence |
|---|---|---|---|
| 1 | In-memory `EffectiveWeight float64 json:"-"` + DUAL-PATH selector; int prefix path bit-identical when no ref carries it; build-time `floatMode`, not a per-pick scan | arch §2.1 :63-83; commission | `config.go:446-451` field added; `selector.go:16-65` builds `floatMode` once in `newWeightedSelector`; no per-pick scan; `floatMode` carried ONLY on the selector struct — one source of truth (§7); `Weight` stays `int`; no wire key (`json:"-"`) |
| 2 | Cooldown walk is a SECOND weight consumer, dual-pathed | arch §2.1 Δ1 :79; commission | `binding.go:126-148` renormalises on the same effective basis; otherwise shares revert to 50/50 during failover and sticky re-binds distort for 30 min |
| 3 | Flatten never emits a computed zero — GROUP-LEVEL precondition, NOT a per-member rule | arch §2.1 Δ2 :80; commission | Shares non-nil AND (Σ over participants == 0, i.e. participants ∅) ⇒ WHOLE group degrades to legacy `W_ref` per member + ONE `[WARN]` — the same path as non-cover and as malformed JSON; never `if >0 else Weight` (that resurrects a parked member at full `W_ref`). The per-member `<= 0`/non-finite check survives only as a defensive invariant. API all-zero is 400; direct-SQL/restore input degrades to legacy with a WARN — a traffic change must never be silent |
| 4 | Shares: int `0..1e9`; `0` = legal park (skip + WARN, never `Weight 0`); normalise by Σ; EXACT COVER all-or-nothing; all-zero 400 from the API; read-time non-cover / all-zero / malformed JSON degrade to legacy + WARN (availability first — never silent, never drop the group) | arch §2.2 :87-108 | Sibling validator with five exact strings; `ErrCredentialGroupSharesInvalid` → 400 via `credentialGroupStatus`; helper skips `S_i=0` and degrades non-cover / Σ==0 / malformed at read time |
| 5 | Storage: ADDITIVE nullable `member_shares_json TEXT`; NOT object-array in `members_json`; migration 037 both dialects + registry append at `migrate.go:122`; NO down-runner → image-only rollback | arch §2.3 :110-159; commission | Old binary's `parseCredentialGroupMembersJSON` (`credential_group.go:79-91`) unmarshals `[]string`; an object array would make the group read EMPTY during the mixed-version window. Down SQL is documentation-only. |
| 6 | API: `*map[string]int`, read-modify-write on create AND update; omitted/null = preserve, `{}` = clear, populated = replace; PUT echoes the re-read stored row | arch §2.4 :161-200; commission | `server.go:127-134` request pointer; `server.go:3598-3622` re-read + `newCredentialGroupDTO(stored)`; POST re-read too; preserve performed IN-STORE inside the existing locked span (§5, C-6) |
| 7 | ONE shared helper `pkg/models.FlattenModelCredentials` used by BOTH flatten twins | arch §2.6 :217-235; commission | Ship the helper (not parity-tests-only); store walker `:589-648` and cache twin `models.go:1568-1623` delegate; undecryptable-member divergence pinned in parity test |
| 8 | Leave the pre-existing `n==1` cooldown bypass alone (`engine.go:248-253`); document in FE help; NOT in scope | arch §7.8 :353; commission | No edit to the fast path; FE help says weights/shares matter only at ≥2 resolved credentials |
| 9 | Two contracts stay distinct: `credentials[].weight int >= 1` vs `member_shares int 0..1e9`; sibling validators, never shared components/aliases; only bridge is flatten | arch §2.5 :202-215; commission | `ValidateCredentialRefs` untouched; sibling `ValidateCredentialGroupShares`; FE share input never reuses the weight input; names never aliased |

---

## 3. Verified anchors — writers' contract (verified at `3a71ae3`, re-verified drift-free at `d85b283`; base `58fbbcba` — `git diff --name-only 3a71ae3..d85b283` over pkg/, cmd/, go.mod, go.sum, Makefile = `pkg/providers/responses.go` + `pkg/providers/responses_request_test.go` only)

Spot-checks performed this session by full file read in the worktree (bash with literal paths, workdir = worktree); drift-corrected values from the two research reports are used where they differ from prose.

| File | Construct | Verified line range | Note |
|---|---|---|---|
| `pkg/models/config.go` | `CredentialRef` {CredentialID, GroupID, Weight int, Position}; doc comment; `IsGroupRef` | `:437-445`, `:446-451`, `:457-459` | Add `EffectiveWeight float64 json:"-"` after `Position`; `Weight` stays `int` |
| `pkg/models/credential_group.go` | `MaxCredentialGroupMembers=16`; `CredentialGroupConfig`; sentinels; `ValidateCredentialGroup`; `ValidateCredentialRefs` weight gate | `:8-10`, `:14-21`, `:24-32`, `:37-83`, `:88-169` (R-2 `:129-134`) | Add `MemberShares` field + new sentinel + SIBLING validator after `:169` |
| `pkg/models/credflatten.go` | **NEW** shared flatten helper | new file | Pure walk; both twins delegate |
| `pkg/store/database/credential_group.go` | `credentialGroupRow`; parse/marshal; SELECT-all + Scan; SELECT-one (SQLite/PG) + Scan; DTO maps | `:63-73` (struct `:66-73`), `:79-91`, `:96-105`, `:115`/`:125`/`:132`, `:148`/`:150`/`:153`/`:163` | 3 SELECT literals, 2 Scan sites (6→7 args); add `COALESCE(member_shares_json,'')` for nullable column |
| 〃 | INSERT / UPDATE (literal + exec) | `:260-268` (`:262`/`:264`/`:266`), `:286-326` (`:307`/`:309`/`:311`) | Both dialects; full-row replace today |
| 〃 | Flatten wrapper / walker / weight copy | `:580-585`, `:589-648`, `:640` | Walker body moves to helper; keep WARN strings byte-identical |
| 〃 | `credentialGroupSnapshotsEqual`; changed/apply chain | `:881-906`, `:865-869`, `:837-859` (best-effort `updated_at` guard `:848-854`) | Add shares comparison; `updated_at` is second-granular on SQLite — never rely on it alone |
| 〃 | Rebuild / fan-out | `:680-720` (reads OUTSIDE `m.mu` `:684-707`, write span `:711-712`), `:922-937` (`scanModels` `:923`, filter `:930`, flatten `:933`, `OnModelChanged` `:934`) | Inherited hazard: unbounded scan under `m.mu`; do not widen |
| `pkg/store/database/migrate.go` | Registry ordered slice, last entry `{"036", ...}` | `:108-122` (036 at `:122`) | Append 037 immediately after; unappended SQL is silently inert |
| `pkg/store/database/migrations/{postgres,sqlite}/036_add_api_type.up.sql` | Style template: PG `IF NOT EXISTS` + idempotency paragraph; SQLite plain `ADD COLUMN` + grammar paragraph | full files read | 037 copies the comment discipline; nullable, no default, no backfill |
| `pkg/modelscache/models.go` | `flattenCredentialRefsCacheSide` / weight copy / undecryptable skip | `:1568-1623` (copy `:1616`, decrypt gate `:1601-1611`) | Delegate to helper; divergence absorbed in the `memberProvider` closure |
| `pkg/modelscache/copy.go` | `deepCopyCredentialGroupConfig` / `deepCopyCredentialGroupConfigs` | `:115-123`, `:125+` | Deep-copy the shares map (a shared map = race + stale cache) |
| `pkg/credentiallb/selector.go` | struct, `newWeightedSelector` guard, `pick` | `:16-21`, `:28-47` (nil on `Weight<=0` `:36-38`), `:54-65` | Add `floatMode` + float prefix; int path untouched |
| `pkg/credentiallb/binding.go` | `pickHealthyLocked`: guard, hot path, cooldown walk | `:117-149` (guard `:118-120`, hot `Intn` `:123`, walk `:126-148`) | Float twin of guard + BOTH pick sites |
| `pkg/credentiallb/engine.go` | `n==1` bypass; `OnModelChanged` (func + doc comment + binding-preserve filter); `applyRefsLocked`; constructor call | `:244-253`, `:365-394` (doc comment `:349-355`, filter `:383-393`), `:421-426` (func `:423`, selector `:425`), `:425` | Bypass untouched; `floatMode` lives ONLY on the selector struct — NO modelState mirror field (S1); constructor signature unchanged, both call sites audited |
| `pkg/credentiallb/testhooks.go` | Rebuild selector in test hook | `:208` | Lockstep with `engine.go:425`; needs NO change beyond the audit (`floatMode` rides the selector) |
| `pkg/ui/server.go` | `CredentialGroup` DTO; `credentialGroupRequest`; `Credential` DTO; weight validator mirror; status mapper; DTO builder; payload validator; POST/PUT; PUT echo | `:115-121`, `:127-134`, `:93-99`, `:887-894`, `:3357-3377`, `:3420-3436`, `:3450`, `:3504-3539` (body `:3505-3535`), `:3598-3622` (:3622 echo) | DTO `map[string]int` omitempty; request pointer; RMW + re-read echo |
| `pkg/ui/server.go` | Route registrations (for acceptance curl recipes) | `:227-230` models, `:261-262` credentials, `:269-270` credential-groups | Local instance is unauthenticated (in-binary OAuth2 dormant) |
| FE `src/types.ts` | `CredentialGroup`; `CredentialGroupMember` | `:37-49`, `:54-58` | Add `member_shares?: Record<string, number> | null` |
| FE `CredentialGroupForm.tsx` | props; state; payload; picker mount | `:25-30`, `:43-47`, `:94-99`, `:156-161` | State keyed by credential id, never index-parallel |
| FE `CredentialGroupMemberPicker.tsx` | props; `handleRemove`; reorder; button JSX; share-input insertion point | `:18-26`, `:68-70`, `:100-122`, `:139-151`, after `:122` | Share-key drop in remove AND select-change handlers |
| FE `MultiCredentialEditor.tsx` | props (`availableGroups`); select; weight input (NO testid); overlap hint | `:6/:22/:27`, `:175-183`, `:222-235`, `:256-288` | Add weight testid; distribution readout after weight div |
| FE `GroupMemberEditor.tsx` | weight-input precedent (aria-label + testid) | `:152-160` | Precedent only — do NOT reuse component for shares |
| FE pinned tests | H5 exact key set; C8 exact payload; B3/B4 exact payloads | `hooks/__tests__/useApiCredentialGroups.test.ts:212-223` (assert `:221`), `components/config/__tests__/CredentialGroupForm.test.tsx:197-226` (assert `:220-225`), `components/config/__tests__/CredentialGroupsTab.test.tsx:126-155`/`:157-181` (asserts `:149-154`/`:175-180`) | Keep VERBATIM; add siblings; never `objectContaining` |
| FE `src/utils/__tests__/tsc-baseline.test.ts` | in-test `npx --no-install tsc --noEmit` verifier | full header read | Baseline 18 errors / 9 files at this base (re-measure Phase 0) |
| FE test files | Count at base | `find pkg/ui/frontend/src -name '*.test.ts*' | wc -l` = **60** | Re-measure in Phase 0 |

---

## 4. Conflicts and resolutions (recorded, not silently resolved)

| # | Conflict | Ruling applied |
|---|---|---|
| C-1 | Commission: FE type `member_shares?: Record<string, number> | null`; arch §3 :267: `Record<string, number>` "(optional, not `| null`)". | Commission wins (authority #1). Use the union. Runtime contract is unchanged: server NEVER emits `null` (DTO `omitempty` plain map), FE treats `null` exactly as absent (legacy), and the submit rule still omits the key when empty. The union only widens tolerated input. |
| C-2 | Commission: `MemberShares *map[string]int` on the DOMAIN config + nil-vs-empty distinction; arch §3 :245: `MemberShares map[string]int`. | Commission wins. Domain + request use the pointer (nil = legacy/unset; non-nil empty = explicit clear; non-nil populated = shares mode). Wire DTO stays a plain `map[string]int json:"member_shares,omitempty"` (arch §2.4, uncontested) — nil and empty both omit the key. Storage collapses nil and empty to SQL NULL; the distinction is an API-layer contract only. |
| C-3 | Commission: `floatMode` set when any ref carries `EffectiveWeight != 0`; arch §2.1 :73: `> 0`. | Use `!= 0`. Flatten guarantees `EffectiveWeight` is exactly 0 (legacy) or `> 0` (share arithmetic); Δ2 never emits `<= 0` from a shares group, so the predicates coincide. `!= 0` is the safer future guard (reject a negative rather than silently taking the int path). |
| C-4 | Commission: "all 4 SELECT literals + Scans 6→7 args"; verified: 3 SELECT literals (`:115`, `:148`, `:150`) and 2 Scan sites (`:125`, `:153`). | Cover EVERY verified site; the numeric discrepancy is informational, not a missed site. The two model SELECT families are untouched. |
| C-5 | Commission says PUT re-read echo; arch §2.4 :200 says apply the same re-read echo on POST. | Both: POST and PUT echo `newCredentialGroupDTO(re-read row, usedBy)`. POST today builds the DTO from the request-built struct (`server.go:3536-3539`) — change it too. |
| C-6 | Arch §2.4 :193-200 outlines the RMW merge at the PUT HANDLER (`stored := GetCredentialGroup(id)` → copy `stored.MemberShares` into the merged group); atomicity analysis shows the store ALREADY holds `m.mu` (`credential_group.go:291`) and reads the row under that lock (`:296`, today discarded into `_`). | Preserve moves INTO `UpdateCredentialGroup`: same contract (nil preserves — arch doc :180/:191), ZERO added lock span, no read-outside-lock TOCTOU window. Handler keeps build → Update → re-read → echo. Disclosed here because it amends the doc's §2.4 FLOW, not its contract. |

---

## 5. Coupling / dependency map (what changes together)

| Coupling | Sites | Invariant to hold |
|---|---|---|
| **8 `CredentialRef.Weight` consumers** | validator `pkg/models/credential_group.go:129-134`; UI mirror `pkg/ui/server.go:887-894`; store flatten copy `credential_group.go:640`; cache twin copy `models.go:1616`; selector build `selector.go:36-40`; cooldown walk `binding.go:131`/`:142`; legacy domain gate `pkg/models/config.go:1218-1219` (`ref.Weight <= 0` → `weight must be > 0` in `ModelsConfig.Validate`); store-level twin `pkg/store/database/store.go:2048-2049` (same gate) | All EIGHT stay `int` and stay distinct from `member_shares`. No other package reads/accumulates `CredentialRef.Weight` (`pkg/proxy` reads CredentialID/count only, `race_executor.go:84-96`; `grouplb`/`imggen`/`decision` use the separate `GroupMember.Weight float64` lane). |
| **BOTH flatten twins → ONE helper** | `pkg/models/credflatten.go` (NEW); store walker `:589-648`; cache twin `:1568-1623` | Same dedup/skip/participant/Σ/degrade algorithm. GROUP-LEVEL degrade preconditions evaluated BEFORE per-member emission, ONE degrade class (legacy `W_ref` per member + ONE WARN, group still serves): non-cover; participants ∅ / Σ == 0 (the all-zero direct-SQL hole); malformed JSON handled at the parse seam (Phase 1 item 4). Per-member `<= 0`/non-finite stays as a defensive invariant only. Undecryptable-member divergence (store keeps DB-snapshot provider, cache skips on `!decryptOK`, `:1601-1611`) injected via the `memberProvider` closure and PINNED in the parity test. O2 (document, do NOT change): pre-existing dedup wins — a DEDUPED member does NOT renormalise Σ, so a shares group realising a duplicate lands BELOW `W_ref`; keep that behaviour. |
| **60 s reconcile chain** | `RebuildCredentialGroupsFromDB :680-720` → snapshot → `credentialGroupSnapshotChanged :865-869` → `credentialGroupSnapshotsEqual :881-906` → `applyCredentialGroupSnapshot :837-859` | Without shares in `snapshotsEqual`, the reconcile early-returns and silently reverts operator shares within 60 s. `updated_at` is second-granular on SQLite — compare the map structurally. nil and empty compare EQUAL (both legacy) to avoid a rewrite loop on NULL-vs-`{}`. |
| **modelscache mirror chain** | `models.go:1568-1623`; `copy.go:115-123` | `deepCopyCredentialGroupConfig` must clone the shares map; two caches aliasing one map = race + stale cache. |
| **Write fan-out (hot reload)** | `UpdateCredentialGroup :286-326` → `applyCredentialGroupToCache :376-390` → `fanOutCredentialGroupLocked :922-937` (`scanModels :923` → filter `:930` → flatten `:933` → `OnModelChanged :934`) → `applyRefsLocked engine.go:421-426` → `newWeightedSelector :425`; async belt-and-braces `:935` → `store.go:906-932` → `OnModelChanged :930` | No restart for a share change. `OnModelChanged` preserves bindings for surviving ids (`engine.go:365-394`, filter `:383-393`) but MUST drop bindings to ids no longer emitted — a share-0 member is dropped at flatten, so its bindings must be dropped by the existing filter (verify, do not add a new mechanism). Bound conversations keep their pin until expiry (30 m absolute), cooling or removal; unbound see the new split immediately. |
| **Selector constructor lockstep** | `engine.go:425` (inside `applyRefsLocked :421-426`), `testhooks.go:208` | Signature unchanged; `floatMode` derived inside `newWeightedSelector` and carried ONLY on the selector struct — consumers read `st.selector.floatMode`/`totalF`; NO modelState floatMode mirror (S1: a duplicate goes stale the moment `testhooks.go:208` rebuilds the selector → int-basis walk under a float pick = the exact Δ1 divergence). Both sites audited in review. |
| **UI RMW placement** | Store `UpdateCredentialGroup` (`credential_group.go:286-326`): `m.mu.Lock()` `:291`, existence read `:296` (today DISCARDED into `_`), validate `:301`, UPDATE `:307-311`, re-read `:319`; handler `server.go:3598-3622` | CHOSEN (revised): nil-preserve is performed INSIDE the store's existing locked span — capture the `:296` row and, when `g.MemberShares == nil`, set `g.MemberShares = existing.MemberShares` BEFORE validation `:301`; validate the MERGED struct. Cost is ZERO added lock span (the `:296` read already runs under `:291`). The handler-level alternative has a read-outside-lock TOCTOU — not acceptable when the atomic form is free. Handler = build from the request (nil stays nil) → `UpdateCredentialGroup` (404 via `:296`) → re-read → echo. |
| **DTO / echo** | `newCredentialGroupDTO :3420-3436`, PUT `:3622`, POST `:3536-3539` | Echo the re-read stored row; legacy submissions produce exactly `{id,name,provider,members,used_by}` with NO `member_shares` key. |
| **Quota/binding knobs** | `cmd/main.go:180-191` | Untouched: only quota cooldown and binding TTLs are boot-captured; shares ride the hot fan-out. |

---

## 6. COMPUTED-ZERO DEFECT callout (Δ2 — non-negotiable)

**Concrete failure scenario:** `W_ref = 1`, shares `{a:0, b:100}`. A naive `if EffectiveWeight > 0 { use it } else { use Weight }` gives `a = 1` (resurrected at FULL `W_ref`) and `b = 1` — i.e. **50/50**, the exact inversion of the operator's intent to park `a`. That is a defect, not a rounding edge case.

**Correct arithmetic:** participants `P = {b}` (`S_a = 0` skipped at flatten with `[WARN]`, never emitted as `Weight 0`); `Σ = 100`; `w_b = 1 × 100/100 = 1`; `a` absent from the flattened list entirely. In the general case `w_i = W_ref × S_i / Σ` with `S_i ≥ 1`, `Σ ≤ 16 × 1e9 = 1.6e10` ⇒ minimum ratio `6.25e-11`, minimum effective `≥ 6.25e-11` — ~200 orders of magnitude above float64's smallest normal (~2.2e-308) and ~313 orders above the smallest subnormal (`~4.94e-324`). Exact zero requires `W_ref × S_i / Σ < 4.94e-324`, impossible for `W_ref ≥ 1`, `S_i ≥ 1`. Float64 relative error `≤ 2^-53 ≈ 1.1e-16` — far below any acceptance band. **The float path never converts to int, so truncation cannot occur.** A member reaches effective 0 only by `S_i = 0` (operator park). ∎ (arch §2.1 :75-83)

**The all-zero hole (why per-member filtering alone is INSUFFICIENT):** with a non-nil map that exactly covers all members and sums to 0 — reachable only via direct SQL (R-1 repair, restore-adjacent edits), never via the API (400) — EVERY member is filtered as parked BEFORE any effective is computed ⇒ participants ∅, Σ = 0, the group contributes ZERO refs, and a model whose only ref is that group gets `ErrNoCredentials`/502. Malformed `member_shares_json` is the same defect class (parse-to-nil would SILENTLY revert the group to legacy). A traffic change must never be silent on this substrate. FIX: the helper evaluates a GROUP-LEVEL precondition FIRST — shares non-nil AND participants ∅ (equivalently Σ == 0) ⇒ whole-group legacy `W_ref` per member + ONE `[WARN]`; malformed JSON degrades at the parse seam (nil + one WARN — Phase 1 item 4). Both malformed and all-zero are the SAME degrade class as non-cover: legacy + WARN + the group STILL SERVES.

**Selector guard change:** `newWeightedSelector` returns nil when ANY `Weight <= 0` (`selector.go:36-38`). Int path: UNCHANGED. Float path: reject only true invalids — `w := effectiveOf(ref)` (EffectiveWeight when non-zero, else `float64(Weight)` for direct refs); reject `w <= 0`, NaN or Inf; never int-truncate. Parked members are dropped BEFORE the selector by flatten; a direct ref with `Weight <= 0` is impossible post-validation but the defensive guard stays in both paths.

---

## 7. Dual-path selection spec (implementation contract)

**Effective basis (per ref, shared by selector and cooldown walk):**
```
effectiveOf(ref) = ref.EffectiveWeight  if ref.EffectiveWeight != 0   // member of a shares-configured group
                 = float64(ref.Weight)  otherwise                     // direct ref, or legacy group member
```
This is load-bearing: a model with a shares-configured group AND a direct credential sets `floatMode = true` from the group refs, while the direct ref must still count as its `Weight` in the same float draw.

**Build once (no per-pick scan):** `newWeightedSelector(refs)` computes `floatMode = any(r.EffectiveWeight != 0)`; `floatMode`/`totalF` are fields ON THE SELECTOR — the single source of truth (S1: no modelState mirror field; `pickHealthyLocked` and the cooldown walk read `st.selector.floatMode` directly).
- `floatMode == false`: build the existing `prefixSum []int` / `totalWeight int` exactly as today (`:29-46`); the extra float fields stay nil/zero. `pick(r int)` untouched (`:54-65`).
- `floatMode == true`: build `prefixF []float64` (cumulative `effectiveOf`) and `totalF float64`; keep `Weight` fields intact for the UI but do not rely on them for picks. O(k) build, zero allocation on the pick path.

**One draw per pick — precisely:**
- int: `st.rng.Intn(st.selector.totalWeight)` → `pick(r)` (`binding.go:123`) — byte-untouched.
- float: `r := st.rng.Float64() * totalF` → binary search FIRST `prefixF[i] > r` (mirror of `pick`), defensive last index on float edge. `rng.Float64()` is one 53-bit draw; granularity `2^-53 ≈ 1.11e-16` is ~5.6e5× finer than the narrowest legal interval share (`1/1.6e10 = 6.25e-11`), so an interval starves only where its true probability < 2^-53. Cumulative prefix error over ≤16 refs `≈ 1.8e-15` relative — invisible against the ±1.0 pp acceptance band (binomial σ ≈ 0.11 pp dominates). No int conversion anywhere.

**Guard twin:** `pickHealthyLocked` starts with `if st.selector == nil { return "" }`; then `st.selector.floatMode ? totalF <= 0 : totalWeight <= 0` → `""` (float twin of `binding.go:118-120`; no modelState mirror — S1).

**Cooldown walk (Δ1):** float branch mirrors `:126-148` with `totalF += effectiveOf(ref)`, `r := rng.Float64() * totalF`, `cumF += effectiveOf(ref)`; same `totalF <= 0` guard; same defensive last-healthy return. Shares 60/40 with A cooling ⇒ survivors renormalise **40/60**, not 50/50.

**Stream difference is deliberate and confined:** only models whose group carries shares enter float mode, so only those models' rng streams differ from v213; every legacy model is bit-identical. Document this in the PR body and the operator note's "no restart" paragraph.

---

## 8. Phases

### Phase 0 (tester, runs FIRST, parallel with Phase 1) — baseline record
See §11 for the exact procedure. Produces `.agents/tester/RESULTS/2026-12-13-cred-group-weight-baseline.md` with the red set (incl. the `TestEngine_GetOrSelect_TOCTOU_CoolingReverify` flake), the tsc baseline (18 errors / 9 files) and the FE file count (60). No production edits.

### Phase 1 — BACKEND (one Go writer)

**Files (exact paths, all under `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight/`):**

1. `pkg/models/config.go` — at `:446-451` add `EffectiveWeight float64 \`json:"-"\`` after `Position`; update the doc comment `:437-445` to state it is set ONLY by flatten, ONLY for shares-configured groups; `Weight int` unchanged.
2. `pkg/models/credential_group.go` — at `:14-21` add `MemberShares *map[string]int \`json:"member_shares,omitempty"\``; add sentinel `ErrCredentialGroupSharesInvalid` in the `:24-32` var block (all `*ConfigError` so `errors.Is` works); add SIBLING `ValidateCredentialGroupShares(g CredentialGroupConfig) error` after `:169` with the five exact messages (arch §2.2 :100-106), each wrapping the sentinel with `: %w`: negative, `> 1e9`, unknown member, missing share (exact cover), sum zero. `nil` ⇒ OK (legacy); non-nil empty ⇒ OK (cleared); populated ⇒ cover/range/sum rules. Evaluation ORDER is fixed so multi-violation input yields a DETERMINISTIC message: (1) range/ceiling, (2) unknown member, (3) cover, (4) sum-zero; iterate the ORDERED `g.Members` slice, never a map (referenced by AC-05c). Never extend `ValidateCredentialRefs`.
3. `pkg/models/credflatten.go` — **NEW**: `FlattenModelCredentials(model *ModelConfig, resolveGroup func(string)(*CredentialGroupConfig,bool), memberProvider func(string)(string,bool)) []CredentialRef` (arch §2.6 :225-233). Owns keep-first dedup, the four existing fail-closed skips with BYTE-IDENTICAL `[WARN]` strings (missing group, empty group, unknown provider, provider divergence), participant scoping `S_i > 0` + parked WARN, `Σ`, effective assignment (`Weight` stays `W_ref`; `EffectiveWeight = W_ref × S_i / Σ` only in shares mode). DEGRADE PRECONDITIONS evaluated at GROUP level BEFORE per-member emission — ONE degrade class (legacy `W_ref` per member + ONE `[WARN]`, group still serves): (i) shares non-nil AND participants ∅ (equivalently Σ == 0) — the all-zero direct-SQL hole; (ii) non-cover (map does not exactly cover the current members); (iii) per-member computed `<= 0`/non-finite kept ONLY as a defensive invariant (practically unreachable after (i)/(ii)). Direct refs verbatim (EffectiveWeight zero). Keep `flattenCredentialRefsLocked` as a thin delegate for internal callers.
4. `pkg/store/database/credential_group.go` — row struct `:66-73` add `MemberSharesJSON string`; all 3 SELECT literals `:115`/`:148`/`:150` gain `COALESCE(member_shares_json, '')` (nullable column, plain `string` Scan, dialect-neutral); both Scans `:125`/`:153` 6→7 args; DTO maps `:128-135`/`:159-166` gain `MemberShares`. NEW `parseCredentialGroupMemberSharesJSON(raw string) (map[string]int, error)` — unparseable / non-object / non-int values return (nil, err), availability-first; the STORE READ PATH (DTO maps `:128-135`/`:159-166` + the reconcile snapshot read `:684-707`) logs ONE `[WARN] [credential-groups] group '%s': member_shares_json malformed (%v) — degrading to legacy` per malformed group per read and yields `MemberShares = nil`. WARN rate bound: parse runs ONLY on store reads — admin CRUD and the 60 s reconcile — never per request. `memberSharesJSONValue(*map[string]int) any` (nil or empty → SQL NULL; else `json.Marshal(map)` — Go sorts map keys ⇒ canonical bytes; marshal error → NULL). INSERT `:262/:264/:266` and UPDATE `:307/:309/:311` gain the column + argument. ATOMIZE the preserve inside the EXISTING locked span: capture the existence-read row at `:296` (today discarded into `_`) and, when `g.MemberShares == nil`, set `g.MemberShares = existing.MemberShares` BEFORE validation `:301`; validate the MERGED struct (`ValidateCredentialGroup` + `ValidateCredentialGroupShares`) at `:301-303` (S3 symmetry: `AddCredentialGroup` ALSO calls `ValidateCredentialGroupShares(g)` right after `ValidateCredentialGroup` at `:247` — create has nothing to preserve; nil = legacy, non-nil authoritative). Store method contract: **nil MemberShares = preserve stored; non-nil = authoritative (empty = clear)** — the UPDATE `:307-311` then writes the merged view. `credentialGroupSnapshotsEqual :881-906` gains a shares comparison with nil≡empty normalisation (helper in same file). Walker `:589-648` delegates to the helper with closures over `m.groups` and `m.groupMemberProviders`.
5. `pkg/store/database/migrations/postgres/037_add_credential_group_member_shares.up.sql` — **NEW**. Copy 036's comment discipline: NULL = legacy, `'{"cred-a":60,"cred-b":40}'` = shares mode, ADDITIVE nullable TEXT, no default, no backfill, never queried by predicate. `ALTER TABLE credential_groups ADD COLUMN IF NOT EXISTS member_shares_json TEXT;` — idempotency paragraph: DDL and `schema_migrations` record are separate non-transactional `ExecContext` calls (`migrate.go` `runMigration`), a kill between them leaves the column present but 037 unrecorded; `IF NOT EXISTS` prevents a crash-loop on re-run.
6. `pkg/store/database/migrations/sqlite/037_add_credential_group_member_shares.up.sql` — **NEW**: `ALTER TABLE credential_groups ADD COLUMN member_shares_json TEXT;` with the 036 paragraph explaining SQLite has NO `ADD COLUMN IF NOT EXISTS` and the residual dev-only window.
7. Both `037_...down.sql` files — **NEW**, DOCUMENTATION-ONLY: `DROP COLUMN IF EXISTS` (PG) / `DROP COLUMN` (SQLite, ≥3.35) plus the house note (no down-runner exists; rollback = restore backup/image; manual re-run of up requires `DELETE FROM schema_migrations WHERE version='037';` first).
8. `pkg/store/database/migrate.go` — append `{"037", "037_add_credential_group_member_shares.up"}` immediately after `:122`, with the ordered-slice trap comment; do not renumber.
9. `pkg/modelscache/models.go` — `:1568-1623` delegates to the helper; `memberProvider` closure keeps the `decryptOK` gate (`:1601-1611`) so the known divergence is preserved, not fixed here.
10. `pkg/modelscache/copy.go` — `:115-123` deep-copy the shares map (allocate + copy every key); `deepCopyCredentialGroupConfigs` inherits it.
11. `pkg/credentiallb/selector.go` — implement §7: `floatMode`, `prefixF`, `totalF`, `effectiveOf`, dual build, float pick, dual reject guard; int path byte-untouched.
12. `pkg/credentiallb/binding.go` — `:117-149`: float-aware guard; float hot path; float cooldown walk; read `st.selector.floatMode` / `st.selector.totalF` directly (ONE source of truth — no modelState mirror field is added anywhere); int branch unchanged.
13. `pkg/credentiallb/engine.go` — `applyRefsLocked :421-426` (func `:423`, selector rebuild `:425`): NO new modelState state — `floatMode`/`totalF` live ONLY on the built selector (S1: a mirrored floatMode field would go stale the moment `testhooks.go:208` rebuilds the selector without touching it — the exact Δ1 divergence); constructor call `:425` audited (no signature change). Do NOT touch the `n==1` bypass `:244-253`.
14. `pkg/credentiallb/testhooks.go` — `:208` audited in lockstep with `engine.go:425`; with `floatMode` carried on the selector it needs NO change beyond the audit.
15. `pkg/ui/server.go` — DTO `:115-121` add `MemberShares map[string]int \`json:"member_shares,omitempty"\``; request `:127-134` add `MemberShares *map[string]int \`json:"member_shares,omitempty"\``; `newCredentialGroupDTO :3420-3436` copies shares (empty → omitted); POST (handler `createCredentialGroup :3504-3539`, body `:3505-3535`) attaches the request's shares pointer (nil stays nil — NO pre-read), validates the payload, `AddCredentialGroup`, re-reads, echoes (`:3536-3539`); PUT `:3598-3622` builds from the request with NO handler-side `GetCredentialGroup` merge and NO pre-read (the store 404s via `credential_group.go:296`; nil-preserve is in-store, §5) → update → re-read → echo stored (`:3622`); `validateCredentialGroupPayload :3450` adds a SIBLING shares check (400, not 500; nil requests pass and are merged in-store); `credentialGroupStatus :3357-3377` adds `errors.Is(ErrCredentialGroupSharesInvalid)` to the 400 case list.

**Guards (what NOT to touch):** `pkg/providers/responses*` (live fix lane); `pkg/grouplb` (separate `GroupMember.Weight float64` lane); `credentials_json` / `parseCredentialsJSON` (`store.go:627-640` — write NOTHING new there); `members_json` shape (must stay `[]string`); `engine.go:244-253`; the `m.mu`/`scanModels` hazard (`:923` — inherited, do not widen); live-store config; no backfill; no `SELECT *`; no float on any wire.

**Risks + mitigations:** (a) missed column site ⇒ silent drop — use the §3 table as a checklist, all 3 SELECT literals / 2 Scans / INSERT / UPDATE / row / parse / marshal / snapshotsEqual / deepCopy / domain / DTO; (b) reconcile revert — snapshotsEqual shares comparison + reconcile pin extension in Phase 3; (c) shallow map alias — deepCopy; (d) RMW race — ELIMINATED by in-lock preserve (`:296`→`:301`); (e) old-client erase — nil-preserve + mixed-version proof.

**AC rows satisfied:** AC-01a–01d, AC-02, AC-02b, AC-03, AC-04, AC-05a–05f, AC-06a–06c, AC-07a–07c, AC-08a–08b, AC-09a–09b, AC-13, AC-14 (implementation side; Phase 3 supplies evidence).

**Verification commands (HOME-quarantined, literal paths):**
```
PATH=/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH GOTOOLCHAIN=local go build ./cmd
mkdir -p /tmp/lpw-p1-home
env HOME=/tmp/lpw-p1-home PATH=/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH GOTOOLCHAIN=local go test ./pkg/models/... ./pkg/store/database/... ./pkg/modelscache/... ./pkg/credentiallb/... ./pkg/ui/...
```
Never bare `go` (system 1.22 offline; cached toolchain dir contains `go` + `gofmt`). `go test` MUST set HOME (config rewrite trap) and avoid inheriting `PORT=9797`/`APPLY_ENV_OVERRIDES` from the daemon env.

**Exit criterion:** build green; all existing Go suites green except the Phase-0 red set; `gofmt` clean; every §3 Go anchor re-read after edit; no change in forbidden files.

### Phase 2 — FRONTEND (SECOND writer, parallel; disjoint files)

**Files (exact paths under `pkg/ui/frontend/src/`):**

1. `types.ts` (`:37-49`) — add to `CredentialGroup`: `member_shares?: Record<string, number> | null;` (C-1). Keep FOUR contracts distinct: `CredentialRef` (weight int ≥ 1, NO shares), `CredentialGroup` (member_shares), `CredentialGroupMember` (view model), `GroupMember` (separate float64 weight lane).
2. `components/config/CredentialGroupForm.tsx` — props `:25-30` onSave payload gains optional `member_shares`; state `:43-47` `shares: Record<string, number>` seeded from `initialData?.member_shares ?? {}` keyed by CREDENTIAL ID; payload `:94-99` serialises `member_shares` ONLY when non-empty (values integers, `0` sent as `0`), otherwise the payload is exactly `{id,name,provider,members}`; submit validation: if any share filled, every FILLED member must have a value (inline error naming the member) and Σ > 0 (`Set at least one share above 0, or clear all shares`), range 0..1e9; mode note `:156-161` area with `data-testid="credential-group-shares-mode-note"` rendered iff any share set — *"Shares active: this group's total share becomes the model ref weight (was ref × N). A member set to 0 is parked."*; help text includes the `n==1` note ("weights and shares matter only when a model resolves to ≥2 credentials; a single resolved credential also bypasses cooldown — and a shares group with only ONE unparked member collapses to that single credential") + "save is refused unless every filled member has a share" + "editing a shares-group's membership from an old client without resending the full share map is refused (400 exact-cover) — clear shares with {} first or resend the full map" + "no restart; pinned conversations move within 30 minutes".
3. `components/config/CredentialGroupMemberPicker.tsx` — props `:18-26` gain `shares` + `onShareChange` (keyed by id); share input after `:122` inside each row: `type="number" min={0} step={1}`, `aria-label={\`Member ${index + 1} share\`}`, `data-testid={\`credential-group-member-share-input-${index}\`}`, value `shares[memberId] ?? ''` (ABSENCE = empty input, NOT `0`); `handleRemove :68-70` drops the share key for the removed id; `handleSelect` drops the old id's share key when a row changes credential (share belongs to the credential, not the row); reorder handlers preserve id-keyed shares.
4. `components/config/MultiCredentialEditor.tsx` — add `data-testid={\`credential-weight-input-${index}\`}` + `aria-label={\`Credential ${index + 1} weight\`}` to the weight input `:222-235` (testid gap); optionally `credential-select-${index}` on `:175`; display-only effective-distribution line on group-ref rows, after the weight div (near the overlap-hint block `:256-288`), `data-testid={\`credential-row-group-distribution-${index}\`}`, format `50 × shares ⇒ cred-a 30% [60/100] · cred-b 20% [40/100] · cred-c 0% (parked) [0/100] — group total = ref weight`; computed inline from `(row.weight, availableGroups)` — NO new fetch, NO new prop, NO hooks in the map callback; render NOTHING when the group has no shares. `availableGroups` already flows from `:6/:22/:27` ← `ModelForm.tsx:172` ← `getCredentialGroups()` (`useApi.ts:1117`).
5. Pinned tests (keep VERBATIM, extend with siblings, NEVER `objectContaining`): `hooks/__tests__/useApiCredentialGroups.test.ts` H5 `:212-223` (retitle "…member_shares omitted when unset"; add 5-key sibling); `components/config/__tests__/CredentialGroupForm.test.tsx` C8 `:197-226` (add C9 = fill 60/40 → 5-key payload; C9b = type a share then clear → exact 4-key payload); `components/config/__tests__/CredentialGroupsTab.test.tsx` B3 `:126-155` / B4 `:157-181` (add B3b = drive a share → 5-key payload; B4b = `mockGroups[0]` with shares, rename only → PUT round-trips them untouched).
6. NEW `components/config/__tests__/MultiCredentialEditor.shares.test.tsx` — distribution readout render/no-render.
7. `src/utils/__tests__/tsc-baseline.test.ts` + `tsc-baseline.txt` — touch ONLY if a deliberate re-freeze is needed; `ModelForm.tsx` must stay at exactly 1 frozen error (a count DROP also breaks the verifier — re-freeze deliberately with a note).

**Guards:** no new fetch/prop for the distribution line; never send `member_shares` from the model form; never put shares on `CredentialRef`; never share a component or input with the weight editor; never loosen pinned tests; never seed state with zeros or an index-parallel array (a routine rename would flip a legacy group to shares mode).

**Risks + mitigations:** highest-severity FE risk = conflating "key absent" with typed `0` — id-keyed `Record`, submit-time omission, exact-equality pins; picker reorders by index — id keys survive reorder; tsc TS6133 from unused imports — re-measure per file.

**AC rows satisfied:** AC-01e, AC-11 (UI surfaces), AC-10b/10c (tsc + FE suite), AC-12a (in-app operator note).

**Verification commands (from the frontend dir):**
```
cd /home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight/pkg/ui/frontend
npx vitest run
npx --no-install tsc --noEmit
```
vitest uses happy-dom, no pool key, run FROM `pkg/ui/frontend`; tsc gate = per-file counts + file set + aggregate (baseline 18/9 from Phase 0).

**Exit criterion:** FE suite green including C9/C9b/B3b/B4b/H5-sibling; tsc delta vs baseline = 0; pinned tests byte-unchanged.

### Phase 3 — TESTS (tester; new test files + fixtures + harness only, no production edits)

**Files (NEW unless noted):** `pkg/models/credflatten_test.go`; `pkg/models/credential_group_shares_test.go`; `pkg/store/database/credential_group_shares_test.go`; `pkg/credentiallb/selector_dualpath_test.go`; `pkg/credentiallb/distribution_test.go`; `pkg/credentiallb/golden_legacy_stream_test.go` + `pkg/credentiallb/testdata/golden_legacy_stream_3a71ae3.txt` (committed fixture); `pkg/credentiallb/fractional_safety_test.go`; `pkg/store/database/mixed_version_test.go`; `pkg/ui/credential_groups_shares_test.go`; `.agents/tester/browser/` harness scripts (durable copy, not `/tmp`); `.agents/tester/RESULTS/…` evidence logs. Existing pins extended (never loosened): `pkg/ui/credential_groups_test.go:157` `TestCredentialGroups_RoundTrip`; `pkg/store/database/credential_group_reconcile_concurrency_test.go:96` `TestCredentialGroup_Rebuild_Unchanged_SkipsFanOut`.

**Tasks (each with testable outcome):**

1. **Phase-0 baseline** per §11 (parallel with Phase 1, before any production edit lands in the test tree).
2. **Distribution test (AC-02):** model = group ref W=50 + direct cred W=50; group shares `{a:60,b:40}`; N = **200,000 seeded draws**; expected direct `0.500`, A `0.300`, B `0.200`. **Derived tolerance:** σ_i = √(p_i(1−p_i)/N) ⇒ σ_direct = √(0.25/2e5) = 0.1118 pp, σ_A = √(0.21/2e5) = 0.1025 pp, σ_B = √(0.16/2e5) = 0.0894 pp; worst-case σ = 0.1118 pp at p=0.5; 9σ ≈ 1.006 pp ⇒ **±1.0 pp** per bucket (≈9σ false-fail ≈ 1 in 10¹⁹). Methodology: drive the real selector + `pickHealthyLocked` with a fixed seed (no cooldowns), count 200k picks; assert all three proportions within ±1.0 pp. Same tolerance for the Δ1 regression (A cooling ⇒ 40/60 renormalised).
3. **Legacy bit-identity PROOF (AC-03), not an assertion:** create the golden base checkout — `git worktree add --detach /home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-golden-3a71ae3 3a71ae3` run ALONE with workdir = main repo and a literal target path (if a named branch is used instead, follow with `git branch --unset-upstream <branch>`). Build the old binary there. Fixed fixture: model `golden-model`, refs = group `g1` (W=50, members cred-a/cred-b, NO shares — LEGACY flatten copies the ref weight to EACH member, so the group contributes 50+50) + direct cred-c W=30 + direct cred-d W=20 ⇒ **totalWeight = 150**; `rngSeed = 42`; `conversationKey = ""` (random path), no cooldowns. Record into the committed golden file: (i) **≥10,000 consecutive picks** from `GetOrSelect` (exact id sequence), (ii) **exhaustive `pick(r)` for every r in [0, 150)** — 150 values, the full tail where a dual-path prefix bug hides, (iii) **rng draw count** via a counting source wrapper (1 draw per pick). Golden generation HOW (O5): a TEMPORARY `_test.go` INSIDE package `credentiallb` in the golden worktree (the rng and selector are unexported), run once, NOT committed — the only committed artifact is `testdata/golden_legacy_stream_3a71ae3.txt`. Golden reference commit stays `3a71ae3` — the pre-feature legacy binary (`58fbbcba` differs only in `pkg/providers/responses*`). Replay all three against the feature build: exact sequence equality, exhaustive pick equality, equal draw count, `selector.floatMode == false`. Any mismatch = FAIL.
4. **Fractional-safety proof (AC-04):** property test over `W_ref ∈ [1,50]`, all share vectors with ≤16 members summing arbitrarily; assert every participant effective `> 0` and `Σ effective == W_ref` within `±1e-9`; include the written proof from §6 in the test comment.
5. **Parked / exact-cover / degrade (AC-05):** `S_i=0` ⇒ member absent from flatten, no emitted `Weight <= 0`, `[WARN]` observed; all-zero POST/PUT ⇒ 400 + exact string; missing key ⇒ 400; unknown key ⇒ 400 (deterministic message order per Phase 1 item 2); direct-SQL non-cover map ⇒ read-time WARN + whole-group legacy (group still serves); direct-SQL all-zero `{"a":0,"b":0}` ⇒ GROUP-LEVEL degrade: ONE WARN, whole-group legacy `W_ref` per member, group still serves (AC-05e); direct-SQL malformed JSON ⇒ parse-seam WARN + `MemberShares = nil` (AC-05f).
6. **Mixed-version (AC-07):** build OLD at the golden worktree and NEW at the feature worktree; NEW boots a quarantined-HOME SQLite DB, sets shares `{a:60,b:40}`; stop NEW, start OLD against the SAME DB — boot OK, group CRUD works, model with group ref still resolves (stub upstream 200), old DTO omits `member_shares`; OLD PUT rename does NOT null `member_shares_json`; restart NEW — shares intact. PG dialect via `TEST_DATABASE_URL=… go test -tags pg_integration -run TestMigration037… ./pkg/store/database/...` if a DSN is available, else the daoduc-first ship step is the PG proof (§10).
7. **Hot reload (AC-08):** AC-08a's job is NO-RESTART: PUT a share change against the local instance WITHOUT restarting; assert PID unchanged + the fan-out hook fired (in-process store test seams `credential_group.go:736`/`:744`/`:752`) + one end-to-end request through the PRELUDE model answers 200 via the stub upstream. Distribution math is AC-02/AC-02b's job — sampled IN-PROCESS with a fixed seed; never sample through the live server where a non-empty conversation key PINs the sample. AC-08b in-process: seed a binding to cred-a (distinct conversation key via `GetOrSelect`), apply `{"cred-a":0,"cred-b":100}` via `UpdateCredentialGroup` (fan-out fires `OnModelChanged`), assert the cred-a binding is deleted by the existing `engine.go:383-393` filter; surviving bindings keep `createdAt`.
8. **Reconcile pin (AC-09):** extend `TestCredentialGroup_Rebuild_Unchanged_SkipsFanOut` with a shares-only direct-SQL delta — unchanged ⇒ 0 fan-outs; shares-only change ⇒ fan-out fires; `snapshotsEqual` unit table covers nil≡empty and populated diffs.
9. **API pins (AC-06):** `TestCredentialGroups_RoundTrip` extended with `member_shares` key assertions; omit ⇒ stored values echoed; `{}` ⇒ key absent; populated ⇒ round-trip; all 400 mappings.
10. **Suites + gates (AC-10):** full Go suite with HOME quarantine, net-new reds vs Phase-0 red set = 0; FE suite green; tsc delta = 0; FE file count re-measured.
11. **Browser (AC-11):** inline recipe below; produce the literal line `BROWSER: PASS|FAIL|UNAVAILABLE — <evidence>`.
12. **No-leak + twin parity (AC-13/14):** marshalled flattened ref has NO `effective_weight` key; store flatten == cache flatten with the undecryptable-member divergence pinned explicitly.

**Browser recipe (durable, zero-install; inline):**
```
# 1. Build FE into the embed dir, then the binary (literal paths)
cd /home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight/pkg/ui/frontend && npm run build   # vite outDir = ../static
cd /home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
PATH=/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH GOTOOLCHAIN=local go build -o /tmp/lpw-browser/llmproxy ./cmd
# 2. Hermetic local instance (never inherit PORT=9797 / APPLY_ENV_OVERRIDES / DATABASE_URL)
mkdir -p /tmp/lpw-browser-home
env -u DATABASE_URL APPLY_ENV_OVERRIDES=1 PORT=14531 HOME=/tmp/lpw-browser-home /tmp/lpw-browser/llmproxy &
# 3. Harness: copy harness.mjs into <worktree>/.agents/tester/browser/ (NOT /tmp — not durable)
#    import playwright-core@1.60.0 by ABSOLUTE path:
#    /home/nea/ensemble-src/frontend/node_modules/playwright-core/index.mjs
#    chromium rev=1223 at ~/.cache/ms-playwright/chromium-1223 (headless shell + ffmpeg-1011)
#    NEVER npx playwright 1.64.1 (wants rev 1248, needs network). NO dump-dom, NO networkidle.
# 4. Drive http://127.0.0.1:14531/ui/ → credential-groups tab → add group → 2 members →
#    fill share inputs (credential-group-member-share-input-0 / -1) → assert mode note testid →
#    save → GET /fe/api/credential-groups/<id> shows member_shares → reopen form, clear shares,
#    save → GET shows no key. Model form: group-ref row shows credential-row-group-distribution-0.
```
The literal `BROWSER:` convention does not pre-exist — THIS plan defines it. Evidence = harness stdout + a screenshot path under `.agents/tester/RESULTS/`.

**Exit criterion:** every AC row in §9 has an evidence artifact; net-new reds = 0; browser line emitted.

### Phase 4 — DOCS

**Files:** `architecture-recommendation.md` (verify no drift vs shipped code, append an implementation-status line); in-app operator note (already in Phase 2 FE — verify near-verbatim §6); `docs/credential-group-internal-shares.md` (per-commission record convention); PR body.

**PR body MUST state:** the two-layer semantics and the mode-flip traffic change (group total goes from `W_ref × N` to `W_ref`); `null` ≡ omitted on the API; the mixed-version compat rule (additive nullable column, old binary ignores it, image-only rollback); that only share-configured models' rng streams change; that no restart is needed (new conversations immediately, pinned within 30 m); the `n==1` bypass; the old-client membership-edit refusal (400 exact-cover — fail-closed by design; remedy: resend the full map or clear shares with `{}` first); and the PRIMARY ask-back stop.

**Operator note (arch §6 :330-340, ship verbatim or near):**
> **What internal shares do.** Each credential group can split its own traffic. Give every member a share number and the group divides its traffic in that proportion — members 60 and 40 get 60% and 40% of the group's traffic.
> **What they do not do.** They do not change how much the group is worth on a model — the group is still worth exactly the weight written on the model's group row. And they are not percentages of the whole model; they split only that group's slice.
> **Setting shares changes the group's total.** Before shares, a group of 3 members counted as 3× its weight. Once you set shares, it counts as **1×** its weight and is split internally. That is the point of the feature — but it is a real traffic change, so set shares deliberately. Clearing all shares restores the old behaviour exactly.
> **A share of 0 parks a member** — it stays configured but receives no traffic. All members at 0 is refused.
> **Editing a shares-group from an old client.** Changing the MEMBERS list without resending the full share map is refused with a 400 exact-cover error — fail-closed by design. Clear the shares with `{}` first, or resend the complete map.
> **No restart needed.** New conversations use the new split immediately. Conversations already pinned to a credential move over only when their pin expires (within 30 minutes), when a credential cools down, or when it is removed.

Plus the FE help line: weights/shares matter only at ≥2 resolved credentials (`n==1` bypass at `engine.go:244-253` also bypasses cooldown — pre-existing, not in scope); a shares group with only ONE unparked member collapses to that single credential.

**Exit criterion:** PR body contains all six statements; in-app note matches §6; docs record committed with the branch.

---

## 9. Numbered acceptance matrix (executable line by line)

**Shared PRELUDE for all API rows (run once; literal commands):**
```
cd /home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
PATH=/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH GOTOOLCHAIN=local go build -o /tmp/lpw-ac/llmproxy ./cmd
mkdir -p /tmp/lpw-ac-home
# stub 200 upstream on :19991 (reachable origin for cred-a/cred-b/cred-c)
cat > /tmp/lpw-ac-stub.py <<'EOF'
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
class H(BaseHTTPRequestHandler):
    def do_POST(self):
        b = json.dumps({"id":"chatcmpl-stub","object":"chat.completion","created":1,"model":"stub-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}).encode()
        self.send_response(200); self.send_header('Content-Type','application/json'); self.send_header('Content-Length',str(len(b))); self.end_headers(); self.wfile.write(b)
    def log_message(self, *a): pass
HTTPServer(('127.0.0.1', 19991), H).serve_forever()
EOF
python3 /tmp/lpw-ac-stub.py &
env -u DATABASE_URL APPLY_ENV_OVERRIDES=1 PORT=14537 HOME=/tmp/lpw-ac-home /tmp/lpw-ac/llmproxy > /tmp/lpw-ac-server.log 2>&1 &
curl -s -X POST http://127.0.0.1:14537/fe/api/credentials -H 'Content-Type: application/json' -d '{"id":"cred-a","provider":"opencode","api_key":"sk-a","base_url":"http://127.0.0.1:19991/v1"}'
curl -s -X POST http://127.0.0.1:14537/fe/api/credentials -H 'Content-Type: application/json' -d '{"id":"cred-b","provider":"opencode","api_key":"sk-b","base_url":"http://127.0.0.1:19991/v1"}'
curl -s -X POST http://127.0.0.1:14537/fe/api/credentials -H 'Content-Type: application/json' -d '{"id":"cred-c","provider":"opencode","api_key":"sk-c","base_url":"http://127.0.0.1:19991/v1"}'
# LEGACY group (no shares) + group-referencing model — the end-to-end 200 path for AC-05d/05e/05f and AC-08a
curl -s -X POST http://127.0.0.1:14537/fe/api/credential-groups -H 'Content-Type: application/json' -d '{"id":"pool-0","name":"Pool Zero","provider":"opencode","members":["cred-a","cred-b"]}'
curl -s -X POST http://127.0.0.1:14537/fe/api/models -H 'Content-Type: application/json' -d '{"id":"ac-model","name":"AC Model","enabled":true,"internal":true,"internal_model":"stub-model","credentials":[{"group_id":"pool-0","weight":50,"position":0},{"credential_id":"cred-c","weight":50,"position":1}]}'
```

| ID | Non-neg | Statement | Phase | Exact procedure | Expected result | Evidence artifact |
|---|---|---|---|---|---|---|
| AC-01a | 1 | Set + read back shares via API | 1/3 | `curl -s -X POST http://127.0.0.1:14537/fe/api/credential-groups -H 'Content-Type: application/json' -d '{"id":"pool-1","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":60,"cred-b":40}}'`; then `curl -s http://127.0.0.1:14537/fe/api/credential-groups/pool-1` | POST 201, response carries `member_shares:{"cred-a":60,"cred-b":40}`; GET detail + GET list carry the same | `.agents/tester/RESULTS/ac-01a.txt` |
| AC-01b | 1 | Update shares via API | 1/3 | `curl -s -X PUT http://127.0.0.1:14537/fe/api/credential-groups/pool-1 -H 'Content-Type: application/json' -d '{"id":"pool-1","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":40,"cred-b":60}}'`; GET detail | 200, GET shows `{"cred-a":40,"cred-b":60}` | `ac-01b.txt` |
| AC-01c | 1 | Clear shares via `{}` | 1/3 | `curl -s -X PUT … -d '{"id":"pool-1","name":"Pool","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{}}'`; GET detail; `python3 -c "import sqlite3;print(sqlite3.connect('/tmp/lpw-ac-home/.config/llm-supervisor-proxy/config.db').execute(\"select member_shares_json from credential_groups where id='pool-1'\").fetchone())"` | 200; GET has NO `member_shares` key; DB value `NULL` | `ac-01c.txt` |
| AC-01d | 1 | Shares survive restart | 1/3 | With shares set, kill the PRELUDE binary; relaunch the SAME literal `env … HOME=/tmp/lpw-ac-home` command; GET detail | Shares exactly as set; no migration re-run error | `ac-01d.txt` |
| AC-01e | 1 | Set / read / update / clear via UI | 2/3 | Browser recipe §Phase-3.11: create with shares, reopen, rename with shares (round-trip), clear, verify GET after each | Mode note appears iff shares set; GET matches each step | `ac-01e.log` + screenshot |
| AC-02 | 2 | Two-layer distribution 30/20/50 | 1/3 | `env HOME=/tmp/lpw-go-home … GOTOOLCHAIN=local go test -run TestTwoLayerDistribution -count=1 ./pkg/credentiallb/...` — N=200,000 seeded draws, group ref W=50 + direct W=50, shares 60/40 | direct `0.500` ±1.0 pp, A `0.300` ±1.0 pp, B `0.200` ±1.0 pp (§Phase-3.2 derivation) | `ac-02.txt` |
| AC-02b | 2 | Mode-flip REVERSAL (the operator-note escape hatch) | 1/3 | In-process, same AC-02 fixture (group ref W=50 + direct cred W=50; legacy group = 2 members each carrying W=50): set shares 60/40 → sample 200k seeded draws → `PUT member_shares:{}` clear → sample 200k seeded draws again | Shares phase = AC-02's 30/20/50; cleared phase = legacy `0.333`/`0.333`/`0.333` ±1.0 pp (σ at p=1/3: √(0.2222/2e5) = 0.1054 pp; 9σ ≈ 0.95 pp) AND `selector.floatMode == false` after the clear | `ac-02b.txt` |
| AC-03a | 3 | Legacy golden pick stream | 1/3 | `go test -run TestGoldenLegacyStream -count=1 ./pkg/credentiallb/...` — fixture golden-model, seed 42, ≥10,000 picks vs committed `testdata/golden_legacy_stream_3a71ae3.txt` | Exact id-sequence equality | `ac-03a.txt` |
| AC-03b | 3 | Exhaustive `pick(r)` equality | 1/3 | Same test: all r ∈ [0,150) for the golden fixture — 150 values (legacy copies the ref weight to EACH member: 50+50+30+20 = 150) | Every `pick(r)` id identical to golden | `ac-03b.txt` |
| AC-03c | 3 | Same rng draw count per pick | 1/3 | Same test with counting source wrapper | 1 draw/pick in both binaries; total counts equal | `ac-03c.txt` |
| AC-03d | 3 | `selector.floatMode == false` on legacy | 1/3 | Assert in `selector_dualpath_test.go` on the legacy fixture: `selector.floatMode == false` (single source of truth — no modelState mirror field exists, S1); JSON of flattened ref has no `effective_weight` (AC-13) | false; int prefix path used | `ac-03d.txt` |
| AC-04 | 4 | Fractional-safe, no computed zero | 1/3 | `go test -run TestFractionalSafety -count=1 ./pkg/models/... ./pkg/credentiallb/...` — W_ref ∈ [1,50], ≤16 members | Every participant effective `> 0`; `Σ effective == W_ref` ±1e-9; proof comment present | `ac-04.txt` |
| AC-05a | 5 | share 0 parks a member | 1/3 | Set shares `{"cred-a":0,"cred-b":100}`; GET detail; run flatten test with `[WARN]` capture; inspect engine bindings | cred-a absent from flattened list; no `Weight <= 0` emitted; `[WARN]` logged; binding to cred-a dropped by `engine.go:383-393` | `ac-05a.txt` |
| AC-05b | 5 | all-zero ⇒ 400 | 1/3 | `curl -s -o /tmp/ac-05b.json -w '%{http_code}' -X POST … -d '{"id":"pool-z","name":"Z","provider":"opencode","members":["cred-a","cred-b"],"member_shares":{"cred-a":0,"cred-b":0}}'` | 400; body contains `credential group shares sum to zero — at least one member must have a share > 0`; GET pool-z = 404 | `ac-05b.json` |
| AC-05c | 5 | exact-cover 400s | 1/3 | POST with `{"cred-a":60}` (missing); POST with `{"cred-a":60,"cred-b":40,"ghost":1}` (unknown); POST with `{"cred-a":-1,"cred-b":2}`; POST with `{"cred-a":1000000001,"cred-b":2}` | 400 + the exact arch §2.2 strings for missing / unknown / negative / `>1e9`, in the deterministic evaluation order of Phase 1 item 2 | `ac-05c.txt` |
| AC-05d | 5 | read-time non-cover degrades | 1/3 | `python3 -c "import sqlite3; c=sqlite3.connect('/tmp/lpw-ac-home/.config/llm-supervisor-proxy/config.db'); c.execute(\"update credential_groups set member_shares_json='{\\\"cred-a\\\":60}' where id='pool-0'\"); c.commit()"`; restart the PRELUDE binary (or wait 60 s reconcile); `curl -s -X POST http://127.0.0.1:14537/v1/chat/completions -H 'Content-Type: application/json' -d '{"model":"ac-model","messages":[{"role":"user","content":"degrade-check"}]}'`; grep `/tmp/lpw-ac-server.log` for the WARN | ONE `[WARN]` in the server log + whole-group legacy `W_ref` per member; model answers **200** via the stub upstream (no drop / no 502-at-resolve) | `ac-05d.txt` + log excerpt |
| AC-05e | 5 | direct-SQL all-zero degrades (group-level, still serves) | 1/3 | `python3 -c "import sqlite3; c=sqlite3.connect('/tmp/lpw-ac-home/.config/llm-supervisor-proxy/config.db'); c.execute(\"update credential_groups set member_shares_json='{\\\"cred-a\\\":0,\\\"cred-b\\\":0}' where id='pool-0'\"); c.commit()"`; restart binary (or wait 60 s reconcile); POST through ac-model as in AC-05d; grep `/tmp/lpw-ac-server.log` | ONE `[WARN]` (group-level precondition: participants ∅ / Σ == 0); whole-group legacy `W_ref` per member; model answers **200** via the stub upstream — the group is NOT dropped, no `ErrNoCredentials`/502 | `ac-05e.txt` + log excerpt |
| AC-05f | 5 | direct-SQL malformed JSON degrades at the parse seam | 1/3 | `python3 -c "import sqlite3; c=sqlite3.connect('/tmp/lpw-ac-home/.config/llm-supervisor-proxy/config.db'); c.execute(\"update credential_groups set member_shares_json='not-json-at-all' where id='pool-0'\"); c.commit()"`; restart binary (or wait 60 s reconcile); POST through ac-model as in AC-05d; grep `/tmp/lpw-ac-server.log` | ONE `[WARN] [credential-groups] group 'pool-0': member_shares_json malformed (…) — degrading to legacy`; `MemberShares = nil`; model answers **200** (legacy behaviour) | `ac-05f.txt` + log excerpt |
| AC-06a | 6 | old client omit preserves | 1/3 | With shares set, `curl -s -X PUT … -d '{"id":"pool-1","name":"Renamed","provider":"opencode","members":["cred-a","cred-b"]}'`; GET detail | 200; GET carries the STORED shares (not the request); response echoes re-read row; nil request reaches `UpdateCredentialGroup` untouched — preserve lives in-store (proven atomically by AC-06c) | `ac-06a.txt` |
| AC-06b | 6 | `null` ≡ omitted | 1/3 | Same PUT with `"member_shares":null` | Identical to AC-06a (same in-store preserve path) | `ac-06b.txt` |
| AC-06c | 6 | store-level atomic preserve | 1/3 | `env HOME=/tmp/lpw-go-home PATH=/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH GOTOOLCHAIN=local go test -run TestCredentialGroupShares_NilPreservesInStore -count=1 ./pkg/store/database/...` — call `modelsMgr.UpdateCredentialGroup(id, cfg-with-MemberShares-nil)` DIRECTLY (no handler read involved) on a group with stored shares | Rename applied; stored shares unchanged — proves the preserve lives inside the store's locked span (`:291`/`:296`/`:301`) | `ac-06c.txt` |
| AC-07a | 7 | Migration forward, both dialects | 1/3 | Boot NEW binary on SQLite (PRELUDE) then `python3 -c "import sqlite3; c=sqlite3.connect('/tmp/lpw-ac-home/.config/llm-supervisor-proxy/config.db'); print(c.execute(\"select version from schema_migrations where version='037'\").fetchone(), c.execute('pragma table_info(credential_groups)').fetchall())"`; PG: `TEST_DATABASE_URL=… env HOME=/tmp/lpw-go-home … go test -tags pg_integration -run TestMigration037 ./pkg/store/database/...` | 037 recorded; `member_shares_json` present, nullable, no default on both; no backfill | `ac-07a.txt` |
| AC-07b | 7 | Mixed-version proof (rollback anchor) | 1/3 | §Phase-3.6 procedure: OLD binary at `3a71ae3` against the 037-migrated SQLite DB — boot, group CRUD, flatten legacy, old PUT rename; restart NEW | OLD boots/serves; OLD PUT leaves `member_shares_json` unchanged; NEW sees shares intact | `ac-07b.txt` |
| AC-07c | 7 | PG basis for image-only rollback | 3 | If `TEST_DATABASE_URL` exists: run BEFORE the daoduc upgrade — `TEST_DATABASE_URL=… env HOME=/tmp/lpw-go-home … go test -tags pg_integration -run TestMigration037 ./pkg/store/database/...`. Rollback evidence ALWAYS (PG included): AC-07b SQLite mixed-version + the verified fact that NO old SELECT/UPDATE names the new column (checked at the pinned old image — explicit column lists, §3) + post-upgrade `schema_migrations`/column check (AC-07a) | 037 applied on PG when a DSN exists; additive column ignored by old binary; rollback basis stated WITHOUT a PG mixed-version run when no DSN is available | `ac-07c.txt` |
| AC-08a | 8 | Hot reload, no restart | 1/3 | Local instance (PID recorded); PUT share change 60/40→40/60 WITHOUT restart; assert the fan-out hook fired (in-process store seams `credential_group.go:736`/`:744`/`:752`) + POST through ac-model answers 200 via the stub upstream; distribution math = AC-02 (in-process seeded sampling; never sample through the server — a non-empty conversation key PINs the sample) | Same process PID; fan-out fired; 200 observed; math covered by AC-02 | `ac-08a.txt` |
| AC-08b | 8 | Binding invalidation on share-0 drop | 1/3 | In-process Go harness: seed a binding to cred-a (distinct conversation key via `GetOrSelect`); `UpdateCredentialGroup` with `{"cred-a":0,"cred-b":100}` (fan-out fires `OnModelChanged`) | Binding to cred-a deleted by the existing `engine.go:383-393` filter; surviving bindings keep `createdAt` | `ac-08b.txt` |
| AC-09a | 9 | snapshotsEqual compares shares | 1/3 | `go test -run TestCredentialGroupSnapshotsEqualShares -count=1 ./pkg/store/database/...` | shares-only delta ⇒ false; nil vs empty ⇒ true; other fields unchanged | `ac-09a.txt` |
| AC-09b | 9 | Reconcile pin extension | 1/3 | `go test -run TestCredentialGroup_Rebuild_Unchanged_SkipsFanOut -count=1 ./pkg/store/database/...` (extended with shares delta) | unchanged ⇒ 0 fan-outs; shares-only DB edit ⇒ fan-out fires | `ac-09b.txt` |
| AC-10a | 10 | Go suites green, net-new reds = 0 | 3 | `env HOME=/tmp/lpw-go-home PATH=/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH GOTOOLCHAIN=local go test ./...` (×5 for flake census); diff failures vs Phase-0 red set | Only the Phase-0 red set (incl. the TOCTOU flake); zero NEW failures | `ac-10a.txt` |
| AC-10b | 10 | tsc delta = 0 | 2/3 | `cd …/pkg/ui/frontend && npx --no-install tsc --noEmit` and the in-test baseline verifier | 18 errors / exactly 9 files (Phase-0 set); `ModelForm.tsx` still exactly 1; new/edited files 0 | `ac-10b.txt` |
| AC-10c | 10 | FE suite green | 2/3 | `cd …/pkg/ui/frontend && npx vitest run` | All files pass; file count re-measured (base 60 + new files); case count reconciled at run time | `ac-10c.txt` |
| AC-11 | 11 | Real browser on group form | 2/3 | §Phase-3.11 recipe (playwright-core@1.60.0 absolute import, chromium-1223, hermetic PORT=14531, HOME quarantined, no dump-dom/networkidle) | Harness drives share inputs + mode note + save + clear; literal line emitted | `ac-11.log` + `BROWSER: PASS|FAIL|UNAVAILABLE — <evidence>` |
| AC-12a | 12 | In-app operator note | 2/4 | Browser + source read: group form mode note, model form distribution line, help text | §6 wording + `n==1` note + "setting shares switches the group to unit semantics" + "no restart" present | `ac-12a.txt` |
| AC-12b | 12 | PR body statements | 4 | Read the PR body against §Phase-4 checklist | All six statements present | `ac-12b.txt` |
| AC-13 | (test l) | No wire leak of effective weight | 1/3 | `json.Marshal` a flattened ref in `selector_dualpath_test.go` | No `effective_weight` key (field is `json:"-"`) | `ac-13.txt` |
| AC-14 | (test j) | Twin parity with pinned divergence | 1/3 | `go test -run TestFlattenTwinsParity -count=1 ./pkg/models/... ./pkg/store/database/... ./pkg/modelscache/...` | Equal for all normal cases; undecryptable-member divergence explicitly pinned | `ac-14.txt` |

---

## 10. Rollback + ship story (exact stop point)

1. **Pre-landing merge-forward (mandatory).** `origin/latest` = `58fbbcba`; the feature branch already sits on it (HEAD `d85b283`, merge-base = `58fbbcba`; the d85b283 delta over `58fbbcba` is the docs commit only). `origin/master` = `e7ec4ce` at plan time. At landing time: fetch, then merge `--no-ff origin/latest` into `feature/credential-group-weight` (repo convention) — `latest` may have moved. Expected conflict-free — the 58fbbcba delta touched ONLY `pkg/providers/responses.go` + `responses_request_test.go`, disjoint from our lanes. **NEVER touch `pkg/providers/responses*`** (a live fix lane owns them); never resolve a conflict there — stop and ask. Re-run ALL gates after the merge (Go build + full HOME-quarantined suite + FE suite + tsc + browser). Landing: feature → `origin/latest` (`--no-ff`), then promote latest → master (`--no-ff`, tree parity gate) per the blueprint. CI builds the image; version = CI run number (`docker-ci.yml:56`).
2. **Ship daoduc (backup) FIRST.** Edit dcs pin → template vs `helm get manifest` (only image differs) → `helm upgrade` → verify rollout + `imageID == OCI index digest` + `/fe/api/version` + catalog parity + `schema_migrations` shows 037 + column present. No `--atomic` (Recreate rollout on daoduc). Image-only rollback safe — basis (S6): AC-07b SQLite mixed-version + the verified fact that NO old SELECT/UPDATE names the new column (explicit column lists, checked at the pinned old image) + the post-upgrade `schema_migrations`/column check; no PG mixed-version run is required when `TEST_DATABASE_URL` is absent. 037 is additive nullable, NULL rows are byte-identical. Standing grant: feature/bug-fix auto-deploys; pins ride along, daoduc-first two-step push.
3. **🛑 STOP — PRIMARY IS AN ASK-BACK.** Do NOT touch the primary (llm.ensem.dev) without the Emperor's word. Exactly what remains:
   - **Who asks whom:** leader/developer → Emperor via Ari, attaching the daoduc evidence bundle.
   - **What remains technically:** the 037 store migration runs at the new image's boot on the PRIMARY store, and the primary pod must restart into the new image (normal rolling update, no gap expected); unlike daoduc, this touches the live ensemble lane's serving substrate.
   - **Evidence required BEFORE the ask:** daoduc version + image digest match; catalog 24==24 parity; AC-07 mixed-version proof (old binary green against a 037 DB); probes green; distribution sanity (AC-02); snapshotsEqual/reconcile pins green; and **rollback-anchor re-verification at ship time** — record the PRIMARY's live `/fe/api/version` (pod-direct `kubectl exec … wget -q -O - --timeout=10 http://127.0.0.1:4321/fe/api/version`), running imageID and registry digest immediately before the ask. The anchor is "the image live at ship time" — v213 may no longer be live.
   - **After approval:** `kubectl apply` primary (Envoy HTTPRoute unchanged), 39/39 edge probes, soak for 0 panics / 0 5xx / 0 "All models failed", then push dcs pins (daoduc-first, two-step).
4. **Rollback (either host):** daoduc `helm rollback` to the prior pin; primary `kubectl set image` to the verified anchor digest. NO schema reversal — no down-runner exists; the down SQL is a documentation-only manual artifact. Do NOT run `DROP COLUMN` as part of a rollback. Never write live-store config during the rollback.
5. **Never-auto-ask-back boundaries still apply:** destructive/irreversible production data ops, security-sensitive changes, live-store CONFIG mutations, external human actions, cost implications, no working rollback anchor, or primary touched while serving the live lane.

---

## 11. Test inventory + Phase-0 baseline record

**Go — existing tests touched (extend pins, never loosen):**
- `pkg/ui/credential_groups_test.go:157` `TestCredentialGroups_RoundTrip` — extend with `member_shares` key assertions (legacy 5-key shape unchanged; populated 6-key).
- `pkg/store/database/credential_group_reconcile_concurrency_test.go:96` `TestCredentialGroup_Rebuild_Unchanged_SkipsFanOut` — add shares-only delta variant.
- `pkg/store/database/credential_group_test.go`, `credential_group_resolve_test.go` — expected to stay GREEN unmodified (walker delegate must preserve behavior); adjust only if a test pins walker internals, with a stated reason.
- `pkg/credentiallb/cooldown_test.go:427` `TestEngine_GetOrSelect_TOCTOU_CoolingReverify` — KNOWN PRE-EXISTING FLAKE (~1/10 plain, ~1/5 race). Put it in the baseline red set; do NOT "fix" it.
- `pkg/store/database/migrations_pg_test.go` — `//go:build pg_integration`, DSN via `TEST_DATABASE_URL`; PG 037 test rides this gate.

**Go — added:** `TestFlattenModelCredentials_Legacy|Shares|Parked|NonCover|Delta2|Dedup|ProviderSkip`; `TestFlattenModelCredentials_AllZeroDegrades` (group-level precondition: participants ∅ / Σ == 0 ⇒ ONE WARN + whole-group legacy `W_ref`); `TestValidateCredentialGroupShares_*` (negative, ceiling, unknown, missing, all-zero, nil, empty); `TestCredentialGroupSharesStoreRoundTrip`, `TestCredentialGroupShares_NilPreservesInStore` (direct store call, nil shares ⇒ stored shares preserved under the :291 lock), `TestCredentialGroupShares_MalformedDegradesWithWarn` (parse seam: (nil, err) + ONE `[WARN] … member_shares_json malformed …` on the store read path), `TestCredentialGroupSnapshotsEqualShares`; `TestNewWeightedSelector_FloatMode|IntPath|Reject`; `TestTwoLayerDistribution`, `TestModeFlipReversal`, `TestCooldownWalkSharesRenormalise`; `TestGoldenLegacyStream` (+ fixture), `TestExhaustivePickEquality`, `TestRngDrawCount`; `TestFractionalSafety`; `TestMixedVersion037`; `TestCredentialGroupsSharesAPI_*`; `TestFlattenTwinsParity`; `TestFlattenRefNoEffectiveWeightKey`.

**FE — existing touched:** `hooks/__tests__/useApiCredentialGroups.test.ts` (H5 + sibling), `components/config/__tests__/CredentialGroupForm.test.tsx` (C8 + C9/C9b), `components/config/__tests__/CredentialGroupsTab.test.tsx` (B3/B4 + B3b/B4b), `src/utils/__tests__/tsc-baseline.test.ts` + `tsc-baseline.txt` (only on deliberate re-freeze). **FE — added:** `components/config/__tests__/MultiCredentialEditor.shares.test.tsx`.

**Phase-0 baseline record procedure (tester, at worktree HEAD `d85b283` = base `58fbbcba` + docs-only commit, code tree identical to `58fbbcba`, before production edits):**
```
# 1. Go red set, 5 runs (flake census), HOME quarantined
mkdir -p /tmp/lpw-go-home
cd /home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight
for i in 1 2 3 4 5; do env HOME=/tmp/lpw-go-home PATH=/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH GOTOOLCHAIN=local go test ./... 2>&1 | tee /tmp/lpw-go-baseline-$i.txt; done
# 2. tsc re-measure
cd /home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight/pkg/ui/frontend
npx --no-install tsc --noEmit 2>&1 | tee /tmp/lpw-tsc-baseline.txt
# 3. FE file count + suite
find /home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight/pkg/ui/frontend/src -name '*.test.ts*' | wc -l
npx vitest run 2>&1 | tee /tmp/lpw-fe-baseline.txt
```
Record into `.agents/tester/RESULTS/2026-12-13-cred-group-weight-baseline.md`: expected tsc = 18 errors / 9 files (SettingsPage 5, ModelsTab 6, EventLog 1, CredentialsTab 1, ModelForm 1, MCPServersTab 1, ModelUsageChart 1, UsageChart 1, helpers 1); expected FE files = 60; expected Go red set = the TOCTOU flake only. All later gates diff against THIS record, never against memory.

---

**No open questions.** The Emperor's ruling resolves Q1 and moots Q2; the architecture doc states "Decisions pending: none"; every conflict in §4 has an applied ruling. The only decision reserved for the Emperor is the PRIMARY ship authorization, which is a gate in §10, not a planning blocker.
