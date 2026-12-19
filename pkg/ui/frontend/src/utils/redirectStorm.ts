// S10 — the redirect-storm breaker (internal-oauth2 phase 1, review item
// S10 from the APPROVED-WITH-NOTES code review; S1 in fix cycle 1).
//
// A pathological 401 -> /oauth2/start -> callback -> SPA -> 401 cycle
// (an IdP that instantly rejects, or an operator-side misconfiguration)
// can bounce across page loads forever: the in-module redirect latch
// (AR-42) is per-page-load BY DESIGN, so every fresh load re-arms it.
// This breaker adds a bounded, PER-TAB record of navigation hops in
// sessionStorage that survives page loads within the tab: every
// auth-navigation initiation (the internal login redirect AND the AR-44
// edge recovery reload) records a hop, and once hops fill up inside the
// window further navigations are PAUSED until the oldest hop ages out
// (a RATE LIMITER, not a stop: at most REDIRECT_STORM_THRESHOLD
// navigations per window per tab), with a visible, dismissible error
// banner surfaced meanwhile (a plain message the operator can read; no
// new dependency, no component library — the Toast idiom is a Preact
// component wired through SettingsPage, which
// non-component code like the redirect choke point cannot reach, so this
// is a minimal inline element).
//
// SLIDING WINDOW (S1 — fix cycle 1). The breaker used to be a STICKY
// counter: 3 hops ever, then tripped until a healthy boot cleared it.
// That was wrong in BOTH directions:
//   * a legitimate ~24 h recovery on the edge+dormant primary burnt one
//     PERMANENT hop each time, so after three days a long-lived tab was
//     stuck behind the loop banner while nothing was looping;
//   * clearing the counter on every authenticated boot re-armed the
//     internal cross-load loop (a persistent TypeError -> reload cycle
//     whose boot probe always answers authenticated:true was unbounded).
// The record is therefore a list of HOP TIMESTAMPS: only hops inside
// REDIRECT_STORM_WINDOW_MS count. A recovery spaced beyond the window
// never accumulates; any genuine loop (reloads/redirects seconds apart)
// trips at REDIRECT_STORM_THRESHOLD hops. Nothing clears on a healthy
// boot — the WINDOW is what restores the budget.
//
// Storage rules:
//   - sessionStorage (NOT localStorage): per-tab, dies with the tab;
//     the stored value is a bare JSON ARRAY OF EPOCH MILLISECONDS —
//     never a principal field, never auth material.
//   - Dormant mode never arms it: a hop is recorded only inside the
//     navigation bookkeeping (utils/apiFetch.beginAuthNavigation), and
//     dormant mode only navigates when the edge-wall probe gave a
//     POSITIVE 'wall' verdict — never merely because a request failed.
//   - The breaker does not weaken the existing protections: the AR-42
//     8000 ms cooldown + re-arm, the probe exemption, the AR-43
//     one-shot reload, and the D13/AR-15 SSE loop break all stay.
//
// Storage failures (privacy mode, a disabled storage partition, a
// quota-exceeded write) must never leave the breaker UNBOUNDED. Since a
// broken store cannot remember hops across loads, the bound comes from
// Navigation Timing instead: when storage is unusable and THIS page load
// is itself a reload, no further recovery navigation is allowed. A real
// session expiry is recovered by the first reload; a loop dies there
// (S1 storage-disabled bound).
//
// NOTE: this module deliberately avoids raw channel spellings — the
// AR-60 census must stay clean outside the guarded modules.

/** The hop threshold: after 3 hops inside the window the next attempt is suppressed. */
export const REDIRECT_STORM_THRESHOLD = 3;

/**
 * The sliding window: only hops younger than this count towards the
 * threshold. Two minutes is far longer than a real redirect/reload cycle
 * (seconds) and far shorter than a legitimate session recovery (hours).
 */
export const REDIRECT_STORM_WINDOW_MS = 120_000;

/**
 * The ONE shared 8 s window of the auth-navigation machinery (M9): the
 * AR-42 per-page-load latch cooldown (utils/apiFetch) and the non-wall
 * verdict TTL of the edge-wall probe (utils/edgeWall) are the SAME
 * window by design — one home, two readers.
 */
export const AUTH_NAVIGATION_COOLDOWN_MS = 8000;

/** The canonical storage key: a JSON array of hop timestamps. */
export const REDIRECT_STORM_STORAGE_KEY = 'oauth2-redirect-hops';

// The pre-S1 (sticky counter) keys. A tab that was open across the
// deploy still carries one of them; their bare-number value is migrated
// into a single timestamp so an in-flight loop is not lost.
const LEGACY_HOP_COUNT_KEYS: readonly string[] = [
  'oauth2_redirect_hops',
  'redirect-hop-count',
  'redirectHopCount',
  'redirectHops',
  'redirect-hops',
  'auth-redirect-hops',
  'login-redirect-hops',
];

