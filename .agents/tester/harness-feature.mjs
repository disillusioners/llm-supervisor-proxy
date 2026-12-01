// FEATURE-MODE browser harness for the request-export feature (llm-supervisor-proxy).
// Validates the export button on the request-detail view against the FIVE phase-2 assertions.
//
// Modes:
//   DEFAULT (self-contained): boots the proxy binary itself.
//     BIN=/tmp/fe-export-harness/llmproxy-feature PORT=14537 RUN_TAG=run1 node harness-feature.mjs
//   ATTACHED: point at an already-running instance (nothing is ever killed in this mode).
//     EXTERNAL_BASE_URL=http://127.0.0.1:<p> RUN_TAG=ext node harness-feature.mjs
//
// Proven recipe (phase-1.5): playwright-core@1.60.0 + cached chromium-1223 (zero install),
// NO dump-dom, NO networkidle (SPA is EventSource/SSE-driven — both hang). waitForSelector only.
//
// Expected outcomes:
//   against the DESCOPE build (HEAD 1ab2e02, byte-faithful no-redaction): (a)-(e) all PASS.
//   against the REDACTION build (7ce343c): (a) PASS, (b) FAIL (id8+startTime filename),
//     (c) FAIL (planted secret altered), (d) FAIL ([REDACTED] marker), (e) PASS.
//   The redact-build REDs are the harness NON-VACUITY proof.
import { chromium } from '/home/nea/ensemble-src/frontend/node_modules/playwright-core/index.mjs';
import { spawn } from 'node:child_process';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, readFileSync, writeFileSync, rmSync } from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';

const OUT_DIR = '/tmp/fe-export-harness';
const BIN = process.env.BIN || '/tmp/fe-export-harness/llmproxy-feature';
const PORT = parseInt(process.env.PORT || '14537', 10);
const RUN_TAG = process.env.RUN_TAG || 'run1';
const EXTERNAL_BASE_URL = process.env.EXTERNAL_BASE_URL || '';
const BASE_URL = EXTERNAL_BASE_URL || `http://127.0.0.1:${PORT}`;
const RESULT_FILE = path.join(OUT_DIR, `feature-harness-${RUN_TAG}.json`);
const DL_DIR = path.join(OUT_DIR, `downloads-${RUN_TAG}`);
mkdirSync(DL_DIR, { recursive: true });

// Hard self-timeout (dual-layer: outer `timeout` on the shell command + this inner guard).
const hardKill = setTimeout(() => {
  console.error('RESULT: TIMEOUT (180s harness self-timeout)');
  process.exit(124);
}, 180000);
hardKill.unref();

const RES = {
  runTag: RUN_TAG,
  bin: BIN,
  port: PORT,
  baseUrl: BASE_URL,
  mode: EXTERNAL_BASE_URL ? 'attached-external' : 'self-booted',
  startedAt: new Date().toISOString(),
  seed: {},
  locator: { tried: [] },
  download: {},
  assertions: {},
  pageRequestDelta: [],
  fatal: null,
};

const sha256 = (s) => crypto.createHash('sha256').update(s).digest('hex');
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// ---------- proxy lifecycle ----------
let child = null;
let homeDir = null;

async function waitReady(baseUrl, timeoutMs = 30000) {
  const t0 = Date.now();
  while (Date.now() - t0 < timeoutMs) {
    try {
      const r = await fetch(`${baseUrl}/fe/api/version`);
      if (r.ok) return true;
    } catch { /* not up yet */ }
    await sleep(300);
  }
  return false;
}

async function bootProxy() {
  homeDir = mkdtempSync(path.join(OUT_DIR, 'home-')); // quarantined HOME stays under our dir
  const env = { ...process.env, APPLY_ENV_OVERRIDES: '1', PORT: String(PORT), HOME: homeDir };
  delete env.DATABASE_URL; // hermetic: no PG line can leak in
  delete env.PORT_LEAK_SENTINEL;
  child = spawn(BIN, [], { env, stdio: ['ignore', 'pipe', 'pipe'] });
  const logChunks = [];
  child.stdout.on('data', (d) => logChunks.push(d));
  child.stderr.on('data', (d) => logChunks.push(d));
  child.logPath = path.join(OUT_DIR, `proxy-${RUN_TAG}.log`);
  const up = await waitReady(BASE_URL, 30000);
  writeFileSync(child.logPath, Buffer.concat(logChunks).toString() || '(empty)');
  if (!up) throw new Error(`proxy on ${BASE_URL} not ready after 30s (log: ${child.logPath})`);
}

