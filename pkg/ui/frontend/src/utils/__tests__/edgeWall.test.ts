// edgeWall — the edge (oauth2-proxy) auth-wall discriminator (M5).
//
// Pins the guarded production module's contract:
//   - a 'wall' verdict is sticky for the page load (no re-probe);
//   - a non-wall verdict expires after NON_WALL_VERDICT_TTL_MS (re-probe);
//   - concurrent calls share ONE probe (single-flight);
//   - a rejected probe resolves to 'offline'.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { detectEdgeAuthWall, resetEdgeWallDetector, NON_WALL_VERDICT_TTL_MS } from '../edgeWall';
import { manualRedirectResponse } from './authProbeMocks';

const realFetch = globalThis.fetch;

describe('edgeWall — the edge auth-wall discriminator', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    resetEdgeWallDetector();
  });
  afterEach(() => {
    vi.restoreAllMocks();
    vi.useRealTimers();
    (globalThis as { fetch: typeof fetch }).fetch = realFetch;
    resetEdgeWallDetector();
  });

  it('a cached wall verdict returns without probing', async () => {
    const wire = vi.fn(async () => manualRedirectResponse());
    (globalThis as { fetch: typeof fetch }).fetch = wire as unknown as typeof fetch;

    const first = await detectEdgeAuthWall('/fe/api/models');
    expect(first).toBe('wall');
    expect(wire).toHaveBeenCalledTimes(1);

    // Second call: cached, no probe.
    const second = await detectEdgeAuthWall('/fe/api/models');
    expect(second).toBe('wall');
    expect(wire).toHaveBeenCalledTimes(1);
  });

  it('an expired non-wall verdict re-probes', async () => {
    const wire = vi.fn(async () => new Response('{}', { status: 200 }));
    (globalThis as { fetch: typeof fetch }).fetch = wire as unknown as typeof fetch;

    const first = await detectEdgeAuthWall('/fe/api/models');
    expect(first).toBe('reachable');
    expect(wire).toHaveBeenCalledTimes(1);

    // Within TTL: cached, no probe.
    await detectEdgeAuthWall('/fe/api/models');
    expect(wire).toHaveBeenCalledTimes(1);

    // Past TTL: re-probe.
    await vi.advanceTimersByTimeAsync(NON_WALL_VERDICT_TTL_MS + 1);
    await detectEdgeAuthWall('/fe/api/models');
    expect(wire).toHaveBeenCalledTimes(2);
  });

  it('concurrent calls share one probe', async () => {
    let resolveProbe: (r: Response) => void = () => {};
    const probePromise = new Promise<Response>((res) => {
      resolveProbe = res;
    });
    const wire = vi.fn(() => probePromise);
    (globalThis as { fetch: typeof fetch }).fetch = wire as unknown as typeof fetch;

    const a = detectEdgeAuthWall('/fe/api/models');
    const b = detectEdgeAuthWall('/fe/api/models');
    expect(wire).toHaveBeenCalledTimes(1);

    resolveProbe(new Response('{}', { status: 200 }));
    const [ra, rb] = await Promise.all([a, b]);
    expect(ra).toBe('reachable');
    expect(rb).toBe('reachable');
  });

  it('a rejected probe resolves to offline', async () => {
    const wire = vi.fn(async () => {
      throw new TypeError('Failed to fetch');
    });
    (globalThis as { fetch: typeof fetch }).fetch = wire as unknown as typeof fetch;

    const verdict = await detectEdgeAuthWall('/fe/api/models');
    expect(verdict).toBe('offline');
  });

  it('navigator.onLine === false short-circuits (no request)', async () => {
    const wire = vi.fn(async () => manualRedirectResponse());
    (globalThis as { fetch: typeof fetch }).fetch = wire as unknown as typeof fetch;
    Object.defineProperty(window.navigator, 'onLine', { configurable: true, get: () => false });
    try {
      const verdict = await detectEdgeAuthWall('/fe/api/models');
      expect(verdict).toBe('offline');
      expect(wire).not.toHaveBeenCalled();
    } finally {
      delete (window.navigator as unknown as Record<string, unknown>).onLine;
    }
  });
});
