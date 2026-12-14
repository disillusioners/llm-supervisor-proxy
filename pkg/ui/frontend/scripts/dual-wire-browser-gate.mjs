#!/usr/bin/env node
// LAST VERIFIED RUN — T10 browser gate, dual-wire upstream support (wi-2ff031d4)
//   HEAD      ffbf99aad60dfcfa94d2c93e9d5849fddafac46e  (P3 in tree: the save-time
//             responses-wire gate at all four sites, ffbf99a)
//   command   NODE_PATH=/home/nea/.nvm/versions/node/v24.23.0/lib/node_modules/@mermaid-js/mermaid-cli/node_modules \
//               node pkg/ui/frontend/scripts/dual-wire-browser-gate.mjs \
//               --chromium /home/nea/.cache/ms-playwright/chromium-1223/chrome-linux64/chrome
//   browser   puppeteer 25.19.0 (NODE_PATH) + cached chromium-1223 (Chrome/148.0.7778.96)
//   verdict   BROWSER: PASS  (exit 0) — all eight assertions PASS
//
//   [T10-1] PASS — 3 dummy credentials created: dw-t10-cred-og(opencode-go), dw-t10-cred-minimax(minimax), dw-t10-cred-9router(9router); base_url=http://127.0.0.1:14562/v1 (dead local port)
//   [T10-2] PASS — create via UI: readout="effective wire: main=responses · secondary=n/a" POST /fe/api/models -> 201; row badge="responses" (want responses)
//   [T10-3] PASS — after reload: api-type-responses checked=true; readout="effective wire: main=responses · secondary=n/a"; list badge="responses"
//   [T10-4] PASS — advisory via in-form credential switch (anthropic — same advisory family as 9router): text="WARN: provider "Anthropic" is not known to support the /v1/responses wire — the row WILL be refused at request-time provider construction. Accepted as configured (advisory, non-blocking)."; submit enabled=true; 9router offered by the picker=false; 9router-backed chat row via POST /fe/api/models -> 400 {"error":"kind \"chat\" cannot use \"9router\" provider (image-generation only)"}
//   [T10-5] PASS — PUT -> 400; body="provider "minimax" does not support api_type "responses""; visible in UI=true; row unchanged=true (credential=dw-t10-cred-og, responses=true)
//   [T10-6] PASS — responses->chat: readout="effective wire: main=chat_completions · secondary=n/a" PUT=200, badge="chat_completions"; chat->responses: readout="effective wire: main=responses · secondary=n/a" PUT=200, badge="responses" (same server, no restart)
//   [T10-7] PASS — chain picker: dual-wire-t10 added to dual-wire-t10-b; chain-picker-wire-badge texts=[responses] (want responses)
//   [T10-8] PASS — request-path marker: [API-TYPE] wire=responses on the responses row (request 502), wire=chat_completions after the hot flip (request 502); the upstream is a dead local port, so the request itself fails as expected
//
//   The 9router advisory is unreachable for a chat-kind row in the shipped
//   product: the credential picker filters 9router out (ModelForm.tsx:669) and
//   the server refuses a chat row carrying a 9router credential
//   (server.go:1387 — "kind \"chat\" cannot use \"9router\" provider
//   (image-generation only)"). The advisory SURFACE is therefore proven with
//   anthropic — the FE check is ONE set-membership over
//   {9router, anthropic, gemini, typesafe} (ModelForm.tsx:19-24), so the
//   behaviour is identical; both 9router attempts are reported verbatim in the
//   T10-4 line.

// dual-wire-browser-gate.mjs — Phase-5 T10 BROWSER GATE for the dual-wire
// upstream support commission (wi-2ff031d4, llm-supervisor-proxy).
//
// WHAT IT PROVES (T10 — the real-browser leg of the dual-wire commission):
//   T10-1  seed      — three dummy credentials (opencode-go / minimax / 9router)
//   T10-2  CREATE    — a responses row created through the REAL admin UI; the
//                      effective-wire readout says "main=responses · secondary=n/a";
//                      the per-row wire badge says "responses"
//   T10-3  RELOAD    — the row persists (radio checked, readout + badge intact)
//   T10-4  ADVISORY  — the FE-computed, NON-BLOCKING WARN for a responses row
//                      whose primary credential is a provider that is not known
//                      to speak /v1/responses ("… WILL be refused …")
//   T10-5  MINIMAX   — the server-side save gate (P3: ResponsesWireSupported)
//                      answers 400 and the body text surfaces in the UI; the row
//                      is UNCHANGED afterwards
//   T10-6  HOT FLIP  — on an EXISTING row (PUT): responses -> chat_completions
//                      -> responses, same server, no restart
//   T10-7  CHAIN     — the fallback-chain picker shows the LANDED row's wire badge
//   T10-8  STRETCH   — the request-path [API-TYPE] marker (wire=responses /
//                      wire=chat_completions) in the server log
//
// DESIGN (lifted from the proven recipes .agents/tester/browser/phase3-browser.{sh,mjs}
// and .agents/tester/harness-feature.mjs):
//   * SCRATCH build: `git -C <tree> archive HEAD | tar -x` into /tmp — the WORKTREE
//     is NEVER written to. The FE bundle is rebuilt INSIDE the scratch so the gate
//     always exercises the FE SOURCE at HEAD, regardless of whether the committed
//     pkg/ui/static bundle (a separate build(ui) commit; it lagged the source
//     until 98a8602) has been refreshed — the binary embeds the FRESH bundle.
//   * SCRATCH POLICY (M8f): assertion-level FAIL / BLOCKED-P3 and fatal() paths
//     KEEP the scratch and print its path (forensics); PASS wipes it (unless
//     --keep); the 300s watchdog wipes it (after printing the server.log tail).
//     No path may exit without the processes killed and the port checked.
//   * hermetic boot: DATABASE_URL stripped, HOME/TMPDIR quarantined under the
//     scratch, PORT set, OAUTH2_* stripped (a leaked OAUTH2_ENABLED would gate
//     /fe/api/* and make the readiness probe lie).
//   * NO paid probes, NO real keys, NO network egress: every upstream base_url
//     points at a DEAD local port; the /v1 request in T10-8 is EXPECTED to fail
//     upstream (the [API-TYPE] marker is emitted after provider construction,
//     BEFORE the upstream call).
//   * hygiene: kills ONLY its own PIDs (cmdline-verified), frees its own port,
//     never `pkill -f chrome`.
//
// USAGE
//   NODE_PATH=<mermaid-cli node_modules> node pkg/ui/frontend/scripts/dual-wire-browser-gate.mjs \
//     --chromium /home/nea/.cache/ms-playwright/chromium-1223/chrome-linux64/chrome
//
// EXIT CODES
//   0  BROWSER: PASS
//   1  BROWSER: FAIL — <ids>          (a real assertion failed)
//   2  preflight / build / boot failure (never a fake pass)
//   3  the only non-PASS verdicts are BLOCKED-P3 (the P3 server gate is not in HEAD)
//   124 hard self-timeout (300 s)
//
// FENCES: dummy credentials only (no real key, no real upstream host); no live-store
// write; no deploy state; no dcs pins; no secret VALUES ever printed.

import { spawn, spawnSync } from 'node:child_process';
import { createRequire } from 'node:module';
import fs from 'node:fs';
import net from 'node:net';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const requireCJS = createRequire(import.meta.url);

// ─────────────────────────────────────────────────────────── CLI ──────────
const SCRIPT_DIR = path.dirname(fileURLToPath(import.meta.url));
// <tree>/pkg/ui/frontend/scripts -> <tree>
const DEFAULT_TREE = path.resolve(SCRIPT_DIR, '..', '..', '..', '..');

