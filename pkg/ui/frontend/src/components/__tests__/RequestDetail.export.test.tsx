import { describe, it, expect, beforeEach, afterEach } from 'vitest';
import { render, cleanup, act } from '@testing-library/preact';
import { RequestDetail } from '../RequestDetail';
import type { RequestDetail as RequestDetailType } from '../../types';
import { installExportDownloadStub, type ExportDownloadStub } from '../../utils/__tests__/exportDownloadMocks';

// The export button is the single "save/download" affordance on the request
// detail surface. Its label must NOT claim redaction — the export is
// byte-faithful (Emperor descope, 2026-12-02).
const EXPORT_TITLE = 'Download request as JSON';

describe('RequestDetail — export button', () => {
  let stub: ExportDownloadStub;

  beforeEach(() => {
    document.body.innerHTML = '';
    stub = installExportDownloadStub();
  });

  afterEach(() => {
    stub.restore();
    cleanup();
  });

  it('surfaces an inline role="alert" when the export fails, and nothing reaches disk', async () => {
    // A circular record makes the serialisation throw — the fail-closed path
    // (serialise BEFORE any Blob exists). The failure must not be silent.
    const cyc: Record<string, unknown> = {
      id: 'circular-1',
      model: 'm',
      status: 'completed',
      startTime: '2026-09-22T09:00:00Z',
      duration: '1s',
      retries: 0,
      messages: [{ role: 'user', content: 'x' }],
    };
    cyc.self = cyc;

    const { container } = render(
      <RequestDetail detail={cyc as unknown as RequestDetailType} loading={false} />,
    );

    const btn = container.querySelector<HTMLButtonElement>(`button[title="${EXPORT_TITLE}"]`);
    expect(btn, 'export button should render').not.toBeNull();
    await act(async () => {
      btn!.click();
    });

    const alert = container.querySelector('[role="alert"]');
    expect(alert, 'export failure should render an inline alert').not.toBeNull();
    expect(alert!.textContent ?? '').toContain('Export failed');
    expect(alert!.textContent ?? '').toMatch(/circular/i);
    // Nothing reached the (stubbed) download path.
    expect(stub.capture()).toBeNull();
    expect(stub.revokeSpy).not.toHaveBeenCalled();
  });
});
