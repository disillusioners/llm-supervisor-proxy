# Sonic Tester Results — fallback-chain-sortable-list

Verdict: TEST: PASS (integration gates green; real-browser leg PASS via Chromium CDP)

## Worktree under test
- Path: /home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-fallback-chain-sortable-list
- Base: 4d87388942787ce5bdd33cbd15630f5530b1160e
- Tip: 5d11c463c6be1a4f1649e46b1f9532bd604b0b74
- HEAD after run: 5d11c463c6be1a4f1649e46b1f9532bd604b0b74 (unchanged)
- git status --porcelain: empty

## Gates (from pkg/ui/frontend, --maxWorkers=1 to stay under cgroup memory)

| Command | Result |
|---|---|
| npx vitest run src/components/config/__tests__/ModelForm.fallbackChain.test.tsx | 7/7 PASS |
| npx vitest run src/components/config/__tests__/ModelForm.mixed.test.tsx | 12/12 PASS |
| npx vitest run (full) | 60 files / 605 tests PASS, exit 0 |
| npx tsc --noEmit | 18 errors / 9 files; per-file histogram IDENTICAL to tsc-baseline.txt (SettingsPage 5, ModelsTab 6, EventLog 1, CredentialsTab 1, ModelForm 1, MCPServersTab 1, ModelUsageChart 1, UsageChart 1, helpers 1) |
| git status --porcelain pkg/ui/static | empty (zero-mod) |
| git diff base..tip --name-only | 7 files: 1 new editor + ModelForm + 4 test files + HANDOFF; no Go, no pkg/ui/static |

## Content checks
- FallbackChainEditor.tsx: rows in saved order; add select offers only chat-kind models + chat/unknown-lane groups (img-1, dec-1 excluded; group-chat, group-unknown included); per-row remove; move-up/move-down with aria-labels, disabled at ends; unknown IDs render "unknown model" flag and are preserved verbatim on save; empty chain saves []; Array.isArray guards at boundary.
- ModelForm.tsx: hydrate `(initialData.fallback_chain ?? []).map(s=>s.trim()).filter(Boolean)`; submit `fallback_chain: formData.fallback_chain` (array, list order); editor wired with models from useModels().
- fallbackChain test asserts all 7 acceptance behaviours: load order, add known-only/no-duplicates, remove, reorder up/down, serialize round-trip identical, unknown preserved+flagged, empty->[].

## Mutant sensitivity (scratch copies under /tmp, removed)
- Positive control: unmodified merged tree runs GREEN (7/7 fallbackChain; full 60/605).
- Mutant M1 (drop unknown-ID preservation on save: filter unknowns at submit): 1/7 RED — "unknown preserved and flagged" (expected ['ghost-id','chat-a'], got ['chat-a']).
- Mutant M2 (drop move-down handling + serialize reversed): 3/7 RED — "reorder up/down", "serialize round-trip identical", "unknown preserved and flagged". 4/7 remained green.
- Suite distinguishes broken component; new tests exercise the real ModelForm through happy-dom (not a stub).

## Real-browser leg (Chromium via CDP; no playwright/puppeteer library)
- Engine: /home/nea/.cache/ms-playwright/chromium-1223/chrome-linux64/chrome (headless=new); driven over CDP by /tmp/fc-browser-drive.mjs (Node 24 global WebSocket).
- Dev stack: vite dev on :5199 (proxy /fe/api -> :4199 via /tmp/fc-vite.config.mjs), Go API on :4199 (HOME=/tmp/llmproxy-dev-home-fc, APPLY_ENV_OVERRIDES=true PORT=4199), CDP :9333. Worktree tracked files untouched.
- Seed: seed-chat (chat, fallback_chain ["ghost-unknown-id","other-chat"]) + other-chat + third-chat + dec-model + img-model; credential cred-dev-1 (openai) + cred-dev-mm (minimax).
- Steps & results (all PASS, real CDP mouse clicks + Page.captureScreenshot):
  - Load edit form: rows in saved order [ghost-unknown-id, other-chat]; unknown flag on ghost row; both rows have remove buttons. Screenshot 01-form-saved-chain-unknown-flag.png.
  - Add-select offers known models only: options ["","seed-chat","third-chat"]; dec-model/img-model excluded; other-chat (already in chain) not offered. Screenshot n/a (asserted via DOM read).
  - Reorder: clicked move-down on row 0 -> [other-chat, ghost-unknown-id]. Screenshot 02-after-reorder.png.
  - Add: selected third-chat (change event), clicked Add -> [other-chat, ghost-unknown-id, third-chat]; select no longer offers third-chat (duplicate impossible). Screenshot 03-after-add.png.
  - Remove: clicked remove on row 0 -> [ghost-unknown-id, third-chat].
  - Save: clicked Save -> PUT /fe/api/models/seed-chat payload fallback_chain = ["ghost-unknown-id","third-chat"] (JSON array, list order). Server-side GET confirms persisted order.
  - Reload: reopened edit form -> [ghost-unknown-id, third-chat], unknown flag still present. Screenshot 04-after-save-and-reload.png.
  - Unknown row removable: clicked remove on ghost row -> row gone (["third-chat"]).
  - Move-up verified separately (fc-up-probe.mjs): [ghost, third-chat] -> [third-chat, ghost] on move-up, restored.
- Screenshots: /tmp/fc-browser-evidence/01-form-saved-chain-unknown-flag.png, 02-after-reorder.png, 03-after-add.png, 04-after-save-and-reload.png (~100KB each, real renders).

## NOT-VERIFIABLES volunteered
- Go embed build not re-run here (handoff records it passing on ed67d55; change is FE-only and pkg/ui/static byte-identical, so no Go behaviour can differ). Could be run by leader if desired.
- `/fe/api/models/validate` name-vs-ID inconsistency left untouched (out of scope per handoff).
- Hook-level normalization in useApi.ts left untouched (out of scope).
