# Phase 4: Ship — latest → master → CI → deploy daoduc (backup first) → dcs pin; PRIMARY HELD

**Commission:** wi-ac82df5d · **Worktree:** `…-wt-responses-api-adapter` · **Base:** `feature/responses-api-adapter` off `latest@298d1c7a`
**Sources:** `.github/workflows/docker-ci.yml`, `.agents/tester/phase2-gate.sh`, project deploy authorization (POK / project metadata), `research-backend-binding.md` §2 (migration additivity), `architecture-recommendation.md` (AR §9 — ship/rollback corrections B11 + N8/N10). **Leader ruling #2 (binding): proceed S1–S4; GATE S5 on the pre-flight below; never force a rollout on a degraded pool under `Recreate`.**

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
| G2 | **Branch/tree invariants** | `feature/responses-api-adapter` merges into `latest` (`--no-ff`); `latest` into `master` (`--no-ff` zero-content promo); verify `tree(promo) == tree(latest)` and exact parents (p1 = prior master tip, p2 = latest tip) per the POK git-topology landing recipe |
| G3 | **Version = CI run number** | CI injects `github.run_number` as `APP_VERSION` (`docker-ci.yml`); record the expected version number = the CI run this push triggers |

---

## Ship premise (B11 — replaces the coexistence assumption)

