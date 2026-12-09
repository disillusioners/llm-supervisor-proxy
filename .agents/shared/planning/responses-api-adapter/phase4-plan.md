# Phase 4: Ship — latest → master → CI → deploy daoduc (backup first) → dcs pin; PRIMARY HELD

**Commission:** wi-ac82df5d · **Worktree:** `…-wt-responses-api-adapter` · **Base:** `feature/responses-api-adapter` off `latest@298d1c7a`
**Sources:** `.github/workflows/docker-ci.yml`, `.agents/tester/phase2-gate.sh`, project deploy authorization (POK / project metadata), `research-backend-binding.md` §2 (migration additivity).

> **HARD FENCES (non-negotiable):**
> 1. No live-store config writes (models/credentials/tokens rows) — this ship is code + additive migration only.
> 2. No paid upstream spend.
> 3. **No primary deploy** — `llm.ensem.dev` is the LIVE ensemble lane; **do NOT deploy it**. Report the hold.
> 4. Deploy order: **backup daoduc first**, gate on health, then (primary is HELD, not deployed).
> 5. dcs pins: **two-step, daoduc-first — ONLY the daoduc step** (primary pin held).
> 6. Rollback anchor recorded BEFORE deploy; migration additive ⇒ image-only rollback.

---

## Objective

Promote the verified feature through the release topology and deploy **only to the backup host (daoduc)**, keeping the primary (live ensemble lane) untouched, with the daoduc dcs pin pushed and the primary hold reported.

---

## Pre-merge gates

| # | Gate | Detail |
|---|------|--------|
| G1 | **`phase2-gate.sh <worktree>` GREEN** | All 7 steps pass on the feature branch before any merge (Phase 3 Leg A). No merge on a red gate |
| G2 | **Branch/tree invariants** | `feature/responses-api-adapter` merges into `latest` (`--no-ff`); `latest` into `master` (`--no-ff` zero-content promo); verify `tree(promo) == tree(latest)` and exact parents (p1 = prior master tip, p2 = latest tip) per the landing recipe (research-frontend/POK git topology) |
| G3 | **Version = CI run number** | CI injects `github.run_number` as `APP_VERSION` (`docker-ci.yml`); record the expected version number = the CI run this push triggers |

---

## Ordered ship steps

| # | Step | Command / check | Verification |
|---|------|-----------------|--------------|
| S1 | **Merge feature → latest** | `git merge --no-ff feature/responses-api-adapter` into a `latest` worktree; `git push origin <sha>:refs/heads/latest` | `origin/latest` tip updated; tree identity sane |
| S2 | **Promote latest → master** | `git checkout --detach origin/master`; `git merge --no-ff origin/latest`; **gate exact parents** (p1 = prior master tip, p2 = latest tip) and **tree identity** `tree(promo) == tree(latest)`; `git push origin <promo-sha>:refs/heads/master` | CI fires (`docker-ci.yml` on push to master); record the promo sha |
| S3 | **WAIT for CI build** | Do not proceed until the image job completes green | CI run green; note `run_number` (= new version) |
| S4 | **Verify image digest (registry-side)** | Resolve the pushed tag → registry digest; confirm it matches the built image | Tag→digest match recorded (image ID/digest) |
| S5 | **Deploy daoduc (BACKUP FIRST)** | Helm rollout on daoduc to the new digest | Rollout completes; pod healthy |
| S6 | **Quick probe `llm.daoduc.org`** | `GET /healthz` + a representative request; confirm `/fe/api/version` == new version | Probe green; version matches |
| S7 | **daoduc dcs pin (two-step, daoduc-first — ONLY this step)** | Push the daoduc pin per the standing two-step ritual | daoduc pin recorded |
| S8 | **PRIMARY HELD — do NOT deploy `llm.ensem.dev`** | No rollout on primary | Report the hold explicitly |
| S9 | **Rollback anchor recorded** | daoduc + primary current digests; 036 additive ⇒ image-only | Anchor table recorded |

---

## Verification checklist per step

- **S2:** parents and tree identity asserted (promo != content change); CI triggered.
- **S3:** CI green; version number captured.
- **S4:** tag resolves to the built digest registry-side (not just local) — `pipeline-02` POK.
- **S5:** daoduc helm revision bumped; rollout restarts bounded; both canaries/health 200.
- **S6:** `llm.daoduc.org/healthz` 200; `llm.daoduc.org/fe/api/version` == new version; a chat completion through daoduc returns 200 (CC path unchanged).
- **S7:** daoduc pin push confirmed.
- **S8:** assert primary rollout count unchanged / no deploy command issued for `llm.ensem.dev`.

---

## Report items (Phase 4 completion report)

1. **D-1 statement:** `api_type` lives on the SECONDARY binding; primary path byte-identical; default `chat_completions`.
2. **Primary placement one-line follow-up:** applying `api_type=responses` to the PRIMARY upstream is a one-line follow-up **awaiting the Emperor's ruling** (out of scope here).
3. **Real-leg result:** the Leg-B outcome including the **wire-shape** result (responses accepted OR parity/baseline) — restated from Phase 3, Leg B.
4. **Any live-smoke question:** e.g., whether the Emperor wants a follow-up live smoke on primary, or a controlled canary, given primary is held.
5. **Deploy evidence:** promo sha, CI run_number/version, image digest, daoduc helm revision, probe outputs, dcs pin sha.

---

## Risks (phase-scoped)

| # | Risk | Impact | Mitigation |
|---|------|--------|------------|
| P4-R1 | Primary accidentally deployed | Critical | S8 explicit hold; no `llm.ensem.dev` command; assert rollout unchanged |
| P4-R2 | Digest mismatch (tag vs built) | High | S4 registry-side verify before deploy |
| P4-R3 | Merge topology wrong (content promo) | High | G2 exact-parents + tree-identity gate |
| P4-R4 | daoduc unhealthy after rollout | High | S5/S6 gate on health + probe; image-only rollback armed |
| P4-R5 | dcs pin pushed for both hosts by habit | High | S7 explicitly daoduc-only |
| P4-R6 | Migration rollback attempted with reverse-migration-first (wrong) | Medium | 036 additive ⇒ image-only; this rule applies only to pre-034 |

---

## Exit Criteria

- `phase2-gate.sh` green on the feature branch (pre-merge).
- latest and master advanced with correct topology; CI green; digest verified.
- daoduc deployed and healthy; `llm.daoduc.org` probe green at the new version.
- daoduc dcs pin pushed (two-step, daoduc-first, daoduc only).
- **Primary NOT deployed; hold reported.**
- Rollback anchor recorded; report items 1-5 delivered.

---

## Rollback

- **Runtime:** omit/clear `api_type` on any model → chat-completions wire (no behaviour change).
- **Schema:** migration 036 additive (`TEXT NOT NULL DEFAULT ''`); down drops the column; Go fields untouched ⇒ **image-only rollback** to the pre-036 image is safe (extra column ignored, reads coalesced).
- **Deploy:** roll daoduc back to the recorded anchor digest (helm). Primary untouched throughout.
