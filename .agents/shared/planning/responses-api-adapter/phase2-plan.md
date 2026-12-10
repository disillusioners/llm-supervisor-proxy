# Phase 2: FE — Reusable `api_type` Radio Group + Wiring + Component Tests

**Commission:** wi-ac82df5d · **Worktree:** `…-wt-responses-api-adapter`
**Sources:** `research-frontend.md` (FE) — all file:line below are from that file unless prefixed `BB`/`PR`. `architecture-recommendation.md` (AR) §7 corrections absorbed. Decisions/gates: `decisions.md` (D-1..D-11). ADDENDUM 1 items A1–A4 are the binding requirements for this phase.

> **Test command discipline:** vitest MUST run from `pkg/ui/frontend` (`FE §6 line 101`; "from repo root the config + happy-dom are skipped and produce false failures"). `npx tsc --noEmit` is judged by **EXACT parity** with `pkg/ui/frontend/tsc-baseline.txt` (`FE §6 line 102`, `FE §8 lines 124`).

---

## Objective

Give operators a **reusable** protocol selector on the chat model form: a two-option radio group (Chat Completions / Responses) placed directly under the Secondary Upstream Model input, persisted as `api_type` on the model row, defaulting to `chat_completions` for legacy rows, and never leaking into non-chat lanes. Zero new dependencies; no rewrite-on-read.

---

## Components (file:line)

