# HANDOFF — fallback-chain-sortable-list (llmproxy, sonic Phase A)

Commission: make the admin UI's "Fallback Chain (comma-separated IDs)" an ORDERED, SORTABLE list of known models (Emperor, 2026-12-13). PHASE A ONLY — nothing is pushed; push / master promotion / deploy / dcs pins are held for the leader's Phase B.

- Project: llm-supervisor-proxy (54debc61-f61c-4a59-bc02-2310e560a3a9) — CRITICAL SUBSTRATE.
- Base: origin/latest 4d87388942787ce5bdd33cbd15630f5530b1160e (origin/master 6be3e17 = v212, BOTH hosts live).
- Feature branch: feature/fallback-chain-sortable-list — merge tip 7da3a09294dc381470e13dd592e7978afe44afed (+ the commit adding this handoff).
- Module branch: module/fallback-chain-field @ ed67d558aae2e252366fd26b1bcf5795feeed111 (merged --no-ff, no conflicts).
- Merge proof: `git rev-parse HEAD^{tree}` == module-tip tree == 0cf4a77e96e28f45c3fb56e26f485e4ec4dbe98c; `git diff --stat module/fallback-chain-field..HEAD` = 0 lines. The gated tree IS the merged tree.

## Files touched across modules

Module `fallback-chain-field` (single module; commits 458b306 + ed67d55):
- NEW pkg/ui/frontend/src/components/config/FallbackChainEditor.tsx — the ordered list editor: rows in saved order, add select, per-row remove, move-up/move-down, "unknown model" flag, non-array guards.
- MOD pkg/ui/frontend/src/components/config/ModelForm.tsx — `fallback_chain` state string -> string[]; hydrate `(initialData.fallback_chain ?? []).map(s => s.trim()).filter(Boolean)` (mirrors the old comma-split trim/empty-drop semantics); submit the array verbatim; free-text input replaced by `<FallbackChainEditor>`; label "Fallback Chain".
- NEW pkg/ui/frontend/src/components/config/__tests__/ModelForm.fallbackChain.test.tsx — 7 component tests through the real form.
- MOD pkg/ui/frontend/src/components/config/__tests__/ModelForm.mixed.test.tsx — hermetic `useModels` mock + G3 fetch stub made leak-proof (try/finally mockRestore); NO assertion weakened or removed.
- MOD pkg/ui/frontend/src/components/config/__tests__/ModelForm.apiType.test.tsx — hermetic `useModels` mock (1 line).
- MOD pkg/ui/frontend/src/components/config/__tests__/ModelForm.groupKind.test.tsx — hermetic `useModels` mock (1 line).

Deliberately NOT touched: ModelsTab.tsx, SettingsPage.tsx, groupLane.ts, types.ts, useApi.ts, apiCache.ts, apiFetch.ts, every Go file, pkg/ui/static.

## What changed

The chat ModelForm's fallback chain is no longer free text. It renders as an ordered list in saved order; entries are added only from a select of known IDs (no free-text entry, no duplicates), removed per row, and reordered with keyboard-accessible move-up/move-down buttons (aria-labels, disabled at the ends; no drag-and-drop, no new dependency). Save serializes the SAME wire format — `fallback_chain: string[]` (pkg/ui/server.go:51), array order = list order. FE-ONLY: no API-contract, store, or routing change.

The option set is DERIVED from what the backend accepts, not invented: chat-kind models (kind absent/''/'chat') + group rows whose derived lane is chat or unknown — mirroring `models.ValidateFallbackChainLanes` (pkg/models/group_lane.go:283), which refuses only decision-lane and image-gen-lane groups. The FE lane fold is the existing `groupLane.ts` twin (`buildKindIndex` / `splitGroupsByLane`); rows come from `useModels()` (GET /fe/api/models with no kind filter = all rows incl. groups, cached 'models' key). Chain entries are model ROW IDs — routing appends them to the race list and resolves by ID (pkg/proxy/handler_functions.go:196-206); the UI never offers decision/image-gen rows.

