#!/usr/bin/env bun
/**
 * TailConnect Live End-to-End Browser <-> Real Go Daemon Verification
 *
 * Zero external dependencies: boots the real compiled `bin/tailassist-agent`
 * daemon in an isolated temp data directory on an ephemeral loopback port,
 * launches headless Chromium over Chrome DevTools Protocol (CDP), and exercises
 * real end-to-end flows across the embedded React UI, signaling WebSockets,
 * Pion WebRTC PeerConnection, clipboard sync, SHA-256 file transfers, Panic
 * Cut, and runtime security boundaries.
 */

import { spawn } from 'node:child_process';
import { createHash } from 'node:crypto';
import { existsSync, mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

const REPO_ROOT = resolve(import.meta.dir ?? import.meta.dirname, '..');
const AGENT_BIN = process.env.TAILASSIST_E2E_BIN || join(REPO_ROOT, 'bin', 'tailassist-agent');

function findChromeBinary() {
  const candidates = [
    process.env.CHROME_BIN,
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
  ].filter(Boolean);
  for (const bin of candidates) {
    if (existsSync(bin)) return bin;
  }
  throw new Error(
    `No Chrome/Chromium binary found (checked ${candidates.join(', ')}). Set CHROME_BIN to run live E2E.`,
  );
}

function reservePort() {
  return new Promise((resolvePort, reject) => {
    const srv = createServer();
    srv.unref();
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address();
      const port = typeof addr === 'object' && addr ? addr.port : 0;
      srv.close(() => resolvePort(port));
    });
  });
}

async function waitUntil(fn, timeoutMs = 15000, label = 'condition', signal) {
  const deadline = Date.now() + timeoutMs;
  let lastErr;
  while (Date.now() < deadline) {
    signal?.throwIfAborted();
    try {
      const val = await fn();
      if (val) return val;
    } catch (err) {
      lastErr = err;
    }
    await new Promise((r) => setTimeout(r, 75));
  }
  throw new Error(
    `Timed out waiting for ${label} after ${timeoutMs}ms${lastErr ? `: ${lastErr.message}` : ''}`,
  );
}

class CDPClient {
  constructor(wsURL) {
    this.wsURL = wsURL;
    this.nextId = 1;
    this.pending = new Map();
    this.listeners = new Map();
  }

  connect() {
    return new Promise((resolveConn, reject) => {
      this.ws = new WebSocket(this.wsURL);
      this.ws.addEventListener('open', () => resolveConn());
      this.ws.addEventListener('error', (err) => reject(err));
      this.ws.addEventListener('message', (ev) => {
        const msg = JSON.parse(String(ev.data));
        if (msg.id) {
          const entry = this.pending.get(msg.id);
          if (entry) {
            this.pending.delete(msg.id);
            if (msg.error) {
              entry.reject(new Error(`CDP ${entry.method}: ${msg.error.message}`));
            } else {
              entry.resolve(msg.result);
            }
          }
        } else if (msg.method) {
          const set = this.listeners.get(msg.method);
          if (set) {
            for (const fn of set) fn(msg.params);
          }
        }
      });
    });
  }

  on(method, fn) {
    if (!this.listeners.has(method)) this.listeners.set(method, new Set());
    this.listeners.get(method).add(fn);
  }

  send(method, params = {}) {
    return new Promise((resolveReq, reject) => {
      const id = this.nextId++;
      this.pending.set(id, { resolve: resolveReq, reject, method });
      this.ws.send(JSON.stringify({ id, method, params }));
    });
  }

  async evalJS(expression, userGesture = false) {
    const res = await this.send('Runtime.evaluate', {
      expression,
      awaitPromise: true,
      returnByValue: true,
      userGesture,
    });
    if (res.exceptionDetails) {
      throw new Error(
        `Page exception: ${res.exceptionDetails.text} ${res.exceptionDetails.exception?.description ?? ''}`,
      );
    }
    return res.result?.value;
  }

  close() {
    try {
      this.ws?.close();
    } catch {}
  }
}

async function waitForCDPPort(proc, stderrChunks) {
  const deadline = Date.now() + 15000;
  while (Date.now() < deadline) {
    const joined = stderrChunks.join('');
    const match = joined.match(/DevTools listening on (ws:\/\/[^\s]+)/);
    if (match) return match[1];
    if (proc.exitCode !== null) {
      throw new Error(`Chrome exited early (${proc.exitCode}): ${joined}`);
    }
    await new Promise((r) => setTimeout(r, 50));
  }
  throw new Error(`Timed out waiting for Chrome DevTools port.\n${stderrChunks.join('')}`);
}

function assert(cond, msg) {
  if (!cond) throw new Error(`Assertion failed: ${msg}`);
}

async function joinViewOnlyGuest(cdp, baseURL, room, signal) {
  const wait = (fn, timeout, label) => waitUntil(fn, timeout, label, signal);
  const options = () =>
    signal
      ? { redirect: 'error', signal: AbortSignal.any([signal, AbortSignal.timeout(10000)]) }
      : {};
  const roomURL = `${baseURL}/api/rooms/${room.id}`;
  const before = await (await fetch(roomURL, options())).json();
  const known = new Set(before.room.participants.map((p) => p.id));
  await wait(
    () => cdp.evalJS(`Boolean(document.querySelector('input[aria-label="Digit 1 of 6"]'))`),
    5000,
    'guest PIN form',
  );
  const manualJoin = await cdp.evalJS(`Boolean(document.querySelector('#guest-name'))`);
  if (manualJoin) {
    await cdp.evalJS(`document.querySelector('#guest-name').focus()`);
    await cdp.send('Input.insertText', { text: 'E2E Download Viewer' });
  }
  await cdp.evalJS(`document.querySelector('input[aria-label="Digit 1 of 6"]').focus()`);
  await cdp.send('Input.insertText', { text: room.pin });
  if (manualJoin) {
    const submit = `document.querySelector('button[type="submit"]:not(:disabled)')`;
    await wait(() => cdp.evalJS(`Boolean(${submit})`), 5000, 'guest join button');
    await cdp.evalJS(`${submit}.click()`, true);
  }

  const viewer = await wait(
    async () => {
      const res = await fetch(roomURL, options());
      const { room: current } = await res.json();
      return current.participants.find((p) => !known.has(p.id));
    },
    5000,
    'download viewer join request',
  );
  if (viewer.approval_state === 'pending_approval') {
    await wait(
      () => cdp.evalJS(`document.body.innerText.includes("Waiting for the host to let you in")`),
      5000,
      'pending guest',
    );
    const approve = await fetch(`${roomURL}/approve`, {
      ...options(),
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ participant_id: viewer.id, grant_input: false }),
    });
    assert(approve.ok, `download viewer approval status = ${approve.status}`);
  }
  return viewer;
}

