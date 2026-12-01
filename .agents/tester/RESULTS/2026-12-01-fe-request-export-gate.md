# Feature Gate — Descoped Request-Export (feature/fe-request-export)

**Date:** 2026-12-01 · **Pack:** `fe_request_export_browser_gate` · **Verdict:** ✅ **PASS — NET-NEW REDS = 0**

| | |
|---|---|
| **Base anchor** | `6486dfe5` (= `origin/latest` tip at gate time) |
| **Feature tip** | `1ab2e02` — `feat(ui): download request as JSON (byte-faithful, no redaction)` |
| **Gate-note commit** | `8337418` — `test(ui): register request-export browser gate + durable admin-UI harness` |
| **Commits base→tip** | 5 (`afa66ec`, `310dea6`, `f038e51`, `7ce343c`, `1ab2e02`) |

**What was gated:** the Emperor-descoped export — ONE button on the request-detail view that
downloads the IN-MEMORY record as JSON, **byte-faithfully, with NO redaction**. The redaction
machinery from `afa66ec`/`310dea6`/`f038e51`/`7ce343c` was **removed** by `1ab2e02`.

---

## 1. Commands and decisive results

| Step | Command | Result | Decisive |
|---|---|---|---|
| S1 | `go build -o /tmp/phase2-cmd ./cmd` | **PASS** exit 0 | 27,200,684 B, sha256 `e28d363d…` |
| S2 | `go vet ./...` | **PASS** | **EMPTY — clean** |
| S3 | `go test -count=1 -timeout 240s ./...` | **PASS-equivalent** exit 1, 182s | 46 pkgs: 41 ok / 1 FAIL / 4 no-test-files |
| S4 | `cd pkg/ui/frontend && timeout 300 npx vitest run` | **PASS** exit 0, 17s | **55 files / 574 tests / 0 failed / 0 skipped** |
| S5 | `cd pkg/ui/frontend && timeout 240 npx tsc --noEmit` | **PASS** exit 2 (expected) | **18 errors / 9 files — EXACT parity**; baseline sha `1bc60a57…` unchanged |
| S6 | `GOFLAGS=-count=1 timeout 300 make test` | **PASS-equivalent** exit 2, 174s | 6 import guards + census `44/45 — OK` |
| S7 | `npm run build` ×2 in a `git archive` scratch copy | **PASS** | committed == rebuilt **byte-identical**; **4** static entries; CSS `index-C-42om3P.css` preserved; all stale assets gone; `TestEmbedStatic` ok |

Notes: S1's binary **differs from base** (`27,196,484 B` / `ba07d36f…`) because `//go:embed`'d
`pkg/ui/static` legitimately changed — **expected, not drift**. S6 exits **2** (GNU make
recipe-failure code), not 1/124 — judge the recipe, not the code.

---

## 2. FAILED-set comparison — the deliverable

```
BASE FAILED SET (6486dfe5):
  github.com/disillusioners/llm-supervisor-proxy/pkg/mcp/TestHandleTestMCPServerDirect_RedirectToLocalhostBlocked
  github.com/disillusioners/llm-supervisor-proxy/pkg/mcp/TestHandleTestMCPServerDirect_RedirectToPrivateIPBlocked

FEATURE FAILED SET (1ab2e02):  IDENTICAL — the same two tests
EXTRAS   (in feature, not base):  NONE
MISSING  (in base, passed here):  NONE

>>> NET-NEW REDS = 0 <<<
```

Both are the QUARANTINE-documented deterministic third-party failures (`handlers_api_test.go:1864` /
`:1904`) — httpbin.org now returns a server-side **403 text/plain** for internal-address redirect
targets *before* the proxy's `CheckRedirect` classifier runs. S6's failed set **==** S3's,
diff-verified after normalising durations. All other quarantined candidates PASSED.

**Hermeticity:** real-home `~/.config/llm-supervisor-proxy/config.json` md5 `5234b626…` /
sha256 `68a06693…` / mtime `2026-10-18 06:08:16` **byte-identical before and after** every Go run;
the quarantined HOME received its own `config.json` with `port: 4321` (the `pkg/config` default,
**not** the leaked daemon `PORT=9797`) — proving the rewrite was redirected, not merely absent.

---

## 3. Browser evidence — (a)–(e), two independent runs

Harness: `.agents/tester/harness-feature.mjs` (playwright-core@1.60.0 + chromium rev=1223, zero-install).

| # | Assertion | Run 1 (`22a74558…`) | Run 2 (`a977478a…`) |
|---|---|---|---|
| **(a)** | real download event fires | PASS — `blob:…`, `failure()=null`, 759 B | PASS — same |
| **(b)** | `suggestedFilename === request-<FULL-uuid>.json` | PASS — `request-22a74558-b436-4ff1-8552-fa6babbdfa15.json` | PASS — `request-a977478a-b092-4c43-8633-483ee6c5b51a.json` |
| **(c)** | bytes deep-equal `GET /fe/api/requests/{id}` | PASS — `differingPaths=[]` | PASS — `differingPaths=[]` |
| **(d)** | NO `[REDACTED]` marker | PASS — absent; planted secrets **present** | PASS — same |
| **(e)** | page-scoped request delta on click | PASS — `[]` | PASS — `[]` |

