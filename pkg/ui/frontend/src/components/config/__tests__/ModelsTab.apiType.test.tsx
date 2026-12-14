import { describe, it, expect, beforeEach, afterEach, vi, type Mock } from 'vitest';
import { render, cleanup, fireEvent, waitFor } from '@testing-library/preact';
import { useState } from 'preact/hooks';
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

// ---------------------------------------------------------------------------
// DUAL-WIRE (P4, wi-2ff031d4) — per-row wire badge + server-400 surfacing.
// ---------------------------------------------------------------------------

function singleWireBadge(container: any): HTMLElement | null {
  // The badge is a descendant of the model row container. A single-row render
  // is unambiguous; for multi-row renders the caller asserts on the ORDERED
  // list via rowWireBadges.
  const rows = Array.from(container.querySelectorAll('[data-testid="model-row-wire-badge"]')) as HTMLElement[];
  return rows.length === 1 ? rows[0] : null;
}

function rowWireBadges(container: any): string[] {
  return (Array.from(container.querySelectorAll('[data-testid="model-row-wire-badge"]')) as HTMLElement[]).map(
    (b) => (b.textContent || '').trim(),
  );
}

describe('ModelsTab — dual-wire per-row wire badge (wi-2ff031d4)', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });
  afterEach(() => {
    cleanup();
    vi.clearAllMocks();
  });

  const baseProps = (overrides: Partial<Record<string, any>> = {}) => ({
    models: [] as Model[],
    onAddModel: vi.fn().mockResolvedValue(undefined),
    onUpdateModel: vi.fn().mockResolvedValue(undefined),
    onDeleteModel: vi.fn().mockResolvedValue(undefined),
    onToggleModel: vi.fn().mockResolvedValue(undefined),
    onCopyModel: vi.fn().mockResolvedValue(undefined),
    status: null,
    setStatus: vi.fn(),
    ...overrides,
  });

  it('responses row renders a badge showing its own wire: "responses"', () => {
    const model: Model = {
      id: 'm-resp',
      name: 'Resp',
      enabled: true,
      fallback_chain: [],
      kind: 'chat',
      api_type: 'responses',
    } as any;
    const { container } = render(<ModelsTab {...baseProps({ models: [model] })} />);
    const badge = singleWireBadge(container);
    expect(badge).not.toBeNull();
    expect((badge!.textContent || '').trim()).toBe('responses');
    expect(badge!.getAttribute('title')).toBe('upstream wire of this row — applies on every leg');
    expect(badge!.getAttribute('aria-label')).toBe('upstream wire of this row — applies on every leg');
  });

  it('chat row renders "chat_completions"; absent api_type normalizes to chat_completions', () => {
    const chat: Model = {
      id: 'm-chat',
      name: 'Chat',
      enabled: true,
      fallback_chain: [],
      kind: 'chat',
      api_type: 'chat_completions',
    } as any;
    const legacy: Model = {
      id: 'm-legacy',
      name: 'Legacy',
      enabled: true,
      fallback_chain: [],
    } as any;
    const { container } = render(<ModelsTab {...baseProps({ models: [chat, legacy] })} />);
    // ordered per-row: both rows carry a badge
    expect(rowWireBadges(container)).toEqual(['chat_completions', 'chat_completions']);
  });

  it('no badge on kinds where api_type is not applicable — image-gen / decision / group rows are excluded from this tab (ValidateAPIType kind guard)', () => {
    const models: Model[] = [
      { id: 'm-img', name: 'Img', enabled: true, fallback_chain: [], kind: 'image-gen' } as any,
      { id: 'm-dec', name: 'Dec', enabled: true, fallback_chain: [], kind: 'decision' } as any,
      { id: 'm-grp', name: 'Grp', enabled: true, fallback_chain: [], kind: 'group' } as any,
    ];
    const { container } = render(<ModelsTab {...baseProps({ models })} />);
    // the chat-tab client filter (C-16) excludes all three kinds — no rows,
    // hence no badges: api_type is meaningless on those kinds' rows
    expect(container.textContent).toContain('No models configured');
    expect(container.querySelectorAll('[data-testid="model-row-wire-badge"]').length).toBe(0);
  });

  it('badge shows the LANDED row wire per row (two rows -> two badges, each its own wire)', () => {
    const models: Model[] = [
      { id: 'm-a', name: 'A', enabled: true, fallback_chain: [], kind: 'chat', api_type: 'responses' } as any,
      { id: 'm-b', name: 'B', enabled: true, fallback_chain: [], kind: undefined, api_type: 'chat_completions' } as any,
    ];
    const { container } = render(<ModelsTab {...baseProps({ models })} />);
    expect(rowWireBadges(container)).toEqual(['responses', 'chat_completions']);
  });
});

// ---------------------------------------------------------------------------
// AC2(e): the server's 400 body text reaches the form's existing error
// surface. Save path: ModelForm.handleSubmit -> onSave = handleSaveModel ->
// onAddModel (useApi addModel throws Error(body.error) on HTTP 400,
// useApi.ts:39-40) -> handleSaveModel catch (:146-147) -> setStatus ->
// rendered by the page container (SettingsPage addToast lane). The harness
// below renders status EXACTLY like the container lane does.
// ---------------------------------------------------------------------------
const DISTINCTIVE_400_BODY = 'E2E-400-BODY: api_type responses not supported for minimax credential';

describe('ModelsTab — server 400 body text reaches the error surface (wi-2ff031d4 AC2e)', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });
  afterEach(() => {
    cleanup();
    vi.clearAllMocks();
  });

  function StatusHost(props: { onAddModel: (m: any) => Promise<void> }) {
    const [status, setStatus] = useState<{ type: 'success' | 'error'; message: string } | null>(null);
    return (
      <>
        <ModelsTab
          models={[]}
          onAddModel={props.onAddModel}
          onUpdateModel={vi.fn()}
          onDeleteModel={vi.fn()}
          onToggleModel={vi.fn()}
          onCopyModel={vi.fn()}
          status={status}
          setStatus={setStatus}
        />
        {status && (
          <div role="alert" data-testid="status-toast">{status.message}</div>
        )}
      </>
    );
  }

  it('a rejected save (HTTP 400 with {"error": body}) surfaces the distinctive body string in the document', async () => {
    const onAddModel = vi.fn().mockRejectedValue(new Error(DISTINCTIVE_400_BODY));
    const { container } = render(<StatusHost onAddModel={onAddModel} />);
    // open the add form
    const addBtn = Array.from(container.querySelectorAll('button')).find(
      (b: any) => b.textContent && b.textContent.includes('Add Model'),
    ) as HTMLButtonElement;
    fireEvent.click(addBtn);
    await waitFor(() => {
      if (!container.querySelector('[data-testid="model-form-submit"]')) {
        throw new Error('form not open yet');
      }
    });
    // fill the required fields so the submit button is enabled (isValid),
    // then submit — onAddModel rejects with the distinctive 400 body
    fillBase(container);
    fireEvent.click(container.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement);
    // the distinctive server body text is IN THE DOCUMENT (the existing
    // onStatus/setStatus error surface — the toast lane)
    await waitFor(() => {
      const toast = document.querySelector('[data-testid="status-toast"]');
      if (!toast) throw new Error('error surface not rendered yet');
      expect(toast.textContent).toContain(DISTINCTIVE_400_BODY);
    });
  });
});
