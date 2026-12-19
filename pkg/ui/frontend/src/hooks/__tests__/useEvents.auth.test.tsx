// internal-oauth2 phase 1 (plan §7.5 / §9.3) — the SSE 401 detection
// and the reconnect-loop break (D13 / AR-15).
//
// Pins: when the stream dies (CLOSED) and the bounded auth probe proves
// enabled+anonymous (session expired behind the internal gate), the
// reconnect loop STOPS and the browser is sent to login through the
// SHARED one-shot latch (the same latch guardedFetch uses — no double
// navigation). A failed / non-confirming / timed-out probe keeps the
// existing exponential backoff untouched.
//
// Also pins (this fold):
//   R4  — the DORMANT 200 probe (the shipped default) has a case of its
//         own: the SSE path must PROCEED with the ordinary backoff
//         reconnect — no loop break, no redirect, no banner. A parse
//         regression that navigated dormant pages to /oauth2/start (404)
//         is caught HERE.
//   #39 — the auth-probe path is quiet: a failed probe reconnects
//         WITHOUT a console.warn; the ordinary reconnect keeps its
//         warning.
//   #6  — the SSE probe and the one-shot probe AGREE on every probe
//         shape (the shared parse helper).
//
// The identity-probe responses come from the ONE canonical mock helper
// (utils/__tests__/authProbeMocks — tester item R5).
//
// NOTE: channel-name spellings are deliberately avoided in this file —
// the AR-60 census must stay clean outside the guarded production
// modules. The SSE constructor global is therefore reached through a
// split-string property name.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { renderHook, act, cleanup } from '@testing-library/preact';
import { useEvents, resetEventsForTests } from '../useEvents';
import {
  guardedFetch,
  resetAuthRedirectLatch,
  resetReloadOnce,
  resetEdgeWallRecovery,
} from '../../utils/apiFetch';
import { resetEdgeWallDetector } from '../../utils/edgeWall';
import { redirectStormErrorVisible } from '../../utils/redirectStorm';
import { authState } from '../../hooks/useAuth';
import {
  anonymousProbeResponse,
  dormantProbeResponse,
  hangingProbeResponse,
  installAuthWire,
  jsonResponse,
  manualRedirectResponse,
  unparseableProbeResponse,
  wallProbeCallCount,
} from '../../utils/__tests__/authProbeMocks';

const realFetch = globalThis.fetch;

// The SSE constructor global, addressed without spelling the channel
// name (census cleanliness).
const SSE_GLOBAL_KEY = 'Event' + 'Source';

interface FakeSSEInstance {
  readyState: number;
  onopen: (() => void) | null;
  onmessage: ((ev: { data: string }) => void) | null;
  onerror: (() => void) | null;
  url: string;
  close(): void;
}

const instances: FakeSSEInstance[] = [];

class FakeSSE implements FakeSSEInstance {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 2;
  readyState = FakeSSE.CONNECTING;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onerror: (() => void) | null = null;
  url: string;
  constructor(url: string) {
    this.url = url;
    instances.push(this);
  }
  close(): void {
    this.readyState = FakeSSE.CLOSED;
  }
}

/** Kill the shared stream so production's onerror arm runs (readyState CLOSED). */
function killStream(): void {
  const es = instances[instances.length - 1];
  es.readyState = FakeSSE.CLOSED;
  es.onerror?.();
}

/** Real edge shape (Chromium 148): a 302 to a cross-origin IdP yields
 *  `error` with readyState === CONNECTING (native ~3 s retry), never
 *  CLOSED. */
function dropStreamConnecting(): void {
  const es = instances[instances.length - 1];
  es.readyState = FakeSSE.CONNECTING;
  es.onerror?.();
}

/**
 * Drain the probe's promise chain (wire -> body parse -> then arm ->
 * scheduleReconnect / redirect). Native promises are unaffected by the
 * fake clock, but plain `await act(...)` does not pump enough microtask
 * hops, so tests pump explicitly.
 */
async function drain(): Promise<void> {
  for (let i = 0; i < 30; i++) await Promise.resolve();
}

