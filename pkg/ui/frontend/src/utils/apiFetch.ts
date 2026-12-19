// apiFetch — the single 401 choke point for every UI request.
//
// Every client-initiated request channel routes through this module so
// an expired internal-oauth2 session drives ONE bounded login redirect
// instead of a storm of raw errors (internal-oauth2 phase 1, plan
// §7.3 / D12 / AR-42 / AR-43).
//
// AR-42: the redirect latch is bounded by an 8 s cooldown — it re-arms
// after the cooldown, so a same-tab retry can attempt one more
// navigation. A full page reload creates a new module state, which
// re-arms the latch naturally. Never an unbounded loop.
//
// AR-43 (internal mode): the reload fires ONLY after the auth probe has
// RESOLVED to enabled:true (an explicit answer, never a timeout): a GET
// rejection that surfaces after the probe resolved enabled:true triggers
// the existing one-shot page reload (now sharing the navigation
// bookkeeping — the storm breaker bounds a reload cycle exactly like a
// redirect cycle). When the probe has NOT resolved enabled:true, a
// /fe/api GET rejection is not a plain error any more (C1): it asks the
// edge-wall detector whether the ingress answered with a redirect and
// reloads only on a POSITIVE wall verdict (the AR-44 counterpart below);
// a normal probe answer or a network outage keeps the plain-error path.
//
// S10 (review item): even the per-page-load latch above cannot stop a
// loop that spans page loads (401 -> /oauth2/start -> callback -> SPA
// -> 401 -> ...). redirectToLogin therefore consults the per-tab
// sessionStorage hop counter (utils/redirectStorm): 3 initiated hops
// abort the cycle with a visible, dismissible error banner. The AR-42
// cooldown, the probe exemption, the one-shot reload and the D13/AR-15
// SSE loop break are untouched; dormant mode never touches the counter
// (it never redirects).
//
// AR-44 (this commission): the EDGE world (the ingress oauth2-proxy in
// front of the primary host) cannot use the 401 path at all — it
// answers every /fe/api/* request with a 302 to the IdP, which the
// browser follows cross-origin, so the fetch REJECTS with a TypeError
// instead of answering 401. The FE would therefore sit there silently
// stale. The edge recovery below turns that rejection into ONE
// full-page reload (the browser re-navigates, the ingress re-runs its
// sign-in and returns the user to the same URL through its own `rd`),
// bounded by the SAME storm breaker and single-flighted so a burst of
// concurrent failures produces exactly ONE reload. A positive wall
// verdict (an opaque-redirect response) is REQUIRED before any reload —
// a known-dormant deployment is NOT "never reload"; it is "reload only
// on a positive wall verdict" (C1).
import { authState } from '../hooks/useAuth';
import { AUTH_ME_PATH } from './authProbe';
import { detectEdgeAuthWall } from './edgeWall';
import type { EdgeWallVerdict } from './edgeWall';
import {
  authNavigationAllowed,
  incrementRedirectHopCount,
} from './redirectStorm';
import { AUTH_NAVIGATION_COOLDOWN_MS } from './redirectStorm';

const LOGIN_PATH = '/oauth2/start';
const LATCH_COOLDOWN_MS = AUTH_NAVIGATION_COOLDOWN_MS; // AR-42: the latch re-arms after a cooldown
let redirectInitiated = false;
let redirectAt = 0;

/**
 * The FE API surface — the only paths the edge recovery may act on.
 *
 * The SPA talks to the backend exclusively under /fe/api (hooks/useApi
 * `API_BASE`, the identity probe utils/authProbe, the event stream
 * hooks/useEvents), so a rejection on any other path is NOT the edge
 * auth wall and must never trigger a page reload.
 */
const FE_API_PREFIX = '/fe/api/';

export function authRedirectTarget(): string {
  const rd = `${window.location.pathname}${window.location.search}`;
  return `${LOGIN_PATH}?rd=${encodeURIComponent(rd)}`;
}