// Run against the same disposable view-only guest as the transfer check.
// A browser fullscreen transition must leave a route back to the dock.
async function verifyCallControls(cdp) {
  const stage = "document.querySelector('.session-stage')";
  const toolbar = "document.querySelector('.session-stage [role=toolbar]')";
  const enter = 'document.querySelector(\'button[aria-label="Fullscreen"]\')';
  const leave = 'document.querySelector(\'button[aria-label="Exit fullscreen"]\')';
  const wait = (expr, label) => waitUntil(() => cdp.evalJS(`Boolean(${expr})`), 8000, label);
  await wait(enter, 'fullscreen control');
  await cdp.evalJS(`${enter}.click()`, true);
  await wait(
    `${stage}.hasAttribute('data-idle') && ${leave} && getComputedStyle(${toolbar}).pointerEvents==='none'`,
    'fullscreen hides the dock',
  );
  await cdp.evalJS(
    `(()=>{const tab=new KeyboardEvent('keydown',{key:'Tab',cancelable:true});tab.preventDefault();window.dispatchEvent(tab)})()`,
  );
  assert(
    await cdp.evalJS(`${stage}.hasAttribute('data-idle')`),
    'a forwarded Tab revealed local controls',
  );
  await cdp.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 300, y: 250 });
  assert(
    await cdp.evalJS(`${stage}.hasAttribute('data-idle')`),
    'pointer over picture revealed dock',
  );
  await cdp.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 300, y: 2 });
  await wait(`!${stage}.hasAttribute('data-idle')`, 'top edge reveals the dock');
  await cdp.evalJS(`${leave}.click()`, true);
  await wait(
    `${enter} && !document.fullscreenElement && !${stage}.hasAttribute('data-idle')`,
    'exit fullscreen restores controls',
  );
  // F11 is controlled by the window manager. Simulate the media query
  // transition independently of the element fullscreen API.
  await cdp.evalJS(`(() => {
    const match = window.matchMedia.bind(window);
    window.matchMedia = q => q === '(display-mode: fullscreen)' ? {matches: true} : match(q);
    window.dispatchEvent(new Event('resize'));
  })()`);
  await wait(
    `${leave} && ${stage}.hasAttribute('data-idle')`,
    'external fullscreen hides controls',
  );
  await cdp.evalJS(`${leave}.click()`, true);
  await wait(`${enter} && !${stage}.hasAttribute('data-idle')`, 'show controls in F11');
  await cdp.evalJS(`${enter}.click()`, true);
  await wait(`${leave} && !document.fullscreenElement`, 'F11 never enters element fullscreen');
  await cdp.evalJS("delete window.matchMedia; window.dispatchEvent(new Event('resize'))");
  await wait(`${enter} && !${stage}.hasAttribute('data-idle')`, 'external fullscreen ended');
  await verifyDiagnostics(cdp);
}

async function verifyDiagnostics(cdp) {
  const wait = (expr, label) => waitUntil(() => cdp.evalJS(`Boolean(${expr})`), 8000, label);
  await cdp.evalJS(`document.querySelector('header button[title^="Stream stats"]').click()`, true);
  await wait(
    `document.querySelector('aside')?.innerText.includes('Copy diagnostics for AI')`,
    'diagnostics button is available',
  );
  // Simulate a denied clipboard and test the manual copy path. The report
  // stays in the page and is never copied to a developer's real clipboard.
  await cdp.evalJS(
    `Object.defineProperty(navigator, 'clipboard', {configurable:true,value:{writeText:()=>Promise.reject(new Error('blocked'))}});
   Array.from(document.querySelectorAll('aside button')).find(b=>b.textContent.includes('Copy diagnostics for AI')).click()`,
    true,
  );
  await wait(
    `document.querySelector('aside textarea[readonly]')?.value.includes('TailConnect connection diagnostic')`,
    'manual copy when clipboard is unavailable',
  );
  await cdp.evalJS('delete navigator.clipboard');
  await cdp.evalJS(`document.querySelector('aside button[aria-label="Close"]').click()`, true);
}

// Opens Stream stats in a viewer of the host's own capture and reads the
// per-stage latency table: the host's frame timings joined to the frames this
// browser presented. Returns milliseconds only.
async function readLatencyStages(cdp, signal) {
  await cdp.evalJS(`document.querySelector('header button[title^="Stream stats"]').click()`, true);
  const read = `(() => {
    const section = Array.from(document.querySelectorAll('aside section')).find(
      (s) => s.querySelector('h4')?.textContent === 'Latency by stage',
    );
    if (!section) return null;
    const rows = Array.from(section.querySelectorAll('tbody tr')).map((tr) => [
      tr.querySelector('th').textContent,
      ...Array.from(tr.querySelectorAll('td')).map((td) => Number.parseFloat(td.textContent)),
    ]);
    const total = rows.find((row) => row[0] === 'Total');
    if (!total || !Number.isFinite(total[1])) return null;
    return { rows, notes: Array.from(section.querySelectorAll('p')).map((p) => p.textContent) };
  })()`;
  const table = await waitUntil(() => cdp.evalJS(read), 20000, 'latency by stage', signal);
  await cdp.evalJS(`document.querySelector('aside button[aria-label="Close"]').click()`, true);
  const stages = Object.fromEntries(
    table.rows.map(([name, typical, slow]) => [
      name,
      Number.isFinite(typical) ? { typical, slow } : null,
    ]),
  );
  return { stages, notes: table.notes };
}