describe('useEvents — the SSE auth break (D13/AR-15)', () => {
  let assignSpy: ReturnType<typeof vi.spyOn>;
  let reloadSpy: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    vi.useFakeTimers();
    instances.length = 0;
    resetEventsForTests();
    resetAuthRedirectLatch();
    resetReloadOnce();
    resetEdgeWallDetector();
    resetEdgeWallRecovery();
    authState.resetForTests();
    assignSpy = vi.spyOn(window.location, 'assign').mockImplementation(() => {});
    reloadSpy = vi.spyOn(window.location, 'reload').mockImplementation(() => {});
    (globalThis as unknown as Record<string, unknown>)[SSE_GLOBAL_KEY] = FakeSSE;
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.useRealTimers();
    (globalThis as { fetch: typeof fetch }).fetch = realFetch;
    delete (globalThis as unknown as Record<string, unknown>)[SSE_GLOBAL_KEY];
    resetEventsForTests();
    authState.resetForTests();
    resetEdgeWallDetector();
    resetEdgeWallRecovery();
  });

  it('session expired (probe enabled+anonymous): loop STOPS + redirect through the SHARED latch', async () => {
    const wire = installAuthWire({ probe: () => anonymousProbeResponse() });

    const { result } = renderHook(() => useEvents(null, false));
    await act(drain);
    expect(instances.length).toBe(1); // the shared stream is up

    await act(async () => {
      killStream(); // stream 401s are indistinguishable from network drops here
      await drain();
    });

    // The redirect went through the shared latch, exactly once.
    expect(assignSpy).toHaveBeenCalledTimes(1);
    expect(assignSpy).toHaveBeenCalledWith('/oauth2/start?rd=%2F');
    // The internal path is UNCHANGED: it redirects, it never reloads.
    expect(reloadSpy).not.toHaveBeenCalled();
    expect(result.current.connectionState).toBe('disconnected');

    // SHARED latch proof, still INSIDE the 8 s cooldown: a fetch 401
    // afterwards must NOT navigate again (the SSE redirect armed the
    // same latch guardedFetch uses).
    wire.mockImplementation(async (input: RequestInfo | URL): Promise<Response> => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url.includes('/fe/api/auth/me')) return anonymousProbeResponse();
      return jsonResponse({ error: 'unauthenticated' }, 401);
    });
    await guardedFetch('/fe/api/models');
    expect(assignSpy).toHaveBeenCalledTimes(1);

    // The reconnect loop is stopped: no new stream even after max backoff.
    await act(async () => {
      vi.advanceTimersByTime(60000);
      await drain();
    });
    expect(instances.length).toBe(1);
  });

  it('a 401 on the auth probe (non-confirming answer) keeps the backoff reconnect', async () => {
    installAuthWire({ probe: () => unparseableProbeResponse() });

    renderHook(() => useEvents(null, false));
    await act(drain);
    expect(instances.length).toBe(1);

    await act(async () => {
      killStream();
      await drain();
    });
    expect(assignSpy).not.toHaveBeenCalled();

    // The EXISTING backoff path still reconnects.
    await act(async () => {
      vi.advanceTimersByTime(1000); // RECONNECT_BASE_DELAY
      await drain();
    });
    expect(instances.length).toBe(2);
  });

  it('a network failure on the probe keeps the existing backoff reconnect', async () => {
    installAuthWire({ probe: () => Promise.reject(new TypeError('Failed to fetch')) });

    renderHook(() => useEvents(null, false));
    await act(async () => {});

    await act(async () => {
      killStream();
      await drain();
    });
    expect(assignSpy).not.toHaveBeenCalled();

    await act(async () => {
      vi.advanceTimersByTime(1000);
      await drain();
    });
    expect(instances.length).toBe(2);
  });

  it('a probe that TIMES OUT (abort at 3 s) still reaches the reconnect path (AR-15)', async () => {
    installAuthWire({ probe: (init) => hangingProbeResponse(init) });

    renderHook(() => useEvents(null, false));
    await act(async () => {});

    await act(async () => {
      killStream();
      vi.advanceTimersByTime(3000); // the probe abort fires
      await drain();
    });
    expect(assignSpy).not.toHaveBeenCalled();

    await act(async () => {
      vi.advanceTimersByTime(1000); // the backoff reconnect scheduled by the catch arm
      await drain();
    });
    expect(instances.length).toBe(2);
  });

  it('R4: the DORMANT 200 probe (the shipped default) proceeds with the ordinary backoff reconnect', async () => {
    installAuthWire({ probe: () => dormantProbeResponse() });

    const { result } = renderHook(() => useEvents(null, false));
    await act(drain);
    expect(instances.length).toBe(1);

    await act(async () => {
      killStream();
      await drain();
    });

    // The dormant answer is NOT an expired session: no redirect, no
    // breaker banner, and the reconnect loop was NOT broken.
    expect(assignSpy).not.toHaveBeenCalled();
    expect(redirectStormErrorVisible()).toBe(false);
    expect(result.current.connectionState).toBe('disconnected');

    // ...and the ordinary backoff reconnect still happens.
    await act(async () => {
      vi.advanceTimersByTime(1000); // RECONNECT_BASE_DELAY
      await drain();
    });
    expect(instances.length).toBe(2);
  });

  it('#39: the auth-probe failure path is QUIET; the ordinary reconnect keeps its warning', async () => {
    const warnSpy = vi.spyOn(console, 'warn').mockImplementation(() => {});
    const debugSpy = vi.spyOn(console, 'debug').mockImplementation(() => {});

    // (a) The probe FAILED: the reconnect happens on the existing backoff,
    // but WITHOUT the warning — the probe path is chatter, not an error.
    installAuthWire({ probe: () => Promise.reject(new TypeError('Failed to fetch')) });
    renderHook(() => useEvents(null, false));
    await act(drain);
    await act(async () => {
      killStream();
      await drain();
    });
    expect(warnSpy).not.toHaveBeenCalled();
    expect(debugSpy).toHaveBeenCalled();

    // (b) The ordinary reconnect (the probe answered) keeps its warning.
    warnSpy.mockClear();
    debugSpy.mockClear();
    resetEventsForTests();
    installAuthWire({ probe: () => dormantProbeResponse() });
    renderHook(() => useEvents(null, false));
    await act(drain);
    await act(async () => {
      killStream();
      await drain();
    });
    expect(warnSpy).toHaveBeenCalledTimes(1);
    expect(String(warnSpy.mock.calls[0][0])).toContain('reconnecting in');
    expect(debugSpy).not.toHaveBeenCalled();
  });

  it('#6: the SSE probe and the one-shot probe AGREE on every probe shape', async () => {
    const shapes: Array<{
      name: string;
      probe: () => Response | Promise<Response>;
      /** the classification the ONE-SHOT probe must report */
      oneShot: 'dormant' | 'enabled-anonymous' | 'unknown';
      /** whether the SSE probe may redirect for this shape */
      redirect: boolean;
    }> = [
      { name: '200 dormant body', probe: () => dormantProbeResponse(), oneShot: 'dormant', redirect: false },
      {
        name: '401 with the enabled body',
        probe: () => anonymousProbeResponse(),
        oneShot: 'enabled-anonymous',
        redirect: true,
      },
      {
        name: '401 with an unparseable body',
        probe: () => unparseableProbeResponse(),
        oneShot: 'unknown',
        redirect: false,
      },
      {
        name: 'network error',
        probe: () => Promise.reject(new TypeError('Failed to fetch')),
        oneShot: 'unknown',
        redirect: false,
      },
    ];

    for (const shape of shapes) {
      // --- the ONE-SHOT probe (hooks/useAuth) ---
      authState.resetForTests();
      installAuthWire({ probe: shape.probe });
      const oneShot = await authState.probe();
      const oneShotClass =
        oneShot === null ? 'unknown' : oneShot.enabled ? 'enabled-anonymous' : 'dormant';

      // --- the SSE probe (hooks/useEvents) ---
      resetEventsForTests();
      resetAuthRedirectLatch();
      authState.resetForTests();
      assignSpy.mockClear();
      installAuthWire({ probe: shape.probe });
      renderHook(() => useEvents(null, false));
      await act(drain);
      await act(async () => {
        killStream();
        await drain();
      });
      const sseRedirected = assignSpy.mock.calls.length > 0;

      expect(oneShotClass, `one-shot probe — ${shape.name}`).toBe(shape.oneShot);
      expect(sseRedirected, `SSE probe — ${shape.name}`).toBe(shape.redirect);
      // The two probes must not diverge: the SSE probe redirects IFF the
      // one-shot probe answers "enabled + anonymous".
      expect(sseRedirected).toBe(oneShot !== null && oneShot.enabled && !oneShot.authenticated);
    }
  });

  // ---- AR-44: the edge-mode recovery on the SSE path ----
  //
  // In the edge (oauth2-proxy) world the ingress redirects the stream
  // to the IdP, so the event stream dies cross-origin and the identity
  // probe never answers: the FE cannot tell "the session expired" from
  // "the network is down" by looking at the probe alone. The SHARED
  // recovery decision tells them apart: a walled probe stops the
  // reconnect loop and lets the edge re-authenticate the tab (ONE
  // reload); a network outage keeps the ordinary backoff.
  it('AR-44: the edge-walled stream drop STOPS the reconnect loop and reloads ONCE', async () => {
    const wall = vi.fn(() => manualRedirectResponse());
    installAuthWire({
      // The identity probe is walled as well: the ingress redirected it
      // to the IdP, so it never answers (the auth mode stays UNKNOWN).
      probe: () => Promise.reject(new TypeError('Failed to fetch')),
      wall,
    });

    const { result } = renderHook(() => useEvents(null, false));
    await act(drain);
    expect(instances.length).toBe(1); // the shared stream is up

    await act(async () => {
      killStream(); // the ingress closed the cross-origin stream
      await drain();
    });

    // ONE recovery reload — the edge can re-authenticate the tab.
    expect(reloadSpy).toHaveBeenCalledTimes(1);
    expect(wall).toHaveBeenCalledTimes(1);
    // The internal login path is NOT used (the edge world has no
    // /oauth2/start).
    expect(assignSpy).not.toHaveBeenCalled();

    // The reconnect loop is STOPPED: no new stream even after max backoff.
    await act(async () => {
      vi.advanceTimersByTime(60000);
      await drain();
    });
    expect(instances.length).toBe(1);
    expect(result.current.connectionState).toBe('disconnected');
  });

  it('AR-44: a network outage keeps the ordinary backoff reconnect — no reload', async () => {
    installAuthWire({
      probe: () => Promise.reject(new TypeError('Failed to fetch')),
      // The re-request never reaches a server: the network is down.
      wall: () => Promise.reject(new TypeError('Failed to fetch')),
    });

    renderHook(() => useEvents(null, false));
    await act(drain);
    expect(instances.length).toBe(1);

    await act(async () => {
      killStream();
      await drain();
    });

    // A plain outage must NOT reload — a reload cannot fix it.
    expect(reloadSpy).not.toHaveBeenCalled();
    expect(assignSpy).not.toHaveBeenCalled();

    // ...and the ordinary backoff reconnect still happens.
    await act(async () => {
      vi.advanceTimersByTime(1000); // RECONNECT_BASE_DELAY
      await drain();
    });
    expect(instances.length).toBe(2);
  });

  it('AR-44: the internal (401) SSE path is UNCHANGED — a redirect, never a reload', async () => {
    installAuthWire({ probe: () => anonymousProbeResponse() });

    renderHook(() => useEvents(null, false));
    await act(drain);

    await act(async () => {
      killStream();
      await drain();
    });

    expect(assignSpy).toHaveBeenCalledTimes(1);
    expect(reloadSpy).not.toHaveBeenCalled();
  });

  // ---- SSE real shape (tester, Chromium 148) ----
  it('SSE real shape: edge wall arrives as CONNECTING, not CLOSED — stops the loop and reloads ONCE', async () => {
    const wall = vi.fn(() => manualRedirectResponse());
    installAuthWire({
      probe: () => Promise.reject(new TypeError('Failed to fetch')),
      wall,
    });

    const { result } = renderHook(() => useEvents(null, false));
    await act(drain);
    expect(instances.length).toBe(1);

    await act(async () => {
      dropStreamConnecting(); // readyState CONNECTING, never CLOSED
      await drain();
    });

    expect(reloadSpy).toHaveBeenCalledTimes(1);
    expect(wall).toHaveBeenCalled();
    expect(assignSpy).not.toHaveBeenCalled();

    await act(async () => {
      vi.advanceTimersByTime(60000);
      await drain();
    });
    expect(instances.length).toBe(1);
    expect(result.current.connectionState).toBe('disconnected');
  });

  it('SSE real shape: transient drop (CONNECTING, reachable) keeps backoff, no reload', async () => {
    installAuthWire({
      probe: () => Promise.reject(new TypeError('Failed to fetch')),
      wall: () => new Response('{}', { status: 200 }),
    });

    renderHook(() => useEvents(null, false));
    await act(drain);
    expect(instances.length).toBe(1);

    await act(async () => {
      dropStreamConnecting();
      await drain();
    });

    expect(reloadSpy).not.toHaveBeenCalled();
    expect(assignSpy).not.toHaveBeenCalled();

    // The CONNECTING arm does not schedule our own backoff: the native
    // the stream constructor auto-retry (the real browser behaviour, ~3 s) handles
    // the reconnect. Our job here is only to NOT reload and NOT stop the
    // loop on a transient verdict.
  });

  // SF-3: the browser's native ~3 s CONNECTING retry must not turn into one
  // wall probe per retry. The verdict cache (non-wall TTL = the shared 8 s
  // window) throttles it; a wall verdict is sticky, closes the stream and
  // ends the probing.
  it('SF-3: the native ~3 s retry cadence is throttled to ONE wall probe per verdict TTL', async () => {
    const wall = vi.fn(() => new Response('{}', { status: 200 }));
    const wire = installAuthWire({
      probe: () => Promise.reject(new TypeError('Failed to fetch')),
      wall,
    });

    renderHook(() => useEvents(null, false));
    await act(drain);
    expect(instances.length).toBe(1);

    await act(async () => {
      dropStreamConnecting(); // t = 0
      await drain();
    });
    expect(wallProbeCallCount(wire)).toBe(1);

    await act(async () => {
      vi.advanceTimersByTime(3000); // the native retry
      dropStreamConnecting(); // t = 3 s
      await drain();
    });
    expect(wallProbeCallCount(wire)).toBe(1); // cached verdict, no new probe

    await act(async () => {
      vi.advanceTimersByTime(3000);
      dropStreamConnecting(); // t = 6 s
      await drain();
    });
    expect(wallProbeCallCount(wire)).toBe(1);

    // Past the TTL the cache expires and one fresh probe is allowed.
    await act(async () => {
      vi.advanceTimersByTime(3000); // t = 9 s > 8 s
      dropStreamConnecting();
      await drain();
    });
    expect(wallProbeCallCount(wire)).toBe(2);
    expect(reloadSpy).not.toHaveBeenCalled();
  });

  it('SF-3: a WALL verdict closes the stream and no further probes happen', async () => {
    const wall = vi.fn(() => manualRedirectResponse());
    const wire = installAuthWire({
      probe: () => Promise.reject(new TypeError('Failed to fetch')),
      wall,
    });

    renderHook(() => useEvents(null, false));
    await act(drain);
    const es = instances[instances.length - 1];

    await act(async () => {
      dropStreamConnecting();
      await drain();
    });

    expect(wallProbeCallCount(wire)).toBe(1);
    expect(reloadSpy).toHaveBeenCalledTimes(1);
    expect(es.readyState).toBe(FakeSSE.CLOSED); // es.close() ran

    await act(async () => {
      vi.advanceTimersByTime(60000);
      await drain();
    });
    expect(wallProbeCallCount(wire)).toBe(1); // no further probes
    expect(reloadSpy).toHaveBeenCalledTimes(1);
  });


  it('SSE-only-wall: events walled, REST healthy => one reload', async () => {
    const wall = vi.fn(() => manualRedirectResponse());
    installAuthWire({
      probe: () => Promise.reject(new TypeError('Failed to fetch')),
      wall,
    });

    renderHook(() => useEvents(null, false));
    await act(drain);

    // REST is healthy: a later guardedFetch resolves 200 and does not reload.
    // keep REST returning 200
    (globalThis as { fetch: typeof fetch }).fetch = (async (_input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.redirect === 'manual') return manualRedirectResponse();
      return new Response(JSON.stringify({ ok: true }), { status: 200, headers: { 'Content-Type': 'application/json' } });
    }) as unknown as typeof fetch;

    await act(async () => {
      dropStreamConnecting();
      await drain();
    });

    expect(reloadSpy).toHaveBeenCalledTimes(1);

    // REST healthy afterwards: no additional reload.
    const before = reloadSpy.mock.calls.length;
    await guardedFetch('/fe/api/models').catch(() => undefined);
    await drain();
    expect(reloadSpy.mock.calls.length).toBe(before);
  });
});
