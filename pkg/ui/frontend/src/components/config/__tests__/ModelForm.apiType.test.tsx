import { describe, it, expect, beforeEach, afterEach, vi, type Mock } from 'vitest';
import { render, cleanup, fireEvent, waitFor } from '@testing-library/preact';
import { ModelForm } from '../ModelForm';
import type { Model, Credential, CredentialGroup } from '../../../types';

const mockProviders: any[] = [
  { type: 'openai', name: 'OpenAI', base_url: 'https://api.openai.com/v1', color: 'green' },
];

const mockCredentials: Credential[] = [
  { id: 'cred-oai-1', provider: 'openai', base_url: 'https://api.openai.com/v1' },
  // Dual-wire (P4, wi-2ff031d4): advisory/refusal-provider fixtures for the
  // edit-mode advisory tests below. 9router = advisory-WARN provider;
  // opencode-go = factory-supported on the Responses wire (no advisory).
  { id: 'cred-9r-1', provider: '9router', base_url: 'https://9router.internal/v1' },
  { id: 'cred-og-1', provider: 'opencode-go', base_url: 'https://opencode.internal/v1' },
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
// DUAL-WIRE semantics (wi-2ff031d4): `api_type` is a MODEL-LEVEL property —
// it applies to this row on EVERY leg: the primary upstream and the secondary
// model SHARE it. main = normalizeApiType(api_type) ALWAYS (secondary present
// or not); the secondary leg INHERITS the row's api_type; a fallback hop uses
// the LANDED row's own api_type. Default: chat_completions. The radio lives at
// the model level (next to the model's own upstream name), NOT under the
// secondary upstream field, and the helper text states the every-leg sharing
// verbatim. (Supersedes the 2026-12-11 "secondary-when-set" precedence.)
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
      'v1/responses sends requests on the Responses wire — applies to this row on every leg — the primary upstream and the secondary model share it.',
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
    // The secondary upstream stays EMPTY on purpose — api_type applies to
    // this row on every leg, so with no secondary the secondary leg is n/a.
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

// ---------------------------------------------------------------------------
// DUAL-WIRE (P4, wi-2ff031d4) — effective-wire readout, save-time advisory,
// and the death of the old secondary-leg precedence wording in the UI.
// ---------------------------------------------------------------------------
const OLD_PRECEDENCE_WORDING = 'for the secondary upstream when one is set';
const NEW_HELPER_PHRASE = 'applies to this row on every leg';

describe('ModelForm — dual-wire effective-wire readout + advisory (wi-2ff031d4)', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });
  afterEach(() => {
    cleanup();
    vi.clearAllMocks();
  });

  function readout(container: any): string {
    const el = container.querySelector('[data-testid="model-form-api-type-effective-wire"]');
    if (!el) throw new Error('effective-wire readout not rendered');
    return (el.textContent || '').trim();
  }

  it('add mode default: "effective wire: main=chat_completions · secondary=n/a"', async () => {
    const { container } = render(
      <ModelForm mode="add" onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      if (!container.querySelector('[data-testid="model-form-api-type-effective-wire"]')) {
        throw new Error('readout not rendered yet');
      }
    });
    expect(readout(container)).toBe('effective wire: main=chat_completions · secondary=n/a');
  });

  it('responses row without secondary: "effective wire: main=responses · secondary=n/a"', async () => {
    const initial: Model = {
      id: 'm-resp',
      name: 'Resp',
      fallback_chain: [],
      credentials: [{ credential_id: 'cred-og-1', weight: 1, position: 0 }],
      api_type: 'responses',
    } as any;
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
      if (!resp) throw new Error('radio not rendered');
      expect(resp.checked).toBe(true);
    });
    expect(readout(container)).toBe('effective wire: main=responses · secondary=n/a');
  });

  it('responses row WITH secondary: "effective wire: main=responses · secondary=responses" (secondary inherits)', async () => {
    const initial: Model = {
      id: 'm-resp2',
      name: 'Resp2',
      fallback_chain: [],
      credentials: [{ credential_id: 'cred-og-1', weight: 1, position: 0 }],
      api_type: 'responses',
      secondary_upstream_model: 'glm-4-flash',
    } as any;
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
      if (!resp) throw new Error('radio not rendered');
      expect(resp.checked).toBe(true);
    });
    expect(readout(container)).toBe('effective wire: main=responses · secondary=responses');
  });

  it('readout reacts LIVE: radio toggle flips main; typing a secondary flips secondary from n/a to the inherited wire', async () => {
    const { container } = render(
      <ModelForm mode="add" onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitForCredsLoaded(container);
    expect(readout(container)).toBe('effective wire: main=chat_completions · secondary=n/a');
    // toggle the radio -> main flips immediately
    fireEvent.click(container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement);
    expect(readout(container)).toBe('effective wire: main=responses · secondary=n/a');
    // typing a secondary -> secondary leg inherits the row wire immediately
    const secondaryInput = container.querySelector(
      `input[placeholder="${SECONDARY_PLACEHOLDER}"]`,
    ) as HTMLInputElement;
    fireEvent.input(secondaryInput, { target: { value: 'glm-4-flash' } });
    expect(readout(container)).toBe('effective wire: main=responses · secondary=responses');
    // clearing it again -> back to n/a
    fireEvent.input(secondaryInput, { target: { value: '' } });
    expect(readout(container)).toBe('effective wire: main=responses · secondary=n/a');
    // downgrade to chat_completions -> main flips, secondary stays n/a
    fireEvent.click(container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement);
    expect(readout(container)).toBe('effective wire: main=chat_completions · secondary=n/a');
  });

  it('old precedence wording is GONE from the form; new every-leg wording is present', async () => {
    const { container } = render(
      <ModelForm mode="add" onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      if (!container.querySelector('[data-testid="api-type-responses"]')) {
        throw new Error('radio not rendered');
      }
    });
    const text = container.textContent || '';
    expect(text).not.toContain(OLD_PRECEDENCE_WORDING);
    expect(text).toContain(NEW_HELPER_PHRASE);
    expect(text).toContain('the primary upstream and the secondary model share it');
  });

  it('no fallback leg is rendered in the form (a fallback hop uses the LANDED row wire — not this row)', async () => {
    const { container } = render(
      <ModelForm mode="add" onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      if (!container.querySelector('[data-testid="model-form-api-type-effective-wire"]')) {
        throw new Error('readout not rendered');
      }
    });
    const text = container.textContent || '';
    expect(text.toLowerCase()).not.toContain('fallback wire');
    expect(text).not.toContain('fallback=');
    const readoutEl = container.querySelector(
      '[data-testid="model-form-api-type-effective-wire"]',
    ) as HTMLElement;
    expect(readoutEl.textContent).not.toContain('fallback');
  });

  it('advisory WARN shows for 9router + responses (edit mode, hydrated primary credential)', async () => {
    const initial: Model = {
      id: 'm-9r',
      name: 'Nine',
      fallback_chain: [],
      credentials: [{ credential_id: 'cred-9r-1', weight: 1, position: 0 }],
      api_type: 'responses',
    } as any;
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      const advisory = container.querySelector('[data-testid="model-form-api-type-advisory"]');
      if (!advisory) throw new Error('advisory not rendered');
    });
    const advisory = container.querySelector('[data-testid="model-form-api-type-advisory"]') as HTMLElement;
    expect(advisory.textContent).toContain('9router');
    // the plan's wording rule: the row WILL be refused at request-time
    // provider construction — never "may fail"
    expect(advisory.textContent).toContain('WILL be refused at request-time provider construction');
    expect(advisory.textContent).not.toContain('may fail');
    // non-blocking: the save button is still enabled
    const saveBtn = container.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement;
    expect(saveBtn.disabled).toBe(false);
  });

  it('advisory WARN does NOT show for opencode-go + responses (factory-supported on the Responses wire)', async () => {
    const initial: Model = {
      id: 'm-og',
      name: 'OG',
      fallback_chain: [],
      credentials: [{ credential_id: 'cred-og-1', weight: 1, position: 0 }],
      api_type: 'responses',
    } as any;
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
      if (!resp) throw new Error('radio not rendered');
      expect(resp.checked).toBe(true);
    });
    expect(container.querySelector('[data-testid="model-form-api-type-advisory"]')).toBeNull();
  });

  it('no advisory on chat_completions rows (precondition: api_type == responses only)', async () => {
    const initial: Model = {
      id: 'm-9r-chat',
      name: 'Nine Chat',
      fallback_chain: [],
      credentials: [{ credential_id: 'cred-9r-1', weight: 1, position: 0 }],
      api_type: 'chat_completions',
    } as any;
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      const chat = container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement;
      if (!chat) throw new Error('radio not rendered');
      expect(chat.checked).toBe(true);
    });
    expect(container.querySelector('[data-testid="model-form-api-type-advisory"]')).toBeNull();
  });

  it('advisory flips LIVE when the operator toggles the radio (9router row)', async () => {
    const initial: Model = {
      id: 'm-9r-live',
      name: 'Nine Live',
      fallback_chain: [],
      credentials: [{ credential_id: 'cred-9r-1', weight: 1, position: 0 }],
      api_type: 'chat_completions',
    } as any;
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitForCredsLoaded(container);
    expect(container.querySelector('[data-testid="model-form-api-type-advisory"]')).toBeNull();
    fireEvent.click(container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement);
    expect(container.querySelector('[data-testid="model-form-api-type-advisory"]')).not.toBeNull();
    fireEvent.click(container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement);
    expect(container.querySelector('[data-testid="model-form-api-type-advisory"]')).toBeNull();
  });

  it('advisory resolves a credential-GROUP primary to the group provider (mirror flatPrimaryCredential)', async () => {
    // server.go flatPrimaryCredential: the first FLATTENED ref — a
    // credential-GROUP primary resolves to the group's first member; pools
    // are provider-homogeneous (server.go:928-942), so the FE reads the
    // GROUP's own provider field (the same provider). The 9router group is
    // normally filtered out of the editor dropdown — a hydrated edit row is
    // how it reaches the form (same as any persisted legacy row).
    const group: CredentialGroup = {
      id: 'grp-9r-1',
      name: 'Nine Router Pool',
      provider: '9router',
      members: ['cred-9r-1'],
    };
    mockGroups.push(group);
    try {
      const initial: Model = {
        id: 'm-grp',
        name: 'Group Primary',
        fallback_chain: [],
        credentials: [{ group_id: 'grp-9r-1', weight: 1, position: 0 }],
        api_type: 'responses',
      } as any;
      const { container } = render(
        <ModelForm mode="edit" initialData={initial} onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
      );
      await waitFor(() => {
        const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
        if (!resp) throw new Error('radio not rendered');
        expect(resp.checked).toBe(true);
      });
      const advisory = container.querySelector(
        '[data-testid="model-form-api-type-advisory"]',
      ) as HTMLElement | null;
      expect(advisory).not.toBeNull();
      expect(advisory!.textContent).toContain('9router');
    } finally {
      // restore the shared module fixture for the other tests in this file
      const idx = mockGroups.indexOf(group);
      if (idx >= 0) mockGroups.splice(idx, 1);
    }
  });

  it('unresolvable primary credential identity ⇒ NO advisory (mirror server.go:2434-2435 early return)', async () => {
    const initial: Model = {
      id: 'm-dangling',
      name: 'Dangling',
      fallback_chain: [],
      credentials: [{ credential_id: 'cred-does-not-exist', weight: 1, position: 0 }],
      api_type: 'responses',
    } as any;
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
      if (!resp) throw new Error('radio not rendered');
      expect(resp.checked).toBe(true);
    });
    // unresolvable provider identity ⇒ no advisory — advisory only
    expect(container.querySelector('[data-testid="model-form-api-type-advisory"]')).toBeNull();
  });
});