Unknown IDs (present in no known row) still render, flagged "unknown model", removable, and are preserved VERBATIM on save — a silent drop would quietly change live fallback routing. Empty chain saves `[]`. Styling mirrors the form's Tailwind vocabulary (gray-800/900 rows, gray-600/700 borders, text-sm); rows are flex with truncation and the add control is a flex row, so it holds the form's narrowest widths; no new CSS, no new dependency.

Acceptance 8 (every editable surface): ModelForm is the ONLY editable surface (rendered only by ModelsTab). GroupModelForm hard-codes `fallback_chain: []`, ImgGenModelForm omits the key, DecisionModelForm has no such field, RequestDetail's "Fallback Chain:" is read-only, and the copy-model dialog clones server-side — none carries an editable chain, so none was changed.

## What is UNTESTED

- Real-browser leg (the tester's): add / reorder / remove / save in a real browser on a local dev build was NOT executed by this lane — exact recipe below. The component tests exercise the same paths in happy-dom.
- `/fe/api/models/validate` compares chain entries against model NAME (pkg/ui/server.go:2457) while routing resolves IDs — a pre-existing inconsistency observed and left untouched (out of scope); the FE save path does not call that endpoint.
- No Go test suite was run: the change is FE-only and pkg/ui/static is byte-identical, so no Go behaviour can differ. The Go embed build WAS run on the merged tree (below); `make test` remains the leader's/tester's call.
- FE "lint": the repo has NO FE lint tooling (no eslint/prettier config or script in pkg/ui/frontend or the repo root). tsc + vitest are the only static gates; nothing was linted because nothing exists to lint with.
- `useApi.useModels()` still does `setModels(data || [])` VERBATIM — a non-array payload would poison every consumer (SettingsPage included). Pre-existing; NOT fixed here (shared file, second commission queued). See Known risks.

## Known risks

- ROOT CAUSE of the red found at integration (pinned; three-way distinction): NOT a hook regression, NOT pre-existing at base. `ModelForm.mixed.test.tsx` test G3 (:193-223) stubs `globalThis.fetch` to resolve `{ok:true}`; that body is written by `defaultAPICache` under key `'models'` (module-global, TTL 15-30s) and `useModels()` stores it verbatim. G3's own render passes (it sees the initial `[]`); LATER tests in the same file get a cache HIT on the poisoned entry and the new editor iterated `{ok:true}` -> `TypeError: (list ?? []) is not iterable` -> 5s timeouts. PROOF: G3->C3 fails, G4->C3 passes, C3 alone passes, C3+O8+O11 pass; base 4d87388 mixed 12/12 and full suite 59/598 green; the real hook yields an array on EVERY render in isolation. Fixed at the correct layers: hermetic `useModels` mocks in all three ModelForm test files + leak-proof try/finally restore + `Array.isArray` guards at the editor boundary. No assertion weakened. The original coder's "605 passed" claim did NOT reproduce (its run predated the leak-proofing); the fix commit is ed67d55.
- Hook-level normalization is a recommended FOLLOW-UP: `setModels(Array.isArray(data) ? data : [])` in useApi.ts would protect every consumer, not just this form. Out of scope here (shared file; the queued credential-group commission touches neighbouring forms; keep the diff tight).
- Option-set drift: if the backend's fallback-chain lane rules change (`ValidateFallbackChainLanes`), the FE option set must follow — the same mirror discipline as groupLane.ts (ADR-19).
- Bundle staleness is INTENTIONAL: pkg/ui/static is byte-identical (zero-mod). CI rebuilds the FE in the Dockerfile (stage 1, `npm run build`), so the shipped image carries the new UI; a local `go build` embeds the committed (older) bundle — use the vite dev recipe for the browser proof. Do NOT commit a rebuilt static in this lane.
- Merge/integration: single module, no conflicts; the merged tree is byte-identical to the gated module tree (tree sha 0cf4a77e...). The only cross-file seam is ModelForm's new `useModels()` consumer, covered by the hermetic mocks and the boundary guard.
- A SECOND commission (credential-group weight support) is queued behind this one and will likely touch neighbouring forms — re-verify ModelForm.tsx and the three test files for contention before it starts.
- Worktrees still hold node_modules (gitignored, ~136M each) so gates can be re-run in Phase B without a fresh install; remove them if disk pressure demands.

## How to verify

Automated legs (run on the MERGED tree; from pkg/ui/frontend):
```
npm ci --no-audit --no-fund
npx vitest run src/components/config/__tests__/ModelForm.fallbackChain.test.tsx   # 7 tests
npx vitest run src/components/config/__tests__/ModelForm.mixed.test.tsx           # 12 tests
npx vitest run                                                                     # 60 files / 605 tests
npx tsc --noEmit                                                                   # 18 errors / 9 files; per-file == tsc-baseline.txt
git status --porcelain pkg/ui/static                                               # empty (zero-mod)
```
Gate evidence on ed67d55 (RE-RUN BY THE INTEGRATOR, not just the coder): mixed 12/12; fallbackChain 7/7; full suite 60 files / 605 tests, exit 0, zero FAIL markers; tsc 18 errors / 9 files with a per-file histogram IDENTICAL to tsc-baseline.txt (ModelForm.tsx=1, new files 0); static zero-mod; Go embed build on the merged tree (`go build -p 1 -o /tmp/... ./cmd`) exit 0, 27,342,443-byte binary. Base for contrast: 4d87388 mixed 12/12, full 59 files / 598 tests green.

Real-browser recipe (local dev build; nothing to push):
```
# terminal 1 — vite dev server (serves the NEW source; /fe/api proxied to :4123 per vite.config.ts)
cd pkg/ui/frontend
npm ci --no-audit --no-fund
npm run dev -- --port 5172

# terminal 2 — Go API on 4123 with an ISOLATED HOME (never the real ~/.config)
mkdir -p /tmp/llmproxy-dev-home
cd <repo-root>
PATH="$HOME/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin:$PATH" \
GOTOOLCHAIN=local HOME=/tmp/llmproxy-dev-home PORT=4123 go run ./cmd

# browser: http://localhost:5172/ui/ -> Settings -> Text -> Models -> Edit (or Add) a chat model
#   expect: Fallback Chain rows in saved order; a select listing ONLY chat models and
#   chat/unknown-lane groups (no decision/image-gen rows, no duplicates); up/down move,
#   x remove, "unknown model" flag on an unrecognized saved id; Save -> DevTools Network shows
#   fallback_chain as a JSON array in list order (POST/PUT /fe/api/models).
```

## Bash-raises used

none — every command ran under the 600 s default; no raises requested or consumed.

## Complexity self-assessment

low — one self-contained FE module (a new editor component + form wiring + tests), no API-contract/store/routing change, no new dependency. No handover raised. The integration-time test red was diagnosed to its layer (test-file cache poisoning — not a hook regression, not pre-existing) and fixed in the owning module; the verdict stays low.

## Worktree census (Phase A close-out)

- Task tree: /home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-fallback-chain-sortable-list — feature/fallback-chain-sortable-list, clean.
- Module tree: /home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-fallback-chain-field — module/fallback-chain-field @ ed67d55, clean.
- KV rows registered: wt.claim.fallback-chain-sortable-list, wt.claim.fallback-chain-field, wt.active.module-fallback-chain-field.b80e5343.
- Close Gate DEFERRED to Phase B by design: G1 (tip must be an ancestor of origin/latest) cannot hold while the push is held. No tree removed, no branch deleted, no KV row dropped. Phase B runs the Close Gate after its landing sequence.
- Diagnostic scratch (/tmp/fc-probe and run logs) removed; build scratch removed; no shared caches touched.