/** sessionStorage can throw (privacy mode / disabled storage) — degrade to a no-op breaker. */
function store(): Storage | null {
  try {
    if (typeof sessionStorage === 'undefined') return null;
    return sessionStorage;
  } catch {
    return null;
  }
}

/**
 * Can this tab actually WRITE to storage? A privacy-mode tab typically
 * answers reads but throws on every write, so a read-only probe would
 * lie. Memoised for the page load: the capability does not change
 * mid-load, and the probe itself must not cost a write per hop.
 */
let storageUsableMemo: boolean | null = null;
export function storageUsable(): boolean {
  if (storageUsableMemo !== null) return storageUsableMemo;
  const s = store();
  if (s === null) {
    storageUsableMemo = false;
    return false;
  }
  try {
    const probeKey = '__redirect_storm_probe__';
    s.setItem(probeKey, '1');
    s.removeItem(probeKey);
    storageUsableMemo = true;
  } catch {
    storageUsableMemo = false;
  }
  return storageUsableMemo;
}

/** A single storage READ can throw (privacy mode / disabled storage) — degrade. */
function safeGetItem(s: Storage, key: string): string | null {
  try {
    return s.getItem(key);
  } catch {
    // Treated as "absent" — the breaker degrades to a no-op.
    return null;
  }
}

/** A single storage WRITE can throw (privacy mode / quota) — degrade. */
function safeSetItem(s: Storage, key: string, value: string): void {
  try {
    s.setItem(key, value);
  } catch {
    // The breaker degrades to a no-op: the record stops advancing and
    // the login path never throws.
  }
}

/** A single storage REMOVE can throw (privacy mode / disabled storage) — degrade. */
function safeRemoveItem(s: Storage, key: string): void {
  try {
    s.removeItem(key);
  } catch {
    // Degrades to a no-op: the record may stay stale, the path never throws.
  }
}

/** Parse the stored JSON timestamp array; anything malformed reads as empty. */
function parseTimestamps(raw: string | null): number[] {
  if (raw === null) return [];
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed.filter((n): n is number => typeof n === 'number' && Number.isFinite(n));
  } catch {
    return [];
  }
}

/**
 * The hop timestamps recorded in this tab. A legacy (pre-S1) sticky
 * counter is migrated to ONE timestamp at read time — the hop it
 * counted already happened, and one entry cannot trip the threshold
 * alone.
 */
function readHopTimestamps(): number[] {
  const s = store();
  if (s === null) return [];
  const timestamps = parseTimestamps(safeGetItem(s, REDIRECT_STORM_STORAGE_KEY));
  if (timestamps.length > 0) return timestamps;
  for (const key of LEGACY_HOP_COUNT_KEYS) {
    const raw = safeGetItem(s, key);
    if (raw === null) continue;
    const n = Number.parseInt(raw, 10);
    if (!Number.isNaN(n) && n > 0) return [Date.now()];
  }
  return [];
}

function writeHopTimestamps(timestamps: number[]): void {
  const s = store();
  if (s === null) return;
  safeSetItem(s, REDIRECT_STORM_STORAGE_KEY, JSON.stringify(timestamps));
  // The canonical record supersedes the legacy numeric keys.
  for (const key of LEGACY_HOP_COUNT_KEYS) safeRemoveItem(s, key);
}

/** Drop the hops that fell out of the sliding window. */
function withinWindow(timestamps: number[], now: number): number[] {
  return timestamps.filter((t) => now - t < REDIRECT_STORM_WINDOW_MS && t <= now);
}

/** Hops recorded inside the current window (0 when storage is unavailable). */
export function getRedirectHopCount(): number {
  return withinWindow(readHopTimestamps(), Date.now()).length;
}

/**
 * True once the tab has burned the threshold hops INSIDE the window.
 * While tripped, auth navigations are PAUSED — a rate limiter, not a
 * permanent stop: at most REDIRECT_STORM_THRESHOLD per window. The trip
 * is not sticky: once the oldest counted hop ages out of the window the
 * breaker re-arms on its own (that is the S1 fix — a legitimate recovery
 * days apart must never accumulate).
 */
export function isRedirectStormTripped(): boolean {
  return getRedirectHopCount() >= REDIRECT_STORM_THRESHOLD;
}

/** Record one initiated auth navigation; returns the hops now in the window. */
export function incrementRedirectHopCount(): number {
  const now = Date.now();
  const timestamps = withinWindow(readHopTimestamps(), now);
  timestamps.push(now);
  writeHopTimestamps(timestamps);
  return timestamps.length;
}

/** Clear the record + the banner (test hooks, and an explicit operator reset). */
export function resetRedirectStormBreaker(): void {
  const s = store();
  if (s !== null) {
    safeRemoveItem(s, REDIRECT_STORM_STORAGE_KEY);
    for (const key of LEGACY_HOP_COUNT_KEYS) safeRemoveItem(s, key);
  }
  // The capability memo is load-scoped — a reset must re-probe it.
  storageUsableMemo = null;
  removeRedirectStormError();
}