// The presenter can be sharing the TailConnect window itself. Check both
// rendered toolbars and hit-test where the presenter controls would appear.
async function verifySharedControls(presenter, viewer) {
  const dock = 'document.querySelector("[role=toolbar]")';
  const stage = 'document.querySelector(".session-stage")';
  const video = 'document.querySelector("[role=application] video")';
  const wait = (expr, label) => waitUntil(() => viewer.evalJS(`Boolean(${expr})`), 5000, label);
  const click = (label) =>
    viewer.evalJS(`${dock}.querySelector('button[aria-label="${label}"]').click()`, true);
  const verifyExit = async (page, host) => {
    const title = host ? 'End this session for everyone?' : 'Leave this session?';
    const dialog = `document.querySelector('dialog[open][aria-label="${title}"]')`;
    const exit = `document.querySelector('button[aria-label="${host ? 'End' : 'Leave'}"]')`;
    assert(
      await page.evalJS(`(() => {
      const action = ${exit};
      const r = action.getBoundingClientRect();
      const group = ${dock}.getBoundingClientRect();
      return !${dock}.contains(action) && r.left - group.right >= 32 &&
        r.right >= innerWidth - 20 && r.right <= innerWidth &&
        document.elementFromPoint(r.left + r.width/2, r.top + r.height/2)?.closest('button') === action;
    })()`),
      'end or leave is reachable and separated from the main controls',
    );
    await page.evalJS(`${exit}.click()`, true);
    await waitUntil(() => page.evalJS(`Boolean(${dialog})`), 5000, title);
    assert(
      await page.evalJS(`document.activeElement?.textContent !== '${host ? 'End' : 'Leave'}'`),
      'confirmation never focuses the destructive action',
    );
    if (host) {
      await page.evalJS(
        `Array.from(${dialog}.querySelectorAll('button')).find(b=>b.textContent==='Cancel').click()`,
      );
    } else {
      await page.send('Input.dispatchKeyEvent', {
        type: 'keyDown',
        key: 'Escape',
        code: 'Escape',
        windowsVirtualKeyCode: 27,
      });
      await page.send('Input.dispatchKeyEvent', {
        type: 'keyUp',
        key: 'Escape',
        code: 'Escape',
        windowsVirtualKeyCode: 27,
      });
    }
    await waitUntil(
      () => page.evalJS(`!${dialog} && !!${exit}`),
      5000,
      'cancel keeps session open',
    );
  };
  const fitted = async () => {
    const ok = await viewer.evalJS(`(() => {
      const toolbar = ${dock}.getBoundingClientRect();
      const header = document.querySelector('header[data-touch-ui]').getBoundingClientRect();
      const picture = ${video}.getBoundingClientRect();
      const drawnHeight = Math.min(picture.height, picture.width * ${video}.videoHeight / ${video}.videoWidth);
      const x = picture.left + picture.width / 2;
      const y = picture.top + picture.height / 2 + drawnHeight * 0.45;
      return toolbar.bottom <= picture.top && toolbar.height <= 54 &&
        (header.right <= toolbar.left || header.bottom <= toolbar.top) &&
        document.elementFromPoint(x, y)?.closest('[role=application]') != null &&
        Array.from(${dock}.querySelectorAll('button')).every(b => {
          const r = b.getBoundingClientRect();
          return b.title && r.left >= 0 && r.right <= innerWidth &&
            document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)?.closest('button') === b;
        });
    })()`);
    assert(ok, 'fitted screen and local controls have distinct, reachable targets');
  };
  assert(
    await presenter.evalJS(`(() => {
      const r = ${dock}.getBoundingClientRect();
      return r.height <= 46 && r.top > innerHeight / 2 && r.bottom <= innerHeight;
    })()`),
    'presenter has compact bottom controls',
  );
  await verifyExit(presenter, true);
  await verifyExit(viewer, false);
  await fitted();
  await click('Fullscreen');
  await wait(
    `${stage}.hasAttribute('data-idle') && ${video}.clientHeight === ${stage}.clientHeight`,
    'fullscreen picture',
  );
  await viewer.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 150, y: 1 });
  await wait(`!${stage}.hasAttribute('data-idle')`, 'reveal viewer controls');
  assert(
    await viewer.evalJS(`${dock}.getBoundingClientRect().bottom < innerHeight / 2 &&
      ${video}.clientHeight === ${stage}.clientHeight`),
    'revealing local controls keeps the fullscreen picture stable and bottom clear',
  );
  await click('Exit fullscreen');
  await wait(`${stage}.dataset.viewing === 'docked'`, 'restore fitted view');
  const switchScale = async (label) => {
    await click('More');
    const item = `Array.from(document.querySelectorAll('aside button')).find(b => b.textContent.includes('${label}'))`;
    await wait(item, label);
    await viewer.evalJS(`${item}.click()`, true);
  };
  await switchScale('1:1 native pixels');
  await wait(
    `${stage}.hasAttribute('data-idle') && ${video}.clientHeight === ${stage}.clientHeight`,
    'native resolution uses the entire window',
  );
  await viewer.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 640, y: 250 });
  assert(
    await viewer.evalJS(`${stage}.hasAttribute('data-idle')`),
    'native pixels preserve remote menu access',
  );
  await viewer.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: 200, y: 1 });
  await wait(`!${stage}.hasAttribute('data-idle')`, 'native pixels edge reveal');
  await switchScale('Fit to screen');
  await wait(`${stage}.dataset.viewing === 'docked'`, 'return from native resolution');
  try {
    await viewer.send('Emulation.setTouchEmulationEnabled', { enabled: true });
    await viewer.send('Emulation.setDeviceMetricsOverride', {
      width: 320,
      height: 640,
      screenWidth: 320,
      screenHeight: 700,
      deviceScaleFactor: 1,
      mobile: true,
    });
    await wait(
      `innerWidth === 320 && ${stage}.dataset.viewing === 'docked' && !${dock}.querySelector('button[aria-label="Files"]') &&
      ${dock}.querySelector('button').clientWidth >= 44`,
      'touch controls on a narrow screen',
    );
    await fitted();
    await verifyExit(viewer, false);
    await click('Fullscreen');
    await wait(`${stage}.hasAttribute('data-idle')`, 'phone fullscreen hides controls');
    assert(
      await viewer.evalJS(
        `document.elementFromPoint(innerWidth/2, innerHeight-12)?.closest('[role=application]') != null`,
      ),
      'touch reveal leaves the bottom center available to the remote',
    );
    const touch = await viewer.evalJS(`(() => {
      const reveal = document.querySelector('.show-session-controls');
      const r = reveal.getBoundingClientRect();
      const x = r.left + r.width / 2, y = r.top + r.height / 2;
      return document.elementFromPoint(x, y) === reveal ? {x, y} : null;
    })()`);
    assert(touch, 'the touch reveal target is reachable');
    await viewer.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [touch] });
    await viewer.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
    await wait(`!${stage}.hasAttribute('data-idle')`, 'touch reveal restores local controls');
    await click('Exit fullscreen');
    await wait(`${stage}.dataset.viewing === 'docked'`, 'restore fitted touch view');
    await click('More');
    await wait(
      `document.querySelector('aside button[aria-label="Files"]')`,
      'mobile Files under More',
    );
    await viewer.evalJS(`document.querySelector('aside button[aria-label="Close"]').click()`);
  } finally {
    await viewer.send('Emulation.clearDeviceMetricsOverride');
    await viewer.send('Emulation.setTouchEmulationEnabled', { enabled: false });
  }
  await wait(`${dock}.querySelector('button[aria-label="Files"]')`, 'restore desktop actions');
}

// Use synthetic media only. The ticket response stands in for the native
// launcher. The dashboard, media connections, signaling, and guest are real.
async function verifyPresenter(cdpPort, dashboard, viewer, baseURL, room) {
  const newTab = await fetch(`http://127.0.0.1:${cdpPort}/json/new?about:blank`, { method: 'PUT' });
  const target = await newTab.json();
  const presenter = new CDPClient(target.webSocketDebuggerUrl);
  await presenter.connect();
  const wait = (page, expression, label) =>
    waitUntil(() => page.evalJS(`Boolean(${expression})`), 15000, label);
  const camera = "document.querySelector('.presenter-camera video')";
  const banner = "document.querySelector('[data-testid=active-call-banner]')";
  const click = async (label) => {
    const btn = `document.querySelector('button[aria-label*="${label}"]')`;
    await wait(presenter, btn, label);
    await presenter.evalJS(`${btn}.click()`, true);
  };
  try {
    await viewer.evalJS(`document.querySelector('aside button[aria-label="Close"]')?.click()`);
    await presenter.send('Page.enable');
    await presenter.send('Page.addScriptToEvaluateOnNewDocument', {
      source: `(${installSyntheticMedia.toString()})(${JSON.stringify(room.id)})`,
    });
    await presenter.send('Page.navigate', { url: `${baseURL}/?viewer=${'b'.repeat(64)}` });
    await wait(dashboard, banner, 'dashboard meeting indicator');
    await click('Turn camera on');
    await wait(
      dashboard,
      `${banner}?.querySelector('[title="Camera on"]')`,
      'camera status in dashboard',
    );
    await click('Share screen');
    await wait(
      dashboard,
      `${banner}?.querySelector('[title="Sharing screen"]')`,
      'sharing status in dashboard',
    );
    await viewer.send('Page.bringToFront');
    await wait(
      viewer,
      `${camera}?.videoWidth && ${camera}.muted && Array.from(document.querySelectorAll('video')).some(v => v.videoWidth && !v.muted && v.srcObject?.getAudioTracks()?.length)`,
      'camera with a separate audible presentation',
    );
    await verifySharedControls(presenter, viewer);
    await viewer.evalJS(
      `document.querySelector('button[aria-label="Hide floating camera"]').click()`,
    );
    await wait(viewer, `!${camera}`, 'hide floating camera');
    await viewer.evalJS(`document.querySelector('button[aria-label="More"]').click()`);
    const restore = `Array.from(document.querySelectorAll('button')).find(b=>b.textContent.includes('Show floating camera'))`;
    await wait(viewer, restore, 'show camera in menu');
    await viewer.evalJS(`${restore}.click()`);
    await wait(viewer, `${camera}?.videoWidth`, 'restore floating camera');
    // Validate what the encoder accepted, not just the selected menu item.
    await click('More');
    const picker = `document.querySelector('select[aria-label="Stream quality"]:not(:disabled)')`;
    await wait(presenter, picker, 'host quality menu');
    for (const [profile, fps] of [
      ['clarity', 5],
      ['high', 60],
    ]) {
      await presenter.evalJS(`(()=>{
       const select=${picker};
       select.value=${JSON.stringify(profile)};
       select.dispatchEvent(new Event('change',{bubbles:true}));
      })()`);
      await wait(
        presenter,
        `window.__taShareSender?.getParameters().encodings[0]?.maxFramerate === ${fps}`,
        `browser sender on ${profile}`,
      );
    }
    await click('More');
    await click('Turn camera off');
    await wait(viewer, `!${camera}`, 'camera off removes last frame');
    await verifyDiagnostics(presenter);
    await viewer.evalJS(`document.querySelector('button[aria-label="Leave"]').click()`, true);
    const confirmLeave = `Array.from(document.querySelectorAll('dialog[open] button')).find(b => b.textContent === 'Leave')`;
    await wait(viewer, confirmLeave, 'confirm leaving the session');
    await viewer.evalJS(`${confirmLeave}.click()`, true);
    await wait(
      viewer,
      `!document.querySelector('.session-stage')`,
      'confirmed leave closes guest session',
    );
    assert(await dashboard.evalJS(`Boolean(${banner})`), 'leaving does not end the host session');
    await presenter.send('Page.close');
    await wait(dashboard, `!${banner}`, 'closing a session removes its indicator');
  } finally {
    presenter.close();
  }
}

