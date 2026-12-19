import { useState, useEffect, useCallback, useRef, useMemo } from 'preact/hooks';
import type { Event, EventType } from '../types';
import { redirectToLogin, requestEdgeRecovery } from '../utils/apiFetch';
import type { EdgeRecoveryVerdict } from '../utils/apiFetch';
// AR-15: the bounded auth probe inside the onerror arm uses the SAME
// budget as the one-shot probe — ONE shared constant (utils/authProbe),
// so the two probes cannot drift apart (tidier item #6).
import { AUTH_ME_PATH, AUTH_PROBE_TIMEOUT_MS, parseAuthProbeResponse } from '../utils/authProbe';

// Configuration constants
const MAX_EVENTS_PER_REQUEST = 500;
const MAX_REQUESTS_IN_MAP = 100;
const RECONNECT_BASE_DELAY = 1000; // 1 second
const RECONNECT_MAX_DELAY = 30000; // 30 seconds

// The event-stream path — also the URL the edge-wall probe re-requests
// when the stream dies (AR-44): it is a /fe/api/* path like every other
// SPA request, so the ingress answers it exactly the same way.
const SSE_PATH = '/fe/api/events';

// Connection state type
export type ConnectionState = 'connecting' | 'connected' | 'disconnected';

// Shared EventSource management to avoid redundant connections
let sharedEventSource: EventSource | null = null;
const subscribers = new Set<(data: Event) => void>();
const stateListeners = new Set<(state: ConnectionState) => void>();
let reconnectAttempts = 0;
let reconnectTimeout: ReturnType<typeof setTimeout> | null = null;
let isConnecting = false;
// D13/AR-15: set when the auth probe proves the session expired — stops
// the reconnect loop so a dead session never retries every 30 s forever,
// and a late subscriber cannot re-enter createEventSource. A full page
// reload (the redirect) recreates the module state.
let authExpired = false;

function notifyStateListeners(state: ConnectionState) {
  stateListeners.forEach((listener) => listener(state));
}

/**
 * D13/AR-15: EventSource exposes no HTTP status — a 401 from the gate
 * looks exactly like a network drop. On CLOSED, probe the auth state
 * ONCE, BOUNDED (AbortController + 3 s): enabled+anonymous means the
 * session expired -> stop the reconnect loop and send the browser to
 * the login flow through the SHARED one-shot latch. Anything else
 * (network error, timeout, non-200 probe) keeps the existing backoff.
 *
 * The body interpretation is the ONE shared helper (utils/authProbe) —
 * the same one the one-shot probe uses, so the two probes cannot drift
 * apart (tidier item #6).
 */
function probeAuth(signal: AbortSignal): Promise<{ enabled: boolean; authenticated: boolean }> {
  // Deliberately NOT guardedFetch — the probe must not recurse into the
  // guard, and a probe failure must reach scheduleReconnect, never a
  // redirect.
  return fetch(AUTH_ME_PATH, { signal }).then(async (res) => {
    const outcome = await parseAuthProbeResponse(res);
    if (outcome.kind !== 'answer') {
      // A 401 without a boolean `enabled` (e.g. an EXTERNAL ingress
      // 401), an unparseable body, or any status that is neither 200
      // nor 401 — none of them confirm an expired session: THROW so the
      // catch arm runs the existing backoff reconnect (AR-15).
      throw new Error(`auth probe HTTP ${res.status}`);
    }
    return { enabled: outcome.body.enabled, authenticated: outcome.body.authenticated };
  });
}

/** D13/AR-15: clear the pending reconnect and stop the loop for this page load. */
function stopReconnectLoop(source?: EventSource | null): void {
  if (reconnectTimeout) {
    clearTimeout(reconnectTimeout);
    reconnectTimeout = null;
  }
  authExpired = true;
  // Close the live stream so the native auto-retry cannot keep hammering
  // a walled endpoint (the edge real shape retries every ~3 s).
  if (source && sharedEventSource === source) {
    try {
      source.close();
    } catch {
      // Closing is best-effort.
    }
    sharedEventSource = null;
  }
}

/**
 * The EXISTING exponential backoff reconnect path (unchanged constants).
 *
 * `quiet` downgrades the reconnect notice to console.debug. It is used
 * by the AUTH-PROBE path only (tidier item #39): a probe that failed or
 * timed out is diagnostic chatter, not an error — warning about it on
 * every reconnect buries the real errors. The ordinary reconnect (the
 * stream dropped while the session is alive) keeps its warning.
 */
