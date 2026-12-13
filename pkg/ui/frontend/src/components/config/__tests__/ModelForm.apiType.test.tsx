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
    useModels: vi.fn(() => ({ models: [], loading: false })),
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

// ---------------------------------------------------------------------------
// MODEL-LEVEL ruling (2026-12-11): `api_type` is a MODEL-LEVEL property,
// INDEPENDENT of secondary_upstream_model. Precedence: with a secondary
// upstream set -> the SECONDARY leg; with none -> the model's own (primary)
// leg. Default: chat_completions. The radio therefore lives at the model
// level (next to the model's own upstream name), NOT under the secondary
// upstream field, and the helper text states that precedence verbatim.
// ---------------------------------------------------------------------------
const SECONDARY_PLACEHOLDER = 'e.g., glm-4-flash (optional retry model)';

// Resolve the text input that belongs to a field label (label + input share
// a wrapping <div> in ModelForm). `startsWith` discriminates
// "Upstream Model Name" from "Secondary Upstream Model".
function inputForLabel(container: any, labelText: string): HTMLInputElement {
  const label = (Array.from(container.querySelectorAll('label')) as HTMLLabelElement[]).find(
    (l) => (l.textContent || '').trim().startsWith(labelText),
  );
  if (!label) throw new Error(`label not found: ${labelText}`);
  const input = label.parentElement!.querySelector('input') as HTMLInputElement | null;
  if (!input) throw new Error(`input not found for label: ${labelText}`);
  return input;
}

function errorStatuses(onStatus: Mock): unknown[] {
  return onStatus.mock.calls.map((c) => c[0]).filter((s) => s && s.type === 'error');
}