function installSyntheticMedia(roomID) {
  const original = window.fetch;
  let screenTrack;
  const add = RTCPeerConnection.prototype.addTransceiver;
  RTCPeerConnection.prototype.addTransceiver = function (track, ...rest) {
    const tr = add.call(this, track, ...rest);
    if (track === screenTrack) window.__taShareSender = tr.sender;
    return tr;
  };
  window.fetch = (resource, ...rest) => {
    const path = new URL(resource, location.href).pathname;
    if (path === '/api/system/viewer-ticket')
      return Promise.resolve(Response.json({ room_id: roomID, label: 'Test meeting' }));
    if (path === '/api/capture/status')
      return Promise.resolve(
        Response.json({
          capture_ready: false,
          display_server: 'browser',
          streaming: false,
          displays: [],
        }),
      );
    return original(resource, ...rest);
  };
  navigator.mediaDevices.getDisplayMedia = async () => {
    const canvas = document.createElement('canvas');
    canvas.width = 1280;
    canvas.height = 720;
    const ctx = canvas.getContext('2d');
    let x = 0;
    setInterval(() => {
      ctx.fillStyle = '#092040';
      ctx.fillRect(0, 0, 1280, 720);
      ctx.fillStyle = '#20fecc';
      ctx.fillRect(x++ % 1200, 15, 68, 690);
    }, 66);
    const screen = canvas.captureStream(15);
    screenTrack = screen.getVideoTracks()[0];
    const ac = new AudioContext();
    const src = ac.createOscillator();
    const sink = ac.createMediaStreamDestination();
    src.frequency.value = 0;
    src.connect(sink);
    src.start();
    screen.addTrack(sink.stream.getAudioTracks()[0]);
    return screen;
  };
}

async function verifyBrowserFileSave(cdp, baseURL, room, expectedHash, downloadPath) {
  // The prior peer joined by API. Enter as a second, view-only guest through
  // the UI so session auth, history sync and the actual Save button are tested.
  await joinViewOnlyGuest(cdp, baseURL, room);
  await verifyCallControls(cdp);
  const save = `document.querySelector('button[aria-label="Save e2e-check.txt"]')`;
  const cancel = `document.querySelector('button[aria-label="Cancel e2e-check.txt"]')`;
  // The session opens with its side panels closed; files are listed in the
  // Files panel, opened from the control dock.
  const filesButton = `document.querySelector('button[aria-label="Files"]')`;
  await waitUntil(() => cdp.evalJS(`Boolean(${filesButton})`), 15000, 'Files button in the dock');
  await cdp.evalJS(`${filesButton}.click()`, true);
  await waitUntil(() => cdp.evalJS(`Boolean(${save})`), 15000, 'verified file in activity feed');

  // Substitute the native dialog with a real file in the disposable Chromium
  // profile. Pause the first write so the Cancel click cannot race a fast LAN.
  await cdp.evalJS(`(async () => {
    const dir = await navigator.storage.getDirectory();
    const handle = await dir.getFileHandle('e2e-stream.txt', { create: true });
    const initial = await handle.createWritable();
    await initial.write('untouched');
    await initial.close();
    const state = window.__diskSave = { handle, picks: 0, aborted: false };
    window.showSaveFilePicker = async ({ suggestedName }) => {
      if (!navigator.userActivation.isActive || suggestedName !== 'e2e-check.txt') {
        throw new Error('Expected a user-initiated Save with the transfer filename');
      }
      if (++state.picks > 1) return handle;
      return {
        async createWritable() {
          const out = await handle.createWritable();
          return {
            async write(bytes) {
              await out.write(bytes);
              await new Promise(resolve => { state.resume = resolve; });
            },
            seek: offset => out.seek(offset),
            close: () => out.close(),
            async abort() {
              await out.abort();
              state.aborted = true;
            },
          };
        },
      };
    };
  })()`);
  await cdp.evalJS(`${save}.click()`, true);
  await waitUntil(
    () => cdp.evalJS(`Boolean(window.__diskSave.resume && ${cancel})`),
    15000,
    'first streaming write and Cancel button',
  );
  await cdp.evalJS(`${cancel}.click(); window.__diskSave.resume()`, true);
  await waitUntil(
    () => cdp.evalJS(`Boolean(window.__diskSave.aborted && ${save})`),
    5000,
    'cancelled file writer',
  );
  const original = await cdp.evalJS(`window.__diskSave.handle.getFile().then(f => f.text())`);
  assert(original === 'untouched', 'cancelled save modified the original file');

  await cdp.evalJS(`${save}.click()`, true);
  await waitUntil(
    () => cdp.evalJS(`Boolean(window.__diskSave.picks === 2 && ${save})`),
    15000,
    'second streaming save',
  );
  const hash = await cdp.evalJS(`(async () => {
    const file = await window.__diskSave.handle.getFile();
    const hash = await crypto.subtle.digest('SHA-256', await file.arrayBuffer());
    return Array.from(new Uint8Array(hash), b => b.toString(16).padStart(2, '0')).join('');
  })()`);
  assert(hash === expectedHash, 'saved browser file digest mismatch');
  // Disable the picker and exercise a real attachment navigation. The file
  // must arrive in the download manager without replacing the guest session.
  await cdp.send('Browser.setDownloadBehavior', { behavior: 'allow', downloadPath });
  await cdp.evalJS(`window.showSaveFilePicker = undefined`);
  await cdp.evalJS(`${save}.click()`, true);
  const saved = join(downloadPath, 'e2e-check.txt');
  await waitUntil(() => existsSync(saved), 15000, 'native browser download');
  const nativeHash = createHash('sha256').update(readFileSync(saved)).digest('hex');
  assert(nativeHash === expectedHash, 'native browser file digest mismatch');
  assert(await cdp.evalJS(`Boolean(${save})`), 'download navigated away from the guest session');
  return { cancelledWithoutOverwrite: true, retrySha256Verified: true, nativeSha256Verified: true };
}

