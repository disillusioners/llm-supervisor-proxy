import { describe, it, expect, beforeEach, afterEach } from 'vitest';
import { render, cleanup, fireEvent } from '@testing-library/preact';
import { FallbackChainEditor } from '../FallbackChainEditor';
import type { Model } from '../../../types';

// Dual-wire upstream support (P4, wi-2ff031d4) — the chain picker's per-row
// wire badge. A fallback hop runs on whichever ROW it lands on, so the hop's
// wire is THAT row's own api_type; the badge makes it visible. The badge is
// shown ONLY where api_type applies (kind chat / absent): image-gen /
// decision / group rows reject any non-empty api_type (ValidateAPIType kind
// guard), so a badge there would be a lie — a group hop's wire comes from its
// member rows. Unknown ids (dangling entries) carry no row data → no badge.

const mockModels: Model[] = [
  { id: 'm-resp', name: 'Resp Row', enabled: true, fallback_chain: [], kind: 'chat', api_type: 'responses' } as any,
  { id: 'm-chat', name: 'Chat Row', enabled: true, fallback_chain: [], kind: 'chat', api_type: 'chat_completions' } as any,
  { id: 'm-legacy', name: 'Legacy Row', enabled: true, fallback_chain: [], kind: undefined } as any,
  { id: 'm-grp', name: 'Group Row', enabled: true, fallback_chain: [], kind: 'group', members: [] } as any,
  { id: 'm-img', name: 'Img Row', enabled: true, fallback_chain: [], kind: 'image-gen' } as any,
];

function badgeTexts(container: any): string[] {
  return (Array.from(container.querySelectorAll('[data-testid="chain-picker-wire-badge"]')) as HTMLElement[]).map(
    (b) => (b.textContent || '').trim(),
  );
}

describe('FallbackChainEditor — per-row wire badge (wi-2ff031d4)', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });
  afterEach(() => {
    cleanup();
  });

  function renderEditor(value: string[]) {
    return render(
      <FallbackChainEditor value={value} onChange={() => {}} models={mockModels} />,
    );
  }

  it('responses row -> badge "responses" with the every-leg title/aria-label', () => {
    const { container } = renderEditor(['m-resp']);
    const badge = container.querySelector('[data-testid="chain-picker-wire-badge"]') as HTMLElement;
    expect(badge).not.toBeNull();
    expect((badge.textContent || '').trim()).toBe('responses');
    expect(badge.getAttribute('title')).toBe('upstream wire of this row — applies on every leg');
    expect(badge.getAttribute('aria-label')).toBe('upstream wire of this row — applies on every leg');
  });

  it('chat row -> badge "chat_completions"; absent api_type normalizes to chat_completions', () => {
    const { container } = renderEditor(['m-chat', 'm-legacy']);
    expect(badgeTexts(container)).toEqual(['chat_completions', 'chat_completions']);
  });

  it('no badge where api_type is not applicable — a group row in the chain carries no wire badge', () => {
    // the chat-lane accepted group is addable in the picker; its hop wire is
    // decided by its MEMBER rows — no badge on the group row itself
    const { container } = renderEditor(['m-grp']);
    expect(container.querySelectorAll('[data-testid="chain-picker-wire-badge"]').length).toBe(0);
    expect((container.textContent || '').trim()).toContain('m-grp');
  });

  it('unknown (dangling) id -> no badge, the existing unknown-model marker stays', () => {
    const { container } = renderEditor(['ghost-row']);
    expect(container.querySelectorAll('[data-testid="chain-picker-wire-badge"]').length).toBe(0);
    expect(container.querySelector('[data-testid="fallback-chain-unknown-0"]')).not.toBeNull();
  });

  it('mixed chain: each landed row shows ITS OWN wire, in chain order', () => {
    const { container } = renderEditor(['m-resp', 'm-chat', 'm-grp']);
    expect(badgeTexts(container)).toEqual(['responses', 'chat_completions']);
  });

  it('picker still allows adding rows (badge is display-only, no behavioural change)', () => {
    const { container } = renderEditor(['m-resp']);
    const select = container.querySelector('[data-testid="fallback-chain-select"]') as HTMLSelectElement;
    expect(select).not.toBeNull();
    // chat + legacy + accepted group rows are offered (m-img excluded upstream
    // by the lane filter, m-resp already in the chain)
    const options = Array.from(select.options).map((o) => o.value);
    expect(options).toContain('m-chat');
    expect(options).toContain('m-legacy');
    expect(options).toContain('m-grp');
    expect(options).not.toContain('m-img');
    expect(options).not.toContain('m-resp');
    const addBtn = container.querySelector('[data-testid="fallback-chain-add"]') as HTMLButtonElement;
    expect(addBtn.disabled).toBe(true); // nothing selected yet
    fireEvent.change(select, { target: { value: 'm-chat' } });
    expect(addBtn.disabled).toBe(false);
  });
});
