// exportDownloadMocks — the ONE canonical mock helper for the client-side
// download path (URL.createObjectURL / revokeObjectURL / <a download> click),
// mirroring authProbeMocks.ts ("eliminate per-file mock drift").
//
// Both export tests (unit + component) stub the object-URL lifecycle through
// this helper instead of hand-rolling it, so the download contract is
// asserted identically in both suites:
//   * the Blob's type + full text are captured via Blob.text();
//   * the anchor's `download` attribute and its DOM presence are captured at
//     click time;
//   * revokeObjectURL is a spy.
//
// NOTE: the intercepted anchor click is deliberately NOT forwarded to the
// original — a real `.click()` on a `blob:` href makes happy-dom attempt a
// navigation. The export contract (filename + blob bytes + revoke + DOM
// cleanup) is fully observable here without it.
import { vi } from 'vitest';

export interface ExportDownloadCapture {
  blobType: string;
  blobText: string;
  filename: string;
  anchorInDomAtClick: boolean;
  /** Resolves once the captured Blob's text has been read. */
  ready: Promise<void>;
}

export interface ExportDownloadStub {
  capture: () => ExportDownloadCapture | null;
  revokeSpy: ReturnType<typeof vi.fn>;
  /** Put the real URL/anchor methods back (call in afterEach). */
  restore: () => void;
}

export function installExportDownloadStub(): ExportDownloadStub {
  let captured: ExportDownloadCapture | null = null;
  const revokeSpy = vi.fn();
  let seq = 0;

  const saved = {
    create: URL.createObjectURL,
    revoke: URL.revokeObjectURL,
    click: HTMLAnchorElement.prototype.click,
  };

  (URL as unknown as { createObjectURL: unknown }).createObjectURL = (blob: Blob) => {
    const record: ExportDownloadCapture = {
      blobType: blob.type,
      blobText: '',
      filename: '',
      anchorInDomAtClick: false,
      ready: Promise.resolve(),
    };
    record.ready = blob.text().then((t) => {
      record.blobText = t;
    });
    captured = record;
    return `blob:mock-${++seq}`;
  };
  (URL as unknown as { revokeObjectURL: unknown }).revokeObjectURL = revokeSpy;

  HTMLAnchorElement.prototype.click = function patchedClick(this: HTMLAnchorElement) {
    if (captured) {
      captured.filename = this.getAttribute('download') ?? '';
      captured.anchorInDomAtClick = document.body.contains(this);
    }
  };

  return {
    capture: () => captured,
    revokeSpy,
    restore() {
      (URL as unknown as { createObjectURL: unknown }).createObjectURL = saved.create;
      (URL as unknown as { revokeObjectURL: unknown }).revokeObjectURL = saved.revoke;
      HTMLAnchorElement.prototype.click = saved.click;
    },
  };
}