// Opt in only with a dedicated, prestarted --dev-local agent and disposable data directory.
// TAILASSIST_E2E_EXISTING_PORT=8765 TAILASSIST_E2E_EXPECT_VERSION=dev bun scripts/e2e-live-session.mjs
// Set CHROME_BIN if needed, and TAILASSIST_E2E_REQUIRE_RELAY=1 to restrict the browser to TURN.
// TAILASSIST_E2E_REAL_CAPTURE=1 streams the host's screen as H.264 instead of
// the test pattern, for a native test host such as TailConnect Test on a Mac.
async function testIsolatedHost() {
  const port = process.env.TAILASSIST_E2E_EXISTING_PORT;
  const version = process.env.TAILASSIST_E2E_EXPECT_VERSION;
  const relay = process.env.TAILASSIST_E2E_REQUIRE_RELAY === '1';
  const realCapture = process.env.TAILASSIST_E2E_REAL_CAPTURE === '1';
  const codec = realCapture ? 'h264' : 'vp8';
  assert(
    /^[1-9][0-9]{0,4}$/.test(port) && Number(port) <= 65535 && version,
    'expected TAILASSIST_E2E_EXISTING_PORT and TAILASSIST_E2E_EXPECT_VERSION',
  );
  const base = `http://127.0.0.1:${port}`;
  const controller = new AbortController();
  const { signal } = controller;
  const cancel = () => controller.abort();
  const watchdog = setTimeout(cancel, 90000);
  process.on('SIGINT', cancel);
  process.on('SIGTERM', cancel);
  let cleaning = false;
  const request = async (path, options = {}) => {
    if (!cleaning) signal.throwIfAborted();
    const res = await fetch(base + path, {
      redirect: 'error',
      signal: AbortSignal.timeout(10000),
      ...options,
    });
    assert(res.ok, `HTTP ${res.status}`);
    return res;
  };
  const post = async (path, data) =>
    request(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(data),
    });
  const result = { relay, realCapture, stage: 'isolated host checks', success: false };
  let chrome, guest, profile, roomPath, captureStarted;
  try {
    const health = await (await request('/api/health')).json();
    assert(
      health.status === 'ok' &&
        health.version === version &&
        health.mode === 'dev-local' &&
        health.active_rooms === 0 &&
        health.funnel_active === false &&
        health.embedded_ui === true,
      'unsafe host',
    );
    const initial = await (await request('/api/capture/status')).json();
    assert(initial.streaming === false, 'capture already active');

    result.stage = 'Chromium startup';
    profile = mkdtempSync(join(tmpdir(), 'tailassist-viewer-'));
    chrome = spawn(
      findChromeBinary(),
      [
        '--headless=new',
        '--disable-gpu',
        '--disable-dev-shm-usage',
        '--no-first-run',
        '--remote-debugging-port=0',
        `--user-data-dir=${profile}`,
        '--window-size=1280,800',
        'about:blank',
      ],
      { stdio: ['ignore', 'ignore', 'pipe'] },
    );
    const logs = [];
    chrome.stderr.on('data', (c) => logs.push(c.toString()));
    const cdpPort = new URL(await waitForCDPPort(chrome, logs)).port;
    const targets = await (await fetch(`http://127.0.0.1:${cdpPort}/json/list`)).json();
    guest = new CDPClient(targets.find((t) => t.type === 'page').webSocketDebuggerUrl);
    await guest.connect();
    guest.ws.addEventListener('close', () => {
      for (const { reject } of guest.pending.values()) reject(new Error('Chromium closed'));
      guest.pending.clear();
    });
    signal.addEventListener('abort', () => guest.close(), { once: true });
    await guest.send('Page.enable');
    await guest.send('Runtime.enable');
    await guest.send('Page.addScriptToEvaluateOnNewDocument', {
      source: `window.__taPeers = [];
        window.RTCPeerConnection = class extends window.RTCPeerConnection {
          constructor(config, ...rest) {
            super(${relay ? '{ ...config, iceTransportPolicy: "relay" }' : 'config'}, ...rest);
            window.__taPeers.push(this);
          }
        };`,
    });

    result.stage = 'create PIN room';
    const { room } = await (
      await post('/api/rooms', {
        title: 'Isolated video check',
        mode: 'guest_funnel',
        require_pin: true,
      })
    ).json();
    roomPath = `/api/rooms/${room.id}`;
    assert(room.pin?.length === 6 && room.token, 'missing PIN');
    result.stage = realCapture ? 'native screen capture' : 'VP8 test pattern';
    captureStarted = true;
    await post(
      '/api/capture/start',
      realCapture
        ? { room_id: room.id, codec, audio_enabled: false, target_fps: 60, bitrate_kbps: 8000 }
        : {
            room_id: room.id,
            allow_test_pattern: true,
            codec,
            audio_enabled: false,
            target_fps: 12,
            bitrate_kbps: 1400,
          },
    );
    await waitUntil(
      async () => {
        const state = await (await request('/api/capture/status')).json();
        return state.streaming && state.active_codec === codec && state.frames_sent >= 3;
      },
      15000,
      result.stage,
      signal,
    );

    result.stage = 'guest PIN and approval';
    await guest.send('Page.navigate', { url: `${base}/?room=${room.id}&token=${room.token}` });
    const viewer = await joinViewOnlyGuest(guest, base, room, signal);
    const approvedAt = performance.now();
    assert(viewer.approval_state === 'pending_approval', 'expected host approval');
    const approved = (await (await request(roomPath)).json()).room.participants.find(
      (p) => p.id === viewer.id,
    );
    assert(
      approved?.approval_state === 'approved' && approved.input_granted === false,
      'expected view only',
    );
    result.viewOnly = true;
    result.stage = 'first decoded frame';
    const sample = async () => {
      signal.throwIfAborted();
      result.video = await guest.evalJS(`(${readVideoStats.toString()})()`);
      return result.video;
    };
    const ready = await waitUntil(
      async () => {
        const v = await sample();
        return v.connected && v.decoded && v.width && v.currentTime > 0 && v;
      },
      30000,
      'video',
      signal,
    );
    result.approvalToPlaybackMs = Math.round(performance.now() - approvedAt);
    result.lostAtPlayback = ready.lost;

    result.stage = 'authenticated transfer';
    const key = `tailassist.participant.${JSON.stringify(['', room.id, viewer.id])}`;
    const session = await waitUntil(
      () => guest.evalJS(`sessionStorage.getItem(${JSON.stringify(key)})`),
      5000,
      'guest session',
      signal,
    );
    const headers = {
      'X-Room-Token': room.token,
      'X-Participant-ID': viewer.id,
      'X-Participant-Session': session,
    };
    const bytes = Buffer.alloc(512 * 1024);
    for (let i = 0; i < bytes.length; i++) bytes[i] = i % 251;
    const digest = (data) => createHash('sha256').update(data).digest('hex');
    const transfer = await (
      await request(`${roomPath}/transfers`, {
        method: 'POST',
        headers: { ...headers, 'Content-Type': 'application/json' },
        body: JSON.stringify({
          file_name: 'ta-check.bin',
          size_bytes: bytes.length,
          expected_sha256: digest(bytes),
        }),
      })
    ).json();
    const chunks = `${roomPath}/transfers/${transfer.id}/chunks`;
    const uploaded = await (
      await request(chunks, {
        method: 'POST',
        body: bytes,
        headers: { ...headers, 'Content-Type': 'application/octet-stream', 'X-Chunk-Offset': '0' },
      })
    ).json();
    assert(uploaded.status === 'completed', 'upload failed');
    const full = await request(chunks, { headers });
    assert(digest(Buffer.from(await full.arrayBuffer())) === digest(bytes), 'SHA-256 mismatch');
    const part = await request(chunks, { headers: { ...headers, Range: 'bytes=23-399999' } });
    assert(
      part.status === 206 &&
        part.headers.get('content-range') === `bytes 23-399999/${bytes.length}` &&
        Buffer.from(await part.arrayBuffer()).equals(bytes.subarray(23, 400000)),
      'range mismatch',
    );
    result.transferVerified = true;

    const first = await sample();
    result.stage = 'sustained playback';
    await new Promise((resolveDelay) => setTimeout(resolveDelay, 5000));
    const last = await sample();
    result.decodedDelta = last.decoded - first.decoded;
    result.lossDelta = last.lost - first.lost;
    result.playbackSeconds = last.currentTime - first.currentTime;
    assert(
      last.connected &&
        last.width &&
        last.codec === (realCapture ? 'video/H264' : 'video/VP8') &&
        last.frames > first.frames &&
        result.decodedDelta >= 5 &&
        result.playbackSeconds > 1,
      'playback stalled',
    );
    assert(
      !relay || (last.local === 'relay' && ['tcp', 'tls'].includes(last.relayProtocol)),
      'missing TCP relay',
    );
    result.stage = 'latency by stage';
    result.latency = await readLatencyStages(guest, signal);
    const { stages } = result.latency;
    // On loopback every stage the two sides can time is present and small.
    // The synthetic pattern comes from an encoder subprocess, which cannot
    // report its own time, so the first stage must say so, not show a number.
    for (const name of ['Host send', 'Network', 'Viewer buffer', 'Wait for display', 'Total']) {
      const value = stages[name];
      assert(
        value && value.typical >= 0 && value.typical <= value.slow && value.slow < 2000,
        `latency stage missing or out of range: ${name}`,
      );
    }
    assert(stages['Host send'].typical < 50 && stages.Network.typical < 50, 'loopback latency');
    // Chromium asked for zero playout delay, so it shows frames once decoded
    // instead of holding them in its smoothing buffer (32 ms here before).
    assert(stages['Viewer buffer'].typical < 10, 'viewer buffer not bypassed');
    if (realCapture) {
      // The Mac and Windows helpers time capture and encode themselves.
      const encode = stages['Capture and encode'];
      assert(
        encode && encode.typical > 0 && encode.typical <= encode.slow && encode.slow < 500,
        'native capture did not report its encode time',
      );
    } else {
      assert(
        stages['Capture and encode'] === null &&
          result.latency.notes.some((note) => note.includes('cannot time its encoder')),
        'encoder time was reported for a backend that cannot measure it',
      );
    }
    result.stage = 'complete';
    result.success = true;
  } catch {
    // Never forward browser errors, invitation URLs, credentials or raw ICE stats.
    throw new Error(`Isolated check failed at ${result.stage}`);
  } finally {
    cleaning = true;
    clearTimeout(watchdog);
    const stopped =
      !captureStarted ||
      (await post('/api/capture/stop', { room_id: roomPath?.split('/').at(-1) }).then(
        () => true,
        () => false,
      ));
    const closed =
      !roomPath ||
      (await request(roomPath, { method: 'DELETE' }).then(
        () => true,
        () => false,
      ));
    result.cleanup = stopped && closed;
    guest?.close();
    if (chrome && chrome.exitCode === null) {
      chrome.kill();
      await Promise.race([
        new Promise((done) => chrome.once('exit', done)),
        new Promise((done) => setTimeout(done, 1500)),
      ]);
    }
    try {
      if (profile) rmSync(profile, { recursive: true, force: true, maxRetries: 4 });
    } catch {
      result.cleanup = false;
    }
    process.off('SIGINT', cancel);
    process.off('SIGTERM', cancel);
    result.success &&= result.cleanup && !signal.aborted;
    console.log(JSON.stringify(result));
    assert(result.cleanup, 'isolated test cleanup failed');
    assert(!signal.aborted, 'isolated test interrupted or timed out');
  }
}

