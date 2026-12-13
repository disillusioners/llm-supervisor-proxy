# Credential-group internal shares

**Branch:** `feature/credential-group-weight` → `latest` → `master`
**Migration:** 037 (additive nullable `credential_groups.member_shares_json`)
**Plan:** `.agents/shared/planning/credential-group-weight/plan.md` · **Design:** `architecture-recommendation.md`
**Operator note:** `docs/credential-group-internal-shares.md`

---

## Summary

A credential group can now split **its own** traffic between members by integer
shares: members set 60/40 receive 60%/40% of that group's slice. The group as a
whole is still worth exactly the weight written on the model's group row — not
that weight multiplied by the member count. A group with no shares configured
is byte-identical to the pre-feature behaviour in storage, selection and RNG
stream.

---

## Semantics

```
W_ref = model-level group-ref weight (int, unchanged, >= 1)
S_i   = member i share (int, 0 <= S_i <= 1e9); P = members with S_i > 0; Σ = Σ_{i∈P} S_i

No shares configured  →  w_i = W_ref                 group aggregate = N · W_ref   (byte-identical legacy)
Shares configured     →  w_i = W_ref × S_i / Σ       group aggregate = W_ref        (unit semantics)
```

Two layers: the group ref is **one** weighted entry at the model layer (ref 50
beside a direct credential 50 ⇒ 50/50), and that entry is split internally
(60/40 ⇒ 30/20/50 across the model). No implicit `1/N`.

Implementation shape:

- `EffectiveWeight float64 \`json:"-"\`` on `models.CredentialRef` — in memory
  only, never on the wire, never replacing the `int Weight`.
- `WeightedSelector` gains a **build-time** `floatMode`: when no ref carries an
  effective weight, the int prefix path and its single `rng.Intn` draw run
  byte-identically; when any ref does, a float prefix path runs with one
  `rng.Float64()` draw per pick (no int truncation anywhere).
- The cooldown walk in `binding.go` is dual-pathed on the **same** effective
  basis, so shares do not revert to 50/50 during failover.
- One shared flatten helper (`pkg/models/credflatten.go`) drives both flatten
  twins (store walker and modelscache twin) — the known undecryptable-member
  divergence is injected via a closure and pinned in the parity test.

---

## ⚠️ Mode flip — this is a real traffic change

**The moment shares are set on a group, that group's total contribution becomes
its model weight (previously `W_ref × N`).** A 2-member group at ref weight 50
goes from contributing 100 to contributing 50. Clearing all shares restores the
old behaviour exactly. This is surfaced in the UI (group-form mode note, amber,
conditional on any share being set; model-form effective-distribution readout)
and is stated loudly in the operator note.

---

## Compatibility and rollback

- **Storage: additive only.** One nullable `TEXT` column, no default, no
  backfill. Every existing row reads `NULL` = legacy.
- **No down-runner** exists in this repo, and the pre-037 binary never SELECTs
  or UPDATEs the new column (explicit column lists). **Image-only rollback**
  therefore requires **no schema reversal** — `NULL` rows are byte-identical to
  the pre-037 shape.
- **Mixed versions:** an old binary works against the migrated schema; its
  UPDATE omits the column, so stored shares survive the mixed-version window
  and `members_json` keeps its exact `[]string` shape (an object array was
  rejected for exactly this reason).
- **API: `null` ≡ omitted.** Both decode to a nil pointer. `PUT` with a nil
  pointer **preserves** the stored shares (an old client must never erase
  operator shares); `{}` clears; a populated map replaces. The nil-preserve
  merge runs inside the store's existing write lock — no read-outside-lock
  window.
- **RNG streams:** only models whose group carries shares enter the float path,
  so only those models' RNG streams differ. Every legacy model reproduces the
  pre-change pick sequence exactly (golden-stream test).

---

## Behaviour rules

- Share `0` = **parked**: member stays configured, receives no traffic. Bindings
  to a parked member are dropped by the existing binding-preserve filter.
- **All shares 0** ⇒ 400. **Exact cover** required: a partial map ⇒ 400; an
  unknown key ⇒ 400; outliers (negative, `> 1e9`) ⇒ 400.
- **A skipped or de-duplicated member does not renormalise Σ** — the group
  lands *below* `W_ref` and one WARN is logged. (60/40 with the second member
  skipped ⇒ 37.5/62.5 across the model.)
- **One degrade class, never silent, never drops the group:** non-cover at read
  time, empty participant set (all-zero / all-negative via direct SQL),
  malformed JSON, and Σ overflow all degrade the whole group to legacy
  `W_ref` per member + one WARN — the group still serves.
- `n == 1` bypass untouched: a model resolving to one credential serves it
  directly (and bypasses cooldown — pre-existing, out of scope).

---

## The eight required statements

1. **Two-layer semantics and the mode flip.** The group ref is one weighted
   entry (ref 50 vs direct 50 ⇒ 50/50); shares split that entry internally
   (60/40 ⇒ 30/20/50). Setting shares changes the group's total from
   `W_ref × N` to `W_ref` — a real traffic change, surfaced in the UI.
2. **`null` ≡ omitted on the API.** A nil/absent `member_shares` preserves
   stored shares on PUT and creates a legacy group on POST; `{}` is the
   explicit clear.
3. **Mixed-version compatibility.** Additive nullable column; the old binary
   ignores it and works against the migrated schema; image-only rollback, no
   schema reversal.
4. **RNG scope.** Only share-configured models' RNG streams change; legacy
   models reproduce the prior pick sequence exactly.
5. **No restart needed.** New conversations use the new split immediately;
   pinned conversations move within 30 minutes (or on cooldown / removal).