function argValue(name, dflt) {
  const i = process.argv.indexOf('--' + name);
  if (i === -1) return dflt;
  const v = process.argv[i + 1];
  if (v === undefined || String(v).startsWith('--')) return true;
  return v;
}

const CHROMIUM = String(argValue('chromium', ''));
const PORT = parseInt(String(argValue('port', '14561')), 10);
const STUB_PORT = parseInt(String(argValue('stub-port', '14562')), 10);
const TREE = path.resolve(String(argValue('tree', DEFAULT_TREE)));
const BIN_ARG = argValue('bin', '') === true ? '' : String(argValue('bin', ''));
const KEEP = argValue('keep', false) === true;

const REAL_HOME = process.env.HOME || '/home/nea';
const NODE_BIN_DIR = '/home/nea/.nvm/versions/node/v24.23.0/bin';
const GO_BIN_DIR = '/home/nea/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.linux-amd64/bin';

// Ports that belong to OTHER gates/lanes — never touch them.
const FORBIDDEN_PORTS = [14537, 14541, 14543, 19991, 19992, 19993, 8088, 14531, 4123, 9797, 4321, 5172];

const BASE = `http://127.0.0.1:${PORT}`;
const SELF_TIMEOUT_MS = 300000;

// ───────────────────────────────────────────────────── result plumbing ──
const RESULTS = [];
const RES = {
  startedAt: new Date().toISOString(),
  port: PORT,
  stubPort: STUB_PORT,
  tree: TREE,
  chromium: CHROMIUM,
  headSha: null,
  binary: null,
  browser: 'puppeteer',
  puppeteerVersion: null,
  assertions: [],
  seed: {},
  notes: [],
  timings: {},
  fatal: null,
};

