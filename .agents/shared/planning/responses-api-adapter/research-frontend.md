# Research — FE partition: `/v1/responses` upstream protocol adapter + FE protocol selector (wi-ac82df5d)

**Worktree:** `/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-responses-api-adapter` (branch `feature/responses-api-adapter`, base `latest` @ `298d1c7a`).
**Read-only research.** Every `file:line` below is from THIS worktree (never the stale main checkout — POK `main-checkout-stale-tree-trap`). Where grep output printed an anchor commit of `5ce0ead`, that is the search tool's anchor label only; all cited files were read from the worktree tree directly.
**Date:** 2026-12-09. Prior plan consulted: `.agents/shared/planning/secondary-upstream-model/` (plan-overview.md, phase3-plan.md) — verified against current code in the last section.

---

## 1. FE stack

- **Stack:** TypeScript + Preact + Vite + Tailwind CSS (AGENTS.md:12). Styling rules: Tailwind utility classes only; Preact uses `class` not `className`; TS strict mode with `noUnusedLocals`/`noUnusedParameters`; JSX `react-jsx` with `preact` import source (AGENTS.md:278-287).
- **Config files** at `pkg/ui/frontend/`: `package.json`, `vite.config.ts`, `vitest.config.ts`, `tsconfig.json`, `tailwind.config.js`, `postcss.config.js`, `tsc-baseline.txt` (directory listing).
- **package.json** (`pkg/ui/frontend/package.json`, 35 lines):
  - `name: llm-supervisor-ui`, `private: true`, `type: module` (:2-5).
  - **Scripts** (:6-12): `dev` = `vite --port 5172` (:7), `build` = `vite build` (:8), `preview` = `vite preview` (:9), `test` = `vitest run` (:10), `test:watch` = `vitest` (:11). **There is NO lint script** (no eslint/prettier anywhere in the file).
  - **Dependencies** (:13-19): `chart.js` ^4.5.1 (:14), `dompurify` ^3.3.1 (:15), `marked` ^17.0.3 (:16), `preact` ^10.19.3 (:17), `preact-router` ^4.1.2 (:18).
  - **devDependencies** (:20-34): `@preact/preset-vite` ^2.8.2 (:21), `@tailwindcss/typography` ^0.5.19 (:22), `@testing-library/dom` ^10.4.2 (:23), `@testing-library/preact` ^3.2.4 (:24), `@types/dompurify` (:25), `@types/marked` (:26), `autoprefixer` (:27), `happy-dom` ^15.11.7 (:28), `postcss` (:29), `tailwindcss` ^3.4.1 (:30), `typescript` ^5.3.3 (:31), `vite` ^5.1.0 (:32), `vitest` ^3.2.7 (:33).
  - **Zero-new-deps check:** a radio group needs NOTHING new — plain Preact `<input type="radio">` + Tailwind classes suffice. No sass, no forms library, no headless-UI, no radix present.

## 2. Model form and the "Secondary Upstream Model" section

