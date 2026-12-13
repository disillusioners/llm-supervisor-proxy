#!/usr/bin/env node
// phase3-browser.mjs — Phase-3 gate leg LBROWSER (AC-01e / AC-11 / AC-12a)
// credential-group shares: REAL browser leg on the ephemeral hermetic instance.
// Dictated zero-install recipe: playwright-core by ABSOLUTE import, cached chromium by
// executablePath. NO dump-dom, NO networkidle (SPA is SSE-driven) — waitForSelector only.
// stdout carries EXACTLY ONE line: BROWSER: PASS|FAIL|UNAVAILABLE — <evidence>.
// NOTE: this file deliberately uses string CONCATENATION only (no JS template literals):
// the authoring channel strips simple  interpolations.
// Exit: 0 PASS · 1 FAIL · 3 UNAVAILABLE · 124 self-timeout (240s).

import { chromium } from '/home/nea/ensemble-src/frontend/node_modules/playwright-core/index.mjs';
import fs from 'node:fs';
import path from 'node:path';

const BASE = (process.env.BASE_URL || 'http://127.0.0.1:14531').replace(/\/+$/, '');
const WT = '/home/nea/Code/opensource-projects/llm-supervisor-proxy-wt-cred-group-weight';
const SHOTS = path.join(WT, '.agents/tester/RESULTS');
const SELF_TIMEOUT_MS = 240000;
const CHROMIUM = [
  '/home/nea/.cache/ms-playwright/chromium-1223/chrome-linux64/chrome',
  '/home/nea/.cache/puppeteer/chrome/linux-158.0.8127.88/chrome-linux64/chrome',
];

const GID = 'browser-leg-grp';
const CREDS = ['browser-leg-cred-a', 'browser-leg-cred-b', 'browser-leg-cred-c'];
const MEMBERS = [CREDS[0], CREDS[1]];
const MODEL_ID = 'browser-leg-model';
const RENAMED = 'Browser Leg Renamed';
const WANT = {};
WANT[CREDS[0]] = 60;
WANT[CREDS[1]] = 40;

const SEL = {
  tabCred: 'button[data-tab-id="credentials"]',
  tabModels: 'button:has-text("Models"):not(:has-text("ImgGen")):not(:has-text("Image")):not(:has-text("Decision")):not(:has-text("Group"))',
  subGroups: '[data-testid="credential-groups-tab-groups"]',
  groupsList: '[data-testid="credential-groups-list"]',
  editGroup: '[data-testid="credential-group-edit-' + GID + '"]',
  share: function (i) { return '[data-testid="credential-group-member-share-input-' + i + '"]'; },
  allShares: '[data-testid^="credential-group-member-share-input-"]',
  modeNote: '[data-testid="credential-group-shares-mode-note"]',
  clearNote: '[data-testid="credential-group-shares-clear-note"]',
  clearBtn: '[data-testid="credential-group-shares-clear"]',
  formErr: '[data-testid="credential-group-form-error"]',
  nameInput: 'input[placeholder="e.g., OpenAI Pool"]',
  saveBtn: 'button:has-text("Save Changes")',
  dist: function (i) { return '[data-testid="credential-row-group-distribution-' + i + '"]'; },
  modelSubmit: '[data-testid="model-form-submit"]',
};

fs.mkdirSync(SHOTS, { recursive: true });
const results = [];
const shots = [];
const consoleErrors = [];
const notFound = [];
const T0 = Date.now();
const log = function () { console.error.apply(console, ['[' + ((Date.now() - T0) / 1000).toFixed(1) + 's]'].concat(Array.prototype.slice.call(arguments))); };
const clip = function (s, n) { return String(s === undefined || s === null ? '' : s).replace(/\s+/g, ' ').trim().slice(0, n || 400); };
function check(id, desc, pass, evidence) {
  const ev = clip(evidence, 420);
  results.push({ id: id, desc: desc, pass: !!pass, evidence: ev });
  log('[' + (pass ? 'PASS' : 'FAIL') + '] ' + id + ' ' + desc + ' :: ' + ev);
  return !!pass;
}
function emit(line) { fs.writeSync(1, line + '\n'); }

