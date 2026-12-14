import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { render, cleanup, fireEvent } from '@testing-library/preact';
import { ApiTypeRadioGroup } from '../ApiTypeRadioGroup';

describe('ApiTypeRadioGroup — structure + verbatim strings (FE-1, FE-6a/b, AC-FE-9)', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });
  afterEach(() => {
    cleanup();
  });

  // Mirrors the options SHIPPED by ModelForm.tsx (pinned verbatim there by
  // ModelForm.apiType.test.tsx). Dual-wire semantics (wi-2ff031d4): api_type
  // applies to this row on EVERY leg — the primary upstream and the secondary
  // model share it — superseding both the wi-ac82df5d "secondary binding"
  // wording and the 2026-12-11 "secondary-when-set" wording.
  const options = [
    { value: 'chat_completions' as const, label: 'v1/chat/completions', helper: 'v1/chat/completions sends requests on the chat-completions wire. **Default**.' },
    { value: 'responses' as const, label: 'v1/responses', helper: 'v1/responses sends requests on the Responses wire — applies to this row on every leg — the primary upstream and the secondary model share it.' },
  ];

  it('renders group + both options with verbatim labels', () => {
    const onChange = vi.fn();
    const { container } = render(
      <ApiTypeRadioGroup
        name="api_type"
        value="chat_completions"
        legend="Upstream API Protocol"
        options={options as any}
        onChange={onChange}
        testIdPrefix="model-form-api-type"
      />,
    );
    const group = container.querySelector('[data-testid="model-form-api-type-group"]');
    expect(group).not.toBeNull();
    expect(group!.tagName).toBe('FIELDSET');
    expect(group!.querySelector('legend')?.textContent).toBe('Upstream API Protocol');
    const chat = container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement;
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    expect(chat).not.toBeNull();
    expect(resp).not.toBeNull();
    // labels resolve via getByLabelText-style: label text contains the verbatim label
    expect(container.textContent).toContain('v1/chat/completions');
    expect(container.textContent).toContain('v1/responses');
    // helper text normalized (no asterisks)
    expect(container.textContent).toContain('v1/chat/completions sends requests on the chat-completions wire. Default.');
    expect(container.textContent).toContain(
      'v1/responses sends requests on the Responses wire — applies to this row on every leg — the primary upstream and the secondary model share it.',
    );
  });

  it('both inputs share the same name and are type=radio', () => {
    const onChange = vi.fn();
    const { container } = render(
      <ApiTypeRadioGroup
        name="api_type"
        value="chat_completions"
        legend="Upstream API Protocol"
        options={options as any}
        onChange={onChange}
        testIdPrefix="model-form-api-type"
      />,
    );
    const chat = container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement;
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    expect(chat.name).toBe('api_type');
    expect(resp.name).toBe('api_type');
    expect(chat.type).toBe('radio');
    expect(resp.type).toBe('radio');
  });

  it('both inputs are focusable', () => {
    const onChange = vi.fn();
    const { container } = render(
      <ApiTypeRadioGroup
        name="api_type"
        value="chat_completions"
        legend="Upstream API Protocol"
        options={options as any}
        onChange={onChange}
        testIdPrefix="model-form-api-type"
      />,
    );
    const chat = container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement;
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    chat.focus();
    expect(document.activeElement).toBe(chat);
    resp.focus();
    expect(document.activeElement).toBe(resp);
  });

  it('getByLabelText resolves each option', () => {
    const onChange = vi.fn();
    const { getByLabelText } = render(
      <ApiTypeRadioGroup
        name="api_type"
        value="chat_completions"
        legend="Upstream API Protocol"
        options={options as any}
        onChange={onChange}
        testIdPrefix="model-form-api-type"
      />,
    );
    // Real accessible-name matcher with normalized exact label text: the label
    // now wraps ONLY the input + path span (helper is a sibling description).
    // DISCRIMINATION PROOF: before the label-scope fix the helper text joined
    // the accessible name and this exact match FAILED.
    const chat = getByLabelText('v1/chat/completions') as HTMLInputElement;
    const responses = getByLabelText('v1/responses') as HTMLInputElement;
    expect(chat.type).toBe('radio');
    expect(responses.type).toBe('radio');
    // each input's aria-describedby id resolves to the helper element carrying
    // the verbatim helper text (helper = description, not part of the name)
    const chatHelperId = chat.getAttribute('aria-describedby');
    const responsesHelperId = responses.getAttribute('aria-describedby');
    expect(chatHelperId).toBe('api-type-chat-completions-helper');
    expect(responsesHelperId).toBe('api-type-responses-helper');
    const chatHelper = document.getElementById(chatHelperId!);
    const responsesHelper = document.getElementById(responsesHelperId!);
    expect(chatHelper).not.toBeNull();
    expect(responsesHelper).not.toBeNull();
    expect(chatHelper!.textContent).toBe(
      'v1/chat/completions sends requests on the chat-completions wire. Default.',
    );
    expect(responsesHelper!.textContent).toBe(
      'v1/responses sends requests on the Responses wire — applies to this row on every leg — the primary upstream and the secondary model share it.',
    );
  });

  it('neither option is disabled', () => {
    const onChange = vi.fn();
    const { container } = render(
      <ApiTypeRadioGroup
        name="api_type"
        value="chat_completions"
        legend="Upstream API Protocol"
        options={options as any}
        onChange={onChange}
        testIdPrefix="model-form-api-type"
      />,
    );
    const chat = container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement;
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    expect(chat.disabled).toBe(false);
    expect(resp.disabled).toBe(false);
  });

  it('aria-describedby present per option', () => {
    const onChange = vi.fn();
    const { container } = render(
      <ApiTypeRadioGroup
        name="api_type"
        value="chat_completions"
        legend="Upstream API Protocol"
        options={options as any}
        onChange={onChange}
        testIdPrefix="model-form-api-type"
      />,
    );
    const chat = container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement;
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    expect(chat.getAttribute('aria-describedby')).toBe('api-type-chat-completions-helper');
    expect(resp.getAttribute('aria-describedby')).toBe('api-type-responses-helper');
  });

  it('selected state is checked (not colour-only)', () => {
    const onChange = vi.fn();
    const { container } = render(
      <ApiTypeRadioGroup
        name="api_type"
        value="responses"
        legend="Upstream API Protocol"
        options={options as any}
        onChange={onChange}
        testIdPrefix="model-form-api-type"
      />,
    );
    const chat = container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement;
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    expect(chat.checked).toBe(false);
    expect(resp.checked).toBe(true);
  });

  it('selecting responses fires onChange("responses")', () => {
    const onChange = vi.fn();
    const { container } = render(
      <ApiTypeRadioGroup
        name="api_type"
        value="chat_completions"
        legend="Upstream API Protocol"
        options={options as any}
        onChange={onChange}
        testIdPrefix="model-form-api-type"
      />,
    );
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    fireEvent.click(resp);
    expect(onChange).toHaveBeenCalledWith('responses');
  });

  it('persisted values are tokens not paths', () => {
    const onChange = vi.fn();
    const { container } = render(
      <ApiTypeRadioGroup
        name="api_type"
        value="chat_completions"
        legend="Upstream API Protocol"
        options={options as any}
        onChange={onChange}
        testIdPrefix="model-form-api-type"
      />,
    );
    const chat = container.querySelector('[data-testid="api-type-chat-completions"]') as HTMLInputElement;
    const resp = container.querySelector('[data-testid="api-type-responses"]') as HTMLInputElement;
    expect(chat.value).toBe('chat_completions');
    expect(resp.value).toBe('responses');
  });
});
