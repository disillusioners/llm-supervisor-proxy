import { describe, it, expect, beforeEach, afterEach } from 'vitest';
import {
  buildExportFilename,
  downloadRequestAsJson,
} from '../exportRequest';
import { installExportDownloadStub, type ExportDownloadStub } from './exportDownloadMocks';

// The export is BYTE-FAITHFUL: the file bytes are `JSON.stringify(record, null, 2)`
// of the in-memory record the view already holds. No redaction, no filtering,
// no field rewriting — the fixture below deliberately carries fields the view
// never renders so the byte-for-byte assertion proves the whole record is
// written, not a filtered projection of it.
describe('exportRequest — byte-faithful export', () => {
  let stub: ExportDownloadStub;

  beforeEach(() => {
    document.body.innerHTML = '';
    stub = installExportDownloadStub();
  });

  afterEach(() => {
    stub.restore();
  });

  it('names the file request-<id>.json with the FULL id (sanitised, with fallbacks)', () => {
    expect(buildExportFilename({ id: 'ad3e5d7e-b5cb-4af6-a78d-910db2b44a50' })).toBe(
      'request-ad3e5d7e-b5cb-4af6-a78d-910db2b44a50.json',
    );
    // Path separators / newlines never reach the filename (dots are legal in
    // the allowed set, so they survive).
    expect(buildExportFilename({ id: '../x/y\nz' })).toBe('request-..xyz.json');
    // Fallbacks when the id is missing or sanitises to nothing.
    expect(buildExportFilename({})).toBe('request-unknown.json');
    expect(buildExportFilename(null)).toBe('request-unknown.json');
  });

  it('writes JSON.stringify(record, null, 2) byte-for-byte, unrendered fields included', async () => {
    const record = {
      id: 'deadbeef-1111-2222-3333-444455556666',
      model: 'gpt-4o-mini',
      status: 'completed',
      startTime: '2026-09-22T09:00:00Z',
      messages: [{ role: 'user', content: 'hello' }],
      // Fields the view never renders — they MUST be in the file.
      usage: { prompt_tokens: 11, completion_tokens: 22, total_tokens: 33 },
      endTime: '2026-09-22T09:00:01Z',
      route_model: 'gpt-4o-mini-route',
      token_id: 'tid-keep-me',
    };

    downloadRequestAsJson(record);
    const cap = stub.capture();
    expect(cap, 'download path should have produced a blob').not.toBeNull();
    await cap!.ready;

    // Byte-for-byte identical to the plain serialisation of the same object.
    expect(cap!.blobText).toBe(JSON.stringify(record, null, 2));
    // The unrendered runtime fields survived.
    expect(cap!.blobText).toContain('"endTime": "2026-09-22T09:00:01Z"');
    expect(cap!.blobText).toContain('"route_model": "gpt-4o-mini-route"');
  });

  it('triggers the download: object URL created, anchor filename set, clicked, revoked', () => {
    downloadRequestAsJson({ id: 'abc-123' });

    const cap = stub.capture();
    expect(cap, 'download path should have produced a blob').not.toBeNull();
    expect(cap!.filename).toBe('request-abc-123.json');
    expect(cap!.anchorInDomAtClick).toBe(true);
    expect(cap!.blobType).toBe('application/json');
    // Revoked exactly once, and the anchor is cleaned out of the DOM.
    expect(stub.revokeSpy).toHaveBeenCalledTimes(1);
    expect(document.querySelectorAll('a[download]').length).toBe(0);
  });

  it('no record → no download and no error surfaced', () => {
    expect(() => downloadRequestAsJson(null)).not.toThrow();
    expect(() => downloadRequestAsJson(undefined)).not.toThrow();
    expect(stub.capture()).toBeNull();
    expect(stub.revokeSpy).not.toHaveBeenCalled();
    expect(document.querySelectorAll('a[download]').length).toBe(0);
  });
});
