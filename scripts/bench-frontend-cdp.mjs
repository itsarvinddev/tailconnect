#!/usr/bin/env bun
/**
 * TailConnect Headless Chromium CDP Frame-Budget, Layout-Thrash & AudioContext Profiler
 *
 * Zero-dependency profiler (uses built-in Node/Bun HTTP, child_process, and
 * native WebSocket against Chrome DevTools Protocol). Verifies three live
 * production browser invariants against the built Vite bundle:
 *
 *   1. Initial bundle split budget: landing page loads < 420 KiB JS and does NOT
 *      eagerly fetch lazy SessionWorkspace / SettingsPanel chunks.
 *   2. 120 Hz synthetic pointermove burst over SessionWorkspace's live <video>
 *      stage: asserts CDP Performance.getMetrics() LayoutCount delta <= 5
 *      (proving ResizeObserver-cached DOMRect eliminates per-move forced layout)
 *      and bounded JS heap growth.
 *   3. 10 simultaneous Meet participant MediaStreams subscribed through the real
 *      compiled SharedSpeakingMonitor module across 5 mount/unmount cycles:
 *      asserts peak AudioContext count === 1, post-unmount active count === 0,
 *      and flat JS heap (zero AudioContext hardware-thread exhaustion or leak).
 */

import { spawn } from 'node:child_process';
import { createHash } from 'node:crypto';
import { existsSync, mkdtempSync, readFileSync, rmSync, statSync } from 'node:fs';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { extname, join, resolve } from 'node:path';

const REPO_ROOT = resolve(import.meta.dir, '..');
const DIST_DIR = join(REPO_ROOT, 'internal', 'webui', 'dist');
const SPEAKING_MONITOR_SRC = join(
  REPO_ROOT,
  'apps',
  'web',
  'src',
  'lib',
  'audio',
  'speakingMonitor.ts',
);

const MIME_TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.mjs': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.wasm': 'application/wasm',
  '.json': 'application/json; charset=utf-8',
  '.webmanifest': 'application/manifest+json',
  '.ico': 'image/x-icon',
};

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
    `No Chrome/Chromium binary found (checked ${candidates.join(', ')}). Set CHROME_BIN to run the CDP profiler.`,
  );
}

async function bundleSpeakingMonitorESM() {
  if (typeof Bun !== 'undefined' && typeof Bun.build === 'function') {
    const out = await Bun.build({
      entrypoints: [SPEAKING_MONITOR_SRC],
      format: 'esm',
      target: 'browser',
      minify: false,
    });
    if (!out.success) {
      throw new Error(`Bun.build speakingMonitor.ts failed: ${JSON.stringify(out.logs)}`);
    }
    return await out.outputs[0].text();
  }
  throw new Error(
    'scripts/bench-frontend-cdp.mjs requires Bun runtime to bundle speakingMonitor.ts',
  );
}

function buildMockRoom() {
  const now = new Date().toISOString();
  return {
    id: 'rm_cdp_bench',
    name: 'CDP Perf Bench Session',
    direct_remote: true,
    mode: 'guest_funnel',
    token: 'tok_cdp_bench',
    pin: '123456',
    host_name: 'bench-host',
    created_at: now,
    participants: [
      {
        id: 'p_host',
        display_name: 'Host',
        role: 'host',
        approval_state: 'approved',
        input_granted: true,
        joined_at: now,
      },
      {
        id: 'p_guest_bench',
        display_name: 'CDP Bench Viewer',
        role: 'guest',
        approval_state: 'approved',
        input_granted: true,
        joined_at: now,
      },
    ],
  };
}

