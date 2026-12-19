// edgeWall — the edge (oauth2-proxy) auth-wall discriminator.
//
// AR-44 (the FE session-expiry recovery). The internal world answers an
// expired session with a 401 JSON body, so the guarded 401 -> login
// redirect IS the recovery. The EDGE world (the ingress oauth2-proxy in
// front of the primary host) cannot use it: the ingress answers EVERY
// /fe/api/* request with a 302 to the IdP. The browser follows it
// cross-origin, the IdP answers without a CORS grant for this origin,
// and the request REJECTS with a TypeError — the FE never sees a 401,
// the internal redirect path cannot fire, and the UI silently goes
// stale.
//
// A TypeError alone cannot tell the edge wall from a plain network
// outage: a browser reports BOTH as "Failed to fetch". The ONLY
// reliable, endpoint-free discriminator is whether the server actually
// ANSWERED with a redirect:
//
//   * `redirect: 'manual'` — the redirect is NOT followed, so the
//     browser hands back an opaque-redirect response (type
//     'opaqueredirect') when, and only when, the server answered with a
//     redirect. The IdP is never contacted, no session material is read
//     or forwarded, and nothing is logged.
//   * a normal response (the internal 401, a 200, a 404, ...) means the
//     server answered and is NOT redirecting us — the failure is
//     something else entirely.
//   * a rejected request means the server never answered at all — a
//     network outage. A reload cannot fix that.
//   * `navigator.onLine === false` short-circuits the probe entirely:
//     while the browser knows it is offline there is nothing to ask.
//
// The verdict is single-flighted (a burst of N concurrent failures
// shares ONE probe) and cached: a 'wall' verdict is sticky for the page
// load (the auth state cannot change without a navigation), while a
// non-wall verdict expires after the AR-42 cooldown so a transient
// outage cannot permanently disarm the recovery.
//
// This module is a guarded production module in the AR-60 census sense:
// it performs exactly ONE client request — the diagnostic re-request
// below. It is NOT the request channel of the app: it never carries
// application data, only the same-origin session cookie the browser
// attaches on its own.
//
// NOTE: this module deliberately avoids raw channel spellings — the
// AR-60 census must stay clean outside the guarded production modules.
import { AUTH_PROBE_TIMEOUT_MS } from './authProbe';
import { AUTH_NAVIGATION_COOLDOWN_MS } from './redirectStorm';

/**
 * The verdict of the edge-wall probe.
 *
 *   'wall'      — the server answered with a redirect we did not follow:
 *                  the ingress is redirecting us to the IdP (the edge
 *                  auth wall) — the session expired and the browser must
 *                  re-navigate so the edge can re-authenticate the tab.
 *   'reachable' — the server answered normally (the internal 401, a 200,
 *                  a 404, ...): it is NOT the edge wall, so the failure
 *                  is something else entirely and keeps the ordinary
 *                  error handling.
 *   'offline'   — the server never answered: a network outage. A reload
 *                  cannot fix that, so the FE keeps its normal error
 *                  handling (and the SSE keeps its backoff reconnect).
 */
export type EdgeWallVerdict = 'wall' | 'reachable' | 'offline';

/**
 * How long a NON-wall verdict stays cached (the AR-42 cooldown window).
 * Single home with the auth-navigation cooldown (M9): the same 8 s
 * window the per-page-load latch uses.
 */
export const NON_WALL_VERDICT_TTL_MS = AUTH_NAVIGATION_COOLDOWN_MS;

// The cached verdict + the in-flight probe (both per page load).
let wallVerdict: EdgeWallVerdict | null = null;
let wallVerdictAt = 0;
let wallProbeInFlight: Promise<EdgeWallVerdict> | null = null;

/** Dev-only diagnostic: the probe's catch arg is logged only in dev, and
 *  only as its error name — never any URL, body, header or cookie value. */
function debugProbeFailure(err: unknown): void {
  try {
    const dev = Boolean(
      (import.meta as unknown as { env?: { DEV?: boolean } }).env?.DEV,
    );
    if (!dev) return;
    const name = err instanceof Error ? err.name : typeof err;
    console.debug('[edgeWall] wall probe did not complete:', name);
  } catch {
    // Logging must never break the probe.
  }
}

/**
 * The wall probe — one request, one answer.
 *
 * `redirect: 'manual'` is the discriminator: the redirect is NOT
 * followed, so the browser hands back an opaque-redirect response when —
 * and only when — the server answered with a redirect.
 */
async function probeEdgeWall(url: string): Promise<EdgeWallVerdict> {
  // The browser's own network state: while it reports "offline" there is
  // nothing to ask — a reload cannot fix a dead network, and the probe
  // would only add noise.
  if (typeof navigator !== 'undefined' && navigator.onLine === false) return 'offline';

  const controller = new AbortController();
  // The ONE shared probe budget (utils/authProbe) — a second constant
  // could drift and the slower one would stall the recovery.
  const timer = setTimeout(() => controller.abort(), AUTH_PROBE_TIMEOUT_MS);
  try {
    const res = await fetch(url, {
      method: 'GET',
      redirect: 'manual',
      cache: 'no-store',
      credentials: 'same-origin',
      signal: controller.signal,
    });
    const verdict: EdgeWallVerdict = res.type === 'opaqueredirect' ? 'wall' : 'reachable';
    // Cancel the response body (guarded): an SSE URL probed non-walled
    // must not leave an abandoned subscriber behind, and a cached response
    // must never mask a wall (cache: 'no-store' above).
    try {
      void res.body?.cancel?.().catch(() => undefined);
    } catch {
      // Body cancellation is best-effort; never break the verdict.
    }
    return verdict;
  } catch (err) {
    // No answer at all — the request never reached the server: a
    // network failure, NOT an auth wall.
    debugProbeFailure(err);
    return 'offline';
  } finally {
    clearTimeout(timer);
  }
}

/**
 * The edge-wall verdict for this page load.
 *
 * Single-flighted (a burst of N concurrent failures shares ONE probe)
 * and cached: a 'wall' verdict is sticky for the page load, while a
 * non-wall verdict expires after the AR-42 cooldown so a transient
 * outage cannot permanently disarm the recovery.
 */
export function detectEdgeAuthWall(url: string): Promise<EdgeWallVerdict> {
  if (wallVerdict === 'wall') return Promise.resolve('wall');
  if (wallVerdict !== null && Date.now() - wallVerdictAt < NON_WALL_VERDICT_TTL_MS) {
    return Promise.resolve(wallVerdict);
  }
  if (wallProbeInFlight === null) {
    wallProbeInFlight = probeEdgeWall(url).then(
      (verdict) => {
        wallVerdict = verdict;
        wallVerdictAt = Date.now();
        wallProbeInFlight = null;
        return verdict;
      },
      () => {
        wallProbeInFlight = null;
        return 'offline' as EdgeWallVerdict;
      },
    );
  }
  return wallProbeInFlight;
}

/** Test hook — resets the cached verdict and the in-flight probe. */
export function resetEdgeWallDetector(): void {
  wallVerdict = null;
  wallVerdictAt = 0;
  wallProbeInFlight = null;
}
