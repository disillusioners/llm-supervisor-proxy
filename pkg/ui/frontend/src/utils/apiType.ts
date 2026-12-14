// Dual-wire upstream support (P4, wi-2ff031d4) — the FE mirror of the Go
// read-side normaliser `NormalizeAPIType` (pkg/models/config.go:201-212):
//
//   "" / "chat_completions" -> "chat_completions"
//   "responses"             -> "responses"
//   anything else           -> "chat_completions"  (defensive downgrade)
//
// The write path REJECTS unknown values (ValidateAPIType, same file), so the
// downgrade here only ever sees legacy/persisted rows — the same defensive
// contract as the Go twin, mirrored verbatim. The admin GET returns the RAW
// stored value and does NOT normalize (server.go:2400), so every FE consumer
// of `row.api_type` must go through `normalizeApiType`.
//
// Effective wire PER LEG (architecture-recommendation §D7b):
//
//   main      = normalizeApiType(row.api_type)   — ALWAYS, secondary present or not
//   secondary = row.secondary ? the same wire : null
//
// The secondary leg INHERITS the row's api_type (same upstream/base — the
// executor drives both legs from the row's own flag). There is deliberately
// NO `fallback` key: a fallback hop lands on ANOTHER row and uses THAT row's
// own api_type — never a property of this row, and not predictable here.
// The per-row wire badge (models list / chain picker) is how a hop's wire
// becomes visible: it is the LANDED row's badge.

// L12: the wire literal union has ONE source — `ApiType` (src/types.ts:153).
// apiType.ts stays the AUTHORITATIVE derivation module: everything downstream
// (normalizeApiType, the per-leg wire, the badge text) still flows through here.
import type { ApiType } from '../types';

export type UpstreamWire = ApiType;

// FE twin of NormalizeAPIType (pkg/models/config.go:201-212). Empty/absent
// and 'chat_completions' resolve to chat_completions; 'responses' resolves to
// responses; ANY other value downgrades to chat_completions (the write path
// rejects unknown values, so this is a defensive read, not a validation).
export function normalizeApiType(v: string | null | undefined): UpstreamWire {
  if (v === 'responses') return 'responses';
  return 'chat_completions';
}

export interface EffectiveWireLegs {
  main: UpstreamWire;
  // null ⇔ the row has no secondary upstream (nothing to inherit the wire).
  secondary: UpstreamWire | null;
}

// Per-leg effective wire of a model row. `secondary` is non-null exactly when
// the row carries a non-empty secondary_upstream_model, in which case it is
// the SAME wire as main (the secondary leg inherits the row's api_type).
export function effectiveWirePerLeg(row: {
  api_type?: string | null;
  secondary_upstream_model?: string | null;
}): EffectiveWireLegs {
  const wire = normalizeApiType(row?.api_type);
  // Go truth: the executor treats the secondary leg as present when the field
  // is non-empty (`!= ""`) — plain truthiness mirrors that exactly (no trim).
  const hasSecondary = !!row?.secondary_upstream_model;
  return { main: wire, secondary: hasSecondary ? wire : null };
}

// Render the legs exactly as the plan's literal:
//   "main=responses · secondary=n/a"
// (middle dot U+00B7, single spaces; secondary=null renders "n/a").
export function formatEffectiveWire(legs: EffectiveWireLegs): string {
  const secondary = legs.secondary ?? 'n/a';
  return `main=${legs.main} · secondary=${secondary}`;
}
