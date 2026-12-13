import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { render, cleanup, fireEvent } from '@testing-library/preact';
import { CredentialGroupForm } from '../CredentialGroupForm';
import type { Credential, Provider } from '../../../types';

// credential-groups commission (2026-11-16) — the credential-group
// form: provider vocabulary, provider-filtered member picker, the
// submit-time guards (missing id/name, empty member list, duplicate
// member, missing member, cross-provider member)
// and the member-share guards (exact cover, 0..1e9 integers, sum > 0, explicit clear)
// and the save payload. (shares: 2026-12-13)

const mockProviders: Provider[] = [
  { type: 'openai', name: 'OpenAI', base_url: 'https://api.openai.com/v1', color: 'green' },
  { type: 'minimax', name: 'MiniMax', base_url: 'https://api.minimax.io/v1', color: 'yellow' },
];

const mockCredentials: Credential[] = [
  { id: 'cred-oai-1', provider: 'openai' },
  { id: 'cred-oai-2', provider: 'openai' },
  { id: 'cred-mm-1', provider: 'minimax' },
];

vi.mock('../../../hooks/useApi', async (importOriginal) => {
  const real = await importOriginal<typeof import('../../../hooks/useApi')>();
  return {
    ...real,
    useProviders: vi.fn(() => ({ providers: mockProviders, loading: false })),
  };
});

function formEl(container: Element): HTMLFormElement {
  return container.querySelector('form') as HTMLFormElement;
}

function errorText(container: Element): string {
  const el = container.querySelector('[data-testid="credential-group-form-error"]');
  return el ? el.textContent || '' : '';
}

function setInput(container: Element, testId: string, value: string): void {
  const input = container.querySelector(`[data-testid="${testId}"]`) as HTMLInputElement;
  fireEvent.input(input, { target: { value } });
}

function setShare(container: Element, index: number, value: string): void {
  const input = container.querySelector(
    `[data-testid="credential-group-member-share-input-${index}"]`,
  ) as HTMLInputElement;
  fireEvent.input(input, { target: { value } });
}

function selectMember(container: Element, index: number, value: string): void {
  fireEvent.change(
    container.querySelector(`[data-testid="credential-group-member-select-${index}"]`) as HTMLSelectElement,
    { target: { value } },
  );
}