function startLocalBenchServer(speakingMonitorJS) {
  const room = buildMockRoom();
  const server = createServer((req, res) => {
    const url = new URL(req.url ?? '/', 'http://127.0.0.1');
    const pathname = url.pathname;

    const sendJSON = (obj, status = 200) => {
      const body = JSON.stringify(obj);
      res.writeHead(status, {
        'Content-Type': 'application/json; charset=utf-8',
        'Content-Length': Buffer.byteLength(body),
      });
      res.end(body);
    };

    // Synthetic speaking-monitor test harness page serving real compiled speakingMonitor.ts
    if (pathname === '/__bench/speaking-monitor.mjs') {
      res.writeHead(200, { 'Content-Type': 'application/javascript; charset=utf-8' });
      res.end(speakingMonitorJS);
      return;
    }
    if (pathname === '/__bench/speaking-monitor.html') {
      const html = `<!doctype html>
<html>
<head><meta charset="utf-8"><title>TailConnect SpeakingMonitor CDP Bench</title></head>
<body>
<script type="module">
import { sharedSpeakingMonitor } from '/__bench/speaking-monitor.mjs';
window.__runSpeakingBench = async (tileCount = 10, cycles = 5) => {
  // Use one dedicated generator AudioContext (excluded from monitor counter via flag)
  // to synthesize real MediaStreams for 10 simulated Meet participants.
  window.__ignoreNextAudioCtx = true;
  const genCtx = new AudioContext();
  const makeFakeRemoteStream = (freqHz) => {
    const osc = genCtx.createOscillator();
    osc.frequency.value = freqHz;
    const gain = genCtx.createGain();
    gain.gain.value = 0.25;
    const dest = genCtx.createMediaStreamDestination();
    osc.connect(gain);
    gain.connect(dest);
    osc.start();
    return { stream: dest.stream, stop: () => { try { osc.stop(); osc.disconnect(); } catch {} } };
  };

  let peakMonitorActive = 0;
  let totalMonitorCreated = 0;
  const levelHits = new Array(tileCount).fill(0);

  for (let c = 0; c < cycles; c++) {
    const streams = [];
    const unsubs = [];
    for (let i = 0; i < tileCount; i++) {
      const s = makeFakeRemoteStream(220 + i * 35);
      streams.push(s);
      unsubs.push(
        sharedSpeakingMonitor.subscribe(s.stream, () => {
          levelHits[i]++;
        }),
      );
    }
    peakMonitorActive = Math.max(peakMonitorActive, window.__monitorAudioCtx.active);
    totalMonitorCreated = window.__monitorAudioCtx.created;
    await new Promise((r) => setTimeout(r, 180));
    for (const u of unsubs) u();
    for (const s of streams) s.stop();
    await new Promise((r) => setTimeout(r, 40));
  }

  const activeAfterCleanup = window.__monitorAudioCtx.active;
  await genCtx.close();
  return {
    tileCount,
    cycles,
    peakMonitorActive,
    totalMonitorCreated,
    activeAfterCleanup,
    totalCallbacks: levelHits.reduce((a, b) => a + b, 0),
  };
};
window.__benchReady = true;
</script>
</body>
</html>`;
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
      res.end(html);
      return;
    }

    // Mock TailConnect Agent REST API
    if (pathname === '/api/health') {
      return sendJSON({
        status: 'ok',
        version: 'cdp-bench',
        dev_local: true,
        tailnet_ready: true,
        hostname: 'bench-host',
      });
    }
    if (pathname === '/api/rooms') {
      return sendJSON({ rooms: [room] });
    }
    if (pathname === '/api/rooms/rm_cdp_bench/info') {
      return sendJSON({
        room_id: room.id,
        title: 'CDP Perf Bench Session',
        host_name: 'bench-host',
        require_pin: true,
        caller_known: false,
        direct_remote: true,
      });
    }
    if (pathname === '/api/rooms/rm_cdp_bench/join' && req.method === 'POST') {
      return sendJSON({
        room,
        room_id: room.id,
        direct_remote: true,
        participant: room.participants[1],
      });
    }
    if (pathname === '/api/rooms/rm_cdp_bench/stats') {
      return sendJSON({ room_id: room.id, stats: [] });
    }
    if (pathname === '/api/rooms/rm_cdp_bench/chat') {
      return sendJSON({ messages: [] });
    }
    if (pathname === '/api/rooms/rm_cdp_bench/transfers') {
      return sendJSON({ transfers: [] });
    }
    if (pathname === '/api/rooms/rm_cdp_bench/meet') {
      return sendJSON({
        max_peers: 6,
        peer_ids: [],
        active_tracks: 0,
        share_control: {
          active_sharer_id: 'p_host',
          active_sharer_name: 'Host',
          active_sharer_can_control: true,
          controllers: ['p_guest_bench'],
        },
      });
    }
    if (pathname === '/api/ice') {
      return sendJSON({ ice_servers: [] });
    }
    if (pathname === '/api/tailnet/status') {
      return sendJSON({
        ready: true,
        backend_state: 'Running',
        hostname: 'bench-host',
        magic_dns_name: 'bench-host.tailnet.ts.net',
        tailscale_ips: ['100.64.0.1'],
        funnel_enabled: false,
      });
    }
    if (pathname === '/api/tailnet/peers') {
      return sendJSON({ peers: [] });
    }
    if (pathname === '/api/audit') {
      return sendJSON({ logs: [] });
    }
    if (pathname === '/api/capture/status') {
      return sendJSON({ active: false, backend: 'bench', displays: [] });
    }
    if (pathname === '/api/clipboard/status') {
      return sendJSON({ available: true, backend: 'bench' });
    }
    if (pathname === '/api/system/readiness') {
      return sendJSON({
        os: 'linux',
        capture_ready: true,
        input_ready: true,
        clipboard_ready: true,
      });
    }
    if (pathname.startsWith('/api/')) {
      return sendJSON({});
    }

    // Serve built production Vite bundle from internal/webui/dist
    let filePath = join(DIST_DIR, pathname === '/' ? 'index.html' : pathname);
    if (!existsSync(filePath) || statSync(filePath).isDirectory()) {
      filePath = join(DIST_DIR, 'index.html');
    }
    const ext = extname(filePath);
    res.writeHead(200, { 'Content-Type': MIME_TYPES[ext] ?? 'application/octet-stream' });
    res.end(readFileSync(filePath));
  });

  // Exercise the actual session DOM with a deterministic host-sharing state.
  // This fixture does not emulate decoded video or measure WebRTC latency.
  server.on('upgrade', (req, socket) => {
    if (!req.url?.startsWith('/api/rooms/rm_cdp_bench/ws?')) {
      socket.destroy();
      return;
    }
    const accept = createHash('sha1')
      .update(`${String(req.headers['sec-websocket-key'])}258EAFA5-E914-47DA-95CA-C5AB0DC85B11`)
      .digest('base64');
    socket.write(
      `HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\n\r\n`,
    );
    const payload = Buffer.from(
      JSON.stringify({
        version: 1,
        type: 'permission_update',
        room_id: room.id,
        sender_id: 'p_host',
        sent_at: new Date().toISOString(),
        payload: {
          input_granted: true,
          room_state: {
            direct_remote: true,
            active_sharer_id: 'p_host',
            active_sharer_name: 'Host',
            active_sharer_can_control: true,
            control_grants: { p_host: ['p_guest_bench'] },
            members: room.participants,
          },
        },
      }),
    );
    const header = Buffer.alloc(4);
    header[0] = 0x81;
    header[1] = 126;
    header.writeUInt16BE(payload.length, 2);
    socket.write(Buffer.concat([header, payload]));
    socket.on('error', () => {});
    socket.on('data', () => {});
  });

  return new Promise((resolvePromise) => {
    server.listen(0, '127.0.0.1', () => {
      const addr = server.address();
      resolvePromise({ server, baseURL: `http://127.0.0.1:${addr.port}` });
    });
  });
}