// Runs in Chromium. Return only aggregate stats and candidate types, never SDP or addresses.
async function readVideoStats() {
  const peers = window.__taPeers || [];
  const pc = peers.findLast((p) => p.connectionState !== 'closed');
  const stats = pc ? await pc.getStats() : new Map();
  const all = Array.from(stats.values());
  const inbound = all.find((s) => s.type === 'inbound-rtp' && s.kind === 'video');
  const pair =
    stats.get(
      all.find((s) => s.type === 'transport' && s.selectedCandidatePairId)?.selectedCandidatePairId,
    ) || all.find((s) => s.type === 'candidate-pair' && s.nominated && s.state === 'succeeded');
  const local = stats.get(pair?.localCandidateId);
  const remote = stats.get(pair?.remoteCandidateId);
  const video = Array.from(document.querySelectorAll('video')).sort(
    (a, b) => b.videoWidth - a.videoWidth,
  )[0];
  return {
    peers: peers.length,
    connected: pc?.connectionState === 'connected',
    ice: pc?.iceConnectionState,
    gathering: pc?.iceGatheringState,
    local: local?.candidateType,
    remote: remote?.candidateType,
    protocol: local?.protocol,
    relayProtocol: local?.relayProtocol,
    candidates: all.filter((s) => s.type === 'local-candidate').map((s) => s.candidateType),
    codec: stats.get(inbound?.codecId)?.mimeType,
    decoded: inbound?.framesDecoded || 0,
    lost: inbound?.packetsLost,
    frames: video?.getVideoPlaybackQuality().totalVideoFrames,
    width: video?.videoWidth,
    height: video?.videoHeight,
    currentTime: video?.currentTime || 0,
  };
}