export function resetAuthRedirectLatch(): void {
  // Test hook — a full page reload creates a new module state, which
  // re-arms the latch naturally; tests call this between cases.
  redirectInitiated = false;
  redirectAt = 0;
}

/** AR-42: the latch is bounded by a cooldown, not permanent. */
function latchArmed(): boolean {
  if (!redirectInitiated) return false;
  if (Date.now() - redirectAt > LATCH_COOLDOWN_MS) {
    // re-arm
    redirectInitiated = false;
    return false;
  }
  return true;
}

/**
 * The browser origin the FE is served from — '' when there is no window.
 * Without an origin nothing can be shown to be same-origin, so the
 * matcher answers FALSE for every input in that case.
 */
function currentOrigin(): string {
  if (typeof window === 'undefined') return '';
  const loc = window.location;
  return loc && typeof loc.origin === 'string' ? loc.origin : '';
}

/**
 * The URL string of a request input, whatever shape it arrives in: a
 * plain string, a URL, or a Request. null when the shape carries no
 * readable URL (the matcher then answers FALSE).
 */
function probeUrlCandidate(input: RequestInfo | URL): string | null {
  if (typeof input === 'string') return input;
  if (typeof URL !== 'undefined' && input instanceof URL) return input.href;
  const request = input as unknown as { url?: unknown };
  return typeof request.url === 'string' ? request.url : null;
}

/**
 * The HTTP method a request actually uses, whatever shape it arrives
 * in: an explicit `init.method` wins, otherwise the method carried by
 * a Request object, otherwise GET. Computed BEFORE the fetch so a
 * Request-object POST is never mistaken for a GET (S2).
 */
function requestMethodOf(input: RequestInfo | URL, init?: RequestInit): string {
  if (init?.method) return init.method.toUpperCase();
  if (typeof Request !== 'undefined' && input instanceof Request) {
    const method = (input as Request).method;
    if (method) return method.toUpperCase();
  }
  return 'GET';
}

/**
 * Is this request one the edge recovery may act on — a SAME-ORIGIN
 * /fe/api/* path?
 *
 * A cross-origin failure (an upstream the SPA calls directly) is NOT
 * the edge auth wall and must never trigger a page reload; a path
 * outside the FE API surface is likewise not ours.
 */
export function isFeApiRequest(input: RequestInfo | URL): boolean {
  const raw = probeUrlCandidate(input);
  if (raw === null) return false;
  const origin = currentOrigin();
  let parsed: URL;
  try {
    parsed = origin ? new URL(raw, origin) : new URL(raw);
  } catch {
    return false; // unparseable -> not ours
  }
  if (origin !== '' && parsed.origin !== origin) return false; // cross-origin
  return parsed.pathname.startsWith(FE_API_PREFIX);
}

/**
 * The probe exemption predicate — is this request the identity probe?
 *
 * Matched by the PARSED PATHNAME against the SHARED AUTH_ME_PATH
 * constant (utils/authProbe) — never by a substring of the raw URL. The
 * old substring form was over-broad in BOTH directions:
 *   * `/fe/api/models?next=/fe/api/auth/me` matched, so a 401 there
 *     would NEVER redirect (an auth-loop hazard);
 *   * a cross-origin request to the same path is not our probe at all.
 *
 * TOTAL by construction: every input shape yields a boolean.
 *
 * UNPARSEABLE INPUT -> FALSE (the ordinary redirect path). Rationale:
 * the two real probe call sites (hooks/useAuth.ts, hooks/useEvents.ts)
 * issue the RELATIVE AUTH_ME_PATH, which always parses, so an
 * unparseable input CANNOT be the probe and the exemption is never
 * needed for it. FALSE keeps the ordinary 401 -> login redirect for
 * every other input (the safe default for a gate), while TRUE would
 * silently exempt an arbitrary 401 from the redirect. The matcher must
 * never throw either: a throw inside the 401 branch would replace the
 * redirect with an unhandled error — strictly worse than a redirect.
 */