// Fence-compliant shutdown: inspect the bound port FIRST, kill only OUR child, only if it holds OUR port.
function stopProxy() {
  if (!child || EXTERNAL_BASE_URL) return { killed: false, reason: EXTERNAL_BASE_URL ? 'external mode — never kill' : 'no child' };
  if (child.exitCode !== null) return { killed: false, reason: `already exited rc=${child.exitCode}` };
  let portPid = null;
  try {
    const ssOut = execFileSync('ss', ['-ltnp'], { encoding: 'utf8' });
    const line = ssOut.split('\n').find((l) => l.includes(`:${PORT} `));
    const m = line && line.match(/pid=(\d+)/);
    if (m) portPid = Number(m[1]);
  } catch { /* ss unavailable — fall through to cmdline identity check */ }
  let identity = null;
  try {
    identity = readFileSync(`/proc/${child.pid}/cmdline`, 'utf8').replace(/\0/g, ' ').trim();
  } catch { /* process gone */ }
  const portConfirmed = portPid === child.pid;
  const cmdlineConfirmed = !!identity && identity.includes(path.basename(BIN));
  if (!portConfirmed && !cmdlineConfirmed) {
    return { killed: false, reason: `REFUSED: port ${PORT} pid=${portPid} does not match child pid=${child.pid} and cmdline unverifiable` };
  }
  child.kill('SIGTERM');
  return { killed: true, portPid, childPid: child.pid, portConfirmed, cmdlineConfirmed, cmdline: identity };
}

// ---------- seeding ----------
const SECRET_PAYLOAD = [
  'hello-browser-feature-harness',
  'sk-featureharness-abcdef1234567890fedcba',                                    // sk- value shape
  'Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJmZWF0dXJlLWhhcm5lc3MifQ.T-JPy0sig', // Bearer JWT shape
  'api_key=FEH_plain_secret_42',                                                 // assignment shape
].join(' | ');
const SEED_MODEL = `no-such-model-${RUN_TAG}-${Date.now()}`;

async function seedRecord() {
  const r = await fetch(`${BASE_URL}/v1/chat/completions`, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ model: SEED_MODEL, messages: [{ role: 'user', content: SECRET_PAYLOAD }] }),
  });
  const bodyText = await r.text();
  RES.seed.httpStatus = r.status;
  RES.seed.model = SEED_MODEL;
  RES.seed.responseSnippet = bodyText.slice(0, 300);
  // Record is created BEFORE auth (handler_functions.go:142) — a 4xx still yields a failed record.
  const list = await (await fetch(`${BASE_URL}/fe/api/requests`)).json();
  const items = Array.isArray(list) ? list : (list.items || list.requests || []);
  const matches = items.filter((it) => JSON.stringify(it).includes(SEED_MODEL));
  let rec = null;
  if (matches.length === 1) { rec = matches[0]; RES.seed.matchStrategy = 'unique model match'; }
  else if (matches.length > 1) {
    matches.sort((a, b) => String(b.startTime || b.created_at || '').localeCompare(String(a.startTime || a.created_at || '')));
    rec = matches[0]; RES.seed.matchStrategy = `newest of ${matches.length} model matches`;
  } else if (items.length === 1) { rec = items[0]; RES.seed.matchStrategy = 'fallback: single list item'; }
  if (!rec || !rec.id) throw new Error(`seeded record not found in /fe/api/requests (list len ${items.length})`);
  RES.seed.id = rec.id;
  RES.seed.listItemKeys = Object.keys(rec);
  return rec.id;
}