function scheduleReconnect(options?: { quiet?: boolean }): void {
  const delay = Math.min(
    RECONNECT_BASE_DELAY * Math.pow(2, reconnectAttempts),
    RECONNECT_MAX_DELAY
  );
  reconnectAttempts++;

  const notice = `SSE connection closed, reconnecting in ${delay}ms (attempt ${reconnectAttempts})...`;
  if (options?.quiet === true) {
    console.debug(notice);
  } else {
    console.warn(notice);
  }

  // Clear any existing reconnect timeout
  if (reconnectTimeout) {
    clearTimeout(reconnectTimeout);
  }

  reconnectTimeout = setTimeout(() => {
    // Only reconnect if there are still subscribers (and the session
    // was not proven expired by the auth probe).
    if (subscribers.size > 0 && !authExpired) {
      createEventSource();
    }
  }, delay);
}

/**
 * A recovery verdict that means the stream will NOT come back without a
 * re-authentication: stop the reconnect loop (and let the reload, if any,
 * happen). A 'wall' verdict is terminal whether or not the reload was
 * actually issued (the storm breaker may have suppressed it — S3).
 */
function isTerminalRecoveryVerdict(verdict: EdgeRecoveryVerdict): boolean {
  return verdict === 'wall' || verdict === 'reload-failed';
}

function createEventSource() {
  if (sharedEventSource) {
    sharedEventSource.close();
    sharedEventSource = null;
  }

  isConnecting = true;
  notifyStateListeners('connecting');

  const es = new EventSource(SSE_PATH);

  es.onopen = () => {
    reconnectAttempts = 0;
    isConnecting = false;
    notifyStateListeners('connected');
  };

  es.onmessage = (event) => {
    try {
      const data: Event = JSON.parse(event.data);
      subscribers.forEach((callback) => callback(data));
    } catch (e) {
      console.error('Failed to parse SSE event:', e);
    }
  };

  es.onerror = () => {
    isConnecting = false;

    // The INTERNAL path (probe resolves enabled+anonymous): the stream
    // died CLOSED, which is what a 401 from the internal gate looks like.
    // Kept unchanged: bounded probe -> loop break + redirect.
    if (es.readyState === EventSource.CLOSED) {
      notifyStateListeners('disconnected');

      const controller = new AbortController();
      const timer = setTimeout(() => controller.abort(), AUTH_PROBE_TIMEOUT_MS); // AR-15 bound
      probeAuth(controller.signal)
        .then((auth) => {
          clearTimeout(timer);
          if (auth.enabled && !auth.authenticated) {
            // Session expired behind the internal gate: stop the
            // reconnect loop and redirect through the SHARED one-shot
            // latch with guardedFetch (a separate latch would allow a
            // double navigation — AR-15).
            stopReconnectLoop(es);
            redirectToLogin();
            return;
          }
          scheduleReconnect(); // the EXISTING backoff path, unchanged
        })
        .catch(() => {
          // AR-15: a FAILED/TIMED-OUT probe must still reconnect.
          clearTimeout(timer);
          // AR-44: the probe could not confirm anything — the identity
          // probe is walled by the edge (the ingress redirected it to the
          // IdP, so it never answered) or the network is down. The
          // SHARED recovery decision tells the two apart: a walled probe
          // stops the reconnect loop and lets the edge re-authenticate
          // the tab (ONE reload, bounded by the storm breaker); a network
          // outage keeps the ordinary backoff.
          requestEdgeRecovery(SSE_PATH)
            .then((verdict) => {
              if (isTerminalRecoveryVerdict(verdict)) {
                // The stream will not come back without a
                // re-authentication: the reload is on its way (or the
                // storm breaker aborted the cycle and surfaced the
                // banner). Stop the loop — a reconnect would only spin.
                notifyStateListeners('disconnected');
                stopReconnectLoop(es);
                return;
              }
              // #39: the probe path is chatter, not an error — the
              // reconnect stays on the existing backoff, but WITHOUT the
              // warning.
              notifyStateListeners('connecting');
              scheduleReconnect({ quiet: true });
            })
            .catch(() => {
              // The recovery decision itself failed (it never rejects by
              // construction) — fall back to the ordinary backoff.
              notifyStateListeners('connecting');
              scheduleReconnect({ quiet: true });
            });
        });
      return;
    }

    // SSE REAL-SHAPE (tester, Chromium 148): a 302 to a cross-origin IdP
    // yields `error` with readyState === CONNECTING (native ~3 s retry),
    // NEVER CLOSED. The CLOSED-gated branch above is therefore dormant
    // for the edge wall, and an idle page with no REST calls would stay
    // silently stale forever. Run the throttled single-flight probe on
    // `error` REGARDLESS of readyState; the verdict cache throttles it
    // (wall sticky, non-wall 8 s TTL).
    requestEdgeRecovery(SSE_PATH)
      .then((verdict) => {
        if (isTerminalRecoveryVerdict(verdict)) {
          notifyStateListeners('disconnected');
          stopReconnectLoop(es);
          return;
        }
        notifyStateListeners('connecting');
      })
      .catch(() => {
        notifyStateListeners('connecting');
      });
  };

  sharedEventSource = es;
}