describe('ModelForm — api_type is a MODEL-LEVEL control (ruling 2026-12-11)', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });
  afterEach(() => {
    cleanup();
    vi.clearAllMocks();
  });

  it('placement: the radio group follows Upstream Model Name and PRECEDES Secondary Upstream Model', async () => {
    const { container } = render(
      <ModelForm mode="add" onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      // Binds the query result to a local BEFORE the null check on purpose:
      // Tailwind's content scanner reads test files too, and a negation
      // operator glued onto the word "container" parses as the
      // important-modifier layout utility — a bogus rule in the shipped CSS.
      const group = container.querySelector('[data-testid="model-form-api-type-group"]');
      if (!group) throw new Error('api-type group not rendered');
    });
    const group = container.querySelector('[data-testid="model-form-api-type-group"]') as HTMLElement;
    const upstreamModelInput = inputForLabel(container, 'Upstream Model Name');
    const secondaryInput = inputForLabel(container, 'Secondary Upstream Model');
    expect(secondaryInput.value).toBe('');
    // querySelectorAll returns DOCUMENT order -> an index comparison is a
    // DOM-order comparison. Regression pin for the relocation: the group
    // used to trail the secondary-upstream field (read as part of it).
    const ordered = Array.from(
      container.querySelectorAll('[data-testid="model-form-api-type-group"], input'),
    );
    const idxUpstreamModel = ordered.indexOf(upstreamModelInput);
    const idxGroup = ordered.indexOf(group);
    const idxSecondary = ordered.indexOf(secondaryInput);
    expect(idxUpstreamModel).toBeGreaterThan(-1);
    expect(idxSecondary).toBeGreaterThan(-1);
    expect(idxUpstreamModel).toBeLessThan(idxGroup);
    expect(idxGroup).toBeLessThan(idxSecondary);
  });

  it('helper text (verbatim): responses states the precedence, chat_completions states the default', () => {
    const { container } = render(
      <ModelForm mode="add" onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    const chat = container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement;
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    const chatHelper = document.getElementById(chat.getAttribute('aria-describedby')!) as HTMLElement;
    const respHelper = document.getElementById(resp.getAttribute('aria-describedby')!) as HTMLElement;
    // EXACT shipped strings (textContent = helper with **bold** resolved).
    expect(respHelper.textContent).toBe(
      "v1/responses sends requests on the Responses wire — for the secondary upstream when one is set, otherwise for this model's own upstream.",
    );
    expect(chatHelper.textContent).toBe(
      'v1/chat/completions sends requests on the chat-completions wire. Default.',
    );
    // the only bold span is the default marker on the chat option
    expect(Array.from(chatHelper.querySelectorAll('strong')).map((s) => s.textContent)).toEqual(['Default']);
    expect(respHelper.querySelector('strong')).toBeNull();
  });

  it('markup semantics unchanged at the new position: fieldset + legend, wire-path labels, aria-describedby, tokens, no disabled option', () => {
    const { container } = render(
      <ModelForm mode="add" onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    const group = container.querySelector('[data-testid="model-form-api-type-group"]') as HTMLElement;
    expect(group.tagName).toBe('FIELDSET');
    expect(group.querySelector('legend')?.textContent).toBe('Upstream API Protocol');
    const chat = container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement;
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    // labels are the wire paths, the label wraps ONLY the input + path span
    expect(chat.closest('label')?.textContent).toBe('v1/chat/completions');
    expect(resp.closest('label')?.textContent).toBe('v1/responses');
    expect(chat.type).toBe('radio');
    expect(resp.type).toBe('radio');
    expect(chat.name).toBe('api_type');
    expect(resp.name).toBe('api_type');
    // persisted tokens, not paths
    expect(chat.value).toBe('chat_completions');
    expect(resp.value).toBe('responses');
    expect(chat.disabled).toBe(false);
    expect(resp.disabled).toBe(false);
    expect(chat.getAttribute('aria-describedby')).toBe('api-type-chat-completions-helper');
    expect(resp.getAttribute('aria-describedby')).toBe('api-type-responses-helper');
    expect(chat.checked).toBe(true);
    expect(resp.checked).toBe(false);
  });

  it('F5: responses with an EMPTY secondary upstream saves, persists and re-opens as responses', async () => {
    const onSave = vi.fn().mockResolvedValue(undefined);
    const onStatus = vi.fn();
    const { container, unmount } = render(
      <ModelForm mode="add" onSave={onSave} onCancel={vi.fn()} onStatus={onStatus} />,
    );
    await waitForCredsLoaded(container);
    fillAndAddCred(container);
    // The secondary upstream stays EMPTY on purpose — the precedence rule
    // then routes the Responses wire to this model's own (primary) leg.
    const secondaryInput = container.querySelector(
      `input[placeholder="${SECONDARY_PLACEHOLDER}"]`,
    ) as HTMLInputElement;
    expect(secondaryInput.value).toBe('');
    fireEvent.click(container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement);
    // selecting the protocol must not touch the secondary field
    expect(secondaryInput.value).toBe('');
    fireEvent.click(container.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement);
    await waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    const saved = (onSave as Mock).mock.calls[0][0];
    expect(saved.api_type).toBe('responses');
    expect(saved.secondary_upstream_model).toBe('');
    // no FE-side "requires secondary upstream" guard fired
    expect(errorStatuses(onStatus as Mock)).toEqual([]);

    // Persist + re-open: feed the stored row (what a GET would return) back
    // as edit-mode initialData — the form must re-initialise to responses.
    unmount();
    const stored: Model = {
      id: saved.id,
      name: saved.name,
      enabled: true,
      fallback_chain: saved.fallback_chain,
      truncate_params: saved.truncate_params,
      credentials: saved.credentials,
      api_type: saved.api_type,
      secondary_upstream_model: saved.secondary_upstream_model,
    } as any;
    const onSaveReopen = vi.fn().mockResolvedValue(undefined);
    const { container: reopened } = render(
      <ModelForm mode="edit" initialData={stored} onSave={onSaveReopen} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      const resp = reopened.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement | null;
      if (!resp) throw new Error('api-type radio not rendered');
      expect(resp.checked).toBe(true);
    });
    expect((reopened.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement).checked).toBe(false);
    expect(
      (reopened.querySelector(`input[placeholder="${SECONDARY_PLACEHOLDER}"]`) as HTMLInputElement).value,
    ).toBe('');
    // saving the re-opened form is stable (no drift back to the default)
    fireEvent.click(reopened.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement);
    await waitFor(() => {
      expect(onSaveReopen).toHaveBeenCalledTimes(1);
    });
    const resaved = (onSaveReopen as Mock).mock.calls[0][0];
    expect(resaved.api_type).toBe('responses');
    expect(resaved.secondary_upstream_model).toBe('');
  });

  it('F6: no FE guard couples api_type to the secondary upstream — clearing it keeps responses and still saves', async () => {
    const initial: Model = {
      id: 'm4',
      name: 'Model 4',
      fallback_chain: [],
      truncate_params: [],
      credentials: [{ credential_id: 'cred-oai-1', weight: 1, position: 0 }],
      api_type: 'responses',
      secondary_upstream_model: 'glm-4-flash',
    } as any;
    const onSave = vi.fn().mockResolvedValue(undefined);
    const onStatus = vi.fn();
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={onSave} onCancel={vi.fn()} onStatus={onStatus} />,
    );
    await waitFor(() => {
      const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement | null;
      if (!resp) throw new Error('api-type radio not rendered');
      expect(resp.checked).toBe(true);
    });
    const secondaryInput = container.querySelector(
      `input[placeholder="${SECONDARY_PLACEHOLDER}"]`,
    ) as HTMLInputElement;
    expect(secondaryInput.value).toBe('glm-4-flash');
    fireEvent.input(secondaryInput, { target: { value: '' } });
    const chat = container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement;
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    // an empty secondary disables nothing and does not reset the protocol
    expect(chat.disabled).toBe(false);
    expect(resp.disabled).toBe(false);
    expect(resp.checked).toBe(true);
    fireEvent.click(container.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement);
    await waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    const saved = (onSave as Mock).mock.calls[0][0];
    expect(saved.api_type).toBe('responses');
    expect(saved.secondary_upstream_model).toBe('');
    expect(errorStatuses(onStatus as Mock)).toEqual([]);
  });
});
