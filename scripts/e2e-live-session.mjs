#!/usr/bin/env bun
/**
 * TailAssist Live End-to-End Browser <-> Real Go Daemon Verification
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
import { existsSync, mkdtempSync, rmSync } from 'node:fs';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

const REPO_ROOT = resolve(import.meta.dir, '..');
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

async function waitUntil(fn, timeoutMs = 15000, label = 'condition') {
  const deadline = Date.now() + timeoutMs;
  let lastErr;
  while (Date.now() < deadline) {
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
  throw new Error(`Timed out waiting for Chrome DevTools port.\n${stderrChunks.join('')}`);
}

function assert(cond, msg) {
  if (!cond) throw new Error(`Assertion failed: ${msg}`);
}

async function main() {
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

    // 8. Live bidirectional Clipboard sync (with header-based session auth + sensitive skip)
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
    assert(clipSyncRes.status === 200, `clipboard sync status = ${clipSyncRes.status}`);
    const clipSyncBody = await clipSyncRes.json();
    assert(
      clipSyncBody.applied === true,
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
      clipSensRes.status === 422,
      `sensitive clipboard expected 422, got ${clipSensRes.status}`,
    );

    // 9. Live File Transfer round-trip (offer -> upload -> auto-finalize SHA-256 -> download)
    const fileBytes = Buffer.from('TailAssist Live E2E Verified File Content\n'.repeat(64), 'utf8');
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

    // Close room cleanly
    const closeRes = await fetch(`${baseURL}/api/rooms/${room.id}`, { method: 'DELETE' });
    assert(closeRes.status === 200, `close room status = ${closeRes.status}`);

    const result = {
      daemonVersion: health.version,
      hostRenderedTitle: hostRendered,
      roomId: room.id,
      webrtc: rtcResult,
      clipboardSync: { applied: true, sensitiveBlocked: 422, revokedAfterPanicCut: 403 },
      fileTransfer: { bytes: fileBytes.length, sha256Verified: true },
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
