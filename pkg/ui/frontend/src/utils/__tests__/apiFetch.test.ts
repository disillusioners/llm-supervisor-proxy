// internal-oauth2 phase 1 (plan §7.3 / §9.3) — the guardedFetch contract.
//
// Pins the single 401 choke point: exactly one bounded login redirect
// per cooldown window (AR-42), never on the probe itself, never in
// dormant mode, and the edge-world one-shot reload (AR-43) firing only
// after the identity probe resolved enabled:true (B2).
//
// The identity-probe responses come from the ONE canonical mock helper
// (./authProbeMocks — tester item R5): the enabled+anonymous shape is
// answered with HTTP 401 + a body carrying `enabled:true` (the backend
// contract, plan §5.8), never with a 200.
//
// NOTE: this file deliberately avoids literal channel-name spellings
// (the wrapped global, SSE class names, etc.) — the AR-60 census scan
// must stay clean outside the guarded production modules.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import {
  guardedFetch,
  authRedirectTarget,
  resetAuthRedirectLatch,
  resetReloadOnce,
  resetEdgeWallRecovery,
  isAuthProbe,
  looksLikeCrossOriginRejection,
} from '../apiFetch';
import { resetEdgeWallDetector } from '../edgeWall';
import { authState } from '../../hooks/useAuth';
import {
  anonymousProbeResponse,
  dormantProbeResponse,
  hangingProbeResponse,
  installAuthWire,
  jsonResponse,
  manualRedirectResponse,
  probeCallCount,
  wallProbeCallCount,
} from './authProbeMocks';

const realFetch = globalThis.fetch;

/**
 * Drain the microtask queue.
 *
 * The edge recovery is ASYNCHRONOUS: the failing request only tells us
 * that the request was rejected; the recovery re-requests the very path
 * (with `redirect: 'manual'`) to find out whether the ingress answered
 * with a redirect, and the reload lands a few promise hops later.
 */
async function drain(): Promise<void> {
  for (let i = 0; i < 40; i++) await Promise.resolve();
}

/**
 * The browser's network flag — the one signal that separates "the
 * machine is offline" from "the server answered with a redirect"
 * WITHOUT a request. The property lives on the Navigator prototype, so
 * the override is an own property and `delete` restores the prototype
 * behaviour.
 */
function setOnline(value: boolean): void {
  Object.defineProperty(window.navigator, 'onLine', {
    configurable: true,
    get: () => value,
  });
}

function restoreOnline(): void {
  delete (window.navigator as unknown as Record<string, unknown>).onLine;
}