async function api(method, p, body) {
  const r = await fetch(BASE + p, {
    method: method,
    headers: { 'content-type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await r.text();
  let json = null;
  try { json = JSON.parse(text); } catch (e) { /* non-JSON */ }
  return { status: r.status, ok: r.ok, text: text, json: json };
}
function unwrapGroup(j) {
  if (!j || typeof j !== 'object') return j;
  if (Array.isArray(j)) return null;
  if ('members' in j || 'member_shares' in j) return j;
  const ks = ['group', 'data', 'credential_group'];
  for (let i = 0; i < ks.length; i++) {
    const v = j[ks[i]];
    if (v && typeof v === 'object') { const u = unwrapGroup(v); if (u) return u; }
  }
  return j;
}
function sharesOf(g) { return (g && g.member_shares && typeof g.member_shares === 'object') ? g.member_shares : null; }
function noShares(s) { return !s || Object.keys(s).length === 0; }
function sameShares(s, want) {
  if (!s) return false;
  const a = Object.keys(s).length, b = Object.keys(want).length;
  if (a !== b) return false;
  return Object.keys(want).every(function (k) { return Number(s[k]) === want[k]; });
}
async function getGroup() {
  const r = await api('GET', '/fe/api/credential-groups/' + GID);
  const raw = r.text;
  let g = null;
  try { g = unwrapGroup(JSON.parse(raw)); } catch (e) { /* ignore */ }
  return { status: r.status, raw: raw, g: g };
}
async function tryCandidates(kind, list) {
  const errs = [];
  for (let i = 0; i < list.length; i++) {
    const r = await api('POST', list[i].path, list[i].body);
    log('[seed:' + kind + '] candidate ' + (i + 1) + '/' + list.length + ' (' + list[i].label + ') -> ' + r.status + ' ' + clip(r.text, 300));
    if (r.ok) return { res: r, idx: i, errs: errs };
    errs.push('#' + (i + 1) + ' ' + list[i].label + ' -> ' + r.status + ' ' + clip(r.text, 260));
  }
  return { res: null, idx: -1, errs: errs };
}
async function seed() {
  const trail = [];
  for (let i = 0; i < CREDS.length; i++) {
    const id = CREDS[i];
    const r = await api('POST', '/fe/api/credentials', { id: id, name: id, provider: 'openai', api_key: 'sk-browser-leg-dummy', base_url: 'http://127.0.0.1:19994/v1' });
    trail.push('cred ' + id + ' -> ' + r.status);
    if (!r.ok) throw new Error('credential seed failed: ' + id + ' -> ' + r.status + ' ' + clip(r.text, 260));
  }
  const ref = { credential_id: '', group_id: GID, weight: 50, position: 0 };
  const g = await tryCandidates('group', [
    { label: 'flat+provider', path: '/fe/api/credential-groups', body: { id: GID, name: 'Browser Leg Group', provider: 'openai', members: MEMBERS } },
    { label: 'flat+strategy', path: '/fe/api/credential-groups', body: { id: GID, name: 'Browser Leg Group', provider: 'openai', members: MEMBERS, strategy: 'round_robin' } },
    { label: 'flat+enabled', path: '/fe/api/credential-groups', body: { id: GID, name: 'Browser Leg Group', provider: 'openai', members: MEMBERS, enabled: true } },
    { label: 'flat-no-provider', path: '/fe/api/credential-groups', body: { id: GID, name: 'Browser Leg Group', members: MEMBERS } }
  ]);
  if (!g.res) throw new Error('group seed failed: ' + g.errs.join(' | '));
  trail.push('group=cand#' + (g.idx + 1));
  const m = await tryCandidates('model', [
    { label: 'internal_model+group_ref', path: '/fe/api/models', body: { id: MODEL_ID, name: MODEL_ID, enabled: true, internal_model: 'gpt-4o-mini', credentials: [ref] } },
    { label: 'internal_model+internal+group_ref', path: '/fe/api/models', body: { id: MODEL_ID, name: MODEL_ID, enabled: true, internal: true, internal_model: 'gpt-4o-mini', credentials: [ref] } },
    { label: 'internal_model+model+group_ref', path: '/fe/api/models', body: { id: MODEL_ID, name: MODEL_ID, enabled: true, internal_model: 'gpt-4o-mini', model: 'gpt-4o-mini', credentials: [ref] } },
    { label: 'internal_model+direct_cred_fallback', path: '/fe/api/models', body: { id: MODEL_ID, name: MODEL_ID, enabled: true, internal_model: 'gpt-4o-mini', credentials: [{ credential_id: CREDS[0], weight: 50, position: 0 }] } }
  ]);
  if (!m.res) throw new Error('model seed failed: ' + m.errs.join(' | '));
  trail.push('model=cand#' + (m.idx + 1));
  const got = await getGroup();
  got.trail = trail.join(' | ');
  return got;
}

async function shot(page, name) {
  const file = path.join(SHOTS, 'cred-group-weight-' + name + '.png');
  await page.screenshot({ path: file, fullPage: false });
  shots.push(file);
  log('[shot] ' + file);
}
async function openGroupForm(page) {
  await page.locator(SEL.editGroup).first().click();
  await page.waitForSelector(SEL.share(0), { state: 'visible', timeout: 15000 });
  await page.waitForSelector(SEL.nameInput, { state: 'visible', timeout: 15000 });
}
async function readShares(page) {
  // Soft read of EVERY share input (attached, short timeout). Returns [] when none are attached; the caller decides what that means.
  const out = [];
  try {
    await page.waitForSelector(SEL.allShares, { state: 'attached', timeout: 4000 });
    const l = page.locator(SEL.allShares);
    const n = await l.count();
    for (let i = 0; i < n; i++) { out.push(await l.nth(i).inputValue({ timeout: 4000 })); }
  } catch (e) { log('[shares] share inputs unreadable: ' + clip(e && e.message ? e.message : e, 160)); }
  return out;
}
async function saveAndClose(page) {
  await page.locator(SEL.saveBtn).first().click();
  try {
    await page.waitForSelector(SEL.share(0), { state: 'hidden', timeout: 15000 });
  } catch (e) {
    const err = await page.locator(SEL.formErr).first().innerText().catch(function () { return '(no form error element)'; });
    throw new Error('form did not close after save: ' + clip(err, 300));
  }
  await page.waitForSelector(SEL.editGroup, { state: 'visible', timeout: 15000 });
}
async function openSettings(page) {
  if ((await page.locator(SEL.tabCred).count()) > 0 && await page.locator(SEL.tabCred).first().isVisible()) { log('[nav] settings surface already open'); return; }
  const cands = [
    'button[aria-label="Settings"]', 'button[title="Settings"]', 'button[aria-label*="setting" i]', 'button[title*="setting" i]',
    'a[href*="settings" i]', 'button:has-text("Settings")', 'a:has-text("Settings")', '[data-testid*="setting" i]',
    'header button:last-child', 'nav button:last-child'
  ];
  for (let i = 0; i < cands.length; i++) {
    const l = page.locator(cands[i]);
    if ((await l.count()) === 0) continue;
    try {
      await l.first().click();
      await page.waitForSelector(SEL.tabCred, { state: 'visible', timeout: 8000 });
      log('[nav] settings opened via ' + cands[i]);
      return;
    } catch (e) { log('[nav] candidate failed: ' + cands[i]); }
  }
  const routes = [BASE + '/ui/settings', BASE + '/ui/#settings', BASE + '/ui/settings/'];
  for (let i = 0; i < routes.length; i++) {
    try {
      await page.goto(routes[i], { waitUntil: 'load', timeout: 15000 });
      await page.waitForTimeout(800);
      if ((await page.locator(SEL.tabCred).count()) > 0) { log('[nav] settings opened via route ' + routes[i]); return; }
    } catch (e) { log('[nav] route failed: ' + routes[i]); }
  }
  const btns = await page.evaluate(function () {
    const els = Array.prototype.slice.call(document.querySelectorAll('header button, header a, button, a')).slice(0, 40);
    return els.map(function (e) {
      return e.tagName + '[aria=' + (e.getAttribute('aria-label') || '') + '|title=' + (e.getAttribute('title') || '') + '|testid=' + (e.getAttribute('data-testid') || '') + '|text=' + (e.textContent || '').trim().slice(0, 20) + ']';
    }).join(' ');
  });
  throw new Error('settings surface not reachable; controls: ' + clip(btns, 1100));
}
async function openCredentialsGroups(page) {
  await page.click(SEL.tabCred);
  await page.waitForSelector(SEL.subGroups, { state: 'visible', timeout: 20000 });
  await page.click(SEL.subGroups);
  await page.waitForSelector(SEL.editGroup, { state: 'visible', timeout: 20000 });
}
async function openModelForm(page) {
  // models tab carries NO data-tab-id (SettingsPage.tsx: only imggen_models/decision_models/credentials do): role+exact-name first, text-chain fallback
  const modelsTab = page.getByRole('button', { name: 'Models', exact: true });
  if ((await modelsTab.count()) > 0) { await modelsTab.first().click(); } else { await page.click(SEL.tabModels); }
  try {
    await page.waitForSelector('text=' + MODEL_ID, { state: 'visible', timeout: 20000 });
  } catch (e) {
    const bodyTxt = await page.locator('body').innerText().catch(function () { return '(no body text)'; });
    throw new Error('seeded model not visible in the models tab; body: ' + clip(bodyTxt, 900));
  }
  let btn = null, via = '';
  const cands = ['button[title*="Edit" i]', 'button[aria-label*="Edit" i]'];
  for (let i = 0; i < cands.length; i++) {
    const l = page.locator(cands[i]);
    if ((await l.count()) > 0) { btn = l.first(); via = cands[i]; break; }
  }
  if (!btn) {
    const l = page.getByRole('button', { name: /edit/i });
    if ((await l.count()) > 0) { btn = l.first(); via = 'role=button name~/edit/i'; }
  }
  if (!btn) {
    const html = await page.evaluate(function (id) {
      const el = Array.prototype.slice.call(document.querySelectorAll('*')).find(function (e) { return e.children.length === 0 && (e.textContent || '').trim() === id; });
      const row = el ? el.closest('tr, li, ul, div') : null;
      return row ? row.outerHTML.slice(0, 2500) : 'row-not-found';
    }, MODEL_ID);
    throw new Error('model edit button not found; first row html: ' + clip(html, 700));
  }
  log('[locator] model edit button via: ' + via);
  const groupsGet = page.waitForResponse(function (r) { return r.url().indexOf('/fe/api/credential-groups') >= 0 && r.request().method() === 'GET'; }, { timeout: 8000 }).catch(function () { return null; });
  await btn.click();
  await page.waitForSelector(SEL.modelSubmit, { state: 'visible', timeout: 20000 });
  const seen = await groupsGet;
  if (!seen) await page.waitForTimeout(2000);
  log('[locator] model form open; groups GET observed: ' + (seen ? 'yes' : 'no (2s settle)'));
}

const timer = setTimeout(function () {
  const passed = results.filter(function (r) { return r.pass; }).length;
  emit('BROWSER: FAIL — TIMEOUT: harness self-timeout ' + (SELF_TIMEOUT_MS / 1000) + 's exceeded (' + passed + '/' + results.length + ' assertions passed before timeout)');
  process.exit(124);
}, SELF_TIMEOUT_MS);

let browser = null, exe = '';
const launchErrs = [];
for (let i = 0; i < CHROMIUM.length; i++) {
  const c = CHROMIUM[i];
  if (!fs.existsSync(c)) { launchErrs.push(c + ': not present'); log('[launch] ' + launchErrs[launchErrs.length - 1]); continue; }
  try {
    browser = await chromium.launch({ executablePath: c, headless: true, args: ['--no-sandbox', '--disable-dev-shm-usage', '--disable-gpu'] });
    exe = c;
    break;
  } catch (e) { launchErrs.push(c + ': ' + clip(e && e.message ? e.message : e, 220)); log('[launch] ' + launchErrs[launchErrs.length - 1]); }
}
if (!browser) {
  clearTimeout(timer);
  emit('BROWSER: UNAVAILABLE — chromium launch failed for every dictated executable: ' + launchErrs.join(' | '));
  process.exit(3);
}

let verdict = 'FAIL';
let evidence = '';
let noteText = '';
try {
  const ctx = await browser.newContext({ viewport: { width: 1366, height: 1000 } });
  const page = await ctx.newPage();
  page.setDefaultTimeout(15000);
  page.on('console', function (m) { if (m.type() === 'error' && consoleErrors.length < 5) consoleErrors.push(clip(m.text(), 200)); });
  page.on('pageerror', function (e) { if (consoleErrors.length < 5) consoleErrors.push('pageerror: ' + clip(String(e), 200)); });
  page.on('response', function (r) { if (r.status() === 404 && notFound.length < 8) { notFound.push(r.url()); log('[404] ' + r.url()); } });

  try {
    const seeded = await seed();
    check('seed', 'seed 3 credentials + group(2 members, NO shares) + model(group ref) via admin API', seeded.status === 200 && noShares(sharesOf(seeded.g)), seeded.trail + ' || GET group: HTTP ' + seeded.status + ' ' + clip(seeded.raw, 200));
  } catch (e) {
    check('seed', 'seed via admin API', false, e && e.message ? e.message : e);
    throw e;
  }

  await page.goto(BASE + '/ui/', { waitUntil: 'load', timeout: 30000 });
  await page.waitForTimeout(800);
  await openSettings(page);
  const ua = await page.evaluate(function () { return navigator.userAgent; });
  check('11-1', 'real Chromium driven (absolute-import playwright-core, cached executablePath, waitForSelector only)', true, 'exe=' + exe + ' ua=' + clip(ua, 120));
  await openCredentialsGroups(page);
  await shot(page, '00-groups-list-before-open');

  try {
    await openGroupForm(page);
    await page.waitForTimeout(300);
    const cnt = await page.locator(SEL.allShares).count();
    const ty0 = await page.getAttribute(SEL.share(0), 'type');
    const ty1 = await page.getAttribute(SEL.share(1), 'type');
    check('01e-1', 'per-member share inputs exist (one per member) and are type=number', cnt === 2 && ty0 === 'number' && ty1 === 'number', 'count=' + cnt + ' type0=' + ty0 + ' type1=' + ty1);
    const v0i = await page.inputValue(SEL.share(0));
    const v1i = await page.inputValue(SEL.share(1));
    const noteBefore = await page.locator(SEL.modeNote).count();
    const clearBefore = await page.locator(SEL.clearBtn).count();
    await shot(page, '01-group-form-initial-no-shares');
    check('01e-3', 'mode note ABSENT while no share is set (iff)', noteBefore === 0, 'modeNote count=' + noteBefore + '; initial inputs="' + v0i + '"/"' + v1i + '"');
    check('01e-7', 'clear affordance ABSENT while no shares are set or stored (iff)', clearBefore === 0, 'clear button count=' + clearBefore);
    await page.fill(SEL.share(0), '60');
    await page.fill(SEL.share(1), '40');
    const v0 = await page.inputValue(SEL.share(0));
    const v1 = await page.inputValue(SEL.share(1));
    check('01e-2', 'share inputs accept typed integers 60/40', v0 === '60' && v1 === '40', 'input0="' + v0 + '" input1="' + v1 + '"');
    await page.waitForSelector(SEL.modeNote, { state: 'visible', timeout: 5000 });
    noteText = clip(await page.locator(SEL.modeNote).first().innerText());
    await shot(page, '02-shares-typed-60-40-mode-note');
    check('01e-4', 'mode note PRESENT once shares are set (iff)', (await page.locator(SEL.modeNote).count()) === 1, 'modeNote="' + noteText + '"');
    await saveAndClose(page);
    await shot(page, '03-after-save-list');
    const g1 = await getGroup();
    check('01e-5', 'save -> GET /fe/api/credential-groups/{id} carries member_shares 60/40', g1.status === 200 && sameShares(sharesOf(g1.g), WANT), 'HTTP ' + g1.status + ' member_shares=' + clip(JSON.stringify(sharesOf(g1.g)), 120));
    await openGroupForm(page);
    await page.waitForTimeout(300);
    const r0 = await page.inputValue(SEL.share(0));
    const r1 = await page.inputValue(SEL.share(1));
    const clearVis = await page.locator(SEL.clearBtn).first().isVisible().catch(function () { return false; });
    const clearTxt = clearVis ? clip(await page.locator(SEL.clearBtn).first().innerText()) : '(absent)';
    await shot(page, '04-reopened-60-40-clear-visible');
    check('01e-6', 'reopen -> share inputs show the stored 60/40', r0 === '60' && r1 === '40', 'input0="' + r0 + '" input1="' + r1 + '"');
    check('01e-9', 'clear affordance VISIBLE when stored shares exist', clearVis, 'visible=' + clearVis + ' text="' + clearTxt + '"');
  } catch (e) {
    check('A', 'phase A (open form / share inputs / mode note iff / save / GET / reopen) ran without exception', false, e && e.message ? e.message : e);
  }

  try {
    const body = clip(await page.locator('body').innerText(), 20000);
    const iRestart = body.search(/no restart/i);
    const iGe2 = body.search(/resolves to >=2 credentials/);
    const iN1 = body.indexOf('only ONE unparked member collapses');
    const iUnit = body.toLowerCase().indexOf('unit semantics');
    const iSem = body.indexOf('total share becomes the model ref weight');
    await page.locator('text=No restart:').first().scrollIntoViewIfNeeded().catch(function () {});
    await shot(page, '05-operator-help-text');
    check('12a-1', 'operator note: "no restart" wording present in the rendered form', iRestart >= 0, iRestart >= 0 ? '"' + clip(body.slice(Math.max(0, iRestart - 12), iRestart + 105)) + '"' : 'phrase "no restart" NOT found in rendered text');
    check('12a-2', 'operator note: n==1 note present', iN1 >= 0 && iGe2 >= 0, iN1 >= 0 ? '"' + clip(body.slice(Math.max(0, iGe2 - 5), iN1 + 62)) + '"' : 'n==1 note NOT found');
    check('12a-3', 'operator note: setting shares switches the group to unit semantics (total share becomes the model ref weight, was ref x N)', iSem >= 0, 'semantic phrase present=' + (iSem >= 0) + '; literal "unit semantics" present=' + (iUnit >= 0) + '; modeNote="' + noteText + '"');
  } catch (e) {
    check('B', 'phase B (operator notes) ran without exception', false, e && e.message ? e.message : e);
  }

  try {
    await page.fill(SEL.nameInput, RENAMED);
    const before = [await page.inputValue(SEL.share(0)), await page.inputValue(SEL.share(1))];
    await saveAndClose(page);
    await shot(page, '06-rename-only-saved');
    const g2 = await getGroup();
    const name2 = g2.g && g2.g.name ? g2.g.name : '(none)';
    check('01e-8', 'rename-only save -> PUT round-trips shares untouched (GET re-check: name changed, shares still 60/40)', g2.status === 200 && name2 === RENAMED && sameShares(sharesOf(g2.g), WANT), 'HTTP ' + g2.status + ' name="' + name2 + '" member_shares=' + clip(JSON.stringify(sharesOf(g2.g)), 120) + ' (inputs before save: ' + before.join('/') + ')');
  } catch (e) {
    check('C', 'phase C (rename-only round-trip) ran without exception', false, e && e.message ? e.message : e);
  }

  try {
    await openModelForm(page);
    await page.waitForSelector(SEL.dist(0), { state: 'visible', timeout: 15000 });
    const dist = clip(await page.locator(SEL.dist(0)).first().innerText());
    await page.locator(SEL.dist(0)).first().scrollIntoViewIfNeeded().catch(function () {});
    await shot(page, '07-model-form-group-distribution');
    const okA = /cred-a\s+60(\.0+)?%\s*\[60\/100\]/.test(dist);
    const okB = /cred-b\s+40(\.0+)?%\s*\[40\/100\]/.test(dist);
    check('12a-4', 'model form group-ref row shows credential-row-group-distribution-0 with the distribution text', okA && okB && dist.indexOf('× shares ⇒') >= 0, '"' + dist + '"');
  } catch (e) {
    check('D', 'phase D (model form distribution line) ran without exception', false, e && e.message ? e.message : e);
  }

  try {
    await openCredentialsGroups(page);
    await openGroupForm(page);
    await page.waitForTimeout(300);
    const vis = await page.locator(SEL.clearBtn).first().isVisible().catch(function () { return false; });
    check('01e-9b', 'clear affordance VISIBLE on reopen with stored shares (pre-clear, second confirmation)', vis, 'visible=' + vis);
    // CLEAR has TWO contracts in CredentialGroupForm.tsx — assert each on its real path:
    //  (1) clear-note (credential-group-shares-clear-note, :348) renders iff hasStoredShares AND no share is set -> MANUAL blank path;
    //  (2) the Clear-all-shares button (:357, handleClearShares :256) awaits onSave({member_shares:{}}) and the form closes on that save —
    //      an immediate save, so the note is unobservable after the click (run2 DOM evidence: form unmounted, 0 share testids).
    let noteShown = true;
    try {
      await page.locator(SEL.share(0)).first().fill('');
      await page.locator(SEL.share(1)).first().fill('');
      await page.waitForSelector(SEL.clearNote, { state: 'visible', timeout: 8000 });
    } catch (err) { noteShown = false; }
    const noteAfter = await page.locator(SEL.modeNote).count();
    const clearNoteN = await page.locator(SEL.clearNote).count();
    const clearNote = clearNoteN > 0 ? clip(await page.locator(SEL.clearNote).first().innerText()) : '(absent)';
    const vals = await readShares(page);
    const clearBtnAfter = await page.locator(SEL.clearBtn).count();
    if (!noteShown) {
      const domIds = await page.evaluate(function () {
        return Array.prototype.slice.call(document.querySelectorAll('[data-testid]'))
          .filter(function (e) { var t = e.getAttribute('data-testid'); return t.indexOf('share') >= 0 || t.indexOf('group-form') >= 0 || t.indexOf('member') >= 0; })
          .map(function (e) { return e.getAttribute('data-testid') + (e.offsetParent === null ? '(hidden)' : ''); })
          .join(' ') || '(no share/group-form/member testids in DOM)';
      }).catch(function () { return '(dom dump failed)'; });
      log('[clear-note DOM evidence] note not visible 8s after blanking every input; testids=' + clip(domIds, 700) + ' clearBtn-after=' + clearBtnAfter + ' inputs=' + vals.join('/') + ' modeNote=' + noteAfter);
    }
    await shot(page, '08-manual-blank-clear-note');
    check('01e-10', 'blank every share input over stored shares -> clear-note shown (manual path), inputs blank, mode note gone', noteShown && vals.length > 0 && vals.every(function (v) { return v === ''; }) && noteAfter === 0, 'inputs="' + vals.join('/') + '" (n=' + vals.length + ') modeNote count=' + noteAfter + ' clearNote count=' + clearNoteN + ' text="' + clearNote + '" clearBtn-after=' + clearBtnAfter);
    await page.locator(SEL.clearBtn).first().click();
    let closedByClick = true;
    try { await page.waitForSelector(SEL.editGroup, { state: 'visible', timeout: 15000 }); } catch (err) { closedByClick = false; }
    const formOpen = (await page.locator(SEL.saveBtn).count()) > 0;
    const inputsAfter = await page.locator(SEL.allShares).count();
    await shot(page, '08b-clear-clicked-form-closed');
    check('01e-10b', 'click Clear all shares -> immediate save closes the form (handleClearShares), no share inputs left', closedByClick && !formOpen && inputsAfter === 0, 'group list visible=' + closedByClick + ' saveBtn present=' + formOpen + ' share inputs=' + inputsAfter);
    if ((await page.locator(SEL.saveBtn).count()) > 0) {
      try { await saveAndClose(page); } catch (err) {
        const closedAny = await page.locator(SEL.editGroup).first().isVisible().catch(function () { return false; });
        if (!closedAny) throw err;
        log('[clear] save raced the clear: form already closed — ' + clip(err && err.message ? err.message : err, 120));
      }
    } else {
      log('[clear] form closed by the clear click itself (no Save button) — clear treated as persisted; GET verifies');
    }
    const g3 = await getGroup();
    const s3 = sharesOf(g3.g);
    const rawHasKey = /"member_shares"\s*:/.test(g3.raw);
    await shot(page, '09-after-clear-list');
    check('01e-11', 'save after clear -> GET no longer carries member_shares (key removed)', g3.status === 200 && !rawHasKey && noShares(s3), 'HTTP ' + g3.status + ' rawHasKey=' + rawHasKey + ' member_shares=' + clip(JSON.stringify(s3), 80) + ' raw=' + clip(g3.raw, 200));
    await openGroupForm(page);
    await page.waitForTimeout(300);
    const v = await readShares(page);
    const cAfter = await page.locator(SEL.clearBtn).count();
    const nAfter = await page.locator(SEL.modeNote).count();
    await shot(page, '10-after-clear-reopened-blank');
    check('01e-12', 'reopen after clear -> inputs blank, no mode note, no clear affordance', v.every(function (x) { return x === ''; }) && cAfter === 0 && nAfter === 0, 'inputs="' + v.join('/') + '" clearBtn count=' + cAfter + ' modeNote count=' + nAfter);
    await page.locator('button:has-text("Cancel")').first().click().catch(function () {});
  } catch (e) {
    check('E', 'phase E (clear affordance + clear round-trip) ran without exception', false, e && e.message ? e.message : e);
  }

  try {
    await openModelForm(page);
    await page.waitForTimeout(500);
    const n = await page.locator(SEL.dist(0)).count();
    await shot(page, '11-model-form-after-clear-no-distribution');
    check('12a-5', 'model form renders NO distribution line once shares are cleared', n === 0, 'credential-row-group-distribution-0 count=' + n);
  } catch (e) {
    check('F', 'phase F (model form after clear) ran without exception', false, e && e.message ? e.message : e);
  }

  const passed = results.filter(function (r) { return r.pass; }).length;
  const failedIds = results.filter(function (r) { return !r.pass; }).map(function (r) { return r.id; });
  verdict = failedIds.length ? 'FAIL' : 'PASS';
  evidence = (notFound.length ? 'http404=[' + notFound.slice(0, 3).join(',') + '] ' : '') + passed + '/' + results.length + ' assertions passed' + (failedIds.length ? '; FAILED: ' + failedIds.join(',') : '') + '; chromium=' + exe.replace('/chrome-linux64/chrome', '') + '; shots=' + shots.length + '; consoleErrors=' + consoleErrors.length;
  if (consoleErrors.length) log('[console errors] ' + consoleErrors.join(' || '));
  await ctx.close().catch(function () {});
} catch (e) {
  const passed = results.filter(function (r) { return r.pass; }).length;
  verdict = 'FAIL';
  evidence = (notFound.length ? 'http404=[' + notFound.slice(0, 3).join(',') + '] ' : '') + 'aborted: ' + clip(e && e.message ? e.message : e, 320) + ' (' + passed + '/' + results.length + ' assertions passed)' + (consoleErrors.length ? '; consoleErrors: ' + clip(consoleErrors.join(' || '), 200) : '');
} finally {
  clearTimeout(timer);
  if (browser) await browser.close().catch(function () {});
}
emit('BROWSER: ' + verdict + ' — ' + evidence);
process.exit(verdict === 'PASS' ? 0 : 1);
