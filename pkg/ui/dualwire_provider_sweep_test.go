package ui

// dualwire_provider_sweep_test.go — W3 (pre-ship code-review follow-up,
// dual-wire-upstream wi-2ff031d4): the provider-SWEEP guard for the
// advisory set.
//
// apiTypeResponsesAdvisoryProviders (server.go) is a hard-coded list
// duplicating pkg/providers/factory.go's construction-refusal arms. A
// FUTURE provider arm — say a new chat-only identity that
// providers.NewProvider refuses, added to the factory switch and to
// GetProviderTypes() — would be silently accepted by the save-time gate
// with NO advisory WARN if nobody remembers the list: T9's INV-3
// violation, born the moment the new type lands.
//
// T9 (dualwire_api_type_gate_test.go) pins the invariants over a
// hand-curated TABLE — a new type does not add itself to that table, so
// it cannot catch the drift. THIS test sweeps the ENUMERATION:
// providers.GetProviderTypes() is iterated and every invariant is
// asserted per type, so a newly added provider type is covered the
// moment it appears in the factory's own list. The factory list is the
// single source of identity; the sweep adds the count pin below so a
// silently SHRINKING enumeration cannot fake a pass either.
//
// The four invariants per type (the same INV numbering T9 defines):
//
//	INV-1 (no false refusal) — a hard gate refusal never lands on a
//	    provider the factory can serve on the responses wire.
//	INV-2 (the WARN set IS the construction-refusal set) — every
//	    type whose providers.NewProvider(p,"","") fails to construct,
//	    or whose responses wrap refuses, is either hard-refused (the
//	    minimax family) or advisory-WARNed. NEVER silently accepted.
//	    Conversely (no false WARN): the advisory WARN's own text says
//	    the row WILL be refused at request-time construction — so a
//	    WARN on a factory-servable provider would be a false statement
//	    and is a failure too.
//	INV-3 (no silent divergence) — an accept-silent verdict means the
//	    factory actually serves api_type=responses for that type.
//	INV-4 (the refusal set IS the predicate) — the gate hard-refuses
//	    a type iff !providers.ResponsesWireSupported(lowercased).
//
// The sweep calls the gate helper DIRECTLY (the unexported
// gateAPITypeResponsesWire — the ONE helper all four write sites call)
// so a verdict is the GATE's own, not masked by an unrelated surface
// rule. Verdict classification and log capture reuse the T9 helpers
// (same package, same fixture machinery).

import (
	"strings"
	"testing"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/models"
	"github.com/disillusioners/llm-supervisor-proxy/pkg/providers"
)

// TestDualWire_ProviderSweep_AdvisorySetCoversEveryEnumeratedType —
// the W3 guard: iterate EVERY providers.GetProviderTypes() entry and
// assert the four invariants per type.
func TestDualWire_ProviderSweep_AdvisorySetCoversEveryEnumeratedType(t *testing.T) {
	types := providers.GetProviderTypes()

	// COVERAGE PIN. 15 = the enumerated provider identities today, in
	// GetProviderTypes order: openai, anthropic, gemini, zhipu, azure,
	// zai, minimax, 9router, grok, deepseek, opencode, opencodego,
	// lightllm, openrouter, typesafe. The count is the ANTI-SHRINK
	// guard, asserted BEFORE the sweep runs: adding a provider arm to
	// the factory and the enumeration is a deliberate edit that must
	// bump this constant (and the sweep below then covers the new type
	// automatically, because it iterates the enumeration itself); a
	// truncated or silently-shrinking enumeration fails here instead
	// of faking a pass over a smaller list.
	const wantCoverage = 15
	if len(types) != wantCoverage {
		t.Fatalf("providers.GetProviderTypes() = %d types (%v), want %d — the enumeration changed; bump this pin deliberately so the sweep below covers the new shape", len(types), types, wantCoverage)
	}

	visited := make(map[string]bool, len(types))

	for _, pt := range types {
		t.Run(string(pt), func(t *testing.T) {
			p := string(pt)
			visited[p] = true
			lowered := strings.ToLower(p)

			// ── the FACTORY's verdicts, probed directly ──────────────
			// construction: NewProvider's own arms (the four
			// not-implemented identities + the default arm).
			_, constructErr := providers.NewProvider(p, "", "")
			constructionOK := constructErr == nil
			// the responses binding: NewProvider + the wrap step.
			_, responsesErr := providers.NewProviderWithAPIType(p, "", "", models.APITypeResponses)
			responsesServed := responsesErr == nil
			// wrap-refused: the base constructed, the wrap refused.
			wrapRefused := constructionOK && !responsesServed
			// the factory refuses the responses binding overall
			// (construction-refused OR wrap-refused).
			factoryRefusesResponses := !constructionOK || wrapRefused

			// ── the GATE's verdict ────────────────────────────────────
			// One fresh harness per type (no credential-id collisions);
			// the helper registers the credential with THIS provider
			// identity and captures the advisory WARN log itself.
			ts := newModelTestServer()
			gateOutcome, gateErr, logged := dualWireGateVerdict(t, ts, "sweep-model", "sweep-cred", p, models.APITypeResponses)
			refused := gateErr != nil
			warned := gateOutcome == dualWireGateAcceptWarn
			acceptedSilent := gateErr == nil && !warned

			// INV-1 — no false refusal: a hard gate refusal only lands
			// on a provider the factory CANNOT serve on the responses
			// wire.
			if refused && responsesServed {
				t.Fatalf("INV-1 false refusal: the save gate hard-refused provider %q (err=%v) but the factory SERVES api_type=responses for it:\n%s", p, gateErr, logged)
			}

			// INV-2 — the WARN set IS the construction-refusal set:
			// construction-refused or wrap-refused ⇒ hard-refused OR
			// advisory-WARNed, never silently accepted.
			if factoryRefusesResponses && !refused && !warned {
				t.Fatalf("INV-2 silent acceptance: provider %q is refused by the factory (construction err=%v, responses err=%v) yet the gate accepted it with NO advisory WARN — a future construction arm drifted out of the advisory set:\n%s", p, constructErr, responsesErr, logged)
			}
			// The WARN is factual: its text states the row WILL be
			// refused at request-time construction, so a WARN on a
			// factory-servable provider is a false statement.
			if warned && responsesServed {
				t.Fatalf("INV-2 false WARN: provider %q carries the advisory WARN but the factory SERVES api_type=responses for it — the advisory set over-warned:\n%s", p, logged)
			}

			// INV-3 — no silent divergence: an accept-silent verdict
			// means the factory actually serves the responses wire.
			if acceptedSilent && !responsesServed {
				t.Fatalf("INV-3 silent divergence: provider %q was accepted with NO warn, but the factory does NOT serve api_type=responses for it (construction err=%v, responses err=%v):\n%s", p, constructErr, responsesErr, logged)
			}

			// INV-4 — the refusal set IS !ResponsesWireSupported
			// (lowercased): the gate's hard refusals and the exported
			// predicate cannot disagree on any enumerated type.
			if refused != !providers.ResponsesWireSupported(lowered) {
				t.Fatalf("INV-4 predicate divergence: gate refused=%v, ResponsesWireSupported(%q)=%v — the hard-refusal set must be EXACTLY the !supported set:\n%s", refused, lowered, providers.ResponsesWireSupported(lowered), logged)
			}
		})
	}

	// The sweep visited every enumerated type — the subtests above ran
	// for the full enumeration (belt-and-braces next to the count pin).
	if len(visited) != wantCoverage {
		t.Fatalf("sweep visited %d distinct types, want %d — the per-type subtests did not all run", len(visited), wantCoverage)
	}
}