| Step | Component | Location | Change |
|------|-----------|----------|--------|
| F1 | **Reusable radio group (A1)** | new `pkg/ui/frontend/src/components/config/ApiTypeRadioGroup.tsx` | **6-prop contract (S18):** `{ name (required), value, legend (required), options: {value,label,helper}[], onChange(value), testIdPrefix }` — DROP `label?`/`helper?`/`disabled?` (duplicate the per-option helper + legend; unconsumed props are TS6133 under `noUnusedLocals`; `disabled?` invites the A1-rule-2 violation). Renders `<fieldset><legend>` (implicit radiogroup semantics) + one `<label>` per option wrapping a native `<input type="radio">` (individually labelled); **`aria-describedby` per option** is the one genuinely useful net-new aria; **NO `role="radiogroup"`, NO `aria-label`** (AR S18). Keyboard-operable (native radios), **no colour-only state** (selected state expressed by the radio mark + label, not hue alone). Tailwind house idioms; **purple** secondary theme (`focus:ring-purple-500`, matching `ModelForm.tsx:692`); **data-testids aligned with requirements.md FE-1: group `model-form-api-type-group`, options `api-type-chat-completions` / `api-type-responses`** (Reviewer suggestion — supersedes the earlier `api-type-radio-group`/`api-type-option-<value>` proposal). **Always-rendered — no hide, no disable** (A1 rule 2; hiding contradicts the sibling field's always-render convention; rely on the BE 400 (A5) via the submit catch → `onStatus`, AR §7). Slots alongside `MultiCredentialEditor.tsx` (`FE §5 line 82`). **No new deps** — plain Preact `<input type=radio>` (`FE §1 line 18`) |
| F2 | **Type** | `pkg/ui/frontend/src/types.ts:170` (adjacent to `secondary_upstream_model`) | **`export type ApiType = 'chat_completions' \| 'responses'`** in `types.ts` (the `InternalProvider` union `:138` precedent, AR S19) — referenced at ALL FOUR sites (`Model` field, form state, both payload enumerations); `api_type?: ApiType;` with a comment mirroring the `kind` precedent (`:153-155`: absent ⇒ legacy default) |
| F3 | **Placement** | `pkg/ui/frontend/src/components/config/ModelForm.tsx` — insert between the secondary input block (`:682-699`) and the Peak Hour divider (`:701`) | Render `<ApiTypeRadioGroup>` using `formData.api_type` |
| F4 | **Form state + `handleInputChange`** | `ModelForm.tsx`: state `:132-164`, `handleInputChange` `:273-302` | Add **`api_type: ApiType` NON-optional** (S20) to the form-state type + init — both `setFormData` full-literal branches are tsc-enforced and the add↔edit stale-value leak is closed by construction; ensure generic `[field]:value` setter handles it (or a dedicated handler) |
| F5 | **Hydration default** | `ModelForm.tsx:233-249` (the `??` mapper; `secondary_upstream_model ?? ''` at `:242`) | `api_type: initialData.api_type ?? 'chat_completions'` (the `kind` precedent, `FE §7 lines 107-108`) |
| F6 | **Add-mode default** | `ModelForm.tsx:252-268` | Reset `api_type: 'chat_completions'` |
| F7 | **onSave payload type** | `ModelForm.tsx:99-116` | Add `api_type?: 'chat_completions' \| 'responses';` (or the payload is rejected by tsc — `FE gotcha 1`) |
| F8 | **Payload site (form)** | `ModelForm.tsx:414-428` (`secondary_upstream_model` written `:421`) | Add `api_type` — see write-normalisation decision (F10) |
| F9 | **Second payload enumeration (ModelsTab)** | `ModelsTab.tsx:86-99` (data type), `:115` (add), `:131` (update) | Add `api_type?` to the type; map it into both add and update payloads |
| F10 | **Write normalisation (decide)** | `ModelForm.tsx:421` (always-string precedent) vs `:422-427` (omit-when-default precedent) | **Decide one** (below) |
| F11 | **List badge** | `ModelsTab.tsx:407-421` (badge row; purple secondary badge `:415-420`) | **SKIPPED** (AR §7: not required by any AC; minimal-additive on the critical substrate) |

### Primary-later reuse contract (AR §7 — explicit)

(i) The *component* is placement-agnostic — a future primary placement is a one-line insertion `<ApiTypeRadioGroup name="primary-api-type" legend="…" …/>` after Upstream Model Name (`:670-680`). (ii) **BUT D-5 rules a primary placement gets a differently-named column (`upstream_api_type`)** — Primary-later binds a NEW form key with its own hydration/payload enumeration; the `api_type` plumbing is secondary-specific. (iii) Both payload enumerations are the tsc-enforced gate. (iv) Absent ⇒ `chat_completions` via hydration `??` + add-mode default + BE normalization (DTO `omitempty` ⇒ legacy rows arrive `undefined`).

### A1 — option table and rules (VERBATIM; the A1 brief lives only in the dispatch, not as a plan-dir file)

These strings are binding and verbatim — the component and its tests must use them exactly.

| Value (persisted `api_type`) | Radio label (verbatim) | Helper text (verbatim) |
|---|---|---|
| `chat_completions` | `v1/chat/completions` | Already supported by the proxy. **Default** for any newly created model. |
| `responses` | `v1/responses` | New upstream protocol — served by the adapter this commission implements. |

**A1 rule 1 (verbatim):** "The radio label should read as the wire path (`v1/chat/completions` / `v1/responses`); the persisted value stays the token (`chat_completions` / `responses`). Do not store the path string as the value — the path has a `/v1/` prefix that belongs to the base URL and would silently double up."

**A1 rule 2 (verbatim):** "Both options selectable. `v1/responses` must not be rendered as disabled once the adapter lands in this same release."

**Component test asserts these exact strings** (see the A1 assertion source in §Tests & Verification).

### F10 — write-normalisation decision (binding; justified against A2 + the PUT full-merge)

**Choose: always-send an explicit value** (`api_type: formData.api_type`), mirroring `secondary_upstream_model` (`:421`) rather than the omit-when-empty `undefined` pattern (`:422-427`).

**Justification:**
- **A2 "no rewrite on read":** the user's stated intent is that simply opening and re-saving a model must NOT silently change behaviour. `useApi.updateModel` PUTs the **full merged row** `{...current, ...updates, id}` (`useApi.ts:327-328`, `FE §4 line 69`), so the value that lands is whatever the form sends. Sending an explicit `api_type` (defaulting to `chat_completions` for legacy rows via F5) makes the write **idempotent**: a legacy row re-saved writes `chat_completions`, which is byte-equivalent to absent (BB migration default `''` ⇒ normalized `chat_completions`). No behavioural change, no surprising drop of an existing non-default value.
- **Omit-when-default would be wrong here** because `updateModel` merges `current` from the GET: if the stored row is `responses` and the form omitted `api_type`, the merge keeps `responses` — but this is fragile (depends on `current` freshness and on the FE never being the authority). Always-send is the **explicit** contract and matches how `secondary_upstream_model` already behaves.
- **Safety:** sending `chat_completions` when the user did not engage the control is harmless (it is the default); sending `responses` requires the user to have picked it AND a non-empty secondary (BE gate A5). The BE rejects `responses` without a secondary, so a mis-write is caught server-side, not silently applied.
- **Downgrade-correctness (AR N11 — the decisive argument):** omit-when-default would **silently discard an explicit `responses → chat_completions` downgrade** — the default-equal payload is overwritten by the stored `responses` in the `{...current, ...updates}` merge. Always-send is a correctness requirement, not a style choice. (Legacy rows: FE writes literal `"chat_completions"` where the column held `""` — indistinguishable and BE-equivalent, so A2 holds.) Optional submit-time validation (responses-without-secondary, before the BE 400) may be added in `handleSubmit` (`:328-407`); the verbatim A1 helper text cannot be extended.

---

## Ordered Tasks with Dependencies

| # | Task | Depends on | Acceptance |
|---|------|------------|------------|
| **T2.1** | Create `ApiTypeRadioGroup.tsx` (F1) | — | Renders two labelled radios; controlled; keyboard; no colour-only state; data-testids |
| **T2.2** | Add `api_type` to `types.ts` `Model` (F2) | — | Type compiles; optional union |
| **T2.3** | Add form state + handler + hydration default + add-mode default (F4–F6) | T2.2 | Edit shows stored value (default `chat_completions`); add defaults |
| **T2.4** | Insert control in `ModelForm.tsx` at `:699-700` (F3) | T2.1, T2.3 | Control visible under Secondary Upstream Model, above Peak Hour |
| **T2.5** | Add `api_type` to `ModelForm` onSave type + payload (F7, F8, F10) | T2.3 | Payload carries explicit `api_type` |
| **T2.6** | Add `api_type` to `ModelsTab` data type + both payload sites (F9) | T2.5 | Add + update payloads carry it |
| **T2.7** | Component unit test for `ApiTypeRadioGroup` — **B14: STRUCTURAL assertions, not arrow-key automation** | T2.1 | Labels + helper text verbatim (A1 table); selection fires `onChange`; **structural:** both inputs share the same `name`, are `type="radio"`, are focusable, `getByLabelText` resolves each option, **none `disabled`**; no colour-only state. Arrow-key navigation stays a **MANUAL gate item (NFR-7)** — happy-dom + `fireEvent` cannot drive browser-internal radio arrow movement, and `@testing-library/user-event` is not a dependency (adding it violates zero-new-deps) |
| **T2.8** | ModelForm integration tests (default/persist/legacy) + **lane-scope test lands on the ImgGen side (S16)** | T2.4–T2.6 | See test matrix |
| **T2.9** | List badge (F11) — **SKIPPED** | — | Not built (AR §7) |
| **T2.10** | `vitest run` from `pkg/ui/frontend`; `npx tsc --noEmit` parity; `package.json` diff | all | Green; exact tsc parity; empty diff |
| **T2.11** | **W7 — build + COMMIT the bundle:** `npm run build` → **commit `pkg/ui/static`** (it is TRACKED and go-embed'd — `server.go:123`; a type-only FE change still changes the content-hashed bundle, so "no bundle commit needed" — requirements assumption A-6 — is WRONG as written); record the new `index-<hash>.js` filename | T2.4–T2.6 | `pkg/ui/static` committed with the new `index-<hash>.js`; the embedded UI serves the new selector; the hash recorded for the phase4 S6 verification |

**P2 environment prerequisite (W8):** `npm ci` inside the worktree's `pkg/ui/frontend` (or symlink a node_modules + set `NODE_MODULES_SRC` — `phase2-gate.sh:46` resolves node_modules from the SCRIPT's own location, env-overridable). Without it neither vitest nor the build can run in the worktree.

---

## Tests & Verification

Run from `pkg/ui/frontend` (`npx vitest run src/components/config/__tests__/...`). Pattern: `vi.mock('../../../hooks/useApi')`, render with `onSave={vi.fn()}`, query by `data-testid`, assert `(onSave as Mock).mock.calls[0][0]` with `toMatchObject` and `not.toHaveProperty` (FE §6 lines 95-100).

| Test (new, under `src/components/config/__tests__/`) | Asserts | AC |
|------|---------|----|
| `ApiTypeRadioGroup.test.tsx` | **A1 assertion source:** each radio's label equals the verbatim A1 label (`v1/chat/completions`, `v1/responses`), helper text equals the verbatim A1 helper, persisted value is the token not the path; **B14 structural assertions:** both inputs share the same `name`, `type="radio"`, focusable, `getByLabelText` resolves each, **none `disabled`**; selecting fires `onChange('responses')`; selected state not colour-only (radio checked); `aria-describedby` present per option; **arrow-key navigation asserted MANUALLY at the gate (NFR-7), not automated here (B14)**. Strings sourced from the **A1 option table** above (§Components), verbatim. | A1, SC8 |
| `ModelForm.apiType.test.tsx` (**single file — consolidates the former `legacy` split, per the filename-alignment suggestion**) | **default on create** = `chat_completions`; **select responses → submit** → payload `api_type==='responses'`; **persistence round-trip**: save→re-render with `initialData={...stored:responses}`→ shows responses selected; **legacy case (FE-4)**: `initialData` with **no `api_type`** → radio shows `chat_completions`, submit writes `chat_completions` (idempotent); **explicit downgrade** responses→chat_completions persists (the always-send argument, N11) | SC1, SC8 |
| **`ImgGenModelForm.apiType.test.tsx`** (renamed standalone, S16 — filename aligned) | The image-gen lane's `onSave` payload has **no** `api_type` — `expect(arg).not.toHaveProperty('api_type')` beside the existing `ImgGenModelForm.test.tsx:312` secondary-upstream exclusion; the chat lane is the only lane that emits it | SC8, R8 |
| `ModelsTab.apiType.test.tsx` | add payload and update payload both carry `api_type` (F9); **round-trip: saved responses rehydrates selected** (requirements FE-3) | SC1 |

**Hermetic/gates (FE):**
- vitest green from `pkg/ui/frontend`.
- `npx tsc --noEmit` → exit 2 with error set **exactly** equal to `tsc-baseline.txt` (no new errors from the new files). **S17 — parity cuts BOTH ways: do NOT fix the pre-existing `peak_hour_*` drift while adding `api_type`** (`ModelsTab.tsx` update branch reads `data.peak_hour_*` `:133-137` not declared in the `:86-99` data type — among the 6 frozen baseline ModelsTab errors; REDUCING the count breaks `tsc-baseline.test.ts` exactly as adding would).
- `pkg/ui/frontend/package.json` diff **empty** (zero new deps — also why arrow-key automation stays manual: no `user-event`).
- `git diff --stat pkg/ui/frontend/src/components/config/ModelForm.tsx` etc. — review by eye for one stray `<Label>`/spacing.
- **Styling reconciliation note (N11):** brief A4.7's "SCSS conventions" is inaccurate for this codebase — the house style is Tailwind utilities inline in TSX (`AGENTS.md:283-287`; zero `.scss`, zero sass deps). Correction already recorded in `requirements.md` (NFR-9/FE-7). Nothing in this plan changes on styling.

---

## Risks (phase-scoped)

| # | Risk | Impact | Mitigation |
|---|------|--------|------------|
| P2-R1 | Add `api_type` to only ONE payload enumeration → tsc break / drop | High | F7 + F9 both; T2.10 tsc parity |
| P2-R2 | Control leaks into image-gen/decision/group lanes | Medium | `ModelForm` is chat-only renderer (`FE §2 line 22`); lane-scope test **on the ImgGen side** (S16: extended `ImgGenModelForm.test.tsx:304-313`) |
| P2-R3 | Omit-when-default chosen by mistake → silent downgrade discard | High | F10 always-send (**correctness requirement** — the downgrade argument, N11) |
| P2-R4 | tsc baseline drift — in EITHER direction (add OR "fix" the pre-existing drift) → gate REVIEW | Medium | tsc parity check both ways (S17); strict mode (`noUnusedLocals`/`noUnusedParameters`) — no unused props (S18 6-prop contract) |
| P2-R5 | Colour-only selected state (a11y) | Low | Native radio + label text carry state; A1 requirement |
| P2-R6 | New dependency smuggled in (incl. `user-event` for arrow-key automation) | Low | package.json diff empty; arrow-key stays manual (B14/NFR-7) |
| P2-R7 | `disabled?` prop or hide-when-empty sneaks in → A1-rule-2 violation | Medium | 6-prop contract has NO `disabled?`; always-rendered; BE 400 path via submit catch (AR §7) |

---

## Exit Criteria

- vitest green from `pkg/ui/frontend`.
- `npx tsc --noEmit` **exact** parity with `tsc-baseline.txt` — in BOTH directions (no new errors; the pre-existing `peak_hour_*` drift untouched, S17).
- `package.json` diff empty (no `user-event` — arrow-key automation stays manual, B14).
- All behavioural tests pass: default / persist / legacy / **ImgGen-side lane-scope (S16)** / downgrade (N11); reusable-component test passes with **structural** keyboard assertions (B14).
- Control placed exactly between `ModelForm.tsx:699` and `:701`, purple-themed, data-testids present, **always-rendered, no hide, no disable**.
- **`pkg/ui/static` committed with the new `index-<hash>.js` (T2.11)** — the bundle is tracked + go-embed'd; the hash recorded for the phase4 S6 verification.

---

## Rollback

Purely additive FE. Reverting the FE change leaves the backend flag and any stored `api_type` values intact (the DTO echoes them; older FE simply doesn't render the control, and the write path keeps `chat_completions`). No FE state migration exists.