6. **The `n == 1` bypass.** A model resolving to a single credential serves it
   directly and shares are inert; weights and shares matter only at ≥2 resolved
   credentials.
7. **Old-client membership-edit refusal.** Editing a shares-enabled group's
   membership without resending the full share map is refused with a 400
   exact-cover error — fail-closed by design. Remedy: resend the complete map,
   or clear shares with `{}` first.
8. **PRIMARY ask-back stop.** Ship daoduc (backup) first; the primary is a hard
   stop pending explicit word, with the rollback anchor re-verified at ship
   time. See "Ship plan" below.

---

## Ship plan

1. Merge-forward `origin/latest` into the feature branch (`--no-ff`), re-run all
   gates. `pkg/providers/responses*` is a live fix lane — never touched here.
2. Deploy **daoduc (backup) first** (helm), verify version + image digest,
   catalog parity, `schema_migrations` shows 037, column present.
3. 🛑 **STOP: the primary (`llm.ensem.dev`) is an ask-back.** Do not touch it
   without the Emperor's word. Before asking, attach: daoduc evidence bundle,
   mixed-version proof, probes green, and the **re-verified** primary live
   version / running imageID / registry digest as the rollback anchor ("the
   image live at ship time" — the anchor may have moved).
4. Rollback (either host): previous image only. **No schema reversal** — the
   down SQL is a documentation-only manual artifact; never run `DROP COLUMN` as
   part of a rollback.

---

## Test evidence

All results below are **TBD BY TESTER** — this PR body records the required
evidence, not the results.

| AC | What | Evidence | Result |
|---|---|---|---|
| AC-02 | Two-layer distribution 30/20/50 over N = 200,000 seeded draws, group ref 50 + direct 50, shares 60/40, tolerance ±1.0 pp per bucket | `.agents/tester/RESULTS/ac-02.txt` | TBD BY TESTER |
| AC-02b | Mode-flip reversal: clear shares ⇒ legacy ⅓/⅓/⅓ ±1.0 pp and `floatMode == false` | `ac-02b.txt` | TBD BY TESTER |
| AC-03a–c | Legacy golden stream (≥10,000 picks), exhaustive `pick(r)` for all r ∈ [0,150), equal RNG draw count — fixture `testdata/golden_legacy_stream_3a71ae3.txt` (digest: TBD BY TESTER), seed 42 | `ac-03a.txt` … `ac-03c.txt` | TBD BY TESTER |
| AC-03d | Legacy fixture: `selector.floatMode == false`; no `effective_weight` key in JSON | `ac-03d.txt` | TBD BY TESTER |
| AC-04 | Fractional safety: every participant effective > 0, `Σ effective == W_ref` ±1e-9, W_ref ∈ [1,50], ≤16 members | `ac-04.txt` | TBD BY TESTER |
| AC-05a–h | Park, all-zero 400, exact-cover 400s, read-time non-cover / all-zero / all-negative / malformed / overflow degrade + WARN, group still serves 200 | `ac-05*.txt` | TBD BY TESTER |
| AC-06a–c | Omit preserves, `null` ≡ omitted, store-level atomic preserve | `ac-06*.txt` | TBD BY TESTER |
| AC-07a–c | Migration 037 forward both dialects; mixed-version old-binary proof; PG basis for image-only rollback | `ac-07*.txt` | TBD BY TESTER |
| AC-08a–b | Hot reload without restart (in-process PUT-chain rebuild proof); binding invalidation on share-0 drop | `ac-08*.txt` | TBD BY TESTER |
| AC-09a–b | `snapshotsEqual` compares shares (nil ≡ empty); reconcile fan-out on shares-only delta | `ac-09*.txt` | TBD BY TESTER |
| AC-10a–d | Full Go suite (net-new reds vs Phase-0 baseline = 0); tsc delta = 0; FE suite green; `-race` over `credentiallb` / `store/database` / `modelscache` (known pre-existing TOCTOU flake excepted — re-run to confirm) | `ac-10*.txt` | TBD BY TESTER |
| AC-11 | Browser: drive share inputs + mode note + save + clear; emit `BROWSER: PASS\|FAIL\|UNAVAILABLE — …` | `ac-11.log` + screenshot | TBD BY TESTER |
| AC-13/14/14b | No `effective_weight` wire leak; flatten-twin parity with pinned divergence; deep-copy isolation at every copy site | `ac-13.txt`, `ac-14*.txt` | TBD BY TESTER |

Phase-0 baseline (red set, tsc error/file counts, FE file count) is recorded in
`.agents/tester/RESULTS/2026-12-13-cred-group-weight-baseline.md` — **TBD BY
TESTER**.

---

## Diff surface

- Backend: `pkg/models` (config, credential_group, **new** `credflatten.go`),
  `pkg/store/database` (row/parse/marshal/DTO/snapshots/reconcile, migrations
  037 up+down for both dialects, registry append), `pkg/modelscache` (twin
  delegate + deep copy), `pkg/credentiallb` (selector dual path, binding walk),
  `pkg/ui/server.go` (DTO, request pointer, sibling validator, POST/PUT echo).
- Frontend: `types.ts`, `CredentialGroupForm.tsx`, `CredentialGroupMemberPicker.tsx`,
  `MultiCredentialEditor.tsx` (effective-distribution readout + weight test id),
  pinned tests extended (never loosened), new `MultiCredentialEditor.shares.test.tsx`.
- Docs: this PR body + `docs/credential-group-internal-shares.md`.

**Not touched:** `pkg/providers/responses*` (live fix lane), `pkg/grouplb`
(separate float weight lane for `kind: "group"`), `credentials_json` /
`parseCredentialsJSON`, `members_json` shape, the `n == 1` fast path, the
pre-existing admin-path `scanModels` under `m.mu` hazard.