function getSharedEventSource() {
  // D13/AR-15: an auth-expired page never re-enters the connect path —
  // the browser is on its way to the login redirect.
  if (authExpired) {
    return sharedEventSource;
  }
  if (!sharedEventSource && !isConnecting) {
    createEventSource();
  }
  return sharedEventSource;
}

/** Test hook — resets the shared connection state between suites. */
export function resetEventsForTests(): void {
  if (reconnectTimeout) {
    clearTimeout(reconnectTimeout);
    reconnectTimeout = null;
  }
  if (sharedEventSource) {
    sharedEventSource.close();
    sharedEventSource = null;
  }
  subscribers.clear();
  stateListeners.clear();
  reconnectAttempts = 0;
  isConnecting = false;
  authExpired = false;
}

function subscribe(callback: (data: Event) => void, onStateChange?: (state: ConnectionState) => void) {
  subscribers.add(callback);
  if (onStateChange) {
    stateListeners.add(onStateChange);
    // Notify current state immediately
    if (sharedEventSource?.readyState === EventSource.OPEN) {
      onStateChange('connected');
    } else if (isConnecting) {
      onStateChange('connecting');
    } else {
      onStateChange('disconnected');
    }
  }
  getSharedEventSource();
  
  return () => {
    subscribers.delete(callback);
    if (onStateChange) {
      stateListeners.delete(onStateChange);
    }
    
    // Only close if no more subscribers and no pending reconnects
    if (subscribers.size === 0 && sharedEventSource) {
      // Cancel any pending reconnection
      if (reconnectTimeout) {
        clearTimeout(reconnectTimeout);
        reconnectTimeout = null;
      }
      reconnectAttempts = 0;
      sharedEventSource.close();
      sharedEventSource = null;
      isConnecting = false;
    }
  };
}

export function useEvents(selectedRequestId: string | null, autoScroll: boolean) {
  const [eventsMap, setEventsMap] = useState<Record<string, Event[]>>({});
  const [connectionState, setConnectionState] = useState<ConnectionState>('connecting');
  const containerRef = useRef<HTMLDivElement | null>(null);
  
  // Track key count with ref to avoid Object.keys() on every event
  const keyCountRef = useRef(0);

  useEffect(() => {
    const handleEvent = (data: Event) => {
      // Most events use 'id', but loop detection events use 'request_id'
      const reqId = data.data?.id || data.data?.request_id;
      if (reqId) {
        setEventsMap((prev) => {
          const isNewKey = !(reqId in prev);
          
          const requestEvents = [...(prev[reqId] || []), data];
          
          // Limit events per request
          const trimmedEvents = requestEvents.length > MAX_EVENTS_PER_REQUEST
            ? requestEvents.slice(-MAX_EVENTS_PER_REQUEST)
            : requestEvents;
          
          const updated = {
            ...prev,
            [reqId]: trimmedEvents,
          };
          
          // Prune old request IDs if map grows too large
          // Only check when we add a new key to avoid Object.keys() on every event
          if (isNewKey) {
            keyCountRef.current++;
            if (keyCountRef.current > MAX_REQUESTS_IN_MAP) {
              // Delete oldest keys - O(k) where k is small
              const toRemove = keyCountRef.current - MAX_REQUESTS_IN_MAP;
              const keys = Object.keys(updated);
              for (let i = 0; i < toRemove; i++) {
                delete updated[keys[i]];
              }
              keyCountRef.current = MAX_REQUESTS_IN_MAP;
            }
          }
          
          return updated;
        });
      }
    };

    return subscribe(handleEvent, setConnectionState);
  }, []);

  // Derive displayedEvents with useMemo instead of state
  const displayedEvents = useMemo(() => {
    if (!selectedRequestId) return [];
    return eventsMap[selectedRequestId] || [];
  }, [selectedRequestId, eventsMap]);

  // Auto-scroll when new events arrive
  useEffect(() => {
    if (autoScroll && containerRef.current) {
      containerRef.current.scrollTop = containerRef.current.scrollHeight;
    }
  }, [displayedEvents, autoScroll]);

  const clearEvents = useCallback(() => {
    if (selectedRequestId) {
      setEventsMap((prev) => {
        const updated = {
          ...prev,
          [selectedRequestId]: [],
        };
        // Sync ref count with actual key count
        keyCountRef.current = Object.keys(updated).length;
        return updated;
      });
    }
  }, [selectedRequestId]);

  return {
    eventsMap,
    displayedEvents,
    containerRef,
    clearEvents,
    connectionState,
  };
}

