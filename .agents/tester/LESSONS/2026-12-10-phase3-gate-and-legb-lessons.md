# Phase-3 verification lessons — `/v1/responses` adapter (wi-ac82df5d)

Date: 2026-12-10 · Worktree HEAD `24f79c7` · Tester (leg A gate + leg B real leg)

## Gate (`phase2-gate.sh`)

1. **`mktemp -d /tmp/fe-export-harness/home-gate-XXXXXX` runs BEFORE `mkdir -p "$LOG_DIR"`.** On a machine without `/tmp/fe-export-harness` the mktemp fails, `$HOME` is empty, and ~every e2e test dies with "neither $XDG_CONFIG_HOME nor $HOME are defined". Pre-create the parent (or reorder `mkdir -p` above the mktemp) before the first run.
2. **`tsc-baseline.txt` is a hand-maintained ledger** (`TOTAL_ERRORS=18` / `TOTAL_FILES=9` + per-file counts), not raw tsc output. The script's `grep 'error TS'` parity diff therefore prints **REVIEW** even when parity is exact. Adjudicate with the footer/enumeration (and `src/utils/__tests__/tsc-baseline.test.ts`, which runs in vitest).
3. **`TestEngine_GetOrSelect_TOCTOU_CoolingReverify` fires in full-package context** (~1/10 plain) and passes isolated — QUARANTINE row 10 holds; do not chase it.
4. The gate's step 7 archives **HEAD**; uncommitted *build inputs* = false green. `.agents/`-only dirt is safe (document it), but never run with source/FE/test dirt.

## Disk rule

5. Pinned pattern (fake HOME + real `GOMODCACHE`/`GOCACHE` + `GOPROXY=off` + go1.26 toolchain + `GOTOOLCHAIN=local`) held: module-cache count 3155 files / 492,337,851 B **unchanged** across the gate and the `-race` runs; fake HOME 105 KB (the old leak was ~820 MB). Re-check the cache count after any run; a growth = the pin leaked.

## Leg B — real upstream

6. **`opencode-go` requires `x-opencode-session` attribution** — set in `pkg/providers/openai.go` (~:293, `p.attribution.SessionID`); provider flavour in `pkg/providers/factory.go` (~:126); attribution attached by `providers.AttachOpenCodeGoAttribution` (`pkg/providers/opencodego.go:347`). A direct-provider harness that builds via `NewProviderWithAPIType` but omits the attribution attach gets **400 "Request is missing x-opencode-session"** deterministically (4 such calls burned most of one run's budget). The real proxy path supplies it — a proxy chat request to the same model returned 200. Rule: attach attribution first in any direct-provider leg, and never mistake a harness omission for an upstream limitation.
7. **`api_type` is secondary-only.** A proxy `/v1/chat/completions` request on the primary path does **not** exercise the responses adapter even when the model row says `api_type=responses`. The idle hedge only substitutes when `secondary_upstream_model` is non-empty **and** the primary takes ≥ `IDLE_TIMEOUT` (min 1s; the upstream answered in 0.99s). Do not claim a proxy-level responses pass from a primary-path 200.
8. **Both hosts run without `INTERNAL_ENCRYPTION_KEY` ⇒ credentials are plaintext at rest.** There is no key to move and no ciphertext to decrypt; the R4 "in-pod decryption" degenerates to a read-only SELECT. Proven no-echo path: port-forward → `psql -tA` SELECT → **stdin** of a validating receiver → HTTP POST to the dev admin API. Report only `key_len` + `sha256[:12]`; delete the dev store (it holds the plaintext) after the leg.
9. **Live-row divergence matters:** primary `coding-free2` = `enabled=false`, `subq-savant-1.4-free`; backup = `enabled=true`, `longcat-2.5-free`; `secondary_upstream_model=''` on both. Always read the row before copying.
10. **Dev-store isolation recipe:** `HOME=$(mktemp -d) DATABASE_URL=sqlite:$TMP/dev.db PORT=14321 APPLY_ENV_OVERRIDES=1` (PORT needs the override flag). A fresh DB + `GET /fe/api/models == []` is a clean end-to-end proof that migration 036 applied (the 22-column SELECT fails on a pre-036 schema).
11. The upstream returns reasoning as **summary text**, not encrypted blobs (`reasoning_details_count=0`) — the encrypted-replay arm cannot be proven against this upstream.

## Postgres smoke recipe (no docker)

12. Boot the built binary with `DATABASE_URL=postgres://…/<throwaway>` → migrations run 001→036 on a fresh DB; verify `schema_migrations` row 036 + `models.api_type text NOT NULL DEFAULT ''`. Down = run `036_add_api_type.down.sql` **and** `DELETE FROM schema_migrations WHERE version='036'` (else the runner skips the re-add and every read fails); re-boot to prove re-up. Then `TEST_DATABASE_URL=… go test -run TestStore_APIType_PostgresUpsertConflictPropagates ./pkg/store/database`. Never `ensemble_dev`; always drop the throwaway DB.
