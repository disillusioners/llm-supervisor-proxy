import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { render, cleanup } from '@testing-library/preact';
import { MultiCredentialEditor } from '../MultiCredentialEditor';
import type { CredentialGroup } from '../../../types';

// credential-group internal shares commission (2026-12-13) — the
// display-only effective-distribution readout on group-ref rows.
//
// The line is computed inline from (row.weight, availableGroups): the
// group's ref weight multiplied by each member's share of sum(shares).
// It renders ONLY on a group-ref row whose group has shares — legacy
// groups (no member_shares) and plain credential rows render nothing,
// so the DOM is byte-identical for them.

const creds = [
  { id: 'cred-oai-1', provider: 'openai' },
  { id: 'cred-oai-2', provider: 'openai' },
  { id: 'cred-oai-3', provider: 'openai' },
];

const groups: CredentialGroup[] = [
  {
    id: 'group-oai',
    name: 'OpenAI Pool',
    provider: 'openai',
    members: ['cred-oai-1', 'cred-oai-2', 'cred-oai-3'],
    member_shares: { 'cred-oai-1': 60, 'cred-oai-2': 40, 'cred-oai-3': 0 },
  },
  {
    id: 'group-legacy',
    name: 'Legacy Pool',
    provider: 'openai',
    members: ['cred-oai-1', 'cred-oai-2'],
  },
];

function distribution(container: Element, index: number): Element | null {
  return container.querySelector(
    `[data-testid="credential-row-group-distribution-${index}"]`,
  );
}

describe('MultiCredentialEditor — group distribution readout (shares commission)', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });
  afterEach(() => {
    cleanup();
  });

  it('S1 — a group-ref row with shares renders the distribution line in the ruled format (RAW S_i/Σ percent — fix pass 1: the % is the raw slice, not the effective weight slice)', () => {
    const { container } = render(
      <MultiCredentialEditor
        credentials={[{ credential_id: '', group_id: 'group-oai', weight: 50, position: 0 }]}
        availableCredentials={creds}
        availableGroups={groups}
        loading={false}
        onChange={vi.fn()}
      />,
    );
    const line = distribution(container, 0);
    expect(line).not.toBeNull();
    expect(line!.textContent).toBe(
      '50 × shares ⇒ cred-oai-1 60% [60/100] · cred-oai-2 40% [40/100] · cred-oai-3 0% (parked) [0/100] — group total = ref weight',
    );
  });

  it('S2 — a group-ref row WITHOUT shares renders nothing (legacy DOM unchanged)', () => {
    const { container } = render(
      <MultiCredentialEditor
        credentials={[{ credential_id: '', group_id: 'group-legacy', weight: 50, position: 0 }]}
        availableCredentials={creds}
        availableGroups={groups}
        loading={false}
        onChange={vi.fn()}
      />,
    );
    expect(distribution(container, 0)).toBeNull();
  });

  it('S3 — a plain credential row renders nothing even while other rows are shares groups', () => {
    const { container } = render(
      <MultiCredentialEditor
        credentials={[
          { credential_id: '', group_id: 'group-oai', weight: 50, position: 0 },
          { credential_id: 'cred-oai-1', weight: 50, position: 1 },
        ]}
        availableCredentials={creds}
        availableGroups={groups}
        loading={false}
        onChange={vi.fn()}
      />,
    );
    expect(distribution(container, 0)).not.toBeNull();
    expect(distribution(container, 1)).toBeNull();
  });

  it('S4 — the weight input carries the indexed testid + aria-label (no positional selection)', () => {
    const { container } = render(
      <MultiCredentialEditor
        credentials={[{ credential_id: '', group_id: 'group-oai', weight: 50, position: 0 }]}
        availableCredentials={creds}
        availableGroups={groups}
        loading={false}
        onChange={vi.fn()}
      />,
    );
    const weight = container.querySelector(
      '[data-testid="credential-weight-input-0"]',
    ) as HTMLInputElement;
    expect(weight).not.toBeNull();
    expect(weight.getAttribute('aria-label')).toBe('Credential 1 weight');
    expect(weight.value).toBe('50');
  });

  it('S5 — a NON-parked member never renders as 0% (W_ref=1, 60/40: the old effective-weight rounding printed 1%/0%)', () => {
    const { container } = render(
      <MultiCredentialEditor
        credentials={[{ credential_id: '', group_id: 'group-oai', weight: 1, position: 0 }]}
        availableCredentials={creds}
        availableGroups={groups}
        loading={false}
        onChange={vi.fn()}
      />,
    );
    const line = distribution(container, 0);
    expect(line).not.toBeNull();
    // Raw S_i/Σ at ref weight 1 — the invariant: cred-oai-2's 40-share
    // is a real slice and must NOT read "0%".
    expect(line!.textContent).toBe(
      '1 × shares ⇒ cred-oai-1 60% [60/100] · cred-oai-2 40% [40/100] · cred-oai-3 0% (parked) [0/100] — group total = ref weight',
    );
    expect(line!.textContent).not.toContain('cred-oai-2 0%');
  });

  it('S6 — the extreme-ratio case renders the <0.1% floor form (S_i=1, Σ=1e9 must not round to 0%)', () => {
    const extremeGroups: CredentialGroup[] = [
      {
        id: 'group-extreme',
        name: 'Extreme Pool',
        provider: 'openai',
        members: ['cred-oai-1', 'cred-oai-2'],
        member_shares: { 'cred-oai-1': 999999999, 'cred-oai-2': 1 },
      },
    ];
    const { container } = render(
      <MultiCredentialEditor
        credentials={[{ credential_id: '', group_id: 'group-extreme', weight: 50, position: 0 }]}
        availableCredentials={creds}
        availableGroups={extremeGroups}
        loading={false}
        onChange={vi.fn()}
      />,
    );
    const line = distribution(container, 0);
    expect(line).not.toBeNull();
    expect(line!.textContent).toBe(
      '50 × shares ⇒ cred-oai-1 100% [999999999/1000000000] · cred-oai-2 <0.1% [1/1000000000] — group total = ref weight',
    );
  });
});