/**
 * Is THIS page load itself a reload? The one cross-load fact available
 * without storage. Read defensively: older browsers expose the
 * deprecated `performance.navigation`, newer ones the Navigation Timing
 * entry; a test environment may expose neither (answer: not a reload).
 */
function loadIsReload(): boolean {
  try {
    if (typeof performance === 'undefined') return false;
    const entries = performance.getEntriesByType?.('navigation') as
      | PerformanceNavigationTiming[]
      | undefined;
    if (entries && entries.length > 0) return entries[0].type === 'reload';
    const legacy = (performance as unknown as { navigation?: { type?: number } }).navigation;
    // 1 === TYPE_RELOAD in the deprecated Navigation Timing API.
    return legacy?.type === 1;
  } catch {
    return false;
  }
}

/**
 * The breaker decision for ONE auth navigation (S1).
 *
 * Storage available: allow until REDIRECT_STORM_THRESHOLD hops are inside
 * the window; then PAUSE the cycle (no navigation) and surface the banner
 * (the window itself restores the budget later — nothing clears the
 * record on a healthy boot). A rate limiter, not a stop: the navigation
 * path re-opens as the oldest hop ages out.
 *
 * Storage unavailable: the Navigation Timing bound — if this load is
 * itself a reload, refuse (a real expiry was already recovered by that
 * one reload; anything more is a loop). A non-reload load is allowed one
 * navigation, which is exactly the "at most one recovery reload" bound.
 */
export function authNavigationAllowed(): boolean {
  if (storageUsable()) {
    if (isRedirectStormTripped()) {
      showRedirectStormError('loop');
      return false;
    }
    return true;
  }
  if (loadIsReload()) {
    showRedirectStormError('storage');
    return false;
  }
  return true;
}

const ERROR_ELEMENT_ID = 'redirect-storm-breaker-error';

/**
 * Surface the visible, dismissible error state. Idempotent: one banner
 * per tab at a time. The Dismiss button removes the banner (the breaker
 * itself stays tripped until the window expires).
 *
 * `reason` distinguishes the window trip (a real loop) from the
 * storage-disabled bound (no record survives the load), so the operator
 * is not told "loop" when storage is simply unavailable.
 */
export function showRedirectStormError(reason: 'loop' | 'storage' = 'loop'): void {
  if (typeof document === 'undefined') return;
  if (document.getElementById(ERROR_ELEMENT_ID) !== null) return;
  const host = document.createElement('div');
  host.id = ERROR_ELEMENT_ID;
  host.setAttribute('role', 'alert');
  host.setAttribute('data-testid', 'redirect-storm-breaker');
  host.setAttribute('data-reason', reason);
  host.style.cssText =
    'position:fixed;top:0;left:0;right:0;z-index:9999;display:flex;' +
    'align-items:center;justify-content:space-between;gap:12px;' +
    'padding:12px 16px;background:#7f1d1d;color:#fff;' +
    'font-family:system-ui,sans-serif;font-size:14px;line-height:1.4;';
  const msg = document.createElement('p');
  msg.style.cssText = 'margin:0;';
  msg.setAttribute('data-testid', 'redirect-storm-breaker-message');
  msg.textContent =
    reason === 'loop'
      ? 'Login redirect loop detected: automatic sign-in retries are paused — ' +
        `${REDIRECT_STORM_THRESHOLD} per 2 minutes to protect this tab. ` +
        'Check the OAuth2 / identity-provider configuration, then dismiss this message.'
      : 'Login recovery paused: this tab keeps reloading and browser storage is unavailable, ' +
        'so automatic retries are limited to one per page load. ' +
        'Sign in again in this tab (a normal navigation, not a reload) to continue.';
  const btn = document.createElement('button');
  btn.type = 'button';
  btn.textContent = 'Dismiss';
  btn.setAttribute('aria-label', 'Dismiss notification');
  btn.style.cssText =
    'flex-shrink:0;padding:6px 12px;border:1px solid #fff;border-radius:4px;' +
    'background:transparent;color:#fff;cursor:pointer;font-size:13px;';
  btn.addEventListener('click', () => {
    host.remove();
  });
  host.append(msg, btn);
  (document.body ?? document.documentElement).appendChild(host);
}

function removeRedirectStormError(): void {
  if (typeof document === 'undefined') return;
  document.getElementById(ERROR_ELEMENT_ID)?.remove();
}

/** Test/inspection hook — is the breaker banner currently on screen? */
export function redirectStormErrorVisible(): boolean {
  if (typeof document === 'undefined') return false;
  return document.getElementById(ERROR_ELEMENT_ID) !== null;
}