describe('apiFetch — the guarded 401 choke point', () => {
  let assignSpy: ReturnType<typeof vi.spyOn>;
  let reloadSpy: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    vi.useFakeTimers();
    resetAuthRedirectLatch();
    resetReloadOnce();
    resetEdgeWallDetector();
    resetEdgeWallRecovery();
    authState.resetForTests();
    assignSpy = vi.spyOn(window.location, 'assign').mockImplementation(() => {});
    reloadSpy = vi.spyOn(window.location, 'reload').mockImplementation(() => {});
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.useRealTimers();
    restoreOnline();
    (globalThis as { fetch: typeof fetch }).fetch = realFetch;
    authState.resetForTests();
    resetEdgeWallDetector();
    resetEdgeWallRecovery();
  });

  it('exports isAuthProbe and the rejection classifier', () => {
    expect(isAuthProbe('/fe/api/auth/me')).toBe(true);
    expect(isAuthProbe('/fe/api/models')).toBe(false);
    expect(looksLikeCrossOriginRejection(new TypeError('Failed to fetch'))).toBe(true);
    expect(looksLikeCrossOriginRejection(new Error('nope'))).toBe(false);
  });

  it('T1: probe 401 WITH real body then /fe/api/models 401 => exactly ONE redirect (E2E)', async () => {
    const wire = installAuthWire({
      probe: () => anonymousProbeResponse(),
      target: () => jsonResponse({ error: 'unauthenticated' }, 401),
    });

    const res = await guardedFetch('/fe/api/models');
    expect(res.status).toBe(401);
    expect(assignSpy).toHaveBeenCalledTimes(1);
    expect(assignSpy).toHaveBeenCalledWith('/oauth2/start?rd=%2F');
    expect(wire).toHaveBeenCalledTimes(2);
  });

  it('T3: probe 401 with UNPARSEABLE body => no redirect, not cached false, next 401 re-probes (AR-16)', async () => {
    const wire = installAuthWire({
      probe: () => new Response('not json', { status: 401, headers: { 'Content-Type': 'text/html' } }),
      target: () => jsonResponse({ error: 'unauthenticated' }, 401),
    });

    const pending = guardedFetch('/fe/api/models');
    await pending;
    expect(assignSpy).not.toHaveBeenCalled();
    expect(authState.isEnabledResolved()).toBe(false);
    expect(probeCallCount(wire)).toBe(1);

    // next 401 re-probes
    wire.mockImplementation(async (input: RequestInfo | URL): Promise<Response> => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/fe/api/auth/me')) return anonymousProbeResponse();
      return jsonResponse({ error: 'unauthenticated' }, 401);
    });

    await guardedFetch('/fe/api/models');
    expect(assignSpy).toHaveBeenCalledTimes(1);
    expect(probeCallCount(wire)).toBe(2);
  });

  it('the auth probe itself never redirects (guarded 401 on /fe/api/auth/me)', async () => {
    installAuthWire({ probe: () => jsonResponse({ error: 'unauthenticated' }, 401) });

    const res = await guardedFetch('/fe/api/auth/me');
    expect(res.status).toBe(401);
    expect(assignSpy).not.toHaveBeenCalled();
    // The probe answered 401 explicitly: internal mode not in charge.
    expect(authState.isEnabledResolved()).toBe(false);
  });

  it('NO redirect when the probe resolved enabled === false (dormant mode)', async () => {
    installAuthWire({
      probe: () => dormantProbeResponse(),
      target: () => jsonResponse({ error: 'unauthenticated' }, 401),
    });

    await guardedFetch('/fe/api/models');
    expect(assignSpy).not.toHaveBeenCalled();
  });

  it('the latch blocks a second redirect within the cooldown and RE-ARMS after it (AR-42)', async () => {
    installAuthWire({
      probe: () => anonymousProbeResponse(),
      target: () => jsonResponse({ error: 'unauthenticated' }, 401),
    });

    await guardedFetch('/fe/api/models');
    expect(assignSpy).toHaveBeenCalledTimes(1);

    await guardedFetch('/fe/api/models'); // within the 8 s cooldown
    expect(assignSpy).toHaveBeenCalledTimes(1);

    await vi.advanceTimersByTimeAsync(8001); // cooldown elapsed — latch re-arms
    await guardedFetch('/fe/api/models');
    expect(assignSpy).toHaveBeenCalledTimes(2);
  });

  it('rd is correctly encoded from pathname + search', () => {
    // pushState URL-normalises the raw space, so location.search carries
    // `x=a%20b`; encodeURIComponent must then escape the `%` itself
    // (%2520) — the faithful per-character encoding the BE rd parser
    // reverses exactly.
    window.history.pushState({}, '', '/ui/settings?tab=models&x=a b');
    const target = authRedirectTarget();
    expect(target).toBe('/oauth2/start?rd=%2Fui%2Fsettings%3Ftab%3Dmodels%26x%3Da%2520b');
    window.history.pushState({}, '', '/ui');
  });

  it('a cross-origin rejection (TypeError) triggers exactly ONE reload — only after the probe resolved enabled:true (AR-43/B2)', async () => {
    const wire = installAuthWire({
      probe: () => anonymousProbeResponse(),
      throwing: () => { throw new TypeError('Failed to fetch'); },
    });

    // Before the probe resolves: a TypeError is a plain error, never a reload.
    await expect(guardedFetch('/fe/api/models')).rejects.toBeInstanceOf(TypeError);
    expect(reloadSpy).not.toHaveBeenCalled();

    // Resolve the probe to enabled:true, then the SAME rejection reloads once.
    await authState.isEnabled();
    await expect(guardedFetch('/fe/api/models')).rejects.toBeInstanceOf(TypeError);
    expect(reloadSpy).toHaveBeenCalledTimes(1);
    expect(wire).toHaveBeenCalled();
  });

  it('the reload is GET-only: a POST rejection never reloads', async () => {
    installAuthWire({
      probe: () => anonymousProbeResponse(),
      throwing: () => { throw new TypeError('Failed to fetch'); },
    });

    await authState.isEnabled();
    await expect(guardedFetch('/fe/api/tokens', { method: 'POST' })).rejects.toBeInstanceOf(TypeError);
    expect(reloadSpy).not.toHaveBeenCalled();
  });

  it('reloadOnce fires at most once per page load', async () => {
    installAuthWire({
      probe: () => anonymousProbeResponse(),
      throwing: () => { throw new TypeError('Failed to fetch'); },
    });

    await authState.isEnabled();
    await expect(guardedFetch('/fe/api/models')).rejects.toBeInstanceOf(TypeError);
    await expect(guardedFetch('/fe/api/requests')).rejects.toBeInstanceOf(TypeError);
    expect(reloadSpy).toHaveBeenCalledTimes(1);
  });

  it('in dormant mode a TypeError never reloads (B2 — probe resolved enabled:false)', async () => {
    installAuthWire({
      probe: () => dormantProbeResponse(),
      throwing: () => { throw new TypeError('Failed to fetch'); },
    });

    await authState.isEnabled();
    await expect(guardedFetch('/fe/api/models')).rejects.toBeInstanceOf(TypeError);
    expect(reloadSpy).not.toHaveBeenCalled();
  });

  it('a probe timeout does NOT cache false — the next 401 re-probes (AR-16)', async () => {
    const wire = installAuthWire({
      probe: (init) => hangingProbeResponse(init),
      target: () => jsonResponse({ error: 'unauthenticated' }, 401),
    });

    // First 401: the probe hangs -> aborts at 3 s -> UNKNOWN -> resolves false -> no redirect.
    const pending = guardedFetch('/fe/api/models');
    await vi.advanceTimersByTimeAsync(3000); // fires the probe's abort timer
    await pending;
    expect(assignSpy).not.toHaveBeenCalled();
    expect(authState.isEnabledResolved()).toBe(false);
    expect(probeCallCount(wire)).toBe(1);

    // A working probe replaces the hanging one: the SECOND 401 must re-probe (not reuse the timeout).
    wire.mockImplementation(async (input: RequestInfo | URL): Promise<Response> => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/fe/api/auth/me')) return anonymousProbeResponse();
      return jsonResponse({ error: 'unauthenticated' }, 401);
    });

    await guardedFetch('/fe/api/models');
    expect(assignSpy).toHaveBeenCalledTimes(1);
    expect(probeCallCount(wire)).toBe(2); // re-probed — the timeout was not cached
  });

  it('#11b: a REJECTED probe is UNKNOWN — no redirect, no unhandled rejection', async () => {
    installAuthWire({
      probe: () => anonymousProbeResponse(),
      target: () => jsonResponse({ error: 'unauthenticated' }, 401),
    });
    // The shared probe promise rejects (a hard failure inside the probe
    // machinery). The guard must swallow it into the UNKNOWN path — the
    // awaited resolution must not reject and must never redirect.
    vi.spyOn(authState, 'isEnabled').mockRejectedValue(new Error('probe exploded'));

    const res = await guardedFetch('/fe/api/models');
    expect(res.status).toBe(401);
    expect(assignSpy).not.toHaveBeenCalled();
    expect(reloadSpy).not.toHaveBeenCalled();
  });

  // ---- isAuthProbe — the adversarial URL-shape table (item 3) ----
  //
  // The matcher is a security gate: it exempts the identity probe from
  // the 401 -> login redirect. The old substring form was over-broad in
  // BOTH directions, so the contract is pinned per URL SHAPE:
  //
  //   shape                                    verdict
  //   ---------------------------------------  ---------------------------
  //   /fe/api/auth/me                           TRUE  (the probe)
  //   /fe/api/auth/me?x=1                       TRUE  (a query is not another resource)
  //   /fe/api/auth/me#section                   TRUE  (a fragment never reaches the server)
  //   /fe/api/auth/me/                          FALSE (a DIFFERENT resource — a 401 there MUST redirect)
  //   <same-origin>/fe/api/auth/me              TRUE  (absolute, same origin)
  //   https://evil.example.com/fe/api/auth/me  FALSE (same path, other origin — NOT our probe)
  //   /fe/api/auth/meta                         FALSE (lookalike)
  //   /fe/api/auth/me/extra                     FALSE (lookalike)
  //
  // The table lives HERE and not in authProbe.test.ts because the
  // matcher's contract is the GUARD's 401-exemption predicate: it only
  // means something together with the redirect it drives (the hazard
  // regression below pins the pair). utils/authProbe stays the pure
  // probe-BODY parser and owns the shared path constant, which this
  // matcher IMPORTS rather than duplicates.
  const ADVERSARIAL_SHAPES: Array<{ shape: string; input: string; expected: boolean }> = [
    { shape: '1 bare path', input: '/fe/api/auth/me', expected: true },
    { shape: '2 with a query string', input: '/fe/api/auth/me?x=1', expected: true },
    { shape: '3 with a hash fragment', input: '/fe/api/auth/me#section', expected: true },
    { shape: '4 with a trailing slash', input: '/fe/api/auth/me/', expected: false },
    {
      shape: '5 absolute, same origin',
      input: new URL('/fe/api/auth/me', window.location.origin).href,
      expected: true,
    },
    {
      shape: '6 absolute, other origin',
      input: 'https://evil.example.com/fe/api/auth/me',
      expected: false,
    },
    { shape: '7 lookalike /fe/api/auth/meta', input: '/fe/api/auth/meta', expected: false },
    { shape: '8 lookalike /fe/api/auth/me/extra', input: '/fe/api/auth/me/extra', expected: false },
  ];

  it.each(ADVERSARIAL_SHAPES)('isAuthProbe shape $shape => $expected', ({ input, expected }) => {
    expect(isAuthProbe(input)).toBe(expected);
  });

  it('the matcher is TOTAL: an unparseable input answers FALSE and never throws', () => {
    // The documented fallback: an unparseable input is NOT the probe,
    // so a 401 on it takes the ordinary redirect path.
    const unparseable = ['http://[invalid', 'https://', 'http://%'];
    for (const input of unparseable) {
      expect(isAuthProbe(input), `input=${input}`).toBe(false);
    }
    expect(() => isAuthProbe('http://[invalid')).not.toThrow();
  });

  it('the matcher reads every input shape guardedFetch forwards (string, URL, Request)', () => {
    const origin = window.location.origin;
    expect(isAuthProbe(new URL('/fe/api/auth/me', origin))).toBe(true);
    expect(isAuthProbe(new URL('https://evil.example.com/fe/api/auth/me'))).toBe(false);
    expect(isAuthProbe(new Request('/fe/api/auth/me'))).toBe(true);
    expect(isAuthProbe(new Request('/fe/api/models?next=/fe/api/auth/me'))).toBe(false);
  });

  it('the redirect hazard: a 401 on /fe/api/models?next=/fe/api/auth/me is NOT the probe and DOES redirect', async () => {
    const wire = installAuthWire({
      probe: () => anonymousProbeResponse(),
      target: () => jsonResponse({ error: 'unauthenticated' }, 401),
    });

    const res = await guardedFetch('/fe/api/models?next=/fe/api/auth/me');
    expect(res.status).toBe(401);
    // The gate fired: the request was NOT exempted, so its 401 redirects.
    expect(assignSpy).toHaveBeenCalledTimes(1);
    // Exactly ONE probe request — the gate's own resolution. The models
    // request was answered by the TARGET handler: the canonical mock
    // routes by the same parsed-pathname contract as the guard.
    expect(probeCallCount(wire)).toBe(1);
  });

  // ---- AR-44: the edge (oauth2-proxy) session-expiry recovery ----
  //
  // The internal world answers an expired session with a 401 JSON body
  // — the redirect above IS the recovery. The EDGE world (the ingress
  // oauth2-proxy in front of the primary host) answers every /fe/api/*
  // request with a 302 to the IdP; the browser follows it cross-origin,
  // the CORS check rejects it, and the fetch REJECTS with a TypeError.
  // The FE must recover from THAT with exactly one page reload — and
  // must NOT confuse it with a plain network outage.
  describe('AR-44 — the edge-walled recovery', () => {
    /**
     * The edge wire: EVERY request is walled by the ingress (the fetch
     * rejects with a TypeError) and the ingress answers the
     * manual-redirect re-request with a redirect.
     */
    function installEdgeWire(
      overrides: {
        wall?: () => Response | Promise<Response>;
        probe?: () => Response | Promise<Response>;
      } = {},
    ) {
      return installAuthWire({
        // The identity probe is walled too: the ingress redirected it to
        // the IdP, so it never answers and the auth mode stays UNKNOWN.
        probe: overrides.probe ?? (() => Promise.reject(new TypeError('Failed to fetch'))),
        // Every API request fails the same way.
        throwing: () => {
          throw new TypeError('Failed to fetch');
        },
        // The ingress answered the manual-redirect re-request with a
        // redirect (the opaque-redirect response).
        wall: overrides.wall ?? (() => manualRedirectResponse()),
      });
    }

    it('an edge-walled GET rejection reloads ONCE — a burst of N concurrent failures yields ONE reload', async () => {
      const wire = installEdgeWire();
      // The boot probe was walled as well: the mode is UNKNOWN.
      await authState.probe();
      expect(authState.isEnabledResolved()).toBe(false);
      expect(authState.isEnabledKnown()).toBe(false);

      const failures = [
        guardedFetch('/fe/api/models'),
        guardedFetch('/fe/api/requests'),
        guardedFetch('/fe/api/tokens'),
        guardedFetch('/fe/api/credentials'),
        guardedFetch('/fe/api/app-tags'),
      ];
      const settled = await Promise.allSettled(failures);
      expect(settled.every((r) => r.status === 'rejected')).toBe(true);
      await drain();

      // ONE reload for the whole burst...
      expect(reloadSpy).toHaveBeenCalledTimes(1);
      // ...and ONE wall probe: the verdict is single-flighted.
      expect(wallProbeCallCount(wire)).toBe(1);
      // The recovery never navigates to the internal login path.
      expect(assignSpy).not.toHaveBeenCalled();
    });

    it('a plain network outage does NOT reload — the server never answered', async () => {
      const wire = installEdgeWire({
        // The re-request never reaches a server: the network is down.
        wall: () => Promise.reject(new TypeError('Failed to fetch')),
      });
      await authState.probe();

      await expect(guardedFetch('/fe/api/models')).rejects.toBeInstanceOf(TypeError);
      await drain();

      // The discriminator RAN (it could tell the two apart)...
      expect(wallProbeCallCount(wire)).toBe(1);
      // ...and the answer was "offline": no reload, no redirect.
      expect(reloadSpy).not.toHaveBeenCalled();
      expect(assignSpy).not.toHaveBeenCalled();
    });

    it('an offline browser does not even ask — navigator.onLine === false short-circuits the probe', async () => {
      const wire = installEdgeWire();
      setOnline(false);
      await authState.probe();

      await expect(guardedFetch('/fe/api/models')).rejects.toBeInstanceOf(TypeError);
      await drain();

      expect(wallProbeCallCount(wire)).toBe(0); // no request while the browser knows it is offline
      expect(reloadSpy).not.toHaveBeenCalled();
      expect(assignSpy).not.toHaveBeenCalled();
    });

    it('a server that answers NORMALLY is not the edge wall — no reload', async () => {
      // The internal shape: the server answers the re-request with the
      // ordinary 401 JSON body. The failure was something else entirely.
      installEdgeWire({ wall: () => jsonResponse({ error: 'unauthenticated' }, 401) });
      await authState.probe();

      await expect(guardedFetch('/fe/api/models')).rejects.toBeInstanceOf(TypeError);
      await drain();

      expect(reloadSpy).not.toHaveBeenCalled();
      expect(assignSpy).not.toHaveBeenCalled();
    });

    it('dormant + probe answered normally => no reload (C1)', async () => {
      const wire = installEdgeWire({
        probe: () => dormantProbeResponse(),
        wall: () => jsonResponse({ error: 'unauthenticated' }, 401),
      });
      await authState.isEnabled();
      expect(authState.isEnabledResolved()).toBe(false);
      expect(authState.isEnabledKnown()).toBe(true);

      await expect(guardedFetch('/fe/api/models')).rejects.toBeInstanceOf(TypeError);
      await drain();

      expect(wallProbeCallCount(wire)).toBe(1); // dormant mode now probes the edge
      expect(reloadSpy).not.toHaveBeenCalled();
      expect(assignSpy).not.toHaveBeenCalled();
    });

    it('dormant + opaqueredirect wall => ONE reload (C1)', async () => {
      installEdgeWire({ probe: () => dormantProbeResponse() }); // default wall = manualRedirectResponse
      await authState.isEnabled();
      expect(authState.isEnabledKnown()).toBe(true);

      await expect(guardedFetch('/fe/api/models')).rejects.toBeInstanceOf(TypeError);
      await drain();

      expect(reloadSpy).toHaveBeenCalledTimes(1);
      expect(assignSpy).not.toHaveBeenCalled();
    });

    it('primary topology: dormant boot probe, then walled GETs => ONE reload (C1)', async () => {
      installEdgeWire({ probe: () => dormantProbeResponse() });
      await authState.isEnabled();
      expect(authState.isEnabledKnown()).toBe(true);

      const failures = [guardedFetch('/fe/api/models'), guardedFetch('/fe/api/requests')];
      const settled = await Promise.allSettled(failures);
      expect(settled.every((r) => r.status === 'rejected')).toBe(true);
      await drain();

      expect(reloadSpy).toHaveBeenCalledTimes(1);
    });

    it('realistic expiry: dormant boot, then first walled GET => one reload (C1)', async () => {
      installEdgeWire({ probe: () => dormantProbeResponse() });
      await authState.isEnabled();

      await expect(guardedFetch('/fe/api/models')).rejects.toBeInstanceOf(TypeError);
      await drain();

      expect(reloadSpy).toHaveBeenCalledTimes(1);
      expect(assignSpy).not.toHaveBeenCalled();
    });

    it('a rejection OUTSIDE the FE API surface never triggers the edge recovery', async () => {
      const wire = installEdgeWire();
      await authState.probe();

      await expect(guardedFetch('/v1/chat/completions')).rejects.toBeInstanceOf(TypeError);
      await drain();

      expect(wallProbeCallCount(wire)).toBe(0);
      expect(reloadSpy).not.toHaveBeenCalled();
    });

    it('a POST rejection never reloads — the recovery is GET-only', async () => {
      installEdgeWire();
      await authState.probe();

      await expect(guardedFetch('/fe/api/models', { method: 'POST' })).rejects.toBeInstanceOf(TypeError);
      await drain();

      expect(reloadSpy).not.toHaveBeenCalled();
    });

    it('the wall probe aborts on the SHARED timeout budget (3 s) — there is no second budget', async () => {
      // The re-request hangs: the server never answers. The probe must
      // abort on the SAME constant the identity probe uses (utils/
      // authProbe) — two budgets could drift apart and the slower one
      // would stall the recovery.
      const wall = vi.fn((init?: RequestInit) => hangingProbeResponse(init));
      installEdgeWire({ wall });
      await authState.probe();

      const pending = guardedFetch('/fe/api/models');
      await expect(pending).rejects.toBeInstanceOf(TypeError);
      await drain();
      await vi.advanceTimersByTimeAsync(3000); // the shared abort budget
      await drain();

      expect(wall).toHaveBeenCalledTimes(1);
      // A timeout is not a wall: no reload, no redirect.
      expect(reloadSpy).not.toHaveBeenCalled();
      expect(assignSpy).not.toHaveBeenCalled();
    });

    it('the internal 401 path is UNCHANGED — a redirect, never a reload', async () => {
      installAuthWire({
        probe: () => anonymousProbeResponse(),
        target: () => jsonResponse({ error: 'unauthenticated' }, 401),
      });

      const res = await guardedFetch('/fe/api/models');
      expect(res.status).toBe(401);
      expect(assignSpy).toHaveBeenCalledTimes(1);
      // The internal login path, with the return path encoded (the
      // absolute path depends on the location the other cases left
      // behind — the redirect TARGET is what matters here).
      expect(String(assignSpy.mock.calls[0][0])).toMatch(/^\/oauth2\/start\?rd=%2F/);
      expect(reloadSpy).not.toHaveBeenCalled();
    });

    it('cross-origin URL exclusion: a cross-origin rejection never triggers the edge recovery', async () => {
      const wire = installEdgeWire();
      await authState.probe();

      await expect(guardedFetch('https://evil.example.com/fe/api/models')).rejects.toBeInstanceOf(TypeError);
      await drain();

      expect(wallProbeCallCount(wire)).toBe(0);
      expect(reloadSpy).not.toHaveBeenCalled();
    });

    it('Request-object inputs: a POST Request never reloads; a GET Request recovers', async () => {
      installEdgeWire();
      await authState.probe();

      const postReq = new Request('/fe/api/models', { method: 'POST' });
      await expect(guardedFetch(postReq)).rejects.toBeInstanceOf(TypeError);
      await drain();
      expect(reloadSpy).not.toHaveBeenCalled();

      resetReloadOnce();
      const getReq = new Request('/fe/api/models');
      await expect(guardedFetch(getReq)).rejects.toBeInstanceOf(TypeError);
      await drain();
      expect(reloadSpy).toHaveBeenCalledTimes(1);
    });
  });
});