// ---------- deep compare (order-insensitive keys, exact arrays/values) ----------
function deepDiff(a, b, p = '$', out = []) {
  if (a === b) return out;
  const ta = a === null || a === undefined ? 'nullish' : Array.isArray(a) ? 'array' : typeof a;
  const tb = b === null || b === undefined ? 'nullish' : Array.isArray(b) ? 'array' : typeof b;
  if (ta !== tb) { out.push({ path: p, downloaded: trunc(a), api: trunc(b), why: `type ${ta} vs ${tb}` }); return out; }
  if (ta === 'array') {
    if (a.length !== b.length) out.push({ path: p, why: `array length ${a.length} vs ${b.length}` });
    const n = Math.max(a.length, b.length);
    for (let i = 0; i < n; i++) deepDiff(a[i], b[i], `${p}[${i}]`, out);
    return out;
  }
  if (ta === 'object') {
    const ka = new Set(Object.keys(a)), kb = new Set(Object.keys(b));
    for (const k of ka) if (!kb.has(k)) out.push({ path: `${p}.${k}`, why: 'key only in downloaded file' });
    for (const k of kb) if (!ka.has(k)) out.push({ path: `${p}.${k}`, why: 'key only in API record' });
    for (const k of ka) if (kb.has(k)) deepDiff(a[k], b[k], `${p}.${k}`, out);
    return out;
  }
  out.push({ path: p, downloaded: trunc(a), api: trunc(b) });
  return out;
}
const trunc = (v) => { const s = typeof v === 'string' ? v : JSON.stringify(v); return s === undefined ? String(v) : s.slice(0, 160); };