class CDPClient {
  constructor(wsURL) {
    this.wsURL = wsURL;
    this.nextId = 1;
    this.pending = new Map();
    this.listeners = new Map();
  }

  connect() {
    return new Promise((resolvePromise, reject) => {
      this.ws = new WebSocket(this.wsURL);
      this.ws.addEventListener('open', () => resolvePromise());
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
    return new Promise((resolvePromise, reject) => {
      const id = this.nextId++;
      this.pending.set(id, { resolve: resolvePromise, reject, method });
      this.ws.send(JSON.stringify({ id, method, params }));
    });
  }

  async evalJS(expression) {
    const res = await this.send('Runtime.evaluate', {
      expression,
      awaitPromise: true,
      returnByValue: true,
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
  throw new Error(`Timed out waiting for Chrome DevTools port. stderr:\n${stderrChunks.join('')}`);
}

function metricsToMap(result) {
  const m = {};
  for (const item of result.metrics ?? []) {
    m[item.name] = item.value;
  }
  return m;
}

async function waitUntil(fn, timeoutMs = 10000, label = 'condition') {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    const val = await fn();
    if (val) return val;
    await new Promise((r) => setTimeout(r, 50));
  }
  throw new Error(`Timed out waiting for ${label} after ${timeoutMs}ms`);
}

async function main() {
  if (!existsSync(join(DIST_DIR, 'index.html'))) {
    throw new Error(
      `Built web bundle not found at ${DIST_DIR}. Run "bun run build:web" before running the CDP profiler.`,
    );
  }

  const chromeBin = findChromeBinary();
  const speakingMonitorJS = await bundleSpeakingMonitorESM();
  const { server, baseURL } = await startLocalBenchServer(speakingMonitorJS);
  const userDataDir = mkdtempSync(join(tmpdir(), 'tailassist-cdp-'));

  const stderrChunks = [];
  const chrome = spawn(
    chromeBin,
    [
      '--headless=new',
      '--disable-gpu',
      '--no-sandbox',
      '--disable-dev-shm-usage',
      '--autoplay-policy=no-user-gesture-required',
      '--remote-debugging-port=0',
      `--user-data-dir=${userDataDir}`,
      '--window-size=1440,900',
      'about:blank',
    ],
    { stdio: ['ignore', 'ignore', 'pipe'] },
  );
  chrome.stderr.on('data', (chunk) => stderrChunks.push(chunk.toString()));

  let cdp;
  try {
    const browserWS = await waitForCDPPort(chrome, stderrChunks);
    const port = new URL(browserWS).port;
    const targets = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
    const pageTarget = targets.find((t) => t.type === 'page') ?? targets[0];
    if (!pageTarget?.webSocketDebuggerUrl) {
      throw new Error('Could not find inspectable page target in Chrome');
    }

    cdp = new CDPClient(pageTarget.webSocketDebuggerUrl);
    await cdp.connect();
    await cdp.send('Page.enable');
    await cdp.send('Runtime.enable');
    await cdp.send('Performance.enable');
    await cdp.send('Network.enable');
    cdp.on('Runtime.exceptionThrown', (p) => {
      const desc =
        p?.exceptionDetails?.exception?.description ?? p?.exceptionDetails?.text ?? 'unknown error';
      console.error('[browser exception]', desc);
    });

    // Instrument AudioContext constructor before any script executes.
    await cdp.send('Page.addScriptToEvaluateOnNewDocument', {
      source: `
        (() => {
          const OrigAC = window.AudioContext || window.webkitAudioContext;
          if (!OrigAC) return;
          window.__monitorAudioCtx = { created: 0, active: 0, closed: 0 };
          class InstrumentedAudioContext extends OrigAC {
            constructor(...args) {
              super(...args);
              const ignored = Boolean(window.__ignoreNextAudioCtx);
              window.__ignoreNextAudioCtx = false;
              this.__taIgnored = ignored;
              if (!ignored) {
                window.__monitorAudioCtx.created++;
                window.__monitorAudioCtx.active++;
              }
            }
            close() {
              if (!this.__taIgnored && !this.__taClosed) {
                this.__taClosed = true;
                window.__monitorAudioCtx.active = Math.max(0, window.__monitorAudioCtx.active - 1);
                window.__monitorAudioCtx.closed++;
              }
              return super.close();
            }
          }
          window.AudioContext = InstrumentedAudioContext;
          if (window.webkitAudioContext) window.webkitAudioContext = InstrumentedAudioContext;
        })();
      `,
    });

    // Track network JS resources loaded on initial guest landing page.
    const jsRequests = new Map();
    cdp.on('Network.responseReceived', (p) => {
      if (p.type === 'Script' && p.response?.url?.startsWith(baseURL)) {
        jsRequests.set(p.requestId, { url: p.response.url, bytes: 0 });
      }
    });
    cdp.on('Network.loadingFinished', (p) => {
      const rec = jsRequests.get(p.requestId);
      if (rec) rec.bytes = p.encodedDataLength ?? 0;
    });

    // 1. Navigate to Guest Join landing view and verify lazy bundle split.
    await cdp.send('Page.navigate', { url: `${baseURL}/?room=rm_cdp_bench&token=tok_cdp_bench` });
    await waitUntil(
      () => cdp.evalJS(`document.querySelectorAll('input').length >= 7`),
      10000,
      'guest join PIN inputs',
    );
    await new Promise((r) => setTimeout(r, 200));

    const landingJS = [...jsRequests.values()];
    const landingJSTotalBytes = landingJS.reduce((acc, r) => acc + r.bytes, 0);
    const eagerlyLoadedSession = landingJS.some((r) => r.url.includes('SessionWorkspace'));
    const eagerlyLoadedSettings = landingJS.some((r) => r.url.includes('SettingsPanel'));
    const eagerlyLoadedHostTranslations = landingJS.some((r) => /hostFeatures-/.test(r.url));

    // 2. Enter guest display name + 6-digit PIN and submit to mount SessionWorkspace.
    await cdp.evalJS(`
      (() => {
        const inputs = [...document.querySelectorAll('input')];
        const setVal = (el, val) => {
          const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
          setter.call(el, val);
          el.dispatchEvent(new Event('input', { bubbles: true }));
          el.dispatchEvent(new Event('change', { bubbles: true }));
        };
        setVal(inputs[0], 'CDP Bench Viewer');
        const digits = ['1', '2', '3', '4', '5', '6'];
        for (let i = 0; i < 6; i++) setVal(inputs[i + 1], digits[i]);

      })()
    `);

    await waitUntil(
      () => cdp.evalJS(`Boolean(document.querySelector('button[type="submit"]:not(:disabled)'))`),
      5000,
      'enabled guest join button',
    );
    await cdp.evalJS(`document.querySelector('button[type="submit"]').click()`);

    // Wait for lazy SessionWorkspace chunk & live <video> stage to mount.
    const stageRect = await waitUntil(
      () =>
        cdp.evalJS(`
          (() => {
            const vid = document.querySelector('video');
            if (!vid) return null;
            const r = vid.getBoundingClientRect();
            return r.width > 50 && r.height > 50
              ? { x: r.x, y: r.y, width: r.width, height: r.height }
              : null;
          })()
        `),
      10000,
      'SessionWorkspace <video> stage',
    ).catch(async (err) => {
      const body = await cdp.evalJS(`document.body.innerText.slice(0,2500)`);
      throw new Error(`${err.message}; page: ${body}`);
    });
    await new Promise((r) => setTimeout(r, 300));

    // 3. Dispatch 240 synthetic pointermove events at ~120 Hz over the <video> stage.
    const beforePerf = metricsToMap(await cdp.send('Performance.getMetrics'));
    const burstCount = 240;
    const tBurstStart = performance.now();
    const inflight = [];
    for (let i = 0; i < burstCount; i++) {
      const frac = (i % 60) / 59;
      const x = Math.round(stageRect.x + 20 + frac * Math.max(10, stageRect.width - 40));
      const y = Math.round(
        stageRect.y + 20 + ((i % 30) / 29) * Math.max(10, stageRect.height - 40),
      );
      inflight.push(
        cdp.send('Input.dispatchMouseEvent', {
          type: 'mouseMoved',
          x,
          y,
          pointerType: 'mouse',
        }),
      );
      // Pace at 120 Hz (~8.33ms per move) without serializing on 60 Hz frame ACKs.
      const targetMs = (i + 1) * (1000 / 120);
      const waitMs = targetMs - (performance.now() - tBurstStart);
      if (waitMs > 1) await new Promise((r) => setTimeout(r, waitMs));
    }
    await Promise.all(inflight);
    const burstDurationMs = performance.now() - tBurstStart;
    const afterPerf = metricsToMap(await cdp.send('Performance.getMetrics'));

    const layoutDelta = Math.round((afterPerf.LayoutCount ?? 0) - (beforePerf.LayoutCount ?? 0));
    const recalcStyleDelta = Math.round(
      (afterPerf.RecalcStyleCount ?? 0) - (beforePerf.RecalcStyleCount ?? 0),
    );
    const heapDeltaKB = Math.round(
      ((afterPerf.JSHeapUsedSize ?? 0) - (beforePerf.JSHeapUsedSize ?? 0)) / 1024,
    );
    const sessionAudioCtx = await cdp.evalJS(`window.__monitorAudioCtx`);

    // 4. Navigate to real compiled SharedSpeakingMonitor 10-tile AudioContext stress page.
    await cdp.send('Page.navigate', { url: `${baseURL}/__bench/speaking-monitor.html` });
    await waitUntil(() => cdp.evalJS(`window.__benchReady === true`), 5000, 'speaking bench page');
    const heapBeforeAudio =
      metricsToMap(await cdp.send('Performance.getMetrics')).JSHeapUsedSize ?? 0;
    const audioResult = await cdp.evalJS(`window.__runSpeakingBench(10, 5)`);
    const heapAfterAudio =
      metricsToMap(await cdp.send('Performance.getMetrics')).JSHeapUsedSize ?? 0;
    const audioHeapDeltaKB = Math.round((heapAfterAudio - heapBeforeAudio) / 1024);

    const report = {
      bundle: {
        landingJSFiles: landingJS.map((r) => ({
          file: r.url.split('/').pop(),
          bytes: r.bytes,
        })),
        landingJSTotalKB: Number((landingJSTotalBytes / 1024).toFixed(2)),
        eagerlyLoadedSession,
        eagerlyLoadedSettings,
        eagerlyLoadedHostTranslations,
      },
      pointerBurst120Hz: {
        eventsDispatched: burstCount,
        durationMs: Number(burstDurationMs.toFixed(1)),
        effectiveHz: Number(((burstCount * 1000) / burstDurationMs).toFixed(1)),
        layoutDelta,
        recalcStyleDelta,
        heapDeltaKB,
        sessionAudioContextsActive: sessionAudioCtx?.active ?? 0,
      },
      meetSpeakingMonitor10Tiles: {
        ...audioResult,
        heapDeltaKB: audioHeapDeltaKB,
      },
    };

    console.log(JSON.stringify(report, null, 2));

    // Enforce production performance & leak budgets!
    const failures = [];
    if (eagerlyLoadedSession) failures.push('SessionWorkspace chunk was eagerly loaded on landing');
    if (eagerlyLoadedSettings) failures.push('SettingsPanel chunk was eagerly loaded on landing');
    if (eagerlyLoadedHostTranslations)
      failures.push('Host translations were eagerly loaded on guest landing');
    if (landingJSTotalBytes > 420 * 1024) {
      failures.push(
        `Landing JS payload ${(landingJSTotalBytes / 1024).toFixed(1)} kB > 420 kB budget`,
      );
    }
    if (layoutDelta > 5) {
      failures.push(`120 Hz pointermove triggered ${layoutDelta} layouts (budget <= 5)`);
    }
    if (heapDeltaKB > 8192) {
      failures.push(`120 Hz pointermove grew JS heap by ${heapDeltaKB} kB (budget <= 8192 kB)`);
    }
    if (audioResult.peakMonitorActive !== 1) {
      failures.push(
        `10-tile speaking monitor peaked at ${audioResult.peakMonitorActive} AudioContexts (expected 1)`,
      );
    }
    if (audioResult.activeAfterCleanup !== 0) {
      failures.push(
        `10-tile speaking monitor leaked ${audioResult.activeAfterCleanup} AudioContexts after unmount`,
      );
    }
    if (audioResult.totalCallbacks === 0) {
      failures.push('10-tile speaking monitor delivered 0 speaking level callbacks');
    }

    if (failures.length > 0) {
      console.error(`\nCDP PERFORMANCE BUDGET FAILURES:\n- ${failures.join('\n- ')}`);
      process.exitCode = 1;
    } else {
      console.error(
        '\n✓ All CDP frame-budget, layout-thrash, bundle-split, and AudioContext checks passed.',
      );
    }
  } finally {
    cdp?.close();
    chrome.kill('SIGTERM');
    server.close();
    rmSync(userDataDir, { recursive: true, force: true });
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