// Hook to detect events that should trigger request list refresh.
//
// Strategy:
//   * 3 s trailing debounce so SSE bursts (continuous agent traffic
//     emits request_started/completed rapidly) coalesce into one
//     refetch. The previous 300 ms value matched the cadence of agent
//     traffic 1:1 → one refetch every few seconds → constant 96 MB
//     transfers. 3 s is the lower bound of the user task window so it
//     does not feel stale while cutting network load by ~10×.
//   * When an SSE payload carries enough data to update a list row
//     directly (`patchListEntry`), apply the patch immediately so the
//     user sees instant visual feedback, AND kick off the debounced
//     full-refetch so the row gets reconciled with backend ground
//     truth. The patch is purely a UI optimisation; the refresh is
//     the source of truth.
//   * Dead event names (retry_attempt, timeout_idle, loop_interrupted)
//     were removed: the backend never publishes them, so they were
//     unreachable noise that made the hook longer than necessary.
//
// Callers that don't need patch-by-id can omit `options`; behaviour
// degrades gracefully to plain debounced full-refetch.
export function useEventRefresh(
  onRefresh: () => void,
  options?: {
    patchListEntry?: <K extends keyof import('../types').RequestListItem>(
      id: string,
      partial: Pick<import('../types').RequestListItem, K>,
    ) => void;
    fetchAndPatchById?: (id: string) => Promise<void>;
  },
) {
  // Single debounce ref for all refetches
  const refreshDebounceRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  // Keep ref to latest callbacks to avoid stale closure and unnecessary re-subscriptions
  const onRefreshRef = useRef(onRefresh);
  onRefreshRef.current = onRefresh;
  const patchRef = useRef(options?.patchListEntry);
  patchRef.current = options?.patchListEntry;
  const fetchByIdRef = useRef(options?.fetchAndPatchById);
  fetchByIdRef.current = options?.fetchAndPatchById;

  useEffect(() => {
    // Event types that benefit from patch-by-id (status transitions on an
    // existing request). Other event types fall through to the full
    // refetch debounce below.
    const PATCH_TYPES = new Set<EventType>(['request_completed']);

    // Event types that trigger data refetch (full list refresh).
    // Anything else is intentionally ignored — the backend doesn't
    // publish retry_attempt / timeout_idle / loop_interrupted, so the
    // original list was dead code.
    const REFRESH_TYPES: EventType[] = [
      'request_started',
      'fallback_triggered',
      'all_models_failed',
      'auth_failed',
      'error_max_upstream_error_retries',
    ];

    const debouncedRefresh = () => {
      if (refreshDebounceRef.current) {
        clearTimeout(refreshDebounceRef.current);
      }
      refreshDebounceRef.current = setTimeout(() => {
        onRefreshRef.current();
      }, 3000);
    };

    const handleEvent = (data: Event) => {
      // Try to patch a single list entry first; this is the optimistic
      // UI fast-path for status transitions on an existing row. The
      // trailing debouncedRefresh() below provides the ground-truth
      // reconciliation.
      if (PATCH_TYPES.has(data.type) && patchRef.current) {
        const id = data.data?.id || data.data?.request_id;
        if (typeof id === 'string') {
          if (data.type === 'request_completed') {
            // request_completed carries enough info to flip the row to
            // 'completed' client-side. If the row is NOT in the list yet,
            // patchListEntry silently no-ops; the trailing refresh will
            // pick it up. fetchAndPatchById is only invoked on
            // request_started below — it fetches and inserts new rows.
            patchRef.current(id, { status: 'completed' });
            debouncedRefresh();
            return;
          }
        }
      }

      // request_started is the event where we may need to insert a
      // brand-new row. fetchAndPatchById is a no-op if the row already
      // exists, so duplicate events for known IDs are safe.
      if (data.type === 'request_started' && fetchByIdRef.current) {
        const id = data.data?.id || data.data?.request_id;
        if (typeof id === 'string') {
          fetchByIdRef.current(id);
          // Still debounce-refresh so we pick up rows we missed.
          debouncedRefresh();
          return;
        }
      }

      if (REFRESH_TYPES.includes(data.type)) {
        debouncedRefresh();
      }
    };

    const unsubscribe = subscribe(handleEvent);

    return () => {
      unsubscribe();
      if (refreshDebounceRef.current) {
        clearTimeout(refreshDebounceRef.current);
      }
    };
  }, []); // No deps - subscribe once, use refs for callbacks
}