**daoduc does NOT roll — it recreates.** The chart renders `strategy: Recreate` when internal OAuth2 is enabled (`k8s/templates/deployment.yaml:19-24` conditional; daoduc runs OAuth2 live → `internalOAuth2.strategy: Recreate` `values.yaml:175`), with `maxSurge: 0` and `replicaCount: 1` (`values.yaml:3`) ⇒ **the old pod is killed BEFORE the new one starts — there is no old/new coexistence** (matches the recorded v209 outage shape). Consequences:
- **A failed boot migration = FULL daoduc outage**, not a stalled rollout ("the rollout stalls while the old pod serves" is false — `maxUnavailable` is not a chart knob).
- **Recovery = `helm rollback`** — itself a second Recreate (~23s + image pull).
- The `ALTER TABLE` lock concern is bounded anyway: one client on a ~36-row table with a catalog-only default; the periodic-reconcile write-mutex note is moot (the reconciler starts AFTER `InitializeAll` — `main.go:131` vs the cache PRIMING at `main.go:217` (`modelscache.NewCachedModelsConfig` — cite corrected per Approver; the reconciler itself starts later, process-local). The two hosts do NOT share one Postgres — the primary stays at 035 untouched.

## S5 entry condition — PRE-FLIGHT GATE (leader rulings #2 + R3/R5, binding)

**S1–S4 proceed unconditionally (merge/promote/CI/digest). S5 (daoduc deploy) is GATED on ALL of the following, IN AC-SHIP-1's ORDER (Approver note — order aligned):**
0. **(S5a FIRST) Rollback anchor = the VERIFIED-RUNNING daoduc state recorded** (R5; an unverified/never-run revision is NOT an anchor) — if daoduc is down/unhealthy or the node pool is degraded at pre-flight → **HOLD S5 and escalate to the Emperor** (node recovery = external human action, `never_auto_ask_back`);
1. **PG dialect smoke PASS ON FILE** (R3 — phase3 A5 / requirements AC-SCH-3 + AC-PG-1: throwaway PG ran migrations 036 up+down + strict-read smoke; NEVER `ensemble_dev`, never any live DB; unreachable ⇒ HOLD S5 and escalate — "PG-unverified at S5" is not an accepted residual risk under `Recreate`);
2. **`internalOAuth2.enabled=true` confirmed** on daoduc (the Recreate rendering depends on it);
3. **`helm template` render diff** — ONLY the image differs (no accidental value drift);
4. **`kubectl get nodes` healthy** — the k3s-agent-x8 Hetzner node outage (recorded at the v210 milestone) must be resolved; with `replicaCount: 1` + Recreate there is NOWHERE to schedule on a degraded pool;
5. **the anchor image digest resolvable** registry-side (the recorded S5a digest is the rollback target).

**If ANY pre-flight item fails: HOLD S5 and report — never force a rollout on a degraded pool under `Recreate`. Failures escalate to the Emperor** (node recovery = external human action, `never_auto_ask_back`).

---

## Ordered ship steps

| # | Step | Command / check | Verification |
|---|------|-----------------|--------------|
| S1 | **Merge feature → latest** | `git merge --no-ff feature/responses-api-adapter` into a `latest` worktree; `git push origin <sha>:refs/heads/latest` | `origin/latest` tip updated; tree identity sane |
| S2 | **Promote latest → master** | `git checkout --detach origin/master`; `git merge --no-ff origin/latest`; **gate exact parents** (p1 = prior master tip, p2 = latest tip) and **tree identity** `tree(promo) == tree(latest)`; `git push origin <promo-sha>:refs/heads/master` | CI fires (`docker-ci.yml` on push to master); record the promo sha |
| S3 | **WAIT for CI build** | Do not proceed until the image job completes green | CI run green; note `run_number` (= new version) |
| S4 | **Verify image digest (registry-side)** | Resolve the pushed tag → registry digest; confirm it matches the built image. **N8: multi-arch INDEX tags (`docker-ci.yml:140-141`) — verify the tag→INDEX digest, never a per-arch child; later compare the daoduc pod's `imageID` to the INDEX digest** | Tag→INDEX-digest match recorded |
| S5a | **Record the rollback anchor (R5 — BEFORE any deploy)** | Capture the **VERIFIED-RUNNING daoduc state**: current helm revision + image digest + a passing health probe — an anchor that has never run is not an anchor | Anchor table recorded; feeds pre-flight items 0 and 5 |
| S5 | **Deploy daoduc (BACKUP FIRST) — GATED on the pre-flight above** | Pre-flight (**5 items**) green → Helm rollout on daoduc to the new digest; pre-flight failed → **HOLD + escalate** | Rollout completes; pod healthy; **under `Recreate` expect the old pod to terminate first — a failed boot = outage, see the ship premise** |
| S6 | **Post-deploy probe — TWO tracks (Approver iteration 002 leader ruling)** | **Track 1 — EDGE** (proves edge + serving end-to-end): `GET https://llm.daoduc.org/v1/models` → **200** (`/v1` IS routed by `ingress-public.yaml:54`; `/v1/models` is PUBLIC BY DESIGN — unauth 200 expected, not a leak). **Track 2 — POD-DIRECT** (`kubectl port-forward` to the pod, then): `/healthz` → 200; `/fe/api/version` → the new version string; `/ui` index → the new `index-<hash>.js` bundle hash (T2.11). **`/healthz` is on NEITHER ingress** (`ingress-public.yaml:46-55` routes `/oauth2` + `/v1`; `ingress-protected.yaml:41-56` routes `/` Exact + `/ui` + `/fe/api` — zero `healthz` routes) so an edge `/healthz` probe would 404 in every mode and read as failure whatever the deploy health. Pod-direct sidesteps the OAuth-gating question entirely (do NOT claim `/fe/api/version` is edge-gated — unconfirmed; the daoduc edge proxy is parked per the 2026-12-07 operating record). A **free-tier model call ONLY if it requires no live-store CONFIG-row write** (models/credentials/tokens rows). **The responses path is NOT exercised on daoduc** — flipping a live model's `api_type` is a live-store CONFIG-row write = `never_auto_ask_back` | **Pod-direct `/healthz` is an UNCONDITIONAL 200 (`cmd/main.go:677-680`) — readiness does NOT prove migrations ran**; a crash-looping pod is marked unready only after ~25s (`initialDelaySeconds: 10` / `failureThreshold: 3` / `periodSeconds: 5`, `values.yaml:80-87`) — watch the pod, not just the probe |
| S7 | **daoduc dcs pin (two-step, daoduc-first — ONLY this step)** | Push the daoduc pin per the standing two-step ritual | daoduc pin recorded |
| S8 | **PRIMARY HELD — do NOT deploy `llm.ensem.dev`** | No rollout on primary | Report the hold explicitly |

---

## Verification checklist per step

- **S2:** parents and tree identity asserted (promo != content change); CI triggered. **G3 note:** CI's `go test ./... || echo` is swallowed (`docker-ci.yml:104`) — the ONLY real test gate is local (G1); CI `go-version: '1.24'` (`:86`, corrected per Approver) against the `go 1.26` module relies on toolchain download.
- **S3:** CI green; version number captured.
- **S4:** tag resolves to the built **INDEX** digest registry-side (not just local, not a per-arch child) — `pipeline-02` POK + AR N8.
- **S5a:** anchor = the **verified-running** daoduc state (revision + digest + passing probe) — recorded BEFORE the deploy (R5).
- **S5:** **pre-flight 5/5 green FIRST** (OAuth2 confirm + render diff + node health + verified anchor + **PG smoke**); daoduc helm revision bumped; rollout completes under `Recreate` (old pod killed first — watch for a boot-migration failure ⇒ full outage ⇒ `helm rollback`); both canaries/health 200.
- **S6:** **Track 1 (edge):** `https://llm.daoduc.org/v1/models` → 200 (public by design — unauth 200 expected, not a leak). **Track 2 (pod-direct via `kubectl port-forward`):** `/healthz` → 200 (**unconditional — verify the pod is not crash-looping**, ~25s unready signal); `/fe/api/version` == new version; `/ui` index **bundle hash** matches the T2.11-committed `index-<hash>.js`. **NO `llm.daoduc.org/healthz` edge probe** (on neither ingress — would 404 and read as failure). **NO responses-path exercise on daoduc** (a live `api_type` flip = live-store CONFIG-row write = forbidden); free-tier model call only if it writes nothing to the live-store CONFIG rows.
- **S7:** daoduc pin push confirmed.
- **S8:** assert primary rollout count unchanged / no deploy command issued for `llm.ensem.dev`.
- **N10 (record for the next rollout):** `terminationGracePeriodSeconds` is unset (k8s default 30s) while `srv.Shutdown` uses a 5s context (`main.go:621-623`) against a `writeTimeout` up to 30 min (`:509-517`) ⇒ in-flight SSE streams are cut at 5s on every Recreate — **pre-existing, unrelated to the 22-column change; do not blame the schema**.

---

## Report items (Phase 4 completion report)

1. **D-1 statement:** `api_type` lives on the SECONDARY binding; primary path byte-identical; default `chat_completions`.
2. **Primary placement follow-up (W12 — stated precisely, both halves):** the FE part is genuinely one line (the component is placement-agnostic), **BUT a Primary flag needs real backend plumbing** — a new column ⇒ the full 21→22-style lock-step (14 SELECT literals, scans, binds, DTO) + FE payload enumerations. **Both halves await the Emperor's word** (out of scope here).
3. **Real-leg result:** the Leg-B outcome including the **wire-shape** result (responses accepted OR parity/baseline) **and the live-row reconciliation** (B2 read the live row; any ADDENDUM-2 discrepancy stated) — restated from Phase 3, Leg B.
4. **Any live-smoke question:** e.g., whether the Emperor wants a follow-up live smoke on primary, or a controlled canary, given primary is held.
5. **Deploy evidence:** promo sha, CI run_number/version, INDEX image digest, daoduc helm revision, probe outputs, **bundle hash**, dcs pin sha.

---

## Risks (phase-scoped)

| # | Risk | Impact | Mitigation |
|---|------|--------|------------|
| P4-R1 | Primary accidentally deployed | Critical | S8 explicit hold; no `llm.ensem.dev` command; assert rollout unchanged |
| P4-R2 | Digest mismatch (tag vs built) | High | S4 registry-side verify before deploy |
| P4-R3 | Merge topology wrong (content promo) | High | G2 exact-parents + tree-identity gate |
| P4-R4 | **daoduc boot-migration failure ⇒ FULL backup-host outage** (`Recreate`, `maxSurge: 0`, `replicas: 1` — no old/new coexistence; recovery = `helm rollback`, itself a second Recreate) | High | S5 pre-flight gate (render diff + node health + verified anchor + **PG smoke**); post-deploy pod watch (~25s unready signal); image-only rollback armed; **never force the rollout on a degraded pool** |
| P4-R5 | dcs pin pushed for both hosts by habit | High | S7 explicitly daoduc-only |
| P4-R6 | Migration rollback attempted with reverse-migration-first (wrong) | Medium | 036 additive ⇒ image-only; this rule applies only to pre-034 |
| P4-R7 | Degraded k3s-agent-x8 pool ⇒ pod unschedulable after the old pod is killed | High | Pre-flight item 3 (`kubectl get nodes`) — HOLD S5 and escalate (node recovery = external human action, `never_auto_ask_back`) |
| P4-R8 | Per-arch child digest verified instead of the multi-arch index ⇒ wrong-image deploy | Medium | S4 verifies the tag→INDEX digest; compare pod `imageID` to the index digest (N8) |
| P4-R9 | **PG-dialect failure invisible to the gate** (`phase2-gate.sh:39` unsets `DATABASE_URL`, never sets `TEST_DATABASE_URL` — PG tests skip) ⇒ a PG-only 036 defect ships under `Recreate` | High | Pre-flight item 5 (R3): throwaway-PG migrations 036 up+down + strict-read smoke (phase3 A5); unreachable ⇒ HOLD S5 and escalate |

---

## Exit Criteria

- `phase2-gate.sh` green on the feature branch (pre-merge).
- latest and master advanced with correct topology; CI green; **INDEX digest** verified.
- **S5 pre-flight 5/5 green** (OAuth2-enabled confirm, render diff image-only, node pool healthy, **verified-running anchor recorded BEFORE the deploy**, **PG smoke green**) — or S5 HELD and escalated.
- daoduc deployed and healthy (pod not crash-looping); **S6 two-track probe green (edge `/v1/models` 200 + pod-direct `/healthz`/`/fe/api/version`/bundle hash)** — no edge `/healthz` (on neither ingress); no responses-path exercise.
- daoduc dcs pin pushed (two-step, daoduc-first, daoduc only).
- **Primary NOT deployed; hold reported.**
- Rollback anchor recorded **before** the deploy; report items 1-5 delivered.

---

## Rollback

- **Runtime:** omit/clear `api_type` on any model → chat-completions wire (no behaviour change).
- **Schema:** migration 036 additive (`TEXT NOT NULL DEFAULT ''`); down drops the column (+ the `schema_migrations` operator note, S10); Go fields untouched ⇒ **image-only rollback to the pre-036 image is safe** — safety comes from the explicit old column lists (old INSERTs hit `DEFAULT ''`, old UPDATEs preserve `api_type`), not from the coalesce wrappers.
- **Deploy:** roll daoduc back to the recorded anchor digest (`helm rollback` — a second Recreate, expect ~23s + pull; in-flight SSE cut at 5s per N10). Primary untouched throughout.
