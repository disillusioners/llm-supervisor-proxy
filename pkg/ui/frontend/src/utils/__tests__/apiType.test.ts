import { describe, it, expect } from 'vitest';
import {
  normalizeApiType,
  effectiveWirePerLeg,
  formatEffectiveWire,
} from '../apiType';

// Dual-wire upstream support (P4, wi-2ff031d4) — AC7 table. The helper
// mirrors NormalizeAPIType (pkg/models/config.go:201-212): "" / unknown ->
// chat_completions (defensive downgrade; the write path rejects unknown
// values), "responses" -> responses. Per-leg semantics (AR §D7b): main is
// normalizeApiType(api_type) ALWAYS; the secondary leg inherits the row's
// api_type when a secondary_upstream_model is set; there is NO fallback key.
describe('apiType — FE mirror of NormalizeAPIType + per-leg effective wire', () => {
  describe('normalizeApiType', () => {
    it('"" (absent/empty) resolves to chat_completions', () => {
      expect(normalizeApiType('')).toBe('chat_completions');
    });

    it('null / undefined resolve to chat_completions', () => {
      expect(normalizeApiType(null)).toBe('chat_completions');
      expect(normalizeApiType(undefined)).toBe('chat_completions');
    });

    it('"chat_completions" resolves to chat_completions', () => {
      expect(normalizeApiType('chat_completions')).toBe('chat_completions');
    });

    it('"responses" resolves to responses', () => {
      expect(normalizeApiType('responses')).toBe('responses');
    });

    it('any other value downgrades to chat_completions (defensive twin)', () => {
      expect(normalizeApiType('grpc')).toBe('chat_completions');
      expect(normalizeApiType('RESPONSES')).toBe('chat_completions');
      expect(normalizeApiType('chat-completions')).toBe('chat_completions');
    });
  });

  describe('effectiveWirePerLeg — AC7 table', () => {
    const cases: Array<{
      name: string;
      api_type?: string | null;
      secondary_upstream_model?: string | null;
      main: 'chat_completions' | 'responses';
      secondary: 'chat_completions' | 'responses' | null;
    }> = [
      // ('' , none) -> main=chat_completions, secondary=n/a
      { name: 'empty api_type, no secondary', api_type: '', main: 'chat_completions', secondary: null },
      // ('chat_completions','x') -> main=chat_completions, secondary=chat_completions
      { name: 'chat_completions with secondary', api_type: 'chat_completions', secondary_upstream_model: 'x', main: 'chat_completions', secondary: 'chat_completions' },
      // ('responses', none) -> main=responses, secondary=n/a
      { name: 'responses without secondary', api_type: 'responses', main: 'responses', secondary: null },
      // ('responses','x') -> main=responses, secondary=responses
      { name: 'responses with secondary', api_type: 'responses', secondary_upstream_model: 'x', main: 'responses', secondary: 'responses' },
    ];

    for (const c of cases) {
      it(`${c.name}: main=${c.main}, secondary=${c.secondary ?? 'n/a'}`, () => {
        expect(effectiveWirePerLeg({ api_type: c.api_type, secondary_upstream_model: c.secondary_upstream_model })).toEqual({
          main: c.main,
          secondary: c.secondary,
        });
      });
    }

    it('absent fields (undefined) behave like empty: main=chat_completions, secondary=null', () => {
      expect(effectiveWirePerLeg({})).toEqual({ main: 'chat_completions', secondary: null });
    });

    it('empty-string secondary counts as no secondary (Go `!= ""` truth)', () => {
      expect(effectiveWirePerLeg({ api_type: 'responses', secondary_upstream_model: '' })).toEqual({
        main: 'responses',
        secondary: null,
      });
    });

    it('secondary leg INHERITS the row api_type — main and secondary are always equal when secondary exists', () => {
      const legs = effectiveWirePerLeg({ api_type: 'responses', secondary_upstream_model: 'glm-4-flash' });
      expect(legs.secondary).toBe(legs.main);
    });

    it('no fallback key anywhere in the result', () => {
      const legs = effectiveWirePerLeg({ api_type: 'responses', secondary_upstream_model: 'x' });
      expect(Object.keys(legs).sort()).toEqual(['main', 'secondary']);
    });
  });

  describe('formatEffectiveWire — exact plan literal', () => {
    it('responses without secondary: "main=responses · secondary=n/a"', () => {
      expect(formatEffectiveWire(effectiveWirePerLeg({ api_type: 'responses' }))).toBe(
        'main=responses · secondary=n/a',
      );
    });

    it('responses with secondary: "main=responses · secondary=responses"', () => {
      expect(
        formatEffectiveWire(effectiveWirePerLeg({ api_type: 'responses', secondary_upstream_model: 'glm-4-flash' })),
      ).toBe('main=responses · secondary=responses');
    });

    it('default row: "main=chat_completions · secondary=n/a"', () => {
      expect(formatEffectiveWire(effectiveWirePerLeg({}))).toBe(
        'main=chat_completions · secondary=n/a',
      );
    });

    it('chat_completions with secondary: "main=chat_completions · secondary=chat_completions"', () => {
      expect(
        formatEffectiveWire(effectiveWirePerLeg({ api_type: 'chat_completions', secondary_upstream_model: 'x' })),
      ).toBe('main=chat_completions · secondary=chat_completions');
    });

    it('separator is U+00B7 (middle dot) with single spaces — not hyphen, not bullet', () => {
      const s = formatEffectiveWire(effectiveWirePerLeg({ api_type: 'responses' }));
      // exactly one middle dot, no hyphen-separator variant, no double
      // spaces WITHIN either half (the plan literal is single-spaced)
      expect(s.split('\u00B7').length - 1).toBe(1);
      expect(s).not.toContain(' - ');
      for (const half of s.split('\u00B7')) {
        expect(half).not.toContain('  ');
      }
    });
  });
});