describe('CredentialGroupForm (credential-groups commission)', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });
  afterEach(() => {
    cleanup();
    vi.clearAllMocks();
  });

  it('C1 — the provider select is fed by useProviders()', () => {
    const { container } = render(
      <CredentialGroupForm
        mode="add"
        credentials={mockCredentials}
        onSave={vi.fn()}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    const select = container.querySelector(
      '[data-testid="credential-group-provider-select"]',
    ) as HTMLSelectElement;
    const values = Array.from(select.querySelectorAll('option')).map((o) => o.value);
    expect(values).toEqual(['openai', 'minimax']);
  });

  it('C2 — the member picker only offers credentials of the group provider', () => {
    const { container } = render(
      <CredentialGroupForm
        mode="add"
        credentials={mockCredentials}
        onSave={vi.fn()}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    fireEvent.click(container.querySelector('[data-testid="credential-group-member-add"]')!);
    let select = container.querySelector(
      '[data-testid="credential-group-member-select-0"]',
    ) as HTMLSelectElement;
    let values = Array.from(select.querySelectorAll('option')).map((o) => o.value);
    expect(values).toContain('cred-oai-1');
    expect(values).not.toContain('cred-mm-1');

    // Switch the group provider — the picker's options follow.
    fireEvent.change(
      container.querySelector('[data-testid="credential-group-provider-select"]') as HTMLSelectElement,
      { target: { value: 'minimax' } },
    );
    select = container.querySelector(
      '[data-testid="credential-group-member-select-0"]',
    ) as HTMLSelectElement;
    values = Array.from(select.querySelectorAll('option')).map((o) => o.value);
    expect(values).toContain('cred-mm-1');
    expect(values).not.toContain('cred-oai-1');
  });

  it('C3 — a cross-provider member is rejected at submit', () => {
    const onSave = vi.fn();
    const { container } = render(
      <CredentialGroupForm
        mode="edit"
        initialData={{
          id: 'pool-1',
          name: 'Pool 1',
          provider: 'openai',
          members: ['cred-mm-1'],
        }}
        credentials={mockCredentials}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    fireEvent.submit(formEl(container));
    expect(errorText(container)).toContain('Member cred-mm-1 is not a openai credential');
    expect(onSave).not.toHaveBeenCalled();
  });

  it('C4 — a member that does not exist is rejected at submit', () => {
    const onSave = vi.fn();
    const { container } = render(
      <CredentialGroupForm
        mode="edit"
        initialData={{ id: 'pool-1', name: 'Pool 1', provider: 'openai', members: ['ghost'] }}
        credentials={mockCredentials}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    fireEvent.submit(formEl(container));
    expect(errorText(container)).toContain('Member ghost does not exist');
    expect(onSave).not.toHaveBeenCalled();
  });

  it('C5 — a duplicate member is rejected at submit', () => {
    const onSave = vi.fn();
    const { container } = render(
      <CredentialGroupForm
        mode="edit"
        initialData={{
          id: 'pool-1',
          name: 'Pool 1',
          provider: 'openai',
          members: ['cred-oai-1', 'cred-oai-1'],
        }}
        credentials={mockCredentials}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    fireEvent.submit(formEl(container));
    expect(errorText(container)).toContain('Member cred-oai-1 is listed more than once');
    expect(onSave).not.toHaveBeenCalled();
  });

  it('C6 — an empty member list is rejected at submit', () => {
    const onSave = vi.fn();
    const { container } = render(
      <CredentialGroupForm
        mode="edit"
        initialData={{ id: 'pool-1', name: 'Pool 1', provider: 'openai', members: [] }}
        credentials={mockCredentials}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    fireEvent.submit(formEl(container));
    expect(errorText(container)).toContain('Add at least one member credential');
    expect(onSave).not.toHaveBeenCalled();
  });

  it('C7 — the group ID is disabled in edit mode', () => {
    const { container } = render(
      <CredentialGroupForm
        mode="edit"
        initialData={{ id: 'pool-1', name: 'Pool 1', provider: 'openai', members: ['cred-oai-1'] }}
        credentials={mockCredentials}
        onSave={vi.fn()}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    const idInput = container.querySelector(
      '[data-testid="credential-group-id-input"]',
    ) as HTMLInputElement;
    expect(idInput.disabled).toBe(true);
    expect(idInput.value).toBe('pool-1');
  });

  it('C8 — the save payload is {id,name,provider,members}', async () => {
    const onSave = vi.fn().mockResolvedValue(undefined);
    const { container } = render(
      <CredentialGroupForm
        mode="add"
        credentials={mockCredentials}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    setInput(container, 'credential-group-id-input', 'pool-1');
    setInput(container, 'credential-group-name-input', 'Pool One');
    fireEvent.click(container.querySelector('[data-testid="credential-group-member-add"]')!);
    fireEvent.change(
      container.querySelector('[data-testid="credential-group-member-select-0"]') as HTMLSelectElement,
      { target: { value: 'cred-oai-2' } },
    );
    fireEvent.submit(formEl(container));

    await vi.waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    expect(onSave).toHaveBeenCalledWith({
      id: 'pool-1',
      name: 'Pool One',
      provider: 'openai',
      members: ['cred-oai-2'],
    });
  });

  it('C9 — shares on both members produce the 5-key payload with member_shares', async () => {
    const onSave = vi.fn().mockResolvedValue(undefined);
    const { container } = render(
      <CredentialGroupForm
        mode="add"
        credentials={mockCredentials}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    setInput(container, 'credential-group-id-input', 'pool-1');
    setInput(container, 'credential-group-name-input', 'Pool One');
    fireEvent.click(container.querySelector('[data-testid="credential-group-member-add"]')!);
    fireEvent.click(container.querySelector('[data-testid="credential-group-member-add"]')!);
    selectMember(container, 0, 'cred-oai-1');
    selectMember(container, 1, 'cred-oai-2');
    setShare(container, 0, '60');
    setShare(container, 1, '40');
    fireEvent.submit(formEl(container));

    await vi.waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    expect(onSave).toHaveBeenCalledWith({
      id: 'pool-1',
      name: 'Pool One',
      provider: 'openai',
      members: ['cred-oai-1', 'cred-oai-2'],
      member_shares: { 'cred-oai-1': 60, 'cred-oai-2': 40 },
    });
  });

  it('C9b — typing a share then clearing it yields the exact 4-key payload (absence, not 0)', async () => {
    const onSave = vi.fn().mockResolvedValue(undefined);
    const { container } = render(
      <CredentialGroupForm
        mode="add"
        credentials={mockCredentials}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    setInput(container, 'credential-group-id-input', 'pool-1');
    setInput(container, 'credential-group-name-input', 'Pool One');
    fireEvent.click(container.querySelector('[data-testid="credential-group-member-add"]')!);
    selectMember(container, 0, 'cred-oai-2');
    setShare(container, 0, '60');
    // Clearing the input deletes the share KEY — absence, never a 0.
    setShare(container, 0, '');
    fireEvent.submit(formEl(container));

    await vi.waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    expect(onSave).toHaveBeenCalledWith({
      id: 'pool-1',
      name: 'Pool One',
      provider: 'openai',
      members: ['cred-oai-2'],
    });
  });

  it('C10 — a share on one member only is refused: inline error names the missing member', async () => {
    const onSave = vi.fn();
    const { container } = render(
      <CredentialGroupForm
        mode="add"
        credentials={mockCredentials}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    setInput(container, 'credential-group-id-input', 'pool-1');
    setInput(container, 'credential-group-name-input', 'Pool One');
    fireEvent.click(container.querySelector('[data-testid="credential-group-member-add"]')!);
    fireEvent.click(container.querySelector('[data-testid="credential-group-member-add"]')!);
    selectMember(container, 0, 'cred-oai-1');
    selectMember(container, 1, 'cred-oai-2');
    setShare(container, 0, '60');
    fireEvent.submit(formEl(container));

    expect(errorText(container)).toContain('cred-oai-2');
    expect(errorText(container)).toContain('missing a share');
    expect(errorText(container)).toContain(
      'save is refused unless every filled member has a share',
    );
    expect(onSave).not.toHaveBeenCalled();
  });

  it('C11 — all shares at 0 are refused with the sum guard message', async () => {
    const onSave = vi.fn();
    const { container } = render(
      <CredentialGroupForm
        mode="add"
        credentials={mockCredentials}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    setInput(container, 'credential-group-id-input', 'pool-1');
    setInput(container, 'credential-group-name-input', 'Pool One');
    fireEvent.click(container.querySelector('[data-testid="credential-group-member-add"]')!);
    fireEvent.click(container.querySelector('[data-testid="credential-group-member-add"]')!);
    selectMember(container, 0, 'cred-oai-1');
    selectMember(container, 1, 'cred-oai-2');
    setShare(container, 0, '0');
    setShare(container, 1, '0');
    fireEvent.submit(formEl(container));

    expect(errorText(container)).toBe(
      'Set at least one share above 0, or clear all shares',
    );
    expect(onSave).not.toHaveBeenCalled();
  });

  it('C12 — out-of-range and non-integer shares are refused, never coerced', async () => {
    const onSave = vi.fn();
    const { container } = render(
      <CredentialGroupForm
        mode="add"
        credentials={mockCredentials}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    setInput(container, 'credential-group-id-input', 'pool-1');
    setInput(container, 'credential-group-name-input', 'Pool One');
    fireEvent.click(container.querySelector('[data-testid="credential-group-member-add"]')!);
    fireEvent.click(container.querySelector('[data-testid="credential-group-member-add"]')!);
    selectMember(container, 0, 'cred-oai-1');
    selectMember(container, 1, 'cred-oai-2');

    setShare(container, 0, '2000000000');
    setShare(container, 1, '40');
    fireEvent.submit(formEl(container));
    expect(errorText(container)).toBe(
      'credential group share for member "cred-oai-1" must be <= 1000000000, got 2000000000',
    );
    expect(onSave).not.toHaveBeenCalled();

    setShare(container, 0, '-1');
    fireEvent.submit(formEl(container));
    expect(errorText(container)).toBe(
      'credential group share for member "cred-oai-1" must be >= 0, got -1',
    );
    expect(onSave).not.toHaveBeenCalled();

    setShare(container, 0, '1.5');
    fireEvent.submit(formEl(container));
    expect(errorText(container)).toBe(
      'credential group share for member "cred-oai-1" must be a whole number, got 1.5',
    );
    expect(onSave).not.toHaveBeenCalled();
  });

  it('C13 — the mode note renders only while a share is set; the clear affordance sends {}', async () => {
    const onSave = vi.fn().mockResolvedValue(undefined);
    const { container } = render(
      <CredentialGroupForm
        mode="add"
        credentials={mockCredentials}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    setInput(container, 'credential-group-id-input', 'pool-1');
    setInput(container, 'credential-group-name-input', 'Pool One');
    fireEvent.click(container.querySelector('[data-testid="credential-group-member-add"]')!);
    selectMember(container, 0, 'cred-oai-2');

    // No share set: neither the mode note nor the clear affordance.
    expect(container.querySelector('[data-testid="credential-group-shares-mode-note"]')).toBeNull();
    expect(container.querySelector('[data-testid="credential-group-shares-clear"]')).toBeNull();

    setShare(container, 0, '60');
    const note = container.querySelector(
      '[data-testid="credential-group-shares-mode-note"]',
    )!;
    expect(note.textContent).toContain(
      "Shares active: this group's total share becomes the model ref weight (was ref × N). A member set to 0 is parked.",
    );
    expect(container.querySelector('[data-testid="credential-group-shares-clear"]')).not.toBeNull();

    // The deliberate clear: member_shares: {} — the only path that
    // clears stored shares (omission would preserve them).
    fireEvent.click(container.querySelector('[data-testid="credential-group-shares-clear"]')!);
    await vi.waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    expect(onSave).toHaveBeenCalledWith({
      id: 'pool-1',
      name: 'Pool One',
      provider: 'openai',
      members: ['cred-oai-2'],
      member_shares: {},
    });
  });

  it('C14 — the help text carries the operator contract (exact cover, n==1, dedup WARN, out-of-band, 30m pins)', () => {
    const { container } = render(
      <CredentialGroupForm
        mode="add"
        credentials={mockCredentials}
        onSave={vi.fn()}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    const text = container.textContent || '';
    expect(text).toContain('save is refused unless every filled member has a share');
    expect(text).toContain('weights and shares matter only when a model resolves to >=2 credentials');
    expect(text).toContain('a single resolved credential also bypasses cooldown');
    expect(text).toContain('a shares group with only ONE unparked member collapses to that single credential');
    expect(text).toContain('the aggregate lands below the group');
    expect(text).toContain('the WARN is the signal');
    expect(text).toContain(
      'the Clear-all-shares button below always offers the {} clear, and the ≤60s reconcile heals out-of-band edits with a WARN',
    );
    expect(text).toContain('new conversations use the new split immediately');
    expect(text).toContain('pinned conversations move within 30 minutes');
  });

  it('C15 — a FAILED clear keeps the pre-clear shares displayed (form never says no-shares while the server keeps them)', async () => {
    const onSave = vi.fn().mockRejectedValue(new Error('boom'));
    const { container } = render(
      <CredentialGroupForm
        mode="edit"
        initialData={{
          id: 'pool-1',
          name: 'Pool 1',
          provider: 'openai',
          members: ['cred-oai-1'],
          member_shares: { 'cred-oai-1': 60 },
        }}
        credentials={mockCredentials}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );

    // Pre-clear: the stored share is displayed.
    const shareInput = () =>
      container.querySelector(
        '[data-testid="credential-group-member-share-input-0"]',
      ) as HTMLInputElement;
    expect(shareInput().value).toBe('60');
    expect(container.querySelector('[data-testid="credential-group-shares-mode-note"]')).not.toBeNull();

    fireEvent.click(container.querySelector('[data-testid="credential-group-shares-clear"]')!);

    await vi.waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    // Wire contract unchanged: the deliberate clear sends {} exactly once.
    expect(onSave).toHaveBeenCalledWith({
      id: 'pool-1',
      name: 'Pool 1',
      provider: 'openai',
      members: ['cred-oai-1'],
      member_shares: {},
    });

    // Failure: the local clear is NOT committed — the form still shows
    // the shares the server holds (mode note + input + clear affordance)
    // and the failure is unambiguous in-form.
    await vi.waitFor(() => {
      expect(errorText(container)).toContain('boom');
    });
    expect(container.querySelector('[data-testid="credential-group-shares-mode-note"]')).not.toBeNull();
    expect(container.querySelector('[data-testid="credential-group-shares-clear"]')).not.toBeNull();
    expect(shareInput().value).toBe('60');
  });

  it('C16 — the clear affordance survives a full blank-out while the SERVER holds shares (fix pass 1: gated on initialData, not the blankable local inputs)', () => {
    const { container } = render(
      <CredentialGroupForm
        mode="edit"
        initialData={{
          id: 'pool-1',
          name: 'Pool 1',
          provider: 'openai',
          members: ['cred-oai-1'],
          member_shares: { 'cred-oai-1': 60 },
        }}
        credentials={mockCredentials}
        onSave={vi.fn()}
        onCancel={vi.fn()}
        saving={false}
      />,
    );

    // Blanking the only share input deletes the LOCAL key — the clear
    // affordance used to vanish exactly here (local-only gate), and the
    // next save omitted member_shares (silent no-op on the server).
    setShare(container, 0, '');
    expect(container.querySelector('[data-testid="credential-group-shares-clear"]')).not.toBeNull();
    // The mode note stays LOCAL-gated (unchanged semantics): no local
    // keys ⇒ hidden, replaced by the explicit-clear warning.
    expect(container.querySelector('[data-testid="credential-group-shares-mode-note"]')).toBeNull();
    const note = container.querySelector('[data-testid="credential-group-shares-clear-note"]')!;
    expect(note.textContent).toBe(
      'All share inputs are blank: saving will send member_shares {} and CLEAR the stored shares (legacy ref × N weighting returns).',
    );
  });

  it('C17 — all inputs blanked while stored shares exist: the save sends member_shares {} (explicit clear), not omission', async () => {
    const onSave = vi.fn().mockResolvedValue(undefined);
    const { container } = render(
      <CredentialGroupForm
        mode="edit"
        initialData={{
          id: 'pool-1',
          name: 'Pool 1',
          provider: 'openai',
          members: ['cred-oai-1'],
          member_shares: { 'cred-oai-1': 60 },
        }}
        credentials={mockCredentials}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );

    // At mount the stored share is seeded into the input, so the note is
    // hidden. Blanking the only input triggers the explicit-clear state.
    expect(container.querySelector('[data-testid="credential-group-shares-clear-note"]')).toBeNull();
    setShare(container, 0, '');
    // The warning note is visible BEFORE the save.
    expect(container.querySelector('[data-testid="credential-group-shares-clear-note"]')).not.toBeNull();
    fireEvent.submit(formEl(container));

    await vi.waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    // `{}` — the explicit clear. Omission would PRESERVE the stored map
    // (silent no-op with a success banner). Exact 5-key payload.
    expect(onSave).toHaveBeenCalledWith({
      id: 'pool-1',
      name: 'Pool 1',
      provider: 'openai',
      members: ['cred-oai-1'],
      member_shares: {},
    });
  });

  it('C19 — a member whose provider differs only in case is accepted (case-insensitive provider compare)', async () => {
    const onSave = vi.fn().mockResolvedValue(undefined);
    const credsCase: Credential[] = [
      ...mockCredentials,
      { id: 'cred-oai-case', provider: 'OpenAI' },
    ];
    const { container } = render(
      <CredentialGroupForm
        mode="edit"
        initialData={{
          id: 'pool-1',
          name: 'Pool 1',
          provider: 'openai',
          members: ['cred-oai-case'],
        }}
        credentials={credsCase}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    fireEvent.submit(formEl(container));
    // The member's provider is 'OpenAI', the group's is 'openai' — the
    // SAME provider, different case ⇒ the cross-provider guard must NOT
    // fire ("Member cred-oai-case is not a openai credential").
    await vi.waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    expect(errorText(container)).toBe('');
    expect(onSave).toHaveBeenCalledWith({
      id: 'pool-1',
      name: 'Pool 1',
      provider: 'openai',
      members: ['cred-oai-case'],
    });
  });

  it('C18 — a missing ID is rejected at submit', () => {
    const onSave = vi.fn();
    const { container } = render(
      <CredentialGroupForm
        mode="add"
        credentials={mockCredentials}
        onSave={onSave}
        onCancel={vi.fn()}
        saving={false}
      />,
    );
    setInput(container, 'credential-group-name-input', 'Pool One');
    fireEvent.click(container.querySelector('[data-testid="credential-group-member-add"]')!);
    fireEvent.change(
      container.querySelector('[data-testid="credential-group-member-select-0"]') as HTMLSelectElement,
      { target: { value: 'cred-oai-1' } },
    );
    fireEvent.submit(formEl(container));
    expect(errorText(container)).toContain('Credential group ID is required');
    expect(onSave).not.toHaveBeenCalled();
  });
});