exit 0 / 3.471s and exit 0 / 3.161s — identical verdicts both runs.

**Export byte format:** `JSON.stringify(record, null, 2)` with **NO trailing newline** (last byte
`7d` = `}`). 759 B. Independently re-parsed and re-hashed, not trusted from the harness verdict.

**Non-vacuity PROVEN:** the same harness goes **RED** on (b)/(c)/(d) against the redaction build
`7ce343c` — (b) got the 8-char slice `request-803608cf-2026-12-01T18-05-47-…Z.json`, (c)
`$.messages[0].content` scrubbed to `[REDACTED]`, (d) marker present; (a)+(e) PASS there too.
The assertions detect the old behaviour rather than rubber-stamping the current one.

**Observability limits (stated, not overstated):**
- **(c)** — both sides' bytes are directly observed, but the *equality judgment* is the harness's
  `deepDiff`, not a playwright API.
- **(e)** — **page-scoped**. `page.on('request')` sees only this page/context. Verified **no service
  worker exists** (zero `serviceWorker`/`workbox`/`registerSW` across `src/`, `vite.config.ts`,
  `package.json`, and the built `pkg/ui/static/`), so no out-of-band channel could hide a re-fetch.
- **(a)** — proves the pipeline fired for the anchor; byte provenance comes from (c)/(d).

---

## 4. Five-line conformance — 5/5 PASS (file:line from the feature worktree)

| # | Line | Verdict | Evidence |
|---|---|---|---|
| 1 | **No re-fetch** | **PASS** | `RequestDetail.tsx:729-738` — `handleExport` passes the already-held `detail` prop (`:734`), no id/URL/fetch. Zero `fetch(`/`apiFetch` in the export module (its one grep hit is a header **comment**). Detail endpoint `server.go:556-572` does one `store.Get(id)` and encodes the **whole** record at `:571` — **no paging** (contrast list endpoint `:504`/`:528`, default 50 `:428`, clamp 200 `:429`) ⇒ the in-memory object **is** the complete payload. |
| 2 | **Byte-faithful** | **PASS** | `exportRequest.ts:50` `JSON.stringify(record, null, 2)`, no trailing newline; Blob `:71`. Token-shape grep (`sk-`,`Bearer`,`eyJ`,`ghp_`,`xox`,`AKIA`,`AIza`) → **zero hits**. The only `replace(` is `:30`, filename-charset sanitation — shapes the *filename*, never content. **No redaction logic remains.** |
| 3 | **No backend route** | **PASS** | `git diff --name-status 6486dfe5..1ab2e02` → **zero `.go` files**, zero `k8s/`, zero `.github/`. The two `fe/api` hits in added lines are a header comment and the rebuilt bundle's *pre-existing* calls. |
| 4 | **Detail view only** | **PASS** | Only `RequestDetail.tsx` (+31) and `exportRequest.ts` (+88) in source. `RequestList.tsx` **absent from the diff**. Button reachable only past both guards (`:856` loading, `:866` `if (!detail)`). |
| 5 | **Touched-spec tests** | **PASS** | filename `exportRequest.test.ts:25`, byte-for-byte content `:37`, download triggered `:63`, negative `:76`; component-level negative `RequestDetail.export.test.tsx:25`. **No redaction tests remain** (only 2 negation comments). |

**Final cumulative diff (base→tip):** `8 files changed, 365 insertions(+), 28 deletions(-)`.
Shipped module **88 LOC**; tests **83 + 57** (+78 shared mock helper, not a test file).

---

## 5. Security posture (recorded, not a defect)

Export is a **faithful dump of the in-memory record — all credentials in it reach the exported
file BY DESIGN**, per the Emperor's descope. This is an **accepted risk, not a defect**, and
assertion (d) now *requires* the absence of `[REDACTED]`. The earlier redaction findings
(P3/P4 encoded-JSON leak; AIza/hex/short-`sk-` residual set) were measured against the
`afa66ec`/`7ce343c` **redaction** builds and are **MOOT** — that design no longer exists.

---

## 6. Notices carried to the orchestrator (all LEFT UNCHANGED in this lane)

**Stale tsc counts — three places disagree; measured truth is 18 errors / 9 files, and only the
`tsc-baseline.txt` footer is authoritative:**

| Location | Claims | Status |
|---|---|---|
| `.agents/tester/rules/ensure.md:7` | "26 errors in 11 files" | **user-owned — not modified** |
| `test/packs/build_gate_test.sh:4-8` | "30 errors in 11 files" | **developer-owned — not modified** |
| `fe-ship-gate` skill | hardcoded `TOTAL_ERRORS=19` | **Tier-3 fix job already filed by the developer** |

**Also:** `.agents/tester/phase2-gate.sh:46` originally hardcoded a `node_modules` path into the
now-removed scratch base worktree; fixed in the follow-up commit to resolve the repo's own
`pkg/ui/frontend/node_modules` from the script's location, env-overridable.