- **Component:** `pkg/ui/frontend/src/components/config/ModelForm.tsx` (848 lines). It is the CHAT-model form; the only production renderer is `ModelsTab.tsx` (comment ModelForm.tsx:491-495).
- **Mount chain:** `SettingsPage.tsx` receives `onAddModel`/`onUpdateModel` props (:23-24, :88-89) and mounts `<ModelsTab onAddModel=… onUpdateModel=…>` (:635-638); `ModelsTab.tsx` defines `handleSaveModel` (:86-146) and mounts `<ModelForm … onSave={handleSaveModel}>` (:522). `TextModelsContainer.tsx` is only the group/decision sub-tab wrapper for the OTHER lanes (TextModelsContainer.tsx:27-37, :143-149).
- **Props** `ModelFormProps` (:96-120): `mode: 'add'|'edit'` (:97), `initialData?: Model` (:98), typed `onSave` payload (:99-116 — includes `secondary_upstream_model?: string` at :109), `onCancel` (:117), `onStatus` (:118), `onNavigateToCredentials` (:119).
- **Form state** `useState<{…}>` (:132-164): all fields as flat strings/booleans; `secondary_upstream_model: string` (:141) initialized `''` (:157).
- **Hydration** `useEffect [mode, initialData]` (:207-271): edit mode maps `initialData` → form with `??` defaults (:233-249); add mode resets everything (:252-268).
- **`handleInputChange`** (:273-302): generic `[field]: value` setter with two special cases (GLM auto-fill truncate_params :279-290; peak-hour clear-on-disable :292-298).
- **`handleSubmit`** (:318-434): builds the `onSave` payload at :409-428 — `secondary_upstream_model: formData.secondary_upstream_model || ''` (:421). Validation lives at :328-407 (peak-hour required fields :328-338; credential list rules :343-397; id/name required :399-407).
- **Section layout — internal-upstream panel** starts `:604` with wrapper class `bg-gray-800/50 rounded-md p-4 space-y-3 border border-gray-600/50`. Field order inside it:
  1. legacy credential notice (conditional) :605-609
  2. `MultiCredentialEditor` :610-619
  3. provider badge row :620-635 (+ group badge :626-633, base-URL note :636-640)
  4. API Key Override (conditional on `formData.credentials[0]?.credential_id`, :642-656)
  5. Base URL Override :658-668
  6. **Upstream Model Name** :670-680 (label :671, input :672-678 with provider-aware placeholder :677, helper :679)
  7. **Secondary Upstream Model — :682-699** ← the section the new `api_type` control goes into:
     - comment marker `{/* Secondary Upstream Model - for retry */}` :682
     - wrapper `<div>` :683
     - label `class="block text-sm font-medium text-gray-300 mb-1"` with `(optional)` suffix `<span class="text-gray-500 font-normal">(optional)</span>` :684-686
     - `<input type="text">` :687-694 — `value={formData.secondary_upstream_model}` :689, `onInput={(e) => handleInputChange('secondary_upstream_model', …)}` :690, classes `w-full px-3 py-2 bg-gray-700 border border-gray-600 rounded-md text-white placeholder-gray-500 focus:outline-none focus:ring-2 focus:ring-purple-500 focus:border-transparent transition-shadow` :691-692 (**purple** focus ring — the field family's theme), placeholder :693
     - helper `<p class="text-xs text-gray-400 mt-1">` :695-698 ("Upstream model to use for retries when the primary fails… Leave empty to retry with the same model.")
  8. Peak Hour Auto-Switch section :701-… (divider `border-t border-gray-600/50 pt-3` :702; nested panel :703; checkbox :704-712; conditional body :714+).
- **Show/hide conditions:** the Secondary field itself has NONE — always rendered. Conditional precedents nearby: API Key Override gate :642, peak-hour body gate :714, peak-hour error block :717-723. The external-upstream tick is GONE — all models are internal (note :597-602; `internal: true` stamped in payload :414-416).
- **List-row display of the field:** `ModelsTab.tsx:407-421` — badge row :408; `internal_model` blue badge :409-414; `secondary_upstream_model` purple badge `↻ {model.secondary_upstream_model}` :415-420.
- **Event-log label:** `EventLog.tsx:131` — `race_secondary_model_used: 'Switched to secondary upstream model: …'`.

## 3. Types

- **File:** `pkg/ui/frontend/src/types.ts` (732 lines).
- **`Model` interface** :140-189. Fields distinguishing primary vs secondary binding:
  - `internal?: boolean` :162 — every model is internal now (chat path stamps it unconditionally).
  - `credentials?: CredentialRef[]` :166 — the weighted binding list (primary = index 0; `CredentialRef` :21-30: `credential_id` :22, `group_id?` :27 with the "set ⇒ points at a CREDENTIAL GROUP" contract :23-26, `weight` :28, `position` :29).
  - `internal_api_key?: string` :167 (display only, write-only), `internal_base_url?: string` :168, `internal_model?: string` :169 — the PRIMARY upstream binding.
  - `secondary_upstream_model?: string` **:170** — "Alternative upstream model for retries". ← **`api_type` belongs adjacent to this line** (it parameterizes the same secondary binding; a sibling optional field with the same additivity rules as `kind`).
  - `kind?: 'chat' | 'image-gen' | 'decision' | 'group'` :155 — the precedent for a small union persisted field with "Absent / legacy default" semantics (comment :153-154).
  - `peak_hour_*` :174-178 — precedent for a sub-config block on the model row.
- Narrowed aliases: `ImgGenModel` :195, `DecisionModel` :201, `GroupModel` :243 (`Model & { kind: '…' }`).
- `GroupMember` :233-237 with the documented absent⇒default pattern for `backup_only?: boolean` (:226-232: "Absent ⇒ default member (D7 backward compat — pre-existing groups with no flag round-trip identically)").
- `InternalProvider` union :138 — precedent for a string-literal union constant type.

## 4. API client

- **Single API layer:** `pkg/ui/frontend/src/hooks/useApi.ts` (1455 lines) — "the components never fetch directly" (:1-14). `API_BASE = '/fe/api'` (:20).
- **`apiFetch<T>`** helper :29-47: routes through `guardedFetch` (:30), injects `Content-Type: application/json` (:33-36), error dialect = `{ "error": "<string>" }` (:38-41), 204→`{}` (:43-45).
- **`guardedFetch`** = `pkg/ui/frontend/src/utils/apiFetch.ts` — the single 401/login-redirect choke point (:1-29 header comment; latch/cooldown :38-64).
- **Model CRUD** — `useModels()` :282-399:
  - load: `defaultAPICache.getOrFetch<Model[]>('models', …)` → `guardedFetch(\`${API_BASE}/models\`)` :289-296 (15s TTL :296).
  - create: `addModel` → `POST /models` with `JSON.stringify(model)` :306-310; cache invalidation quadruple `'models'|'imggen-models'|'decision-models'|'group-models'` :319-322 (never `deleteByPrefix` — comment :311-318).
  - update: `updateModel(id, updates)` → **merge `{ ...current, ...updates, id }`** :327-328 then `PUT /models/${id}` :329-332 — a PUT carries the FULL merged row, so any new field must survive this merge (it does: `current` comes from the GET).
  - delete: `DELETE /models/${id}` :343-344. copy: `POST /models/${encodeURIComponent(sourceId)}/copy` body `{ new_id }` :371-380.
  - return shape `{ models, loading, addModel, updateModel, deleteModel, copyModel, refetch }` :398.
- **Payload construction for the chat lane:** `ModelsTab.handleSaveModel` :86-146 — add → `onAddModel({ id, name, enabled: true, fallback_chain, truncate_params, internal: true, …, secondary_upstream_model: data.secondary_upstream_model || '', … })` :101-118 (:115); edit → `onUpdateModel(data.id, { …, secondary_upstream_model: data.secondary_upstream_model || '', peak_hour_* … })` :121-138 (:131). Note: the type annotation of `handleSaveModel`'s `data` param (:86-99) lists the fields ModelForm may send — a new `api_type` field must be added THERE too, or TS rejects the payload.
- **Direct-fetch exception inside ModelForm:** Test Connection → `POST /fe/api/models/test` via `guardedFetch` (ModelForm.tsx:462-468, payload :451-456).

## 5. Form-control conventions

- **There are NO radio inputs anywhere in `src/`** — grep `type="radio"` / `fieldset` / `role="radiogroup"` over `pkg/ui/frontend/src` returns ZERO matches. The `api_type` radio group is a NET-NEW UI pattern for this codebase; a small reusable component must be created (there is no existing RadioGroup to reuse).
- **Closest existing two-option patterns:**
  - checkbox + conditional reveal: `ModelForm.tsx:704-714` (peak-hour enable).
  - `<select>` dropdowns with `data-testid`: `CredentialGroupForm.tsx:138-142` (provider select, `data-testid="credential-group-provider-select"`), `DecisionModelForm.tsx:437`, `ImgGenModelForm.tsx:370`, `GroupModelForm.tsx:516`, `MultiCredentialEditor.tsx:175` (per-row select idiom, documented at `CredentialGroupMemberPicker.tsx:7`).
  - button-based segmented nav: `CredentialsContainer.tsx:190-221` (sub-tab buttons with data-testids `credential-groups-tab-credentials` / `…-groups`).
- **Reusable control components** under `src/components/config/`: `MultiCredentialEditor.tsx` (props interface :3-10, controlled `onChange(next)` contract :8, row handlers :29-68), `CredentialGroupMemberPicker.tsx`, `GroupMemberEditor.tsx`. A reusable radio group would slot alongside these; it takes `value`, `options`, `onChange` and renders Preact `class`-based labels.
- **data-testid convention:** kebab-case `feature-form-field` — e.g. `decision-model-form` (DecisionModelForm.tsx:356), `decision-form-id-input` (:381), `credential-group-submit` (CredentialGroupForm.tsx:173), `model-form-primary-group-badge` (ModelForm.tsx:628), `imggen-form-submit` (referenced ImgGenModelForm.test.tsx:285). Tests target these ids plus text content.
- **Label / helper / required-marker idiom:** label `class="block text-sm font-medium text-gray-300 mb-1"` (ModelForm.tsx:684); optional suffix `<span class="text-gray-500">(optional)</span>` (:685, also :563, :645, :659); required marker `<span class="text-red-400">*</span>` (:528, :540, :671); helper text `<p class="text-xs text-gray-400 mt-1">` (:695; also :559, :571, :654, :667, :679).
- **Section/panel patterns (settings-section equivalents):** page-card `bg-gray-700/50 rounded-lg p-5 border border-gray-600` (ModelForm.tsx:521); inner panel `bg-gray-800/50 rounded-md p-4 space-y-3 border border-gray-600/50` (:604 and again :703); divider `border-t border-gray-600/50 pt-3` (:702); footnote `text-xs text-gray-500 border-t border-gray-600 pt-4` (:600-602). The same panel idiom recurs across forms (e.g. DecisionModelForm, ImgGenModelForm).
- **SCSS: THERE IS NONE.** No `.scss` files, no sass devDependency, no variables/mixins. Styling = Tailwind utility classes inline in TSX (`tailwind.config.js:1-19` — content globs :3, gray 900/800/700 color extension :7-13, `@tailwindcss/typography` plugin :17; `src/index.css:1-26` = the three `@tailwind` directives :1-3 plus scrollbar rules :6-22 and one custom class `.monitor-font` :24-26). "Where section styles live" = inline class strings on the wrapper divs cited above. Theme accent colors: blue = internal section, purple = secondary/secondary-adjacent fields (:692, and ModelsTab badge :416), amber = peak hour (:709), red = required/errors (:528, :720).
- **Accessibility state:** no `aria-*` attributes, no fieldset/legend in the forms surveyed; tests query via data-testid and text. A new radio group should still follow the existing minimalism (label + data-testid) — but adding real `role="radiogroup"`/`aria-label` would be net-new and cheap.

## 6. Test setup

- **Runner/config:** `vitest.config.ts:1-15` — `@preact/preset-vite` plugin (:8), `environment: 'happy-dom'` (:10), `globals: false` (:11), `include: ['src/**/__tests__/**/*.test.{ts,tsx}']` (:12), `css: false` (:13).
- **Libraries:** `vitest` + `@testing-library/preact` + `@testing-library/dom` + `happy-dom` (package.json:23-24, :28, :33).
- **Locations:** `src/components/config/__tests__/` (28 files — dir listing: ModelForm.mixed.test.tsx, ModelForm.groupKind.test.tsx, ImgGenModelForm.test.tsx, DecisionModelForm.test.tsx, GroupModelForm.*.test.tsx, MultiCredentialEditor.mixed.test.tsx, ModelsTab.chatFilter.test.tsx, …), `src/utils/__tests__/` (8 files incl. exportRequest.test.ts, exportDownloadMocks.ts, tsc-baseline.test.ts), `src/__tests__/clientChannels.test.ts`, `src/hooks/__tests__/`.
- **Naming:** `<Component>.<topic>.test.tsx` (e.g. `ModelForm.mixed.test.tsx`, `GroupModelForm.decisionLane.test.tsx`).
- **Form-testing pattern** (ModelForm.mixed.test.tsx:1-110):
  - imports: `describe/it/expect/beforeEach/afterEach/vi` from vitest (:1); `render, cleanup, fireEvent, waitFor` from `@testing-library/preact` (:2).
  - mock the API layer by module: `vi.mock('../../../hooks/useApi', …)` returning `useProviders`/`getCredentials`/`getCredentialGroups` stubs (:20-28).
  - render the component with `onSave={vi.fn()}` etc.; wait for async loads with a `waitFor` helper (`waitForCredsLoaded` :30-37).
  - query by `container.querySelector('[data-testid="…"]')` (badge assertion :60-64) or by text content (:98-100).
  - submit via `fireEvent.click` on the data-testid submit button (ImgGenModelForm.test.tsx:285-286), then assert payload: `const arg = (onSave as Mock).mock.calls[0][0]` :291, `toMatchObject` :292-300, and **field-exclusion contracts** `expect(arg).not.toHaveProperty('fallback_chain')` … `not.toHaveProperty('secondary_upstream_model')` (ImgGenModelForm.test.tsx:304-313 — :312 is the secondary-upstream exclusion itself).
- **Run one test file:** `cd pkg/ui/frontend && npx vitest run src/components/config/__tests__/ModelForm.mixed.test.tsx`. IMPORTANT (gate-verified): vitest MUST run from `pkg/ui/frontend` — "from repo root the config + happy-dom are skipped and produce false failures" (phase2-gate.sh:17-18, enforced at :93-95).
- **TS baseline:** `pkg/ui/frontend/tsc-baseline.txt` — pre-existing standalone-tsc error set; `npx tsc --noEmit` EXPECTS exit 2 and is judged by EXACT parity with that file (gate step 5, phase2-gate.sh:99-113). There is even a test guarding the baseline in `src/utils/__tests__/tsc-baseline.test.ts`. New files may add NO new tsc errors or the gate goes REVIEW.
- **Browser gate / durable admin-UI harness** (the commit the task cited as `ac19817`): the tester RESULTS record attributes the message `test(ui): register request-export browser gate + durable admin-UI harness` to commit **`8337418`** (`.agents/tester/RESULTS/2026-12-01-fe-request-export-gate.md:9`; feature tip `1ab2e02`, base `6486dfe5`, :7-10). The harness itself is **`.agents/tester/harness-feature.mjs`** — playwright-core@1.60.0 + chromium rev=1223, zero-install (:64); it asserts real-browser behaviors (download event, filename, byte-equality vs the API, no re-fetch, page-scoped request delta) (:66-74) and was proven non-vacuous by going RED against the old build (:79-82). Its subject code IS present in this worktree: `RequestDetail.tsx:8` imports `downloadRequestAsJson`, `:729` `handleExport`, `:927` button; `src/utils/exportRequest.ts` + `exportRequest.test.ts` + `exportDownloadMocks.ts` exist. → For wi-ac82df5d the harness is the reusable vehicle for any browser-level gate on the new protocol selector (a new pack would be registered the same way phase2-gate.sh was: a staged script + RESULTS doc).

## 7. Defaults precedent (default-on-create / absent-field→default)

- **Read-path `??` defaults in the hydration mapper** (ModelForm.tsx:233-249): `internal_model: initialData.internal_model ?? ''` (:241), `secondary_upstream_model: initialData.secondary_upstream_model ?? ''` (:242), `release_stream_chunk_deadline ?? ''` (:243), `peak_hour_enabled ?? false` (:244), `peak_hour_start/end ?? ''` (:245-246), `peak_hour_timezone ?? '+0'` (:247), `peak_hour_model ?? ''` (:248).
- **Kind default:** `const formKind = initialData?.kind ?? 'chat'` (ModelForm.tsx:496); documented wire rule "Absent / 'chat' is the legacy default. Optional so existing chat models keep working without a migration" (types.ts:153-155). ← **This is the exact precedent for `api_type`**: optional union field, absent ⇒ default value (`chat_completions`), no migration.
- **Default-on-create:** the add-mode state block initializes every field (ModelForm.tsx:252-268 — `secondary_upstream_model: ''` :261, `peak_hour_enabled: false` :263, `peak_hour_timezone: '+0'` :266).
- **Write-path normalization:** `secondary_upstream_model: formData.secondary_upstream_model || ''` at ModelForm.tsx:421 AND ModelsTab.tsx:115/:131 — i.e. this field is ALWAYS sent as a string (empty string when unset), unlike `release_stream_chunk_deadline` which is `undefined` when empty (ModelForm.tsx:422). Precedent choice for `api_type`: either always-send (like secondary_upstream_model) or omit-when-default (like the peak-hour fields' `… : undefined` pattern :424-427).
- **Merge-on-update default:** `useApi.updateModel` spreads `{ ...current, ...updates, id }` (useApi.ts:327-328) — fields the form omits fall back to the stored row.
- **Tri-state/optional wire conventions:** `CredentialRef.group_id?` — "a plain ref leaves it undefined (⇒ plain lists round-trip byte-identically)" (types.ts:23-30); `GroupMember.backup_only?` absent⇒false (types.ts:226-232).

## 8. Gates

- **File:** `.agents/tester/phase2-gate.sh` (148 lines, executable; STAGED gate suite authored for the fe-request-export lane, recipe-lifted from the validated base gate @ 6486dfe5 — header :1-28). Usage: `bash /tmp/fe-export-harness/phase2-gate.sh [GATE_TREE]` (:8-10) — for this commission pass the responses-api-adapter worktree as GATE_TREE (default at :43 points at the fe-request-export worktree).
- **node_modules resolution (POK confirmed):** `NODE_MODULES_SRC="${NODE_MODULES_SRC:-$(cd "$(dirname "$0")/../.." && pwd)/pkg/ui/frontend/node_modules}"` (:46) — resolves from the SCRIPT's own location, env-overridable; originally hardcoded into a now-deleted scratch worktree, fixed per the results doc (:130-132).
- **Hermeticity preamble** (:31-41): pinned go1.26 toolchain on PATH (:32) with `GOTOOLCHAIN=local` (:33), `GOPROXY=off` (:37), `unset DATABASE_URL` (:39), `unset PORT` (:40 — PORT=9797 leaks from the daemon env), quarantined `HOME` via mktemp (:41 — go test without it rewrites `~/.config/llm-supervisor-proxy/config.json`).
- **Steps (FE-relevant marked ★):**
  1. `go build -o /tmp/phase2-cmd ./cmd` (:61-64; real entry — root test_load.go is a stub :14).
  2. `go vet ./...` (:67-70).
  3. `go test -count=1 -timeout 240s ./...` single full suite, sequenced before make test, with expected-fail-set diff against the quarantined mcp pair (:73-90).
  4. ★ **vitest**: `( cd pkg/ui/frontend && timeout 300 npx vitest run )` (:93-96).
  5. ★ **tsc**: `npx tsc --noEmit` EXPECT exit 2; verdict = EXACT parity of the error set against `pkg/ui/frontend/tsc-baseline.txt` IN THE TESTED TREE (:99-113).
  6. `make test` (:116-119; exits 2 on recipe failure; includes the census-gate anti-drift check — Makefile:83-87, :112).
  7. ★ **build determinism**: `git archive HEAD → /tmp` scratch copy, node_modules symlinked (:125-126), `npm run build` TWICE, sha256 manifests of `pkg/ui/static` diffed (:127-136); GATE_TREE's `pkg/ui/static` is NEVER dirtied (:122, :140). (POK `fe-gate-node-modules-from-script-location` / step-7 determinism confirmed verbatim.)
- **What FE checks run in the gate: vitest (step 4) + tsc parity (step 5) + double-build determinism (step 7). NO lint step exists** (no lint script in package.json — nothing to wire).
- Summary block prints per-step exit codes (:143-148).

---

## Prior-plan verification (`.agents/shared/planning/secondary-upstream-model/` vs current code)

| Plan claim | Where | Verdict in current code |
|---|---|---|
| ModelForm layout tree with "☑ Internal Upstream" tick (phase3-plan.md:16-33) | — | **STALE**: the tick is gone; "All models use internal upstream providers" (ModelForm.tsx:597-602); `internal: true` stamped unconditionally (:414-416; ModelsTab.tsx:108-110). Rest of the tree matches. |
| Place the field after "Upstream Model Name", before Peak Hour (phase3-plan.md:35-41) | — | **VERIFIED**: :670-680 → :682-699 → :701+. |
| Purple theme for the secondary field (phase3-plan.md:43-46) | — | **VERIFIED**: `focus:ring-purple-500` :692; purple badge ModelsTab.tsx:416. |
| Task 1: `secondary_upstream_model?: string` on `Model` (phase3-plan.md:52/:68-72) | — | **VERIFIED**: types.ts:170. |
| Task 2: `race_secondary_model_used` EventType (phase3-plan.md:53) | — | **VERIFIED** (as an EventLog label): EventLog.tsx:131. |
| Task 4: include the field "only when internal=true and non-empty" (phase3-plan.md:55, :89-95) | — | **DIVERGED**: code sends `formData.secondary_upstream_model || ''` unconditionally (ModelForm.tsx:421) — always a string, never undefined. |
| Task 7: clear the field when the internal tick is toggled off (phase3-plan.md:58, :119-123) | — | **MOOT**: no internal tick exists; `handleInputChange` only clears peak-hour fields (:292-298). |
| Task 8: badge after the internal-model badge (phase3-plan.md:59) | — | **VERIFIED**: ModelsTab.tsx:409-420. |
| Phase 1 delivered `secondary_upstream_model` on the models API (phase3-plan.md:14) | — | Consistent with FE always round-tripping the field (:115, :131, :421) and the ImgGen exclusion test proving kind-scoping (ImgGenModelForm.test.tsx:312). |

**Lesson for `api_type`:** mirror the secondary-upstream-model additivity pattern — optional field on `Model`, `??` default in hydration, `||` normalization on save, always-string (or explicit default) in the payload, badge/indicator optional, and a kind-scoping exclusion test like ImgGenModelForm.test.tsx:304-313 if the control must not appear on other lanes.

## `.agents/shared/context.md` (worktree) — FE relevance

**STALE and FE-irrelevant:** last updated 2026-08-28 for the db-cache-layer commission (context.md:3, :7-21) — all backend. Standing notes :23-27 are BE-only (credential handling, 503 posture). No FE conventions live there. The operative FE conventions are in AGENTS.md:278-287 (Tailwind-only, `class` not `className`, strict TS) and AGENTS.md:55-71 (frontend npm scripts), plus the panel/label idioms cited in §5.

## Gotchas for the implementer (all cited above)

1. `handleSaveModel`'s inline `data` type (ModelsTab.tsx:86-99) AND `ModelFormProps['onSave']` (ModelForm.tsx:99-116) BOTH enumerate the payload fields — a new `api_type` must be added to both or tsc breaks (and tsc parity is gate-enforced, §8 step 5).
2. New TS surface must add ZERO standalone-tsc errors beyond `tsc-baseline.txt` (phase2-gate.sh:99-113; tsc-baseline.test.ts guards the file).
3. There is no radio precedent — the reusable control is net-new; no dependency needed (§5).
4. `useApi.updateModel` PUTs the merged full row (useApi.ts:327-328), so the new field round-trips automatically once in `Model` + the two payload types.
5. vitest only from `pkg/ui/frontend` (phase2-gate.sh:17-18); no HOME-isolation needed for vitest, but the gate's HOME quarantine (:41) exists for go tests.
6. If the selector should appear ONLY on the chat lane, the kind-gate precedent is `GROUP_ALLOWED_KINDS` (ModelForm.tsx:9-24) and the payload-exclusion test precedent is ImgGenModelForm.test.tsx:304-313.
7. The "Secondary Upstream Model" section (:682-699) is inside the always-rendered internal-upstream panel (:604) with no show/hide gate — the new control inherits that placement unless a lane gate is added deliberately.
