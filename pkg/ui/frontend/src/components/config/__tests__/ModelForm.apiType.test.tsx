import { describe, it, expect, beforeEach, afterEach, vi, type Mock } from 'vitest';
import { render, cleanup, fireEvent, waitFor } from '@testing-library/preact';
import { ModelForm } from '../ModelForm';
import type { Model, Credential, CredentialGroup } from '../../../types';

const mockProviders: any[] = [
  { type: 'openai', name: 'OpenAI', base_url: 'https://api.openai.com/v1', color: 'green' },
];

const mockCredentials: Credential[] = [
  { id: 'cred-oai-1', provider: 'openai', base_url: 'https://api.openai.com/v1' },
];

const mockGroups: CredentialGroup[] = [];

vi.mock('../../../hooks/useApi', async (importOriginal) => {
  const real = await importOriginal<typeof import('../../../hooks/useApi')>();
  return {
    ...real,
    useProviders: vi.fn(() => ({ providers: mockProviders, loading: false, error: null })),
    getCredentials: vi.fn(async () => mockCredentials),
    getCredentialGroups: vi.fn(async () => mockGroups),
  };
});

async function waitForCredsLoaded(container: any) {
  await waitFor(() => {
    const addCredBtn = Array.from(container.querySelectorAll('button')).find(
      (b: any) => b.textContent && b.textContent.includes('+ Add credential'),
    );
    if (!addCredBtn) throw new Error('credentials not yet loaded');
  }, { timeout: 5000 });
}

function fillAndAddCred(container: any) {
  const idInput = container.querySelector('input[placeholder="e.g., gpt-4"]') as HTMLInputElement;
  fireEvent.input(idInput, { target: { value: 'm-new' } });
  const nameInput = container.querySelector('input[placeholder="e.g., GPT-4"]') as HTMLInputElement;
  fireEvent.input(nameInput, { target: { value: 'New Model' } });
  const addCredBtn = Array.from(container.querySelectorAll('button')).find(
    (b: any) => b.textContent && b.textContent.includes('+ Add credential'),
  ) as HTMLButtonElement;
  fireEvent.click(addCredBtn);
  const selects = Array.from(container.querySelectorAll('select')) as HTMLSelectElement[];
  const credSelect = selects[selects.length - 1];
  fireEvent.change(credSelect, { target: { value: 'cred-oai-1' } });
}

describe('ModelForm — api_type selector (FE-2/3/4, FE-8a/c)', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });
  afterEach(() => {
    cleanup();
    vi.clearAllMocks();
  });

  it('create mode defaults chat_completions (chat radio checked before interaction)', async () => {
    const onSave = vi.fn().mockResolvedValue(undefined);
    const { container } = render(
      <ModelForm mode="add" onSave={onSave} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitForCredsLoaded(container);
    const chat = container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement;
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    expect(chat.checked).toBe(true);
    expect(resp.checked).toBe(false);
  });

  it('selecting responses -> submit -> payload api_type === responses', async () => {
    const onSave = vi.fn().mockResolvedValue(undefined);
    const { container } = render(
      <ModelForm mode="add" onSave={onSave} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitForCredsLoaded(container);
    fillAndAddCred(container);
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    fireEvent.click(resp);
    const saveBtn = container.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement;
    fireEvent.click(saveBtn);
    await waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    const arg = (onSave as Mock).mock.calls[0][0];
    expect(arg.api_type).toBe('responses');
  });

  it('persistence round-trip: stored responses -> responses selected', async () => {
    const initial: Model = {
      id: 'm1',
      name: 'Model 1',
      fallback_chain: [],
      truncate_params: [],
      credentials: [{ credential_id: 'cred-oai-1', weight: 1, position: 0 }],
      api_type: 'responses',
    } as any;
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
      expect(resp).not.toBeNull();
      expect(resp.checked).toBe(true);
    });
  });

  it('legacy: absent api_type -> chat_completions selected, submit writes chat_completions', async () => {
    const initial: Model = {
      id: 'm2',
      name: 'Model 2',
      fallback_chain: [],
      truncate_params: [],
      credentials: [{ credential_id: 'cred-oai-1', weight: 1, position: 0 }],
    } as any;
    const onSave = vi.fn().mockResolvedValue(undefined);
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={onSave} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      const chat = container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement;
      expect(chat.checked).toBe(true);
    });
    const saveBtn = container.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement;
    fireEvent.click(saveBtn);
    await waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    const arg = (onSave as Mock).mock.calls[0][0];
    expect(arg.api_type).toBe('chat_completions');
  });

  it('explicit downgrade responses -> chat_completions persists', async () => {
    const initial: Model = {
      id: 'm3',
      name: 'Model 3',
      fallback_chain: [],
      truncate_params: [],
      credentials: [{ credential_id: 'cred-oai-1', weight: 1, position: 0 }],
      api_type: 'responses',
    } as any;
    const onSave = vi.fn().mockResolvedValue(undefined);
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={onSave} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
      expect(resp.checked).toBe(true);
    });
    const chat = container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement;
    fireEvent.click(chat);
    const saveBtn = container.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement;
    fireEvent.click(saveBtn);
    await waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    const arg = (onSave as Mock).mock.calls[0][0];
    expect(arg.api_type).toBe('chat_completions');
  });
});
