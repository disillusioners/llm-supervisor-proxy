import { describe, it, expect, beforeEach, afterEach, vi, type Mock } from 'vitest';
import { render, cleanup, fireEvent, waitFor } from '@testing-library/preact';
import { ImgGenModelForm } from '../ImgGenModelForm';

const minimaxCreds: any[] = [{ id: 'cred-mini-1', provider: 'minimax' }];

vi.mock('../../../hooks/useApi', async (importOriginal) => {
  const real = await importOriginal<typeof import('../../../hooks/useApi')>();
  return {
    ...real,
    getCredentials: vi.fn(async () => minimaxCreds),
  };
});

async function waitForCredsLoaded() {
  await waitFor(() => {
    const addCredBtn = Array.from(document.querySelectorAll('button')).find(
      (b) => b.textContent && b.textContent.trim() === '+ Add credential',
    );
    if (!addCredBtn) throw new Error('credentials not yet loaded');
  });
}

describe('ImgGenModelForm — api_type must NOT leak (lane-scope, S16)', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });
  afterEach(() => {
    cleanup();
    vi.clearAllMocks();
  });

  it('image-gen lane onSave payload has no api_type', async () => {
    const onSave = vi.fn().mockResolvedValue(undefined);
    const { container } = render(
      <ImgGenModelForm mode="add" onSave={onSave} onCancel={vi.fn()} onStatus={vi.fn()} />,
    );
    await waitForCredsLoaded();

    fireEvent.input(container.querySelector('[data-testid="imggen-form-id-input"]')!, {
      target: { value: 'imggen-test' },
    });
    fireEvent.input(container.querySelector('[data-testid="imggen-form-name-input"]')!, {
      target: { value: 'Test Model' },
    });
    fireEvent.input(container.querySelector('[data-testid="imggen-form-internal-model-input"]')!, {
      target: { value: 'image-01' },
    });

    const addCredBtn = Array.from(container.querySelectorAll('button')).find(
      (b) => b.textContent && b.textContent.trim() === '+ Add credential',
    ) as HTMLButtonElement;
    fireEvent.click(addCredBtn);

    const selects = Array.from(container.querySelectorAll('select')) as HTMLSelectElement[];
    const select = selects.find((s) =>
      Array.from(s.querySelectorAll('option')).some((o) => o.textContent && o.textContent.includes('cred-mini-1')),
    ) as HTMLSelectElement;
    fireEvent.change(select, { target: { value: 'cred-mini-1' } });

    const submit = container.querySelector('[data-testid="imggen-form-submit"]') as HTMLButtonElement;
    fireEvent.click(submit);

    await waitFor(() => {
      expect(onSave).toHaveBeenCalledTimes(1);
    });
    const arg = (onSave as Mock).mock.calls[0][0];
    expect(arg).not.toHaveProperty('api_type');
  });
});
