# Phase 4: UI (D7b)

## Objective

Correct the UI to reflect the new per-attempt wire semantics: rewrite the helper text (delete the old "binds to the secondary leg" wording), show an FE-computed `main=<X> · secondary=<Y>` readout (`main = NormalizeAPIType(row.api_type)` always; `secondary = row.secondary ? same : n/a`), add a per-row wire badge in the models list / chain picker so a fallback hop's wire is visible as the landed row's wire, and keep `tsc-baseline.txt` count + file-set discipline. No API response-shape change.

## Files Owned (sole writer: Phase 4)

| # | File | Change |
|---|------|--------|
| 1 | `pkg/ui/frontend/src/components/config/ModelForm.tsx` | Corrected helper text ("api_type applies to this row on every leg — the primary upstream and the secondary model share it"); `main`/`secondary` readout; remove old "binds to the secondary leg" wording |
| 2 | `pkg/ui/frontend/src/components/config/ApiTypeRadioGroup.tsx` | Helper-text alignment with new semantics |
| 3 | `pkg/ui/frontend/src/components/config/ModelsTab.tsx` + `FallbackChainEditor.tsx` | Per-row wire badge (fallback hop's wire visible as the landed row's wire) |
| 4 | `pkg/ui/frontend/src/types.ts` | Update `:147-150` / `:183-187` docs that still describe the OLD secondary-leg precedence |
| 5 | `pkg/ui/frontend/src/utils/apiType.ts` (new) | Shared FE `NormalizeAPIType` helper for the `main`/`secondary` readout |
| 6 | FE unit tests + `tsc-baseline.txt` | T10 assertions; tsc exact-match (18/9, per-file counts + file key set) |

## Ordered Tasks

| # | Task | Depends On | Acceptance |
|---|------|------------|------------|
| 1 | Verify anchors: `ModelForm.tsx:688-704`, `ApiTypeRadioGroup.tsx` exists | P1 (effective-wire semantics) | Anchors confirmed |
| 2 | Rewrite helper text in `ModelForm.tsx` radio options: chat_completions default; responses "applies to this row on every leg — primary upstream and secondary model share it" | 1 | Old "binds to the secondary leg" wording deleted |
| 3 | Add FE-computed readout `effective wire: main=<X> · secondary=<Y>` where `main = NormalizeAPIType(row.api_type)` (always) and `secondary = row.secondary_upstream_model ? NormalizeAPIType(row.api_type) : n/a` | 2 | Readout present on save + reload |
| 4 | Do NOT render `fallback` in the per-row form (would be a lie); instead add a small wire badge in the models list / chain picker so a fallback hop's wire is visible as the landed row's wire | 2 | Badge present; no fallback field in form |
| 5 | Update FE unit tests for T10: create responses row on opencode-go cred → save → reload shows responses + `main=responses · secondary=n/a`; switch provider to minimax + responses → save refused 400 | 3,4 | Tests pass |
| 6 | Update `tsc-baseline.txt` count + file-set per discipline (new TS6133 on new files counts) OR deliberately re-baseline `tsc-baseline.txt` + its header (`:14-26`) with cause + owner named in the commit | 5 | `npm test` exact-match green: 18 errors / 9 files, per-file counts + file key set unchanged (`tsc-baseline.test.ts:141/:146/:149-156`) |

## Coupling

- **Loose with P1:** depends on effective-wire semantics, not on code.
- **Loose with P3:** save-time 400 surfaces here (P3 owns the gate).

## Risks (phase-specific)

- 🟡 New TS6133 on new files counts against the baseline — must update `tsc-baseline.txt` deliberately.
- 🟡 Two at-risk baselined files edited by P4: `ModelForm.tsx` (1 err) and `ModelsTab.tsx` (6 errs) — any count delta in either direction turns `npm test` RED. Re-baseline discipline: any re-baseline commit of `tsc-baseline.txt` MUST name the **cause** and the **owner**.
- 🟢 No API response-shape change — readout computed FE-side from fields already present.

## Exit Criterion

Phase 4 is complete when: (a) helper text corrected; (b) readout shows `main=responses · secondary=n/a` on reload for a responses row without secondary; (c) per-row wire badge present; (d) T10 **unit-level** assertions pass (helper text, readout, badge, save-400 surfacing); the real-browser run is P5's (P5-owned harness); (e) `npm test` exact-match green (18/9, per-file counts + file key set unchanged) and `npx tsc --noEmit` baseline-compared; any re-baseline commit of `tsc-baseline.txt` names the **cause** and the **owner** (at-risk baselined files: `ModelForm.tsx` (1 err), `ModelsTab.tsx` (6 errs)).