// ---------- main ----------
let exitCode = 0;
let browser = null;
try {
  if (!EXTERNAL_BASE_URL) await bootProxy();
  else { RES.proxyLog = 'external mode — no boot, no kill'; if (!(await waitReady(BASE_URL, 10000))) throw new Error(`external ${BASE_URL} not ready`); }

  const recordId = await seedRecord();
  const detailApiRes = await fetch(`${BASE_URL}/fe/api/requests/${recordId}`);
  const apiRecord = await detailApiRes.json();
  const apiRaw = JSON.stringify(apiRecord);

  browser = await chromium.launch({ headless: true });
  const context = await browser.newContext({ viewport: { width: 1400, height: 900 }, acceptDownloads: true });
  const page = await context.newPage();

  // (e) instrument page requests BEFORE any navigation.
  const pageUrls = [];
  page.on('request', (r) => pageUrls.push(r.url()));

  await page.goto(`${BASE_URL}/ui/`, { waitUntil: 'domcontentloaded', timeout: 30000 });

  // Row (proven selector) — filter by our unique seed model.
  const ROW_SEL = 'div.flex-1.overflow-y-auto.min-h-0 > div.cursor-pointer';
  await page.locator(ROW_SEL).first().waitFor({ state: 'visible', timeout: 30000 });
  const row = page.locator(ROW_SEL).filter({ hasText: SEED_MODEL }).first();
  await row.waitFor({ state: 'visible', timeout: 10000 });
  await row.click();

  // Detail pane loaded <=> header buttons visible (pane root only exists after data loads).
  await page.locator('button[title="View cURL command"]').waitFor({ state: 'visible', timeout: 30000 });
  const detailRoot = page.locator('div[class*="flex-[3]"][class*="min-h-0"]').first();

  // ---- button locator: 3 strategies, tried in order, winner reported ----
  const strategies = [
    { name: 's1: div.flex.items-center.gap-1 button[title*="download" i]', loc: page.locator('div.flex.items-center.gap-1 button[title*="download" i]') },
    { name: 's2: detailRoot button[title*="download" i]', loc: detailRoot.locator('button[title*="download" i]') },
    { name: 's3: detail actions cluster third button (nth(2))', loc: detailRoot.locator('div.flex.items-center.gap-1').first().locator('button').nth(2) },
  ];
  let button = null, strategyHit = null;
  for (const s of strategies) {
    let n = -1;
    try { n = await s.loc.count(); } catch (e) { RES.locator.tried.push({ strategy: s.name, error: String(e) }); continue; }
    const entry = { strategy: s.name, matches: n };
    if (n === 1) { entry.hit = true; button = s.loc; strategyHit = s.name; }
    RES.locator.tried.push(entry);
    if (button) break;
  }
  if (!button) throw new Error(`no unique export button via any strategy: ${JSON.stringify(RES.locator.tried)}`);
  RES.locator.strategyHit = strategyHit;
  RES.locator.element = await (await button.elementHandle()).evaluate((el) => ({
    tag: el.tagName,
    title: el.getAttribute('title'),
    ariaLabel: el.getAttribute('aria-label'),
    text: (el.textContent || '').trim(),
    class: el.className,
    siblingIndex: Array.from(el.parentElement.children).indexOf(el),
    siblings: el.parentElement.children.length,
    parentClusterClass: el.parentElement.className,
  }));

  // ---- (e) pre-click snapshot MUST come after the row-click detail fetch has landed ----
  const beforeUrls = pageUrls.slice();
  const beforeCount = pageUrls.length;

  // ---- (a) real download event ----
  const dlPromise = page.waitForEvent('download', { timeout: 15000 });
  await button.click();
  const dl = await dlPromise;
  const suggested = dl.suggestedFilename();
  const dlUrl = dl.url();
  const dlFailure = await dl.failure();
  const savePath = path.join(DL_DIR, suggested.replace(/[^A-Za-z0-9._-]/g, '_') || 'download.json');
  await dl.saveAs(savePath);
  const raw = readFileSync(savePath, 'utf8');

  RES.download = { suggestedFilename: suggested, url: dlUrl, failure: dlFailure, savedPath: savePath, bytes: Buffer.byteLength(raw), sha256: sha256(raw) };

  const A = RES.assertions;
  A.a_downloadEvent = { asserted: true, pass: dlFailure === null, evidence: { eventFired: true, url: dlUrl, failure: dlFailure, suggestedFilename: suggested } };

  // ---- (b) filename is request-<FULL-uuid>.json ----
  const expectedName = `request-${recordId}.json`;
  A.b_filenameFullId = {
    asserted: true, pass: suggested === expectedName,
    expected: expectedName, actual: suggested,
    evidence: suggested === expectedName ? 'exact match' : `mismatch: expected ${expectedName} got ${suggested}`,
  };

  // ---- (c) byte-faithfulness vs the SAME instance's API record ----
  let parsed = null;
  try { parsed = JSON.parse(raw); } catch (e) { A.c_byteFaithful = { asserted: true, pass: false, evidence: `downloaded file does not parse as JSON: ${e.message}` }; }
  if (parsed) {
    const diffs = deepDiff(parsed, apiRecord);
    A.c_byteFaithful = {
      asserted: true, pass: diffs.length === 0,
      differingPaths: diffs.slice(0, 25), differingPathCount: diffs.length,
      downloadedSha256: sha256(raw), apiRecordSha256: sha256(apiRaw),
      apiHttpStatus: detailApiRes.status,
    };
  }

  // ---- (d) no transformation marker; formatting REPORTED ----
  const hasRedacted = raw.includes('[REDACTED]');
  const markerRegex = /\[(?:[A-Z][A-Z0-9]*(?:[ _-][A-Z0-9]+)*)\]/g;
  const markers = [...new Set((raw.match(markerRegex) || []))];
  const canonicalNoNL = JSON.stringify(parsed, null, 2);
  A.d_noTransformationMarker = {
    assertedRedactedAbsent: true, pass: !hasRedacted,
    reportedOtherBracketedMarkers: markers, reportedMarkersAreAsserted: false,
    reportedCanonical2SpaceNoTrailingNewlineMatch: canonicalNoNL !== undefined ? raw === canonicalNoNL : null,
    reportedCanonical2SpacePlusNewlineMatch: canonicalNoNL !== undefined ? raw === canonicalNoNL + '\n' : null,
    plantedSecretStillPresent: raw.includes('sk-featureharness-abcdef1234567890fedcba'),
  };

  // ---- (e) no re-fetch by the export path ----
  await sleep(700); // settle: catch any straggler requests after the download resolves
  const delta = pageUrls.slice(beforeCount);
  const refetchHits = delta.filter((u) => u.includes('/fe/api/requests/'));
  A.e_noRefetch = { asserted: true, pass: refetchHits.length === 0, refetchHits, deltaVerbatim: delta, beforeSnapshotCount: beforeCount, beforeUrls: beforeUrls.slice(-12) };

  // ---- verdict ----
  const assertedChecks = [
    ['a_downloadEvent', A.a_downloadEvent.pass],
    ['b_filenameFullId', A.b_filenameFullId.pass],
    ['c_byteFaithful', A.c_byteFaithful.pass],
    ['d_noTransformationMarker', A.d_noTransformationMarker.pass],
    ['e_noRefetch', A.e_noRefetch.pass],
  ];
  const failedList = assertedChecks.filter(([, p]) => !p).map(([n]) => n);
  RES.failedAsserted = failedList;
  RES.finishedAt = new Date().toISOString();
  RES.wallSeconds = (Date.now() - Date.parse(RES.startedAt)) / 1000;
  writeFileSync(RESULT_FILE, JSON.stringify(RES, null, 2));

  console.log(`=== FEATURE EXPORT HARNESS: ${RUN_TAG} (${RES.mode}) ===`);
  console.log(`seed: model=${SEED_MODEL} id=${recordId} http=${RES.seed.httpStatus}`);
  console.log(`locator: ${strategyHit}`);
  console.log(`(a) download-event     : ${A.a_downloadEvent.pass ? 'PASS' : 'FAIL'} url=${dlUrl} failure=${JSON.stringify(dlFailure)}`);
  console.log(`(b) filename-full-uuid : ${A.b_filenameFullId.pass ? 'PASS' : 'FAIL'} expected=${expectedName} actual=${suggested}`);
  console.log(`(c) byte-faithful      : ${A.c_byteFaithful.pass ? 'PASS' : 'FAIL'} diffs=${A.c_byteFaithful.differingPathCount ?? 'n/a'}`);
  if (!A.c_byteFaithful.pass && A.c_byteFaithful.differingPaths) console.log(`    first diffs: ${JSON.stringify(A.c_byteFaithful.differingPaths.slice(0, 5))}`);
  console.log(`(d) no-[REDACTED]      : ${A.d_noTransformationMarker.pass ? 'PASS' : 'FAIL'} otherMarkers=${JSON.stringify(markers)} canonicalNoNL=${A.d_noTransformationMarker.reportedCanonical2SpaceNoTrailingNewlineMatch} plantedSecretPresent=${A.d_noTransformationMarker.plantedSecretStillPresent}`);
  console.log(`(e) no-refetch         : ${A.e_noRefetch.pass ? 'PASS' : 'FAIL'} delta=${JSON.stringify(delta)}`);
  console.log(`RESULT: ${failedList.length === 0 ? 'PASS' : `FAIL (${assertedChecks.length - failedList.length}/${assertedChecks.length} asserted checks passed; failed: ${failedList.join(', ')})`}`);
  exitCode = failedList.length === 0 ? 0 : 1;
} catch (e) {
  RES.fatal = String(e && e.stack ? e.stack : e);
  RES.finishedAt = new Date().toISOString();
  RES.wallSeconds = (Date.now() - Date.parse(RES.startedAt)) / 1000;
  writeFileSync(RESULT_FILE, JSON.stringify(RES, null, 2));
  console.error(`FATAL: ${RES.fatal}`);
  console.error('RESULT: FAIL (fatal)');
  exitCode = 1;
} finally {
  if (browser) { try { await browser.close(); } catch { /* already gone */ } }
  const stop = stopProxy();
  RES.stopProxy = stop;
  if (RESULT_FILE && RES.fatal) writeFileSync(RESULT_FILE, JSON.stringify(RES, null, 2));
}
process.exit(exitCode);