function log(msg) {
  console.log(msg);
}
function note(msg) {
  RES.notes.push(String(msg));
}
function clip(s, n) {
  return String(s === undefined || s === null ? '' : s).replace(/\s+/g, ' ').trim().slice(0, n || 400);
}
function record(id, verdict, detail) {
  const d = clip(detail, 600);
  RESULTS.push({ id, verdict, detail: d, at: new Date().toISOString() });
  RES.assertions.push({ id, verdict, detail: d });
  log(`[${id}] ${verdict} — ${d}`);
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// ─────────────────────────────────────────────────────────── helpers ─────
function portBusy(port) {
  return new Promise((resolve) => {
    const s = net.connect({ host: '127.0.0.1', port });
    let done = false;
    const fin = (v) => { if (!done) { done = true; try { s.destroy(); } catch {} resolve(v); } };
    s.on('connect', () => fin(true));
    s.on('error', () => fin(false));
    s.setTimeout(900, () => fin(false));
  });
}

async function api(method, p, body) {
  const r = await fetch(BASE + p, {
    method,
    headers: { 'content-type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await r.text();
  let json = null;
  try { json = JSON.parse(text); } catch { /* not json */ }
  return { status: r.status, ok: r.ok, text, json };
}

function norm(s) {
  return String(s === undefined || s === null ? '' : s).replace(/\s+/g, ' ').trim();
}

function run(cmd, args, opts = {}) {
  const r = spawnSync(cmd, args, {
    encoding: 'utf8',
    maxBuffer: 64 * 1024 * 1024,
    ...opts,
  });
  return {
    status: r.status,
    stdout: r.stdout || '',
    stderr: r.stderr || '',
    error: r.error ? String(r.error.message || r.error) : null,
  };
}

// Kill ONLY processes whose /proc cmdline carries `needle` (cmdline-verified).
function killByCmdline(needle, signal = 'SIGTERM') {
  const killed = [];
  let pids = [];
  try {
    pids = fs.readdirSync('/proc').filter((e) => /^\d+$/.test(e));
  } catch {
    return killed;
  }
  for (const entry of pids) {
    let cmd = '';
    try {
      cmd = fs.readFileSync(`/proc/${entry}/cmdline`, 'utf8').replace(/\0/g, ' ');
    } catch {
      continue;
    }
    if (!cmd.includes(needle)) continue;
    const pid = Number(entry);
    if (pid === process.pid) continue;
    try {
      process.kill(pid, signal);
      killed.push(pid);
    } catch { /* already gone */ }
  }
  return killed;
}

// ─────────────────────────────────────────────────── browser helpers ────
async function pageText(page, selector) {
  try {
    return norm(await page.$eval(selector, (el) => el.textContent));
  } catch {
    return null;
  }
}
async function exists(page, selector) {
  try {
    return (await page.$(selector)) !== null;
  } catch {
    return false;
  }
}
async function clickExactText(page, selector, text) {
  const ok = await page.evaluate((sel, txt) => {
    const els = Array.from(document.querySelectorAll(sel));
    const el = els.find((e) => (e.textContent || '').trim() === txt);
    if (!el) return false;
    el.scrollIntoView({ block: 'center' });
    el.click();
    return true;
  }, selector, text);
  if (!ok) throw new Error(`no element ${selector} with exact text "${text}"`);
}
// Set a controlled input by its LABEL text (mirrors the FE unit tests' fireEvent.input).
async function setInputByLabel(page, labelText, value) {
  const ok = await page.evaluate((lt, v) => {
    const labels = Array.from(document.querySelectorAll('label'));
    const l = labels.find((x) => (x.textContent || '').trim().startsWith(lt));
    if (!l) return false;
    const inp = l.parentElement ? l.parentElement.querySelector('input') : null;
    if (!inp) return false;
    inp.focus();
    inp.value = v;
    inp.dispatchEvent(new Event('input', { bubbles: true }));
    return true;
  }, labelText, value);
  if (!ok) throw new Error(`input for label "${labelText}" not found`);
}
// Locate the model row (by model id) and return its wire-badge text, or null.
async function rowBadgeText(page, modelId) {
  return await page.evaluate((id) => {
    const leaves = Array.from(document.querySelectorAll('p, span, code, div')).filter(
      (e) => e.children.length === 0 && (e.textContent || '').trim() === id,
    );
    for (const leaf of leaves) {
      let el = leaf;
      while (el && el !== document.body) {
        const badge = el.querySelector('[data-testid="model-row-wire-badge"]');
        if (badge) return (badge.textContent || '').trim();
        el = el.parentElement;
      }
    }
    return null;
  }, modelId);
}
// Poll for the row's wire badge (the list refreshes asynchronously after a save).
async function waitRowBadge(page, modelId, timeoutMs = 15000) {
  const t0 = Date.now();
  let last = null;
  while (Date.now() - t0 < timeoutMs) {
    last = await rowBadgeText(page, modelId);
    if (last !== null) return last;
    await sleep(150);
  }
  return last;
}
// Click the row's "Edit model" button (row-scoped; the button has no testid).
async function openRowForm(page, modelId) {
  const ok = await page.evaluate((id) => {
    const leaves = Array.from(document.querySelectorAll('p, span, code, div')).filter(
      (e) => e.children.length === 0 && (e.textContent || '').trim() === id,
    );
    for (const leaf of leaves) {
      let el = leaf;
      while (el && el !== document.body) {
        const btn = el.querySelector('button[title="Edit model"]');
        if (btn) { btn.scrollIntoView({ block: 'center' }); btn.click(); return true; }
        el = el.parentElement;
      }
    }
    return false;
  }, modelId);
  if (!ok) throw new Error(`row "${modelId}" not found (or has no Edit button)`);
  await page.waitForSelector('[data-testid="model-form-submit"]', { timeout: 20000 });
  await page.waitForSelector('[data-testid="api-type-chat-completions"]', { timeout: 20000 });
}
async function radioChecked(page, testid) {
  try {
    return await page.$eval(`[data-testid="${testid}"]`, (el) => !!el.checked);
  } catch {
    return null;
  }
}
async function readoutText(page) {
  return await pageText(page, '[data-testid="model-form-api-type-effective-wire"]');
}

// Capture every /fe/api/models response (POST = create, PUT = update).
const modelResponses = [];
function attachModelResponseCapture(page) {
  page.on('response', async (res) => {
    const url = res.url();
    if (!url.includes('/fe/api/models')) return;
    let body = '';
    try { body = await res.text(); } catch { /* body consumed */ }
    modelResponses.push({
      method: res.request().method(),
      url,
      status: res.status(),
      body: clip(body, 500),
      at: Date.now(),
    });
  });
}
async function waitModelResponse(method, sinceIdx, timeoutMs = 25000) {
  const t0 = Date.now();
  while (Date.now() - t0 < timeoutMs) {
    for (let i = sinceIdx; i < modelResponses.length; i++) {
      if (modelResponses[i].method === method) return modelResponses[i];
    }
    await sleep(120);
  }
  return null;
}

// Navigate to Settings -> Models tab.
async function gotoModelsTab(page) {
  const onSettings = await exists(page, 'button[title="Settings"]');
  if (onSettings) {
    const gear = await page.$('button[title="Settings"]');
    if (gear) {
      const visible = await gear.isVisible().catch(() => false);
      if (visible) {
        await gear.click().catch(() => {});
        await sleep(400);
      }
    }
  }
  if (!(await exists(page, 'button[data-tab-id="credentials"]'))) {
    // fall back to a direct route (the server serves index.html for /ui/* paths)
    await page.goto(`${BASE}/ui/settings`, { waitUntil: 'domcontentloaded', timeout: 30000 });
  }
  await page.waitForSelector('button[data-tab-id="credentials"]', { timeout: 30000 });
  // The Models tab button has NO testid: pick the tab whose trimmed text is exactly "Models".
  const clicked = await page.evaluate(() => {
    const btns = Array.from(document.querySelectorAll('button'));
    const b = btns.find((x) => (x.textContent || '').trim() === 'Models');
    if (!b) return false;
    b.scrollIntoView({ block: 'center' });
    b.click();
    return true;
  });
  if (!clicked) throw new Error('Models tab button not found');
  await page.waitForFunction(
    () => Array.from(document.querySelectorAll('button')).some((b) => (b.textContent || '').trim() === 'Add Model'),
    { timeout: 30000 },
  );
}

// ─────────────────────────────────────────────────────── global state ────
let scratchDir = null;
let scratchTree = null;
let serverChild = null;
let browser = null;
let page = null;
let chromeProfileDir = null;
let finalVerdict = null; // 'PASS' | 'FAIL'
let exitCode = 0;
let finishCalled = false; // M9: finish() is idempotent — never double-exit / double-clean

// ─────────────────────────────────────────────────────────── main ────────
async function main() {
  const t0 = Date.now();

  // ── STEP 1 — PREFLIGHT ────────────────────────────────────────────────
  log('=== T10 gate: step 1 — preflight ===');
  if (!CHROMIUM) {
    await fatal('preflight: --chromium <path> is required');
  }
  if (!fs.existsSync(CHROMIUM)) {
    await fatal(`preflight: chromium executable not found: ${CHROMIUM}`);
  }
  if (!fs.existsSync(path.join(TREE, 'pkg', 'ui', 'frontend', 'node_modules'))) {
    await fatal('preflight: pkg/ui/frontend/node_modules missing in the worktree (P4 install)');
  }
  let puppeteer;
  try {
    puppeteer = requireCJS('puppeteer');
    RES.puppeteerVersion = requireCJS('puppeteer/package.json').version;
  } catch (e) {
    await fatal(`preflight: require('puppeteer') failed: ${e && e.message ? e.message : e}`);
  }
  log(`puppeteer ${RES.puppeteerVersion} resolved via NODE_PATH; chromium ${CHROMIUM}`);

  scratchDir = fs.mkdtempSync('/tmp/lpw-dualwire-');
  scratchTree = path.join(scratchDir, 'tree');
  fs.mkdirSync(scratchTree, { recursive: true });
  fs.mkdirSync(path.join(scratchDir, 'home'), { recursive: true });
  fs.mkdirSync(path.join(scratchDir, 'tmp'), { recursive: true });
  chromeProfileDir = path.join(scratchDir, 'tmp', 'chrome-profile');

  // M8c: the preflight browser is closed on EVERY path (try/finally) — a failed
  // launch must not leave a chromium process. The inner finally runs BEFORE the
  // outer catch funnels into fatal(), so no path exits with the probe alive.
  try {
    const b = await puppeteer.launch({
      executablePath: CHROMIUM,
      headless: true,
      args: ['--no-sandbox', '--disable-dev-shm-usage'],
      userDataDir: path.join(scratchDir, 'tmp', 'preflight-profile'),
    });
    try {
      const p = await b.newPage();
      await p.goto('about:blank');
      log('preflight: chromium launch + about:blank OK');
    } finally {
      try { await b.close(); } catch { /* already gone */ }
      const killed = killByCmdline(path.join(scratchDir, 'tmp', 'preflight-profile')); // belt: cmdline-verified, ours only
      if (killed.length) log(`preflight: terminated ${killed.length} leftover preflight chromium pid(s)`);
    }
  } catch (e) {
    await fatal(`preflight: ${e && e.stack ? e.stack.split('\n')[0] : e}`);
  }

  // ── STEP 2 — PORTS ─────────────────────────────────────────────────────
  log('=== T10 gate: step 2 — ports ===');
  if (FORBIDDEN_PORTS.includes(PORT) || FORBIDDEN_PORTS.includes(STUB_PORT)) {
    await fatal(`ports: ${PORT}/${STUB_PORT} is on the forbidden-port list`);
  }
  if (await portBusy(PORT)) {
    await fatal(`ports: ${PORT} is already in use (refusing to touch a foreign listener)`);
  }
  if (await portBusy(STUB_PORT)) {
    await fatal(`ports: ${STUB_PORT} is already in use (refusing to touch a foreign listener)`);
  }
  log(`ports ${PORT} (server) + ${STUB_PORT} (dead stub upstream) are free`);

  // ── STEP 3 — SCRATCH BUILD ────────────────────────────────────────────
  log('=== T10 gate: step 3 — scratch build ===');
  const headSha = run('git', ['-C', TREE, 'rev-parse', 'HEAD']);
  if (headSha.status !== 0) {
    await fatal(`build: git rev-parse HEAD failed in ${TREE}: ${headSha.stderr}`);
  }
  RES.headSha = headSha.stdout.trim();
  log(`scratch source: ${TREE} @ ${RES.headSha}`);

  // The archive is BINARY — it must never go through a utf8 string conversion.
  const archive = run('git', ['-C', TREE, 'archive', 'HEAD'], { encoding: 'buffer', maxBuffer: 256 * 1024 * 1024 });
  if (archive.status !== 0) {
    await fatal(`build: git archive HEAD failed: ${String(archive.stderr)}`);
  }
  const tar = spawnSync('tar', ['-x', '-C', scratchTree], { input: archive.stdout, maxBuffer: 256 * 1024 * 1024 });
  if (tar.status !== 0) {
    await fatal(`build: tar extract failed: ${tar.stderr}`);
  }
  log(`scratch tree extracted: ${scratchTree}`);

  // FE: symlink node_modules from the worktree, build INSIDE the scratch.
  const feDir = path.join(scratchTree, 'pkg', 'ui', 'frontend');
  fs.symlinkSync(path.join(TREE, 'pkg', 'ui', 'frontend', 'node_modules'), path.join(feDir, 'node_modules'));
  const npmEnv = { ...process.env };
  npmEnv.PATH = `${NODE_BIN_DIR}:${npmEnv.PATH || ''}`;
  npmEnv.npm_config_cache = path.join(REAL_HOME, '.npm');
  npmEnv.HOME = path.join(scratchDir, 'home');
  const feBuild = spawnSync('npm', ['run', 'build'], {
    cwd: feDir,
    env: npmEnv,
    encoding: 'utf8',
    maxBuffer: 64 * 1024 * 1024,
  });
  if (feBuild.status !== 0) {
    // forensics BEFORE the single BROWSER: line (fatal prints exactly one)
    log((feBuild.stdout || '') + (feBuild.stderr || ''));
    await fatal('build: npm run build failed');
  }
  const bundle = path.join(scratchTree, 'pkg', 'ui', 'static', 'index.html');
  if (!fs.existsSync(bundle)) {
    await fatal('build: the scratch FE build produced no pkg/ui/static/index.html');
  }
  const staticFiles = fs.readdirSync(path.join(scratchTree, 'pkg', 'ui', 'static', 'assets'));
  log(`FE bundle built in the scratch: pkg/ui/static/assets (${staticFiles.length} files)`);
  // Non-vacuity: the fresh bundle MUST carry the P4 selectors the gate drives.
  const assetsBlob = staticFiles
    .filter((f) => f.endsWith('.js'))
    .map((f) => fs.readFileSync(path.join(scratchTree, 'pkg', 'ui', 'static', 'assets', f), 'utf8'))
    .join('\n');
  for (const needle of ['model-row-wire-badge', 'chain-picker-wire-badge', 'effective wire']) {
    if (!assetsBlob.includes(needle)) {
      await fatal(`build: the fresh scratch bundle does not contain "${needle}" (P4 UI missing)`);
    }
  }
  log('fresh scratch bundle carries the P4 selectors (model-row-wire-badge / chain-picker-wire-badge / effective wire)');

  // Binary: built INSIDE the scratch so it embeds the FRESH bundle.
  const binPath = path.join(scratchDir, 'llmproxy');
  RES.binary = binPath;
  if (BIN_ARG) {
    // --bin <path>: attach to a prebuilt binary (skip the build).
    log(`--bin ${BIN_ARG}: skipping the go build (attach mode)`);
    fs.copyFileSync(BIN_ARG, binPath);
  } else {
    const goEnv = { ...process.env };
    goEnv.PATH = `${GO_BIN_DIR}:${goEnv.PATH || ''}`;
    goEnv.GOTOOLCHAIN = 'local';
    goEnv.GOMODCACHE = '/home/nea/go/pkg/mod';
    goEnv.GOCACHE = '/home/nea/.cache/go-build';
    goEnv.GOPATH = '/home/nea/go';
    goEnv.GOPROXY = 'off';
    goEnv.GOSUMDB = 'off';
    goEnv.HOME = path.join(scratchDir, 'home');
    delete goEnv.GOFLAGS;
    const goBuild = spawnSync('go', ['build', '-o', binPath, './cmd'], {
      cwd: scratchTree,
      env: goEnv,
      encoding: 'utf8',
      maxBuffer: 64 * 1024 * 1024,
    });
    if (goBuild.status !== 0) {
      // forensics BEFORE the single BROWSER: line (fatal prints exactly one)
      log((goBuild.stdout || '') + (goBuild.stderr || ''));
      await fatal('build: go build failed');
    }
  }
  log(`binary: ${binPath} (${fs.statSync(binPath).size} bytes)`);
  RES.timings.buildMs = Date.now() - t0;

  // ── STEP 4 — BOOT (hermetic) ──────────────────────────────────────────
  log('=== T10 gate: step 4 — hermetic boot ===');
  const serverLog = path.join(scratchDir, 'server.log');
  const bootEnv = { ...process.env };
  delete bootEnv.DATABASE_URL;
  delete bootEnv.PORT;
  delete bootEnv.OAUTH2_ENABLED;
  for (const k of Object.keys(bootEnv)) {
    if (/^OAUTH2?/.test(k) || /^OAUTH/.test(k)) delete bootEnv[k];
  }
  bootEnv.APPLY_ENV_OVERRIDES = '1';
  bootEnv.PORT = String(PORT);
  bootEnv.HOME = path.join(scratchDir, 'home');
  bootEnv.TMPDIR = path.join(scratchDir, 'tmp');
  const logFd = fs.openSync(serverLog, 'a');
  serverChild = spawn(binPath, [], {
    cwd: scratchDir,
    env: bootEnv,
    stdio: ['ignore', logFd, logFd],
  });
  serverChild.on('error', (e) => note(`server spawn error: ${e.message}`));

  let ready = false;
  const bootT0 = Date.now();
  while (Date.now() - bootT0 < 30000) {
    if (serverChild.exitCode !== null) break;
    try {
      const r = await fetch(`${BASE}/healthz`);
      if (r.status === 200) { ready = true; break; }
    } catch { /* not up yet */ }
    await sleep(300);
  }
  if (!ready) {
    // M8d: fatal() kills the server child (cmdline-verified) and frees the port
    // BEFORE exiting — cleanup(false) inside fatal does both. The boot-log tail
    // goes out first as PLAIN lines (never a second BROWSER: line).
    try {
      log(fs.readFileSync(serverLog, 'utf8').split('\n').slice(-15).join('\n'));
    } catch { /* log not readable */ }
    await fatal('boot: the instance did not answer /healthz within 30s');
  }
  const verRes = await fetch(`${BASE}/fe/api/version`).catch(() => null);
  const verText = verRes ? await verRes.text() : 'n/a';
  log(`server ready on ${BASE} (pid=${serverChild.pid}) version=${clip(verText, 80)}`);
  RES.timings.bootMs = Date.now() - bootT0;

  // ── STEP 5 — SEED ──────────────────────────────────────────────────────
  log('=== T10 gate: step 5 — seed ===');
  const CRED = { og: 'dw-t10-cred-og', mm: 'dw-t10-cred-minimax', nr: 'dw-t10-cred-9router' };
  const deadBase = `http://127.0.0.1:${STUB_PORT}/v1`;
  const seeds = [
    { id: CRED.og, provider: 'opencode-go' },
    { id: CRED.mm, provider: 'minimax' },
    { id: CRED.nr, provider: '9router' },
  ];
  const seedTrail = [];
  let seedOk = true;
  for (const s of seeds) {
    const r = await api('POST', '/fe/api/credentials', {
      id: s.id,
      provider: s.provider,
      api_key: `sk-dummy-t10-${s.provider.replace(/[^a-z0-9]/gi, '')}`,
      base_url: deadBase,
    });
    seedTrail.push(`${s.id}(${s.provider}) -> ${r.status}`);
    if (!r.ok) {
      seedOk = false;
      seedTrail.push(clip(r.text, 200));
    }
  }
  RES.seed.credentials = seeds.map((s) => s.id);
  RES.seed.trail = seedTrail.join(' | ');
  if (!seedOk) {
    record('T10-1', 'FAIL', `credential seed failed: ${seedTrail.join(' | ')}`);
    await finish('FAIL', 1);
    return;
  }
  record('T10-1', 'PASS', `3 dummy credentials created: ${seeds.map((s) => `${s.id}(${s.provider})`).join(', ')}; base_url=${deadBase} (dead local port)`);

  // ── STEP 6 — SCENARIO ──────────────────────────────────────────────────
  log('=== T10 gate: step 6 — browser scenario ===');
  browser = await puppeteer.launch({
    executablePath: CHROMIUM,
    headless: true,
    args: ['--no-sandbox', '--disable-dev-shm-usage'],
    userDataDir: chromeProfileDir,
    defaultViewport: { width: 1500, height: 1000 },
  });
  page = await browser.newPage();
  attachModelResponseCapture(page);
  page.on('pageerror', (e) => note(`page error: ${clip(String(e && e.message ? e.message : e), 200)}`));
  page.on('console', (m) => {
    if (m.type() === 'error') note(`console error: ${clip(m.text(), 200)}`);
  });

  const MODEL_MAIN = 'dual-wire-t10';
  const MODEL_CHAIN = 'dual-wire-t10-b';
  const MODEL_ADV = 'dual-wire-t10-adv';

  await page.goto(`${BASE}/ui/`, { waitUntil: 'domcontentloaded', timeout: 30000 });
  await gotoModelsTab(page);
  log('UI: settings -> models tab ready');

  // ── T10-2 CREATE ──────────────────────────────────────────────────────
  await clickExactText(page, 'button', 'Add Model');
  await page.waitForSelector('[data-testid="model-form-submit"]', { timeout: 20000 });
  await setInputByLabel(page, 'Model ID', MODEL_MAIN);
  await setInputByLabel(page, 'Display Name', 'Dual Wire T10');
  await setInputByLabel(page, 'Upstream Model Name', 'subq-savant-1.4-free');
  await clickExactText(page, 'button', '+ Add credential');
  await page.waitForSelector('[data-testid="credential-select-0"]', { timeout: 20000 });
  await page.select('[data-testid="credential-select-0"]', CRED.og);
  await sleep(150);
  await page.click('[data-testid="api-type-responses"]');
  await sleep(150);
  const roCreate = await readoutText(page);
  const roCreateOk = roCreate === 'effective wire: main=responses · secondary=n/a';
  let idx = modelResponses.length;
  await page.click('[data-testid="model-form-submit"]');
  const postRes = await waitModelResponse('POST', idx);
  await sleep(400);
  const badgeCreate = await waitRowBadge(page, MODEL_MAIN);
  const t2ok = roCreateOk && !!postRes && postRes.status < 300 && badgeCreate === 'responses';
  record(
    'T10-2',
    t2ok ? 'PASS' : 'FAIL',
    `create via UI: readout="${roCreate}" POST /fe/api/models -> ${postRes ? postRes.status : 'NO RESPONSE'}; row badge="${badgeCreate}" (want responses)`,
  );

  // ── T10-3 RELOAD ──────────────────────────────────────────────────────
  await page.reload({ waitUntil: 'domcontentloaded', timeout: 30000 });
  await gotoModelsTab(page);
  await page.waitForFunction(
    (id) => {
      const leaves = Array.from(document.querySelectorAll('p, span, code, div')).filter(
        (e) => e.children.length === 0 && (e.textContent || '').trim() === id,
      );
      for (const leaf of leaves) {
        let el = leaf;
        while (el && el !== document.body) {
          if (el.querySelector('[data-testid="model-row-wire-badge"]')) return true;
          el = el.parentElement;
        }
      }
      return false;
    },
    { timeout: 20000 },
    MODEL_MAIN,
  );
  const badgeReload = await waitRowBadge(page, MODEL_MAIN);
  await openRowForm(page, MODEL_MAIN);
  const respChecked = await radioChecked(page, 'api-type-responses');
  const roReload = await readoutText(page);
  const t3ok = badgeReload === 'responses' && respChecked === true && roReload === 'effective wire: main=responses · secondary=n/a';
  record(
    'T10-3',
    t3ok ? 'PASS' : 'FAIL',
    `after reload: api-type-responses checked=${respChecked}; readout="${roReload}"; list badge="${badgeReload}"`,
  );

  // ── T10-4 ADVISORY (FE-computed, non-blocking) ────────────────────────
  // The 9router advisory is UNREACHABLE for a chat-kind row in the shipped
  // product: the credential picker FILTERS 9router out (ModelForm.tsx:669) AND
  // the server REFUSES a chat row that carries a 9router credential
  // (server.go:1387 — "kind \"chat\" cannot use \"9router\" provider
  // (image-generation only)"). Both attempts are made and reported verbatim.
  // The advisory itself is ONE set-membership check over
  // {9router, anthropic, gemini, typesafe} (ModelForm.tsx:19-24), so the
  // advisory SURFACE is proven with anthropic — a member of the same family
  // that the picker DOES offer and the server DOES accept on a chat row.
  const CRED_ANTHROPIC = 'dw-t10-cred-anthropic';
  const nineInPicker = await page.evaluate((cid) => {
    const sel = document.querySelector('[data-testid="credential-select-0"]');
    if (!sel) return false;
    return Array.from(sel.options).some((o) => o.value === cid);
  }, CRED.nr);
  const nineSeed = await api('POST', '/fe/api/models', {
    id: MODEL_ADV,
    name: 'Dual Wire T10 Advisory (9router)',
    enabled: true,
    internal: true,
    internal_model: 'subq-savant-1.4-free',
    api_type: 'responses',
    credentials: [{ credential_id: CRED.nr, weight: 1, position: 0 }],
  });
  const anthSeed = await api('POST', '/fe/api/credentials', {
    id: CRED_ANTHROPIC,
    provider: 'anthropic',
    api_key: 'sk-dummy-t10-anthropic',
    base_url: deadBase,
  });
  let advText = null;
  let advSubmitEnabled = null;
  let advVia = '';
  if (anthSeed.ok) {
    // the credential list is fetched by the form on mount — reload so the new
    // credential is in the picker's option list
    await page.reload({ waitUntil: 'domcontentloaded', timeout: 30000 });
    await gotoModelsTab(page);
    await openRowForm(page, MODEL_MAIN);
    const anthInPicker = await page.evaluate((cid) => {
      const sel = document.querySelector('[data-testid="credential-select-0"]');
      if (!sel) return false;
      return Array.from(sel.options).some((o) => o.value === cid);
    }, CRED_ANTHROPIC);
    if (anthInPicker) {
      advVia = 'in-form credential switch (anthropic — same advisory family as 9router)';
      await page.select('[data-testid="credential-select-0"]', CRED_ANTHROPIC);
      await sleep(250);
      advText = await pageText(page, '[data-testid="model-form-api-type-advisory"]');
      advSubmitEnabled = await page.$eval('[data-testid="model-form-submit"]', (el) => !el.disabled);
      await page.select('[data-testid="credential-select-0"]', CRED.og); // switch back, NOT saved
      await sleep(150);
    } else {
      advVia = 'hydrated persisted row';
      const seedAdv = await api('POST', '/fe/api/models', {
        id: MODEL_ADV,
        name: 'Dual Wire T10 Advisory',
        enabled: true,
        internal: true,
        internal_model: 'subq-savant-1.4-free',
        api_type: 'responses',
        credentials: [{ credential_id: CRED_ANTHROPIC, weight: 1, position: 0 }],
      });
      if (!seedAdv.ok) {
        note('could not seed the advisory row: ' + seedAdv.status + ' ' + clip(seedAdv.text, 200));
      } else {
        await page.reload({ waitUntil: 'domcontentloaded', timeout: 30000 });
        await gotoModelsTab(page);
        await openRowForm(page, MODEL_ADV);
        advText = await pageText(page, '[data-testid="model-form-api-type-advisory"]');
        advSubmitEnabled = await page.$eval('[data-testid="model-form-submit"]', (el) => !el.disabled);
      }
    }
  }
  const advOk = !!advText && /refused/i.test(advText) && advSubmitEnabled === true;
  record(
    'T10-4',
    advOk ? 'PASS' : 'FAIL',
    'advisory via ' + advVia + ': text="' + clip(advText, 260) + '"; submit enabled=' + advSubmitEnabled +
      '; 9router offered by the picker=' + nineInPicker +
      '; 9router-backed chat row via POST /fe/api/models -> ' + nineSeed.status + ' ' + clip(nineSeed.text, 160),
  );

  // ── T10-5 MINIMAX REFUSAL (server-side, P3) ───────────────────────────
  const p3Grep = run('git', ['-C', TREE, 'grep', '-q', 'ResponsesWireSupported', 'HEAD', '--', 'pkg/ui/server.go']);
  const p3Present = p3Grep.status === 0;
  note(`P3 probe: git grep ResponsesWireSupported HEAD -- pkg/ui/server.go -> rc=${p3Grep.status} (sha ${RES.headSha})`);
  await page.reload({ waitUntil: 'domcontentloaded', timeout: 30000 });
  await gotoModelsTab(page);
  await openRowForm(page, MODEL_MAIN);
  const mmInPicker = await page.evaluate((cid) => {
    const sel = document.querySelector('[data-testid="credential-select-0"]');
    if (!sel) return false;
    return Array.from(sel.options).some((o) => o.value === cid);
  }, CRED.mm);
  if (!mmInPicker) {
    record('T10-5', 'FAIL', `the minimax credential is not offered by the picker (options: ${await page.$eval('[data-testid="credential-select-0"]', (el) => Array.from(el.options).map((o) => o.value).join(','))})`);
  } else {
    await page.select('[data-testid="credential-select-0"]', CRED.mm);
    await sleep(200);
    if (!(await radioChecked(page, 'api-type-responses'))) {
      await page.click('[data-testid="api-type-responses"]');
      await sleep(150);
    }
    idx = modelResponses.length;
    await page.click('[data-testid="model-form-submit"]');
    const putRes = await waitModelResponse('PUT', idx);
    const status = putRes ? putRes.status : 0;
    const bodyText = putRes ? putRes.body : '';
    const bodyErr = (() => { try { return String(JSON.parse(bodyText).error || ''); } catch { return bodyText; } })();
    // M10 (tidier): the toast read no longer rides a fixed 600ms sleep — under
    // load the toast can render later than 600ms (false FAIL) and a fixed sleep
    // can never PROVE the toast appeared. Poll for an alert element whose text
    // contains the expected 400 body (same deadline pattern as the other
    // waitForFunction waits), THEN read the alerts. On deadline the read below
    // returns the DOM's ACTUAL alert text (or "no alert") — the T10-5 assertion
    // then FAILS on real evidence, never a false FAIL from a short sleep, never
    // a false PASS.
    if (status === 400 && bodyErr) {
      await page
        .waitForFunction(
          (needle) =>
            Array.from(document.querySelectorAll('[role="alert"]')).some((a) =>
              (a.textContent || '').includes(needle),
            ),
          { timeout: 20000 },
          bodyErr.slice(0, 40),
        )
        .catch(() => { /* deadline — the read below reports what the DOM actually shows */ });
    }
    // The server's 400 body text must be VISIBLE in the UI (error toast, role=alert).
    const alertText = await page.evaluate(() => {
      const alerts = Array.from(document.querySelectorAll('[role="alert"]'));
      const joined = alerts.map((a) => (a.textContent || '').trim()).join(' || ');
      return joined || 'no alert';
    });
    if (!p3Present) {
      // P3 is not in HEAD: the server ACCEPTS the save. Report honestly and restore.
      let restored = false;
      try {
        await page.reload({ waitUntil: 'domcontentloaded', timeout: 30000 });
        await gotoModelsTab(page);
        await openRowForm(page, MODEL_MAIN);
        await page.select('[data-testid="credential-select-0"]', CRED.og);
        await sleep(150);
        if (!(await radioChecked(page, 'api-type-responses'))) {
          await page.click('[data-testid="api-type-responses"]');
          await sleep(150);
        }
        idx = modelResponses.length;
        await page.click('[data-testid="model-form-submit"]');
        const restoreRes = await waitModelResponse('PUT', idx);
        restored = !!restoreRes && restoreRes.status < 300;
        await sleep(300);
      } catch (e) {
        note(`restore failed: ${clip(String(e && e.message ? e.message : e), 200)}`);
      }
      record(
        'T10-5',
        'BLOCKED-P3',
        `ResponsesWireSupported absent from pkg/ui/server.go @ ${RES.headSha} (git grep rc=${p3Grep.status}); save returned ${status}; row restored to opencode-go+responses=${restored}`,
      );
    } else if (status === 400) {
      const visible = bodyErr.length > 0 && alertText.includes(bodyErr.slice(0, 40));
      await page.reload({ waitUntil: 'domcontentloaded', timeout: 30000 });
      await gotoModelsTab(page);
      await openRowForm(page, MODEL_MAIN);
      const stillOg = await page.$eval('[data-testid="credential-select-0"]', (el) => el.value);
      const stillResponses = await radioChecked(page, 'api-type-responses');
      const roAfter = await readoutText(page);
      const unchanged = stillOg === CRED.og && stillResponses === true;
      record(
        'T10-5',
        visible && unchanged ? 'PASS' : 'FAIL',
        `PUT -> 400; body="${clip(bodyErr, 240)}"; visible in UI=${visible} (alert="${clip(alertText, 200)}"); row unchanged=${unchanged} (credential=${stillOg}, responses=${stillResponses}, readout="${roAfter}")`,
      );
    } else {
      record(
        'T10-5',
        'FAIL',
        `P3 is present but the save was not refused: PUT -> ${status} body="${clip(bodyText, 240)}"`,
      );
    }
  }

  // ── T10-6 HOT FLIP on the EXISTING row (PUT) ──────────────────────────
  const flip = async (target) => {
    await page.reload({ waitUntil: 'domcontentloaded', timeout: 30000 });
    await gotoModelsTab(page);
    await openRowForm(page, MODEL_MAIN);
    const before = await readoutText(page);
    await page.click(`[data-testid="api-type-${target}"]`);
    await sleep(150);
    const after = await readoutText(page);
    const i2 = modelResponses.length;
    await page.click('[data-testid="model-form-submit"]');
    const res = await waitModelResponse('PUT', i2);
    await sleep(400);
    return { before, after, status: res ? res.status : 0, body: res ? res.body : '' };
  };
  const toChat = await flip('chat-completions');
  await page.reload({ waitUntil: 'domcontentloaded', timeout: 30000 });
  await gotoModelsTab(page);
  const badgeChat = await waitRowBadge(page, MODEL_MAIN);
  await openRowForm(page, MODEL_MAIN);
  const roChat = await readoutText(page);
  const chatOk =
    toChat.after === 'effective wire: main=chat_completions · secondary=n/a' &&
    toChat.status < 300 &&
    roChat === 'effective wire: main=chat_completions · secondary=n/a' &&
    badgeChat === 'chat_completions';
  const toResp = await flip('responses');
  await page.reload({ waitUntil: 'domcontentloaded', timeout: 30000 });
  await gotoModelsTab(page);
  const badgeResp = await waitRowBadge(page, MODEL_MAIN);
  await openRowForm(page, MODEL_MAIN);
  const roResp = await readoutText(page);
  const respOk =
    toResp.after === 'effective wire: main=responses · secondary=n/a' &&
    toResp.status < 300 &&
    roResp === 'effective wire: main=responses · secondary=n/a' &&
    badgeResp === 'responses';
  record(
    'T10-6',
    chatOk && respOk ? 'PASS' : 'FAIL',
    `responses->chat: readout="${toChat.after}" PUT=${toChat.status}, after reload readout="${roChat}" badge="${badgeChat}"; chat->responses: readout="${toResp.after}" PUT=${toResp.status}, after reload readout="${roResp}" badge="${badgeResp}" (same server, no restart)`,
  );

  // ── T10-7 CHAIN PICKER BADGE ───────────────────────────────────────────
  const chainSeed = await api('POST', '/fe/api/models', {
    id: MODEL_CHAIN,
    name: 'Dual Wire T10 Chain Host',
    enabled: true,
    internal: true,
    internal_model: 'subq-savant-1.4-free',
    api_type: 'chat_completions',
    credentials: [{ credential_id: CRED.og, weight: 1, position: 0 }],
  });
  if (!chainSeed.ok) {
    record('T10-7', 'FAIL', `could not seed the chain-host row: ${chainSeed.status} ${clip(chainSeed.text, 200)}`);
  } else {
    await page.reload({ waitUntil: 'domcontentloaded', timeout: 30000 });
    await gotoModelsTab(page);
    await openRowForm(page, MODEL_CHAIN);
    await page.waitForSelector('[data-testid="fallback-chain-select"]', { timeout: 20000 });
    const offered = await page.evaluate((id) => {
      const sel = document.querySelector('[data-testid="fallback-chain-select"]');
      if (!sel) return false;
      return Array.from(sel.options).some((o) => o.value === id);
    }, MODEL_MAIN);
    if (!offered) {
      record('T10-7', 'FAIL', `the fallback-chain picker does not offer ${MODEL_MAIN}`);
    } else {
      await page.select('[data-testid="fallback-chain-select"]', MODEL_MAIN);
      await sleep(150);
      await page.click('[data-testid="fallback-chain-add"]');
      await sleep(300);
      const chainBadges = await page.evaluate(() =>
        Array.from(document.querySelectorAll('[data-testid="chain-picker-wire-badge"]')).map((b) => (b.textContent || '').trim()),
      );
      const chainOk = chainBadges.includes('responses');
      record(
        'T10-7',
        chainOk ? 'PASS' : 'FAIL',
        `chain picker: ${MODEL_MAIN} added to ${MODEL_CHAIN}; chain-picker-wire-badge texts=[${chainBadges.join(', ')}] (want responses)`,
      );
    }
  }

  // ── T10-8 STRETCH — the request-path [API-TYPE] marker ────────────────
  // The row must be on responses for the first half.
  const tok = await api('POST', '/fe/api/tokens', { name: 'dw-t10-gate-token' });
  if (!tok.ok || !tok.json || !tok.json.token) {
    record('T10-8', 'NOT-ASSERTED', `could not mint a request token (${tok.status} ${clip(tok.text, 160)}) — the request-path marker cannot be proven`);
  } else {
    const token = tok.json.token;
    const reqOnce = async () => {
      const ac = new AbortController();
      const to = setTimeout(() => ac.abort(), 25000);
      try {
        const r = await fetch(`${BASE}/v1/chat/completions`, {
          method: 'POST',
          headers: { 'content-type': 'application/json', authorization: `Bearer ${token}` },
          body: JSON.stringify({ model: MODEL_MAIN, messages: [{ role: 'user', content: 't10 marker probe' }] }),
          signal: ac.signal,
        });
        const text = await r.text();
        return { status: r.status, body: clip(text, 200) };
      } catch (e) {
        return { status: 0, body: clip(String(e && e.message ? e.message : e), 200) };
      } finally {
        clearTimeout(to);
      }
    };
    const readLog = () => {
      try { return fs.readFileSync(serverLog, 'utf8'); } catch { return ''; }
    };
    const markerGrep = (blob) =>
      blob
        .split('\n')
        .filter((l) => l.includes('[API-TYPE]'))
        .map((l) => clip(l.replace(/^.*\[API-TYPE\]/, '[API-TYPE]'), 260));

    const req1 = await reqOnce();
    await sleep(800);
    const markers1 = markerGrep(readLog());
    const sawResponses = markers1.some((l) => l.includes('wire=responses'));
    // flip the row to chat_completions via the UI (a PUT), request again, flip back
    await page.reload({ waitUntil: 'domcontentloaded', timeout: 30000 });
    await gotoModelsTab(page);
    await openRowForm(page, MODEL_MAIN);
    await page.click('[data-testid="api-type-chat-completions"]');
    await sleep(150);
    idx = modelResponses.length;
    await page.click('[data-testid="model-form-submit"]');
    await waitModelResponse('PUT', idx);
    await sleep(400);
    const req2 = await reqOnce();
    await sleep(800);
    const markers2 = markerGrep(readLog());
    const sawChat = markers2.some((l) => l.includes('wire=chat_completions'));
    // restore the row to responses
    await page.reload({ waitUntil: 'domcontentloaded', timeout: 30000 });
    await gotoModelsTab(page);
    await openRowForm(page, MODEL_MAIN);
    await page.click('[data-testid="api-type-responses"]');
    await sleep(150);
    idx = modelResponses.length;
    await page.click('[data-testid="model-form-submit"]');
    await waitModelResponse('PUT', idx);
    await sleep(300);

    if (sawResponses && sawChat) {
      record(
        'T10-8',
        'PASS',
        `request-path marker: [API-TYPE] wire=responses on the responses row (request ${req1.status}), wire=chat_completions after the hot flip (request ${req2.status}); upstream is a dead local port, so the request itself fails as expected`,
      );
    } else {
      record(
        'T10-8',
        'NOT-ASSERTED',
        `the [API-TYPE] marker was not observed (responses=${sawResponses}, chat=${sawChat}); request statuses ${req1.status}/${req2.status}; bodies "${req1.body}" / "${req2.body}"; markers seen: [${markers2.slice(-3).join(' | ')}]`,
      );
    }
  }

  RES.timings.totalMs = Date.now() - t0;
  await finish(null, null);
}

// ──────────────────────────────────────────────── failure funnel (M8) ────
// EVERY infra failure (CLI parse, preflight, ports, scratch build, boot)
// exits through fatal() — no path can orphan a process, a port or the
// scratch dir. Every step is null-guarded, so it is safe from the EARLIEST
// failure, before scratchDir / browser / chromeProfileDir / serverChild exist.
// fatal() paths KEEP the scratch (result.json written best-effort for
// forensics). The single BROWSER: line is printed AFTER cleanup resolves, so
// it is the LAST line of output — never a second line from a caller.
async function fatal(msg, code = 2) {
  RES.fatal = msg;
  try {
    if (scratchDir) {
      RES.verdict = 'FAIL';
      RES.exitCode = code;
      RES.assertions = RESULTS.map((r) => ({ id: r.id, verdict: r.verdict, detail: r.detail, at: r.at }));
      fs.writeFileSync(path.join(scratchDir, 'result.json'), JSON.stringify(RES, null, 2) + '\n');
    }
  } catch { /* forensics are best effort */ }
  try { await cleanup(false); } catch { /* hygiene is best effort */ }
  log(`BROWSER: FAIL — ${msg}`); // exactly ONE BROWSER: line, and the last line
  process.exit(code);
}

// ────────────────────────────────────────────────────── final verdict ────
async function finish(forced, forcedExit) {
  if (finishCalled) return; // M9: a second call must not double-exit or double-clean
  finishCalled = true;
  const fails = RESULTS.filter((r) => r.verdict === 'FAIL');
  const blocked = RESULTS.filter((r) => r.verdict === 'BLOCKED-P3');
  let verdict;
  let code;
  if (forced) {
    verdict = forced;
    code = forcedExit === null ? 1 : forcedExit;
  } else if (fails.length === 0 && blocked.length === 0) {
    verdict = 'PASS';
    code = 0;
  } else if (fails.length === 0 && blocked.length > 0) {
    verdict = 'FAIL';
    code = 3;
  } else {
    verdict = 'FAIL';
    code = 1;
  }
  finalVerdict = verdict;
  exitCode = code;

  const resultPath = path.join(scratchDir || '/tmp', 'result.json');
  RES.verdict = verdict;
  RES.exitCode = code;
  RES.assertions = RESULTS.map((r) => ({ id: r.id, verdict: r.verdict, detail: r.detail, at: r.at }));
  try {
    fs.writeFileSync(resultPath, JSON.stringify(RES, null, 2) + '\n');
  } catch (e) {
    note(`could not write result.json: ${String(e && e.message ? e.message : e)}`);
  }
  log(`result.json: ${resultPath}`);

  const bad = RESULTS.filter((r) => r.verdict === 'FAIL' || r.verdict === 'BLOCKED-P3').map((r) => r.id);
  if (verdict === 'PASS') {
    log('BROWSER: PASS');
  } else {
    // M9: exactly ONE BROWSER: line. Assertion failures name the failing ids;
    // a driver error (funnelled here from main().catch with no assertions)
    // carries RES.fatal instead — today that path printed TWO BROWSER lines.
    const why = bad.length ? bad.join(',') : clip(RES.fatal || 'no failing assertion recorded', 200);
    log(`BROWSER: FAIL — ${why}`);
  }
  log(`scratch: ${scratchDir}${verdict === 'PASS' && !KEEP ? ' (wiped on PASS)' : ' (kept)'}`);

  await cleanup(verdict === 'PASS');
  // M9: disarm the watchdog ONLY after cleanup resolved — a wedged cleanup is
  // still caught by hardKill. Immediately before process.exit (no .finally).
  clearTimeout(hardKill);
  process.exit(code);
}

// ───────────────────────────────────────────────────────── hygiene ───────
async function cleanup(passed) {
  // 1) the browser (puppeteer owns its process tree)
  if (browser) {
    try { await browser.close(); } catch { /* already gone */ }
    browser = null;
  }
  // 2) any chromium child that survived — cmdline-verified against OUR profile dir
  if (chromeProfileDir) {
    const killed = killByCmdline(chromeProfileDir);
    if (killed.length) log(`cleanup: terminated ${killed.length} chromium pid(s) matching our --user-data-dir`);
  }
  // 3) the server — cmdline-verified against OUR scratch binary
  if (serverChild && serverChild.pid) {
    let cmd = '';
    try { cmd = fs.readFileSync(`/proc/${serverChild.pid}/cmdline`, 'utf8').replace(/\0/g, ' '); } catch { /* gone */ }
    if (cmd.includes(scratchDir || '@@none@@')) {
      try { serverChild.kill('SIGTERM'); } catch { /* gone */ }
      for (let i = 0; i < 40; i++) {
        if (serverChild.exitCode !== null) break;
        await sleep(100);
      }
      if (serverChild.exitCode === null) {
        try { serverChild.kill('SIGKILL'); } catch { /* gone */ }
      }
      log(`cleanup: server pid ${serverChild.pid} stopped (cmdline verified inside ${scratchDir})`);
    } else {
      log(`cleanup: pid ${serverChild.pid} is NOT our binary — left untouched`);
    }
  }
  // 4) the port must be free again
  await sleep(300);
  const busy = await portBusy(PORT);
  log(`cleanup: port ${PORT} ${busy ? 'STILL BUSY' : 'free'}`);
  // 5) wipe the scratch only on PASS (and never when --keep was asked for)
  if (passed && !KEEP && scratchDir) {
    try {
      fs.rmSync(scratchDir, { recursive: true, force: true });
      log('cleanup: scratch tree/binary/home wiped');
    } catch (e) {
      note(`scratch wipe failed: ${String(e && e.message ? e.message : e)}`);
    }
  }
}

// hard self-timeout (300 s). The event loop may be wedged — this callback must
// stay SYNCHRONOUS (no await): SIGKILL our server + chromium, best-effort-close
// the browser, print the server.log tail, wipe the scratch, then ONE final line.
const hardKill = setTimeout(() => {
  // 1) forensics FIRST (before the wipe) — dummy creds only, never a secret value
  if (scratchDir) {
    try {
      const tail = fs.readFileSync(path.join(scratchDir, 'server.log'), 'utf8').split('\n').slice(-20).join('\n');
      log('--- server.log tail (last 20 lines) ---');
      log(tail);
    } catch { /* no log yet */ }
  }
  // 2) best-effort browser close (fire-and-forget: cannot await in a wedged loop)
  if (browser) {
    try { browser.close().catch(() => {}); } catch { /* already gone */ }
  }
  // 3) synchronous SIGKILL of OUR server + chromium (cmdline-verified)
  try {
    if (serverChild && serverChild.pid) {
      const cmd = (() => { try { return fs.readFileSync(`/proc/${serverChild.pid}/cmdline`, 'utf8').replace(/\0/g, ' '); } catch { return ''; } })();
      if (cmd.includes(scratchDir || '@@none@@')) { try { serverChild.kill('SIGKILL'); } catch { /* gone */ } }
    }
    if (chromeProfileDir) killByCmdline(chromeProfileDir, 'SIGKILL');
  } catch { /* best effort */ }
  // 4) the port must be checked too — synchronous /dev/tcp probe (no await)
  try {
    const chk = spawnSync('bash', ['-c', `(exec 3<>/dev/tcp/127.0.0.1/${PORT}) 2>/dev/null && echo BUSY || echo FREE`], { encoding: 'utf8', timeout: 5000 });
    log(`cleanup: port ${PORT} ${(chk.stdout || '').trim() || 'UNKNOWN'} (watchdog, sync probe)`);
  } catch { /* best effort */ }
  // 5) SAME scratch wipe cleanup uses on PASS — the watchdog keeps no forensics
  if (!KEEP && scratchDir) {
    try { fs.rmSync(scratchDir, { recursive: true, force: true }); } catch { /* best effort */ }
  }
  log('BROWSER: FAIL — self-timeout (300s)'); // the FINAL line
  process.exit(124);
}, SELF_TIMEOUT_MS);

// M9: driver errors funnel through finish (ONE BROWSER: line) and the catch
// RETURNS finish's promise — the chain must not resolve before cleanup completes.
// No .finally: the watchdog is cleared inside finish, only after cleanup resolved.
main().catch((e) => {
  RES.fatal = clip(String(e && e.stack ? e.stack : e), 1200);
  return finish('FAIL', 1);
});