async function main() {
  if (
    process.env.TAILASSIST_E2E_EXISTING_PORT !== undefined ||
    process.env.TAILASSIST_E2E_EXPECT_VERSION !== undefined ||
    process.env.TAILASSIST_E2E_REQUIRE_RELAY !== undefined
  ) {
    return testIsolatedHost();
  }
  if (!existsSync(AGENT_BIN)) {
    throw new Error(`Compiled agent binary not found at ${AGENT_BIN}. Run "make build" first.`);
  }

  const chromeBin = findChromeBinary();
  const port = await reservePort();
  const baseURL = `http://127.0.0.1:${port}`;
  const dataDir = mkdtempSync(join(tmpdir(), 'tailassist-e2e-data-'));
  const chromeDir = mkdtempSync(join(tmpdir(), 'tailassist-e2e-chrome-'));

  const agentLogs = [];
  const agent = spawn(
    AGENT_BIN,
    ['--dev-local', '--addr', `127.0.0.1:${port}`, '--hostname', 'e2e-host', '--no-telemetry'],
    {
      env: {
        ...process.env,
        TAILASSIST_DATA_DIR: dataDir,
        TAILASSIST_NO_UPDATE_CHECK: '1',
      },
      stdio: ['ignore', 'pipe', 'pipe'],
    },
  );
  agent.stdout.on('data', (c) => agentLogs.push(c.toString()));
  agent.stderr.on('data', (c) => agentLogs.push(c.toString()));

  const chromeStderr = [];
  let chrome;
  let hostCDP;
  let guestCDP;

  try {
    // 1. Wait for live daemon health
    const health = await waitUntil(
      async () => {
        if (agent.exitCode !== null) {
          throw new Error(`tailassist-agent exited (${agent.exitCode}):\n${agentLogs.join('')}`);
        }
        const res = await fetch(`${baseURL}/api/health`);
        if (!res.ok) return null;
        const body = await res.json();
        return body.status === 'ok' ? body : null;
      },
      15000,
      'daemon /api/health',
    );
    assert(health.status === 'ok', 'health status must be ok');

    // 2. Launch headless Chromium
    chrome = spawn(
      chromeBin,
      [
        '--headless=new',
        '--disable-gpu',
        '--no-sandbox',
        '--disable-dev-shm-usage',
        '--autoplay-policy=no-user-gesture-required',
        '--use-fake-device-for-media-stream',
        '--use-fake-ui-for-media-stream',
        '--disable-background-timer-throttling',
        '--disable-renderer-backgrounding',
        '--remote-debugging-port=0',
        `--user-data-dir=${chromeDir}`,
        '--window-size=1280,800',
        'about:blank',
      ],
      { stdio: ['ignore', 'ignore', 'pipe'] },
    );
    chrome.stderr.on('data', (c) => chromeStderr.push(c.toString()));

    const browserWS = await waitForCDPPort(chrome, chromeStderr);
    const cdpPort = new URL(browserWS).port;
    const targets = await (await fetch(`http://127.0.0.1:${cdpPort}/json/list`)).json();
    const hostTarget = targets.find((t) => t.type === 'page') ?? targets[0];
    assert(hostTarget?.webSocketDebuggerUrl, 'Chrome host page target missing');

    hostCDP = new CDPClient(hostTarget.webSocketDebuggerUrl);
    await hostCDP.connect();
    await hostCDP.send('Page.enable');
    await hostCDP.send('Runtime.enable');

    const hostExceptions = [];
    hostCDP.on('Runtime.exceptionThrown', (params) => {
      hostExceptions.push(params.exceptionDetails?.text || 'unknown host exception');
    });

    // 3. Load Host Dashboard in real Chromium and verify clean render
    await hostCDP.send('Page.navigate', { url: `${baseURL}/` });
    const hostRendered = await waitUntil(
      () =>
        hostCDP.evalJS(
          `document.getElementById('root')?.innerText?.trim().length > 20 ? document.title : ''`,
        ),
      15000,
      'host dashboard render',
    );
    assert(hostRendered.includes('TailConnect'), `unexpected dashboard title: ${hostRendered}`);
    assert(hostExceptions.length === 0, `host page exceptions: ${hostExceptions.join('; ')}`);

    // 4. Create a room on the live daemon
    const createRes = await fetch(`${baseURL}/api/rooms`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ title: 'Live E2E Room', mode: 'guest_funnel', require_pin: true }),
    });
    assert(createRes.status === 201, `POST /api/rooms returned ${createRes.status}`);
    const { room } = await createRes.json();
    assert(room?.id && room?.token && room?.pin?.length === 6, 'room metadata incomplete');

    // 5. Open a second browser tab for the Guest Join page
    const guestTargetRes = await fetch(
      `http://127.0.0.1:${cdpPort}/json/new?${encodeURIComponent(`${baseURL}/?room=${room.id}&token=${room.token}`)}`,
      { method: 'PUT' },
    );
    assert(guestTargetRes.ok, `failed to open guest tab: ${guestTargetRes.status}`);
    const guestTarget = await guestTargetRes.json();

    guestCDP = new CDPClient(guestTarget.webSocketDebuggerUrl);
    await guestCDP.connect();
    await guestCDP.send('Page.enable');
    await guestCDP.send('Runtime.enable');

    const guestExceptions = [];
    guestCDP.on('Runtime.exceptionThrown', (params) => {
      guestExceptions.push(params.exceptionDetails?.text || 'unknown guest exception');
    });

    await waitUntil(
      () =>
        guestCDP.evalJS(
          `document.getElementById('root')?.innerText?.trim().length > 20 ? true : false`,
        ),
      15000,
      'guest join view render',
    );
    assert(guestExceptions.length === 0, `guest page exceptions: ${guestExceptions.join('; ')}`);

    // 6. Join via API from inside the Guest browser context (verifies CORS/origin + Cache-Control)
    const joinData = await guestCDP.evalJS(`(async () => {
      const res = await fetch(${JSON.stringify(`/api/rooms/${room.id}/join`)}, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          token: ${JSON.stringify(room.token)},
          pin: ${JSON.stringify(room.pin)},
          display_name: 'E2E Chrome Guest'
        })
      });
      return {
        status: res.status,
        cacheControl: res.headers.get('cache-control') || '',
        body: await res.json()
      };
    })()`);
    assert(joinData.status === 202, `guest join status = ${joinData.status}`);
    assert(
      joinData.cacheControl.includes('no-store'),
      `join response missing Cache-Control: no-store (${joinData.cacheControl})`,
    );
    const guestId = joinData.body?.participant?.id;
    const guestSessionToken = joinData.body?.session_token;
    assert(guestId && guestSessionToken, 'guest participant id or session_token missing');

    // Approve guest with input permission on Host
    const approveRes = await fetch(`${baseURL}/api/rooms/${room.id}/approve`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ participant_id: guestId, grant_input: true }),
    });
    assert(approveRes.status === 200, `approve status = ${approveRes.status}`);

    const inputStatus = (session) =>
      fetch(`${baseURL}/api/rooms/${room.id}/input-status`, {
        headers: {
          'X-Room-Token': room.token,
          'X-Participant-ID': guestId,
          'X-Participant-Session': session,
        },
      });
    assert((await inputStatus('')).status === 403, 'input status needs a private session');
    const controlRes = await inputStatus(guestSessionToken);
    assert(
      controlRes.ok && controlRes.headers.get('cache-control') === 'no-store',
      'controller input status unavailable or cacheable',
    );
    const control = await controlRes.json();
    assert(
      Object.keys(control).length === 2 &&
        typeof control.input_backend === 'string' &&
        typeof control.input_ready === 'boolean',
      'unexpected controller status fields',
    );

    // 7. Establish a REAL WebRTC PeerConnection from Chrome -> Go Pion host over live WS signaling
    const rtcResult = await guestCDP.evalJS(`(async () => {
      const wsURL = location.origin.replace(/^http/, 'ws')
        + ${JSON.stringify(`/api/rooms/${room.id}/ws?participant_id=`)}
        + encodeURIComponent(${JSON.stringify(guestId)})
        + '&token=' + encodeURIComponent(${JSON.stringify(room.token)})
        + '&session_token=' + encodeURIComponent(${JSON.stringify(guestSessionToken)});

      const ws = new WebSocket(wsURL);
      await new Promise((resolve, reject) => {
        ws.onopen = resolve;
        ws.onerror = () => reject(new Error('signaling websocket failed'));
      });

      const pc = new RTCPeerConnection({ iceServers: [] });
      const inputDC = pc.createDataChannel('input', { ordered: false });
      const filesDC = pc.createDataChannel('files', { ordered: true });
      const clipDC = pc.createDataChannel('clipboard', { ordered: true });
      pc.addTransceiver('video', { direction: 'recvonly' });
      pc.addTransceiver('audio', { direction: 'recvonly' });

      const pendingIce = [];
      let remoteSet = false;
      let dcOpened = false;
      inputDC.onopen = () => { dcOpened = true; };

      pc.onicecandidate = (ev) => {
        if (!ev.candidate) return;
        ws.send(JSON.stringify({
          version: 1,
          type: 'ice_candidate',
          room_id: ${JSON.stringify(room.id)},
          sender_id: ${JSON.stringify(guestId)},
          target_id: 'p_host',
          payload: ev.candidate.toJSON()
        }));
      };

      const connectedPromise = new Promise((resolve, reject) => {
        const timer = setTimeout(() => reject(new Error('WebRTC connection timeout; state=' + pc.connectionState + '/' + pc.iceConnectionState)), 12000);
        const check = () => {
          if (pc.iceConnectionState === 'connected' || pc.iceConnectionState === 'completed' || pc.connectionState === 'connected') {
            clearTimeout(timer);
            resolve({ connectionState: pc.connectionState, iceState: pc.iceConnectionState });
          }
        };
        pc.onconnectionstatechange = check;
        pc.oniceconnectionstatechange = check;
      });

      ws.onmessage = async (ev) => {
        const msg = JSON.parse(ev.data);
        if (msg.type === 'sdp_answer' && msg.payload?.sdp) {
          await pc.setRemoteDescription({ type: 'answer', sdp: msg.payload.sdp });
          remoteSet = true;
          for (const c of pendingIce.splice(0)) {
            try { await pc.addIceCandidate(c); } catch {}
          }
        } else if (msg.type === 'ice_candidate' && msg.payload?.candidate) {
          if (remoteSet) {
            try { await pc.addIceCandidate(msg.payload); } catch {}
          } else {
            pendingIce.push(msg.payload);
          }
        }
      };

      const offer = await pc.createOffer();
      await pc.setLocalDescription(offer);
      ws.send(JSON.stringify({
        version: 1,
        type: 'sdp_offer',
        room_id: ${JSON.stringify(room.id)},
        sender_id: ${JSON.stringify(guestId)},
        target_id: 'p_host',
        payload: { sdp: offer.sdp }
      }));

      const state = await connectedPromise;
      // Wait up to 3s for input/files/clipboard DataChannels to open, then send a real 6-byte binary input frame.
      const dcStart = Date.now();
      while (inputDC.readyState !== 'open' && Date.now() - dcStart < 3000) {
        await new Promise((r) => setTimeout(r, 50));
      }
      let binaryInputSent = false;
      if (inputDC.readyState === 'open') {
        const frame = new Uint8Array([0x01, 0x00, 0x40, 0x00, 0x40, 0x00]);
        inputDC.send(frame.buffer);
        binaryInputSent = true;
      }
      await new Promise((r) => setTimeout(r, 150));
      const summary = {
        connectionState: state.connectionState,
        iceState: state.iceState,
        inputDCState: inputDC.readyState,
        filesDCState: filesDC.readyState,
        clipDCState: clipDC.readyState,
        dcOpened,
        binaryInputSent,
      };
      pc.close();
      ws.close();
      return summary;
    })()`);
    assert(
      rtcResult.iceState === 'connected' || rtcResult.iceState === 'completed',
      `WebRTC failed to connect: ${JSON.stringify(rtcResult)}`,
    );

    assert(
      rtcResult.binaryInputSent === true,
      `input DataChannel did not open: ${JSON.stringify(rtcResult)}`,
    );

    // 8. Xvfb on a headless runner has no signed-in user on seat0. An
    // unverified console must refuse both normal and sensitive writes.
    const consoleRes = await fetch(`${baseURL}/api/system/secure-desktop`);
    assert(consoleRes.ok, 'cannot verify console state');
    const consoleStatus = await consoleRes.json();
    const noConsole =
      consoleStatus.platform === 'linux' && consoleStatus.console_session === 'unknown';
    if (noConsole) {
      assert(
        health.input_backend === 'linux-control-unavailable' && !health.input_ready,
        'unverified Linux console reported ready',
      );
    }
    const clipboardStatus = noConsole ? 403 : 200;
    const sensitiveStatus = noConsole ? 403 : 422;
    const clipPayload = Buffer.from('hello-from-e2e-guest', 'utf8').toString('base64');
    const clipSyncRes = await fetch(`${baseURL}/api/rooms/${room.id}/clipboard`, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'X-Room-Token': room.token,
        'X-Participant-ID': guestId,
        'X-Participant-Session': guestSessionToken,
      },
      body: JSON.stringify({ mime_type: 'text/plain', content_base64: clipPayload }),
    });
    assert(clipSyncRes.status === clipboardStatus, `clipboard sync status = ${clipSyncRes.status}`);
    const clipSyncBody = await clipSyncRes.json();
    assert(
      noConsole
        ? clipSyncBody.error === 'clipboard sync is paused during sign-in'
        : clipSyncBody.applied === true,
      `clipboard sync not applied: ${JSON.stringify(clipSyncBody)}`,
    );

    const clipSensRes = await fetch(`${baseURL}/api/rooms/${room.id}/clipboard`, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'X-Room-Token': room.token,
        'X-Participant-ID': guestId,
        'X-Participant-Session': guestSessionToken,
      },
      body: JSON.stringify({
        mime_type: 'text/plain',
        content_base64: clipPayload,
        sensitive: true,
      }),
    });
    assert(
      clipSensRes.status === sensitiveStatus,
      `sensitive clipboard expected ${sensitiveStatus}, got ${clipSensRes.status}`,
    );

    // 9. Live File Transfer round-trip (offer -> upload -> auto-finalize SHA-256 -> download)
    const fileBytes = Buffer.from(
      'TailConnect Live E2E Verified File Content\n'.repeat(32768),
      'utf8',
    );
    const fileHash = createHash('sha256').update(fileBytes).digest('hex');
    const offerRes = await fetch(`${baseURL}/api/rooms/${room.id}/transfers`, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'X-Room-Token': room.token,
        'X-Participant-ID': guestId,
        'X-Participant-Session': guestSessionToken,
      },
      body: JSON.stringify({
        file_name: 'e2e-check.txt',
        size_bytes: fileBytes.length,
        mime_type: 'text/plain',
        expected_sha256: fileHash,
      }),
    });
    assert(offerRes.status === 201, `transfer offer status = ${offerRes.status}`);
    const tr = await offerRes.json();

    const uploadRes = await fetch(`${baseURL}/api/rooms/${room.id}/transfers/${tr.id}/chunks`, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/octet-stream',
        'X-Chunk-Offset': '0',
        'X-Room-Token': room.token,
        'X-Participant-ID': guestId,
        'X-Participant-Session': guestSessionToken,
      },
      body: fileBytes,
    });
    assert(uploadRes.status === 200, `transfer chunk upload status = ${uploadRes.status}`);
    const uploaded = await uploadRes.json();
    assert(uploaded.status === 'completed', `transfer not completed: ${JSON.stringify(uploaded)}`);

    const dlRes = await fetch(`${baseURL}/api/rooms/${room.id}/transfers/${tr.id}/chunks`, {
      headers: {
        'X-Room-Token': room.token,
        'X-Participant-ID': guestId,
        'X-Participant-Session': guestSessionToken,
      },
    });
    assert(dlRes.status === 200, `transfer download status = ${dlRes.status}`);
    const downloaded = Buffer.from(await dlRes.arrayBuffer());
    assert(Buffer.compare(downloaded, fileBytes) === 0, 'downloaded bytes mismatch');

    // 10. Live Panic Cut revokes remote control + clipboard sync immediately
    const panicRes = await fetch(`${baseURL}/api/input/panic`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
    });
    assert(panicRes.status === 200, `panic-revoke status = ${panicRes.status}`);
    assert(
      (await inputStatus(guestSessionToken)).status === 403,
      'input status survived Panic Cut',
    );

    const postPanicClip = await fetch(`${baseURL}/api/rooms/${room.id}/clipboard`, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'X-Room-Token': room.token,
        'X-Participant-ID': guestId,
        'X-Participant-Session': guestSessionToken,
      },
      body: JSON.stringify({
        mime_type: 'text/plain',
        content_base64: Buffer.from('after-panic', 'utf8').toString('base64'),
      }),
    });
    assert(
      postPanicClip.status === 403,
      `post-panic clipboard expected 403, got ${postPanicClip.status}`,
    );

    // 11. Live runtime security checks (cross-origin, DNS-rebinding, non-JSON admin POST)
    const csrfRes = await fetch(`${baseURL}/api/rooms`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Origin: 'https://evil.example' },
      body: '{}',
    });
    assert(
      csrfRes.status === 403,
      `cross-origin POST /api/rooms expected 403, got ${csrfRes.status}`,
    );

    const openUrlTextRes = await fetch(`${baseURL}/api/system/open-url`, {
      method: 'POST',
      headers: { 'Content-Type': 'text/plain' },
      body: '{"url":"https://login.tailscale.com/a/test"}',
    });
    assert(
      openUrlTextRes.status === 415,
      `text/plain POST /api/system/open-url expected 415, got ${openUrlTextRes.status}`,
    );

    // 12. Cancel an in-flight save, then retry to a real browser file.
    const browserSave = await verifyBrowserFileSave(guestCDP, baseURL, room, fileHash, chromeDir);

    await verifyPresenter(cdpPort, hostCDP, guestCDP, baseURL, room);

    // Close room cleanly
    const closeRes = await fetch(`${baseURL}/api/rooms/${room.id}`, { method: 'DELETE' });
    assert(closeRes.status === 200, `close room status = ${closeRes.status}`);

    const result = {
      daemonVersion: health.version,
      hostRenderedTitle: hostRendered,
      roomId: room.id,
      webrtc: rtcResult,
      clipboardSync: {
        applied: !noConsole,
        sensitiveBlocked: sensitiveStatus,
        revokedAfterPanicCut: 403,
      },
      fileTransfer: { bytes: fileBytes.length, sha256Verified: true, browserSave },
      security: { crossOriginBlocked: 403, nonJsonOpenUrlBlocked: 415 },
      pageErrors: { host: hostExceptions.length, guest: guestExceptions.length },
    };
    console.log(JSON.stringify(result, null, 2));
    console.log('\n✓ Live Browser <-> Daemon E2E verification passed.');
  } finally {
    hostCDP?.close();
    guestCDP?.close();
    try {
      chrome?.kill('SIGTERM');
    } catch {}
    try {
      agent?.kill('SIGTERM');
    } catch {}
    await new Promise((r) => setTimeout(r, 250));
    try {
      chrome?.kill('SIGKILL');
    } catch {}
    try {
      agent?.kill('SIGKILL');
    } catch {}
    rmSync(dataDir, { recursive: true, force: true });
    rmSync(chromeDir, { recursive: true, force: true });
  }
}

main().catch((err) => {
  console.error('✗ Live E2E failed:', err);
  process.exit(1);
});
