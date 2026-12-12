import { describe, it, expect, beforeEach, afterEach, vi, type Mock } from 'vitest';
import { render, cleanup, fireEvent, waitFor } from '@testing-library/preact';
import { ModelsTab } from '../ModelsTab';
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

function fillBase(container: any) {
  const idInput = container.querySelector('input[placeholder="e.g., gpt-4"]') as HTMLInputElement;
  fireEvent.input(idInput, { target: { value: 'm-new' } });
  const nameInput = container.querySelector('input[placeholder="e.g., GPT-4"]') as HTMLInputElement;
  fireEvent.input(nameInput, { target: { value: 'New Model' } });
  const modelInput = container.querySelector('input[placeholder*="gpt-4o"]') as HTMLInputElement;
  if (modelInput) fireEvent.input(modelInput, { target: { value: 'gpt-4o' } });
  const addCredBtn = Array.from(container.querySelectorAll('button')).find(
    (b: any) => b.textContent && b.textContent.includes('+ Add credential'),
  ) as HTMLButtonElement;
  fireEvent.click(addCredBtn);
  const selects = Array.from(container.querySelectorAll('select')) as HTMLSelectElement[];
  const credSelect = selects[selects.length - 1];
  fireEvent.change(credSelect, { target: { value: 'cred-oai-1' } });
}

describe('ModelsTab — api_type payload (FE-3, FE-8b)', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });
  afterEach(() => {
    cleanup();
    vi.clearAllMocks();
  });

  it('add payload carries api_type', async () => {
    const onAddModel = vi.fn().mockResolvedValue(undefined);
    const { container } = render(
      <ModelsTab
        models={[]}
        onAddModel={onAddModel}
        onUpdateModel={vi.fn()}
        onDeleteModel={vi.fn()}
        onToggleModel={vi.fn()}
        onCopyModel={vi.fn()}
        status={null}
        setStatus={vi.fn()}
      />,
    );
    // open add form
    const addBtn = Array.from(container.querySelectorAll('button')).find(
      (b: any) => b.textContent && b.textContent.includes('Add Model'),
    ) as HTMLButtonElement;
    fireEvent.click(addBtn);
    await waitForCredsLoaded(container);
    fillBase(container);
    // select responses
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    fireEvent.click(resp);
    const saveBtn = container.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement;
    fireEvent.click(saveBtn);
    await waitFor(() => {
      expect(onAddModel).toHaveBeenCalledTimes(1);
    });
    const arg = (onAddModel as Mock).mock.calls[0][0];
    expect(arg.api_type).toBe('responses');
  });

  it('update payload carries api_type', async () => {
    const onUpdateModel = vi.fn().mockResolvedValue(undefined);
    const model: Model = {
      id: 'm1',
      name: 'M1',
      enabled: true,
      fallback_chain: [],
      credentials: [{ credential_id: 'cred-oai-1', weight: 1, position: 0 }],
      internal_model: 'gpt-4o',
      api_type: 'chat_completions',
    } as any;
    const { container } = render(
      <ModelsTab
        models={[model]}
        onAddModel={vi.fn()}
        onUpdateModel={onUpdateModel}
        onDeleteModel={vi.fn()}
        onToggleModel={vi.fn()}
        onCopyModel={vi.fn()}
        status={null}
        setStatus={vi.fn()}
      />,
    );
    // open edit form
    const editBtn = container.querySelector('button[title="Edit model"]') as HTMLButtonElement;
    fireEvent.click(editBtn);
    await waitForCredsLoaded(container);
    // switch to responses
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    fireEvent.click(resp);
    const saveBtn = container.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement;
    fireEvent.click(saveBtn);
    await waitFor(() => {
      expect(onUpdateModel).toHaveBeenCalledTimes(1);
    });
    const arg = (onUpdateModel as Mock).mock.calls[0][1];
    expect(arg.api_type).toBe('responses');
  });

  it('round-trip: saved responses rehydrates selected', async () => {
    const model: Model = {
      id: 'm1',
      name: 'M1',
      enabled: true,
      fallback_chain: [],
      credentials: [{ credential_id: 'cred-oai-1', weight: 1, position: 0 }],
      internal_model: 'gpt-4o',
      api_type: 'responses',
    } as any;
    const { container } = render(
      <ModelsTab
        models={[model]}
        onAddModel={vi.fn()}
        onUpdateModel={vi.fn()}
        onDeleteModel={vi.fn()}
        onToggleModel={vi.fn()}
        onCopyModel={vi.fn()}
        status={null}
        setStatus={vi.fn()}
      />,
    );
    const editBtn = container.querySelector('button[title="Edit model"]') as HTMLButtonElement;
    fireEvent.click(editBtn);
    await waitFor(() => {
      const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
      expect(resp).not.toBeNull();
      expect(resp.checked).toBe(true);
    });
  });

  it('F5 (container lane): add with responses + EMPTY secondary -> the persisted row re-opens with responses selected', async () => {
    const onAddModel = vi.fn().mockResolvedValue(undefined);
    const first = render(
      <ModelsTab
        models={[]}
        onAddModel={onAddModel}
        onUpdateModel={vi.fn()}
        onDeleteModel={vi.fn()}
        onToggleModel={vi.fn()}
        onCopyModel={vi.fn()}
        status={null}
        setStatus={vi.fn()}
      />,
    );
    const addBtn = Array.from(first.container.querySelectorAll('button')).find(
      (b: any) => b.textContent && b.textContent.includes('Add Model'),
    ) as HTMLButtonElement;
    fireEvent.click(addBtn);
    await waitForCredsLoaded(first.container);
    fillBase(first.container);
    // The secondary upstream stays EMPTY on purpose — api_type is a
    // MODEL-LEVEL property, so responses must save without one.
    fireEvent.click(first.container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement);
    fireEvent.click(first.container.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement);
    await waitFor(() => {
      expect(onAddModel).toHaveBeenCalledTimes(1);
    });
    const added = (onAddModel as Mock).mock.calls[0][0];
    expect(added.api_type).toBe('responses');
    expect(added.secondary_upstream_model).toBe('');

    // Re-open the persisted row (what GET would return) in edit mode.
    first.unmount();
    const onUpdateModel = vi.fn().mockResolvedValue(undefined);
    const second = render(
      <ModelsTab
        models={[added]}
        onAddModel={vi.fn()}
        onUpdateModel={onUpdateModel}
        onDeleteModel={vi.fn()}
        onToggleModel={vi.fn()}
        onCopyModel={vi.fn()}
        status={null}
        setStatus={vi.fn()}
      />,
    );
    const editBtn = second.container.querySelector('button[title="Edit model"]') as HTMLButtonElement;
    fireEvent.click(editBtn);
    await waitForCredsLoaded(second.container);
    await waitFor(() => {
      const resp = second.container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement | null;
      if (!resp) throw new Error('api-type radio not rendered');
      expect(resp.checked).toBe(true);
    });
    const secondaryInput = second.container.querySelector(
      'input[placeholder="e.g., glm-4-flash (optional retry model)"]',
    ) as HTMLInputElement;
    expect(secondaryInput.value).toBe('');
    fireEvent.click(second.container.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement);
    await waitFor(() => {
      expect(onUpdateModel).toHaveBeenCalledTimes(1);
    });
    const updated = (onUpdateModel as Mock).mock.calls[0][1];
    expect(updated.api_type).toBe('responses');
    expect(updated.secondary_upstream_model).toBe('');
  });
});
