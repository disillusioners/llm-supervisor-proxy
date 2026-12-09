# Phase 2: FE — Reusable `api_type` Radio Group + Wiring + Component Tests

**Commission:** wi-ac82df5d · **Worktree:** `…-wt-responses-api-adapter`
**Sources:** `research-frontend.md` (FE) — all file:line below are from that file unless prefixed `BB`/`PR`. Decisions/gates: `decisions.md` (D-1..D-11). ADDENDUM 1 items A1–A4 are the binding requirements for this phase.

> **Test command discipline:** vitest MUST run from `pkg/ui/frontend` (`FE §6 line 101`; "from repo root the config + happy-dom are skipped and produce false failures"). `npx tsc --noEmit` is judged by **EXACT parity** with `pkg/ui/frontend/tsc-baseline.txt` (`FE §6 line 102`, `FE §8 lines 124`).

---

## Objective

Give operators a **reusable** protocol selector on the chat model form: a two-option radio group (Chat Completions / Responses) placed directly under the Secondary Upstream Model input, persisted as `api_type` on the model row, defaulting to `chat_completions` for legacy rows, and never leaking into non-chat lanes. Zero new dependencies; no rewrite-on-read.

---

## Components (file:line)

| Step | Component | Location | Change |
|------|-----------|----------|--------|
| F1 | **Reusable radio group (A1)** | new `pkg/ui/frontend/src/components/config/ApiTypeRadioGroup.tsx` | Props `{ value, options: {value,label,helper}[], onChange(value), name, testIdPrefix }`. Renders `<fieldset><legend>` + one `<label>` per option wrapping a native `<input type="radio">` (individually labelled), `role`/`aria` sane, keyboard-operable (native radios already are), **no colour-only state** (selected state expressed by the radio mark + label, not hue alone). Tailwind house idioms; **purple** secondary theme (`focus:ring-purple-500`, matching `ModelForm.tsx:692`); data-testids `api-type-radio-group`, `api-type-option-<value>` (kebab-case per `FE §5 line 83`). Slots alongside `MultiCredentialEditor.tsx` (`FE §5 line 82`). **No new deps** — plain Preact `<input type=radio>` (`FE §1 line 18`) |
| F2 | **Type** | `pkg/ui/frontend/src/types.ts:170` (adjacent to `secondary_upstream_model`) | `api_type?: 'chat_completions' \| 'responses';` with a comment mirroring the `kind` precedent (`:153-155`: absent ⇒ legacy default) |
| F3 | **Placement** | `pkg/ui/frontend/src/components/config/ModelForm.tsx` — insert between the secondary input block (`:682-699`) and the Peak Hour divider (`:701`) | Render `<ApiTypeRadioGroup>` using `formData.api_type` |
| F4 | **Form state + `handleInputChange`** | `ModelForm.tsx`: state `:132-164`, `handleInputChange` `:273-302` | Add `api_type: 'chat_completions' \| 'responses'` to the form-state type + init; ensure generic `[field]:value` setter handles it (or a dedicated handler) |
| F5 | **Hydration default** | `ModelForm.tsx:233-249` (the `??` mapper; `secondary_upstream_model ?? ''` at `:242`) | `api_type: initialData.api_type ?? 'chat_completions'` (the `kind` precedent, `FE §7 lines 107-108`) |
| F6 | **Add-mode default** | `ModelForm.tsx:252-268` | Reset `api_type: 'chat_completions'` |
| F7 | **onSave payload type** | `ModelForm.tsx:99-116` | Add `api_type?: 'chat_completions' \| 'responses';` (or the payload is rejected by tsc — `FE gotcha 1`) |
| F8 | **Payload site (form)** | `ModelForm.tsx:414-428` (`secondary_upstream_model` written `:421`) | Add `api_type` — see write-normalisation decision (F10) |
| F9 | **Second payload enumeration (ModelsTab)** | `ModelsTab.tsx:86-99` (data type), `:115` (add), `:131` (update) | Add `api_type?` to the type; map it into both add and update payloads |
| F10 | **Write normalisation (decide)** | `ModelForm.tsx:421` (always-string precedent) vs `:422-427` (omit-when-default precedent) | **Decide one** (below) |
| F11 | **Optional list badge** | `ModelsTab.tsx:407-421` (badge row; purple secondary badge `:415-420`) | Only if zero-risk: a `responses` badge; else skip (not required by ACs) |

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
| **T2.7** | Component unit test for `ApiTypeRadioGroup` | T2.1 | Labels, helper text, selection, keyboard (arrow keys), onChange |
| **T2.8** | ModelForm integration tests (default/persist/legacy/lane-scope) | T2.4–T2.6 | See test matrix |
| **T2.9** | (Optional) list badge (F11) | T2.6 | Only if zero-risk; skip otherwise |
| **T2.10** | `vitest run` from `pkg/ui/frontend`; `npx tsc --noEmit` parity; `package.json` diff | all | Green; exact tsc parity; empty diff |

