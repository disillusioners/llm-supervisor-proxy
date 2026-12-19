// authProbeMocks — the ONE canonical mock helper for the identity-probe
// responses (internal-oauth2 phase 1; tester item R5 — "eliminate
// per-file mock drift").
//
// Every FE test that mocks GET /fe/api/auth/me imports these shapes
// instead of hand-rolling a response body. The tester flagged two
// per-file blind spots:
//   * "200-where-401" drift — the enabled+anonymous shape is answered
//     with HTTP 401 + a body carrying `enabled:true` (plan §5.8); a test
//     that mocks it as a 200 hides the 401 arm;
//   * catch-all `{}` bodies — a body with no boolean `enabled` is not an
//     explicit answer at all (AR-16): the FE treats it as UNKNOWN, never
//     as `enabled:false`.
// The five canonical shapes below are the ONLY bodies the FE auth tests
// use, so a status/body drift is a one-line change here instead of a
// per-file divergence.
//
// NOTE: channel-name spellings are deliberately avoided in this file —
// the AR-60 census must stay clean outside the guarded production
// modules.
import { vi } from 'vitest';
import { AUTH_ME_PATH } from '../authProbe';

/**
 * Is this request the identity probe?
 *
 * Matched by the PARSED PATHNAME — the SAME contract the production
 * guard uses (utils/apiFetch.isAuthProbe). The old substring form
 * mis-routed a request that merely CARRIES the probe path (e.g.
 * `/fe/api/models?next=/fe/api/auth/me`) to the probe handler, which
 * hid the guard's redirect hazard behind a mock artefact.
 */
function isProbeRequest(url: string): boolean {
  try {
    return new URL(url, window.location.origin).pathname === AUTH_ME_PATH;
  } catch {
    return false; // unparseable -> not the probe
  }
}

/** A JSON response (the default shape of every probe answer). */
export function jsonResponse(payload: unknown, status = 200): Response {
  return new Response(JSON.stringify(payload), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

/** A non-JSON response (the unparseable-body case). */
export function textResponse(body: string, status: number, contentType = 'text/html'): Response {
  return new Response(body, { status, headers: { 'Content-Type': contentType } });
}

/** 200 — the DORMANT shape (the shipped default). */
export function dormantProbeResponse(): Response {
  return jsonResponse({ enabled: false, authenticated: false, state_store_count: 0 });
}

/** 200 — the SIGNED-IN shape (enabled + a session). */
export function authenticatedProbeResponse(): Response {
  return jsonResponse({
    enabled: true,
    authenticated: true,
    user: { sub: 'sub-1', email: 'op@example.com', name: 'Operator' },
    state_store_count: 2,
  });
}

/** 401 — the enabled+anonymous shape (the body carries enabled:true). */
export function anonymousProbeResponse(): Response {
  return jsonResponse(
    {
      error: 'unauthenticated',
      enabled: true,
      authenticated: false,
      user: null,
      state_store_count: 1,
    },
    401,
  );
}

/** 401 — an UNPARSEABLE body (an EXTERNAL ingress 401) → UNKNOWN. */
export function unparseableProbeResponse(): Response {
  return textResponse('not json', 401);
}

/**
 * A MANUAL-REDIRECT response — what a browser hands back for a request
 * made with `redirect: 'manual'` when the server answered with a
 * redirect.
 *
 * Such a response is OPAQUE: no status, no body, no readable headers —
 * the only observable fact is the TYPE ('opaqueredirect'), which is
 * exactly the discriminator the edge-wall probe uses (the server
 * answered with a redirect — the ingress sent us to the IdP — without
 * the request ever reaching the IdP).
 *
 * A real Response cannot express an opaque/opaqueredirect type (the
 * constructor only accepts 200-599), so this is a faithful stand-in
 * with the same observable surface.
 */
export function manualRedirectResponse(): Response {
  return {
    type: 'opaqueredirect',
    url: '',
    status: 0,
    statusText: '',
    ok: false,
    redirected: false,
    headers: new Headers(),
    body: null,
    bodyUsed: false,
    clone() {
      return manualRedirectResponse();
    },
    arrayBuffer: async () => new ArrayBuffer(0),
    blob: async () => new Blob([]),
    formData: async () => new FormData(),
    json: async () => {
      throw new Error('an opaque response has no readable body');
    },
    text: async () => '',
  } as unknown as Response;
}

/** A probe that never resolves on its own but rejects when aborted. */
export function hangingProbeResponse(init?: RequestInit): Promise<Response> {
  return new Promise<Response>((_resolve, reject) => {
    const signal = init?.signal;
    if (signal) {
      signal.addEventListener('abort', () =>
        reject(new DOMException('The operation was aborted.', 'AbortError')),
      );
    }
  });
}

export interface AuthWireHandlers {
  /** The identity-probe answer. */
  probe?: (init?: RequestInit) => Response | Promise<Response>;
  /** Any other request (the 401 target of the guardedFetch tests). */
  target?: (init?: RequestInit) => Response | Promise<Response>;
  /** A request that throws (the cross-origin-rejection case). */
  throwing?: (input: RequestInfo | URL, init?: RequestInit) => never;
  /**
   * The EDGE-WALL probe: the manual-redirect re-request the recovery
   * issues to find out whether the server answered with a redirect.
   *
   * It is distinguishable by its init — `redirect: 'manual'` — exactly
   * as it is in a real browser.
   */
  wall?: (init?: RequestInit) => Response | Promise<Response>;
}

/**
 * Install a wire stub answering by URL; returns the mock for the call
 * assertions (probe-call counting in particular).
 */
export function installAuthWire(handlers: AuthWireHandlers) {
  const wire = vi.fn(async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const url = typeof input === 'string' ? input : input.toString();
    // The edge-wall probe is a MANUAL-redirect request: the browser
    // never follows the redirect, so this is decided by the init, not by
    // the URL (the probe re-requests the very path that failed).
    if (init?.redirect === 'manual') {
      if (!handlers.wall) throw new Error('unexpected edge-wall probe');
      return handlers.wall(init);
    }
    if (isProbeRequest(url)) {
      if (!handlers.probe) throw new Error('unexpected probe request');
      return handlers.probe(init);
    }
    if (handlers.throwing) return handlers.throwing(input, init);
    if (!handlers.target) throw new Error(`unexpected request: ${url}`);
    return handlers.target(init);
  });
  (globalThis as { fetch: typeof fetch }).fetch = wire as unknown as typeof fetch;
  return wire;
}

/** Count the probe requests on a wire mock (the AR-16 re-probe pins). */
export function probeCallCount(wire: { mock: { calls: unknown[][] } }): number {
  return wire.mock.calls.filter(([u]) => isProbeRequest(String(u))).length;
}


/** Count the edge-wall (manual-redirect) probe requests on a wire mock. */
export function wallProbeCallCount(wire: { mock: { calls: unknown[][] } }): number {
  return wire.mock.calls.filter(([, init]) => (init as RequestInit | undefined)?.redirect === 'manual').length;
}
