// Export a request record to a downloadable JSON file — client-side only.
//
// BYTE-FAITHFUL BY CONTRACT (Emperor descope, 2026-12-02). The bytes written
// to disk are `JSON.stringify(record, null, 2)` of the IN-MEMORY object the
// request-detail view already holds — the `detail` prop from `useRequestDetail`
// (src/hooks/useApi.ts:203) ← `GET /fe/api/requests/{id}`.
//
// That endpoint encodes the whole `store.RequestLog` VERBATIM — no DTO, no
// field stripping, NO paging (pkg/ui/server.go:556-572). Only the LIST
// endpoint pages (pkg/ui/server.go:495-528, `applyPagination`). So the
// in-memory object IS the complete payload and the exported file is identical
// to what that URL returns.
//
// NO TRANSFORMATION OF ANY KIND: no redaction, no "[REDACTED]" marker, no
// field rewriting, no filtering, no key tiers, no value shapes, no allowlist.
// The record goes to disk exactly as the proxy received it.
//
// The guards that remain are correctness, not censorship:
//   * no record → no download and no error;
//   * the record is serialised BEFORE any Blob exists (fail-closed: a record
//     that cannot be serialised throws and nothing can reach disk);
//   * the object URL is revoked in `finally` — also when the click throws.

// Fallback id used when the record carries no usable id.
const FILENAME_FALLBACK_ID = 'unknown';

// Strip everything outside [A-Za-z0-9._-] so a hostile id can never inject
// path separators, newlines or shell metacharacters into the filename.
function sanitizeFilenameComponent(value: string): string {
  return value.replace(/[^A-Za-z0-9._-]/g, '');
}

// Public: the download filename for a record — `request-<id>.json`, carrying
// the FULL id (e.g. `request-ad3e5d7e-b5cb-4af6-a78d-910db2b44a50.json`).
export function buildExportFilename(record: unknown): string {
  const obj =
    record !== null && typeof record === 'object' ? (record as { id?: unknown }) : {};
  const rawId = typeof obj.id === 'string' ? obj.id : '';
  const id = sanitizeFilenameComponent(rawId) || FILENAME_FALLBACK_ID;
  return `request-${id}.json`;
}

// Public: pretty-print (2-space) the record — the exact bytes that reach the
// Blob. Throws (instead of writing "undefined") for a nullish record or a
// value that does not serialise to a string.
export function serializeRequest(record: unknown): string {
  if (record === null || record === undefined) {
    throw new Error('Cannot export: no request record to serialise');
  }
  const serialized = JSON.stringify(record, null, 2);
  if (typeof serialized !== 'string') {
    throw new Error('Cannot export: request record did not serialise to JSON');
  }
  return serialized;
}

// Public: serialise (throws on a bad record — fail-closed, nothing reaches
// disk), build the Blob, hand it to a temporary <a download>, click it, clean
// up, and revoke the object URL. The revoke runs synchronously in `finally` —
// deliberate: the browser has already captured the blob reference at click()
// time, and revoking immediately reclaims the URL without waiting on the
// (unobservable) download completion event. The revoke also runs when the
// click throws. No innerHTML / dangerouslySetInnerHTML anywhere — the payload
// is plain JSON text on its way to disk, never the DOM.
export function downloadRequestAsJson(record: unknown): void {
  // No record → no download, and no error surfaced.
  if (record === null || record === undefined) return;

  const json = serializeRequest(record);
  const filename = buildExportFilename(record);
  const blob = new Blob([json], { type: 'application/json' });
  const url = URL.createObjectURL(blob);

  const anchor = document.createElement('a');
  anchor.href = url;
  anchor.download = filename;
  anchor.style.display = 'none';

  try {
    document.body.appendChild(anchor);
    anchor.click();
  } finally {
    if (anchor.parentNode) {
      anchor.parentNode.removeChild(anchor);
    }
    URL.revokeObjectURL(url);
  }
}