---

## Tests & Verification

Run from `pkg/ui/frontend` (`npx vitest run src/components/config/__tests__/...`). Pattern: `vi.mock('../../../hooks/useApi')`, render with `onSave={vi.fn()}`, query by `data-testid`, assert `(onSave as Mock).mock.calls[0][0]` with `toMatchObject` and `not.toHaveProperty` (FE §6 lines 95-100).

| Test (new, under `src/components/config/__tests__/`) | Asserts | AC |
|------|---------|----|
| `ApiTypeRadioGroup.test.tsx` | **A1 assertion source:** each radio's label equals the verbatim A1 label (`v1/chat/completions`, `v1/responses`), helper text equals the verbatim A1 helper, persisted value is the token not the path; both options are selectable (neither disabled); selecting fires `onChange('responses')`; keyboard arrow navigation moves selection; selected state not colour-only (radio checked). Strings sourced from the **A1 option table** above (§Components), verbatim. | A1, SC8 |
| `ModelForm.apiType.test.tsx` | **default on create** = `chat_completions`; **select responses → submit** → payload `api_type==='responses'`; **persistence round-trip**: save→re-render with `initialData={...stored:responses}`→ shows responses selected | SC1, SC8 |
| `ModelForm.apiType.legacy.test.tsx` | `initialData` with **no `api_type`** (legacy fixture) → radio shows `chat_completions`; submit writes `chat_completions` (idempotent) | SC1, SC2, A2 |
| `ModelForm.apiType.laneScope.test.tsx` | mirrors `ImgGenModelForm.test.tsx:304-313` pattern: the image-gen lane's `onSave` payload has **no** `api_type` (kind-scoping exclusion); the chat lane is the only lane that emits it | SC8, R8 |
| `ModelsTab.apiType.test.tsx` | add payload and update payload both carry `api_type` (F9) | SC1 |

**Hermetic/gates (FE):**
- vitest green from `pkg/ui/frontend`.
- `npx tsc --noEmit` → exit 2 with error set **exactly** equal to `tsc-baseline.txt` (no new errors from the new files).
- `pkg/ui/frontend/package.json` diff **empty** (zero new deps).
- `git diff --stat pkg/ui/frontend/src/components/config/ModelForm.tsx` etc. — review by eye for one stray `<Label>`/spacing.

---

## Risks (phase-scoped)

| # | Risk | Impact | Mitigation |
|---|------|--------|------------|
| P2-R1 | Add `api_type` to only ONE payload enumeration → tsc break / drop | High | F7 + F9 both; T2.10 tsc parity |
| P2-R2 | Control leaks into image-gen/decision/group lanes | Medium | `ModelForm` is chat-only renderer (`FE §2 line 22`); lane-scope test mirroring `ImgGenModelForm.test.tsx:304-313` |
| P2-R3 | Omit-when-default chosen by mistake → stale-value merge surprises | Medium | F10 always-send decision (justified) |
| P2-R4 | New tsc error beyond baseline → gate REVIEW | Medium | tsc parity check; strict mode (`noUnusedLocals`/`noUnusedParameters`) — no unused props |
| P2-R5 | Colour-only selected state (a11y) | Low | Native radio + label text carry state; A1 requirement |
| P2-R6 | New dependency smuggled in | Low | package.json diff empty |

---

## Exit Criteria

- vitest green from `pkg/ui/frontend`.
- `npx tsc --noEmit` **exact** parity with `tsc-baseline.txt`.
- `package.json` diff empty.
- All four behavioural tests (default / persist / legacy / lane-scope) pass; reusable-component test passes.
- Control placed exactly between `ModelForm.tsx:699` and `:701`, purple-themed, data-testids present.

---

## Rollback

Purely additive FE. Reverting the FE change leaves the backend flag and any stored `api_type` values intact (the DTO echoes them; older FE simply doesn't render the control, and the write path keeps `chat_completions`). No FE state migration exists.
