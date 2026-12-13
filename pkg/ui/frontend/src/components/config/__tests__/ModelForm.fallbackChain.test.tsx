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

const mockModels: Model[] = [
  { id: 'chat-a', name: 'Chat A', enabled: true, fallback_chain: [], kind: 'chat' } as any,
  { id: 'chat-b', name: 'Chat B', enabled: true, fallback_chain: [], kind: undefined } as any,
  { id: 'img-1', name: 'Img', enabled: true, fallback_chain: [], kind: 'image-gen' } as any,
  { id: 'dec-1', name: 'Dec', enabled: true, fallback_chain: [], kind: 'decision' } as any,
  { id: 'group-chat', name: 'Group Chat', enabled: true, fallback_chain: [], kind: 'group', members: [{ model_id: 'chat-a', weight: 1 }] } as any,
  { id: 'group-unknown', name: 'Group Unknown', enabled: true, fallback_chain: [], kind: 'group', members: [] } as any,
];

vi.mock('../../../hooks/useApi', async (importOriginal) => {
  const real = await importOriginal<typeof import('../../../hooks/useApi')>();
  return {
    ...real,
    useProviders: vi.fn(() => ({ providers: mockProviders, loading: false, error: null })),
    getCredentials: vi.fn(async () => mockCredentials),
    getCredentialGroups: vi.fn(async () => mockGroups),
    useModels: vi.fn(() => ({ models: mockModels, loading: false, error: null })),
  };
});

function baseInitial(overrides: Partial<Model> = {}): Model {
  return {
    id: 'm-edit',
    name: 'Edit Model',
    enabled: true,
    fallback_chain: [],
    truncate_params: [],
    credentials: [{ credential_id: 'cred-oai-1', weight: 1, position: 0 }],
    ...overrides,
  } as any;
}

describe('ModelForm — fallback chain sortable list', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });
  afterEach(() => {
    cleanup();
    vi.clearAllMocks();
  });

  it('load order: renders chain entries in stored order', async () => {
    const initial = baseInitial({ fallback_chain: ['chat-b', 'chat-a'] });
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      expect(container.querySelectorAll('[data-testid^="fallback-chain-row-"]')).toHaveLength(2);
    });
    const rows = Array.from(container.querySelectorAll('[data-testid^="fallback-chain-row-"]'));
    expect(rows[0].textContent).toContain('chat-b');
    expect(rows[1].textContent).toContain('chat-a');
  });

  it('add known-only + no duplicates', async () => {
    const initial = baseInitial({ fallback_chain: [] });
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      expect(container.querySelector('[data-testid="fallback-chain-add"]')).not.toBeNull();
    });

    const select = container.querySelector('[data-testid="fallback-chain-select"]') as HTMLSelectElement;
    const optionValues = Array.from(select.querySelectorAll('option')).map((o: any) => o.value);
    expect(optionValues).toContain('chat-a');
    expect(optionValues).toContain('chat-b');
    expect(optionValues).toContain('group-chat');
    expect(optionValues).toContain('group-unknown');
    expect(optionValues).not.toContain('img-1');
    expect(optionValues).not.toContain('dec-1');

    fireEvent.change(select, { target: { value: 'chat-a' } });
    fireEvent.click(container.querySelector('[data-testid="fallback-chain-add"]') as HTMLButtonElement);
    await waitFor(() => {
      expect(container.querySelectorAll('[data-testid^="fallback-chain-row-"]')).toHaveLength(1);
    });

    const select2 = container.querySelector('[data-testid="fallback-chain-select"]') as HTMLSelectElement;
    const optionValues2 = Array.from(select2.querySelectorAll('option')).map((o: any) => o.value);
    expect(optionValues2).not.toContain('chat-a');
  });

  it('remove', async () => {
    const initial = baseInitial({ fallback_chain: ['chat-a', 'chat-b'] });
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      expect(container.querySelectorAll('[data-testid^="fallback-chain-row-"]')).toHaveLength(2);
    });
    fireEvent.click(container.querySelector('[data-testid="fallback-chain-remove-0"]') as HTMLButtonElement);
    await waitFor(() => {
      expect(container.querySelectorAll('[data-testid^="fallback-chain-row-"]')).toHaveLength(1);
    });
    const rows = Array.from(container.querySelectorAll('[data-testid^="fallback-chain-row-"]'));
    expect(rows[0].textContent).toContain('chat-b');
  });

  it('reorder up/down', async () => {
    const initial = baseInitial({ fallback_chain: ['chat-a', 'chat-b'] });
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={vi.fn()} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      expect(container.querySelectorAll('[data-testid^="fallback-chain-row-"]')).toHaveLength(2);
    });
    fireEvent.click(container.querySelector('[data-testid="fallback-chain-up-1"]') as HTMLButtonElement);
    await waitFor(() => {
      const rows = Array.from(container.querySelectorAll('[data-testid^="fallback-chain-row-"]'));
      expect(rows[0].textContent).toContain('chat-b');
      expect(rows[1].textContent).toContain('chat-a');
    });
    fireEvent.click(container.querySelector('[data-testid="fallback-chain-down-0"]') as HTMLButtonElement);
    await waitFor(() => {
      const rows = Array.from(container.querySelectorAll('[data-testid^="fallback-chain-row-"]'));
      expect(rows[0].textContent).toContain('chat-a');
      expect(rows[1].textContent).toContain('chat-b');
    });
  });

  it('serialize round-trip identical', async () => {
    const initial = baseInitial({ fallback_chain: ['chat-a', 'chat-b'] });
    const onSave = vi.fn().mockResolvedValue(undefined);
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={onSave} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      expect(container.querySelector('[data-testid="model-form-submit"]')).not.toBeNull();
    });
    const saveBtn = container.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement;
    fireEvent.click(saveBtn);
    await waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    const arg = (onSave as Mock).mock.calls[0][0];
    expect(arg.fallback_chain).toEqual(['chat-a', 'chat-b']);
  });

  it('unknown preserved and flagged', async () => {
    const initial = baseInitial({ fallback_chain: ['ghost-id', 'chat-a'] });
    const onSave = vi.fn().mockResolvedValue(undefined);
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={onSave} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      expect(container.querySelectorAll('[data-testid^="fallback-chain-row-"]')).toHaveLength(2);
    });
    const unknowns = container.querySelectorAll('[data-testid^="fallback-chain-unknown-"]');
    expect(unknowns.length).toBe(1);
    expect(Array.from(unknowns)[0].textContent).toContain('unknown model');

    const saveBtn = container.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement;
    fireEvent.click(saveBtn);
    await waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    const arg = (onSave as Mock).mock.calls[0][0];
    expect(arg.fallback_chain).toEqual(['ghost-id', 'chat-a']);
  });

  it('empty -> []', async () => {
    const initial = baseInitial({ fallback_chain: [] });
    const onSave = vi.fn().mockResolvedValue(undefined);
    const { container } = render(
      <ModelForm mode="edit" initialData={initial} onSave={onSave} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitFor(() => {
      expect(container.querySelector('[data-testid="model-form-submit"]')).not.toBeNull();
    });
    const saveBtn = container.querySelector('[data-testid="model-form-submit"]') as HTMLButtonElement;
    fireEvent.click(saveBtn);
    await waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    const arg = (onSave as Mock).mock.calls[0][0];
    expect(arg.fallback_chain).toEqual([]);
  });
});