export function isAuthProbe(input: RequestInfo | URL): boolean {
  const raw = probeUrlCandidate(input);
  if (raw === null) return false;
  const origin = currentOrigin();
  let parsed: URL;
  try {
    parsed = origin ? new URL(raw, origin) : new URL(raw);
  } catch {
    return false; // unparseable -> NOT the probe
  }
  return parsed.pathname === AUTH_ME_PATH && parsed.origin === origin;
}

/**
 * AR-43: the shared one-shot reload primitive (at most once per page
 * load). The navigation-aware entry point is performReload() — it adds
 * the AR-42 latch and the S10 hop counter (AR-44) on top of this
 * one-shot.
 */
let reloadIssued = false;
export function reloadOnce(): void {
  if (reloadIssued) return;
  reloadIssued = true;
  window.location.reload();
}

/** Test hook — resets the per-page-load one-shot reload latch. */
export function resetReloadOnce(): void {
  reloadIssued = false;
}

export function looksLikeCrossOriginRejection(err: unknown): boolean {
  return err instanceof TypeError;
}

// ---------------------------------------------------------------------------
// AR-44 — the edge-mode recovery (the ingress oauth2-proxy world).
// ---------------------------------------------------------------------------

// The in-flight recovery decision (single-flighted per page load).
let edgeRecoveryInFlight: Promise<EdgeWallVerdict | 'reload-failed'> | null = null;

export type EdgeRecoveryVerdict = EdgeWallVerdict | 'reload-failed';

export function requestEdgeRecovery(url: string): Promise<EdgeRecoveryVerdict> {
  if (edgeRecoveryInFlight === null) {
    edgeRecoveryInFlight = detectEdgeAuthWall(url)
      .then((verdict) => {
        edgeRecoveryInFlight = null;
        if (verdict !== 'wall') return verdict;
        try {
          performReload();
        } catch (err) {
          debugReloadFailure(err);
          return 'reload-failed' as EdgeRecoveryVerdict;
        }
        return 'wall' as EdgeRecoveryVerdict;
      })
      .catch(() => {
        edgeRecoveryInFlight = null;
        return 'offline' as EdgeRecoveryVerdict;
      });
  }
  return edgeRecoveryInFlight;
}

function debugReloadFailure(err: unknown): void {
  try {
    const dev = Boolean(
      (import.meta as unknown as { env?: { DEV?: boolean } }).env?.DEV,
    );
    if (!dev) return;
    const name = err instanceof Error ? err.name : typeof err;
    console.warn('[edgeWall] recovery reload did not issue:', name);
  } catch {
    // Logging must never throw.
  }
}

/** Test hook — resets the in-flight recovery decision. */
export function resetEdgeWallRecovery(): void {
  edgeRecoveryInFlight = null;
}

/**
 * Resolve the internal-mode flag for the 401 path.
 *
 * #11b: a REJECTED probe is UNKNOWN (AR-16) — it must never become an
 * unhandled rejection and never a redirect. The resolution is awaited
 * inside a try/catch, so a probe that rejects degrades to "not
 * enabled" exactly like a timeout does.
 */
async function resolveEnabled(): Promise<boolean> {
  try {
    return await authState.isEnabled();
  } catch {
    return false;
  }
}

/**
 * The shared one-shot login navigation. The fetch 401 path and the SSE
 * auth break (useEvents) share this latch — a separate latch would
 * allow a double navigation (AR-15).
 *
 * S10: this is the hop counter's single choke point. When the per-tab
 * record has already burned the threshold hops, auth navigations are
 * PAUSED (a rate limiter: at most REDIRECT_STORM_THRESHOLD per window,
 * no navigation, no counter increment) and the visible, dismissible
 * error banner is surfaced meanwhile.
 *
 * AR-44: the edge-mode recovery reload is a navigation too, so it goes
 * through the SAME bookkeeping (beginAuthNavigation) — one latch, one
 * hop counter, one breaker, for every navigation the auth machinery
 * initiates.
 */
export function redirectToLogin(): void {
  if (!beginAuthNavigation()) return;
  window.location.assign(authRedirectTarget());
}

/**
 * The shared navigation bookkeeping — the AR-42 latch and the S10 hop
 * record, in one place.
 *
 * Returns false when the navigation is NOT allowed:
 *   - the per-tab breaker has already burned its hops (the visible,
 *     dismissible banner is surfaced instead — S10); or
 *   - the storage-unavailable Navigation Timing bound trips; or
 *   - a navigation was already initiated inside the cooldown window
 *     (AR-42: at most ONE navigation per 8 s).
 *
 * On success the caller owns the navigation; the hop record has
 * already been advanced so a cycle that spans page loads is bounded.
 */
function beginAuthNavigation(): boolean {
  if (!authNavigationAllowed()) return false;
  if (latchArmed()) return false;
  redirectInitiated = true;
  redirectAt = Date.now();
  incrementRedirectHopCount();
  return true;
}

/**
 * The ONE reload primitive — the AR-43 one-shot (at most once per page
 * load) plus the shared navigation bookkeeping, so a recovery reload is
 * a hop in the SAME storm breaker as the internal login redirect and is
 * bounded by it (AR-44: once the window is full the navigation is
 * PAUSED and the visible banner is surfaced instead of another reload;
 * the budget re-opens as the oldest hop ages out).
 *
 * Returns true when a reload was actually issued.
 */
export function performReload(): boolean {
  // The AR-43 one-shot already fired in this page load — do not spend a
  // hop on a reload that will never happen.
  if (reloadIssued) return false;
  if (!beginAuthNavigation()) return false;
  reloadOnce();
  return true;
}

export async function guardedFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const isGet = requestMethodOf(input, init) === 'GET';
  let res: Response;
  try {
    res = await fetch(input, init);
  } catch (err) {
    // AR-43/B2: the reload fires ONLY when the auth probe has RESOLVED
    // to enabled:true (the internal mode is in charge) AND the failing
    // request is a GET (the reload path is GET-only — a POST/PUT/DELETE
    // rejection must surface as a normal error, never a page reload).
    // Without that resolution a /fe/api GET rejection goes to the
    // edge-wall detector instead (C1 below): dormant mode is provably
    // inert for a plain outage — a dormant probe answered normally, so
    // the detector answers 'reachable'/'offline' and nothing reloads.
    // See plan §9.5 criterion 1.
    if (isGet && looksLikeCrossOriginRejection(err)) {
      if (authState.isEnabledResolved()) {
        // The internal mode is in charge: the EXISTING AR-43/B2 one-shot
        // reload (now sharing the navigation bookkeeping — the storm
        // breaker bounds a reload cycle exactly like a redirect cycle).
        try {
          performReload();
        } catch (reloadErr) {
          debugReloadFailure(reloadErr);
        }
      } else if (isFeApiRequest(input)) {
        // C1: a known-dormant deployment (enabled:false) is NOT "never
        // reload" — it is "reload only on a POSITIVE wall verdict". The
        // boot probe answered normally, so the request failure is NOT the
        // wall; ask the wall detector whether the server answered with a
        // redirect and, if it did, reload ONCE so the edge can
        // re-authenticate the tab. A plain network outage keeps the
        // ordinary error handling (the detector answers 'offline').
        // An UNKNOWN auth state (never probed / timed out / walled) takes
        // the same path — that is the production-primary topology.
        const url = probeUrlCandidate(input);
        if (url !== null) void requestEdgeRecovery(url);
      }
      // A known-dormant deployment with a non-FE-API rejection (or a
      // URL we cannot parse) never reloads and never redirects.
    }
    throw err;
  }
  if (res.status === 401 && !isAuthProbe(input)) {
    // Only redirect when the INTERNAL oauth2 mode is active; in dormant
    // mode a 401 can only come from an upstream ingress and a redirect
    // to /oauth2/start would 404. isEnabled() resolves the pending probe
    // (bounded 3 s; a timeout resolves false and is never cached); a
    // REJECTED probe resolves false as well (#11b — the UNKNOWN path).
    const enabled = await resolveEnabled();
    if (enabled) redirectToLogin();
  }
  return res;
}
