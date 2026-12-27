import { afterEach, beforeEach, describe, expect, mock, spyOn, test } from 'bun:test';

const audioNode = globalThis.AudioWorkletNode;
globalThis.AudioWorkletNode ??= class {} as typeof AudioWorkletNode;
for (const asset of [
  'gtcrn.wasm?url',
  'gtcrnWorklet.js?url',
  'noiseGateWorklet.js?url&no-inline',
  'rnnoise.wasm?url',
  'rnnoise_simd.wasm?url',
  'rnnoiseWorklet.js?url',
]) {
  mock.module(`@sapphi-red/web-noise-suppressor/${asset}`, () => ({
    default: `/assets/${asset.split('?')[0]}`,
  }));
}
const { TailConnectWebRTC, resolveICEServers } = await import('./webrtc');
globalThis.AudioWorkletNode = audioNode;

const originalWindow = (globalThis as { window?: unknown }).window;
beforeEach(() => {
  (globalThis as { window: unknown }).window = {
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
  };
});
afterEach(() => {
  (globalThis as { window?: unknown }).window = originalWindow;
});

describe('private locked-pointer receipts', () => {
  function controller() {
    const onSnapshot = mock(() => {});
    const rtc = new TailConnectWebRTC({
      roomId: 'room',
      participantId: 'viewer',
      token: 'token',
      onSnapshot,
    });
    const peer = rtc as unknown as {
      snap: import('./webrtc').WebRTCSessionSnapshot;
      update(patch: Partial<import('./webrtc').WebRTCSessionSnapshot>): void;
      handleControlMessage(raw: string): void;
    };
    peer.update({ wsState: 'connected', connectionState: 'connected', openChannels: ['control'] });
    const receive = (kind: string, more = {}) =>
      peer.handleControlMessage(
        JSON.stringify({ kind, sent_at: new Date().toISOString(), ...more }),
      );
    const grant = () => receive('permission_update', { input_granted: true });
    return { peer, receive, grant, rtc, onSnapshot };
  }

  test('feedback never grants input and clears immediately on revoke or Panic Cut', () => {
    const { peer, receive, grant } = controller();
    receive('locked_pointer_moved', { input_granted: true });
    receive('locked_pointer_moved');
    expect(peer.snap.inputGranted).toBe(false);
    expect(peer.snap.recentLockedPointerMove).toBe(false);
    grant();
    receive('locked_pointer_moved', { cursor: { x: 0.1, y: 0.9 } });
    expect(peer.snap.recentLockedPointerMove).toBe(false);
    receive('locked_pointer_moved');
    expect(peer.snap.recentLockedPointerMove).toBe(true);
    receive('permission_update', { input_granted: false });
    expect(peer.snap.recentLockedPointerMove).toBe(false);
    grant();
    receive('locked_pointer_moved');
    receive('panic_cut');
    receive('locked_pointer_moved');
    expect(peer.snap.recentLockedPointerMove).toBe(false);
    expect(peer.snap.inputGranted).toBe(false);
  });

  test('repeated receipts only extend the notice and expiration preserves the grant', () => {
    const { peer, receive, grant, onSnapshot } = controller();
    const timers = new Map<number, () => void>();
    let next = 0;
    window.setTimeout = ((fn: () => void, duration: number) => {
      expect(duration).toBe(4000);
      timers.set(++next, fn);
      return next;
    }) as typeof window.setTimeout;
    window.clearTimeout = (id) => timers.delete(Number(id));
    grant();
    const before = peer.snap;
    receive('locked_pointer_moved');
    const count = onSnapshot.mock.calls.length;
    receive('locked_pointer_moved');
    expect(onSnapshot).toHaveBeenCalledTimes(count);
    expect([...timers.keys()]).toEqual([2]);
    expect(peer.snap).toEqual({ ...before, recentLockedPointerMove: true });
    timers.get(2)?.();
    expect(peer.snap).toEqual(before);
  });

  test('losing signaling, the control channel or the connection clears and suppresses feedback', () => {
    for (const patch of [
      { wsState: 'reconnecting' },
      { connectionState: 'disconnected' },
      { openChannels: [] },
    ] as const) {
      const { peer, receive, grant, rtc } = controller();
      grant();
      receive('locked_pointer_moved');
      expect(peer.snap.recentLockedPointerMove).toBe(true);
      peer.update(patch);
      receive('locked_pointer_moved');
      expect(peer.snap.recentLockedPointerMove).toBe(false);
      rtc.disconnect();
      expect(peer.snap.inputGranted).toBe(false);
    }
  });
});

function directPeer() {
  const rtc = new TailConnectWebRTC({
    roomId: 'room',
    participantId: 'peer',
    token: 'token',
    onSnapshot() {},
  });
  const dc = { readyState: 'open', bufferedAmount: 0, send: mock((_raw: unknown) => {}) };
  const peer = rtc as unknown as {
    channels: Map<string, typeof dc>;
    handleFileDataMessage(raw: unknown): void;
    wakeFileDataWaiters(): void;
    abortActiveFileDataTransfers(): void;
  };
  peer.channels.set('filedata', dc);
  const control = (msg: object) =>
    peer.handleFileDataMessage(JSON.stringify({ id: 'test', ...msg }));
  control({ kind: 'ready', max_chunk: 65536 });
  const chunk = (offset: number, data: Uint8Array) => {
    const frame = new Uint8Array(14 + data.length);
    frame.set([2, 4, ...new TextEncoder().encode('test')]);
    new DataView(frame.buffer).setBigUint64(6, BigInt(offset));
    frame.set(data, 14);
    peer.handleFileDataMessage(frame.buffer);
  };
  return { rtc, peer, dc, control, chunk };
}

describe('direct WebRTC file downloads', () => {
  test('a multi-gigabyte download can stream its first frame and cancel without a Blob', async () => {
    const { rtc, dc, chunk } = directPeer();
    const reader = rtc.openFileDownloadDirect('test', 4 * 1024 ** 3).getReader();
    await Promise.resolve();
    const request = JSON.parse(String(dc.send.mock.calls[0][0]));
    expect(request.kind).toBe('download_req');
    chunk(0, new Uint8Array([7]));
    expect((await reader.read()).value).toEqual(new Uint8Array([7]));
    await reader.cancel();
    expect(JSON.parse(String(dc.send.mock.calls[1][0]))).toEqual({
      kind: 'download_cancel',
      id: 'test',
      request_id: request.request_id,
    });
  });

  test('stream completion waits for the matching host acknowledgment', async () => {
    const { rtc, dc, chunk, control } = directPeer();
    const reader = rtc.openFileDownloadDirect('test', 1).getReader();
    await Promise.resolve();
    const request = JSON.parse(String(dc.send.mock.calls[0][0]));
    chunk(0, new Uint8Array([9]));
    expect((await reader.read()).value).toEqual(new Uint8Array([9]));
    control({ kind: 'download_done', request_id: request.request_id, size: 1 });
    expect((await reader.read()).done).toBe(true);
    expect(dc.send).toHaveBeenCalledTimes(1);
  });

  test('a slow disk cancels the producer before more than 64 frames queue', async () => {
    const { rtc, dc, chunk } = directPeer();
    const stream = rtc.openFileDownloadDirect('test', 100);
    await Promise.resolve();
    for (let i = 0; i < 64; i++) chunk(i, new Uint8Array([1]));
    expect(dc.send).toHaveBeenCalledTimes(1);
    chunk(64, new Uint8Array([1]));
    expect(JSON.parse(String(dc.send.mock.calls[1][0])).kind).toBe('download_cancel');
    await Promise.resolve();
    await Promise.resolve();
    await expect(stream.getReader().read()).rejects.toThrow('interrupted');
  });

  test('cancels only the failed attempt and ignores its delayed completion', async () => {
    const { rtc, dc, chunk, control } = directPeer();
    const first = rtc.openFileDownloadDirect('test', 1).getReader();
    await Promise.resolve();
    const request = JSON.parse(String(dc.send.mock.calls[0][0]));
    expect(request.request_id).toBeTruthy();
    chunk(1, new Uint8Array([7]));
    await expect(first.read()).rejects.toThrow('interrupted');
    expect(JSON.parse(String(dc.send.mock.calls[1][0]))).toEqual({
      kind: 'download_cancel',
      id: 'test',
      request_id: request.request_id,
    });
    const retry = rtc.openFileDownloadDirect('test', 1).getReader();
    await Promise.resolve();
    const next = JSON.parse(String(dc.send.mock.calls[2][0]));
    expect(next.request_id).not.toEqual(request.request_id);
    control({ kind: 'download_done', request_id: request.request_id, size: 1 });
    control({ kind: 'download_err', request_id: request.request_id });
    chunk(0, new Uint8Array([9]));
    control({ kind: 'download_done', request_id: next.request_id, size: 1 });
    expect((await retry.read()).value).toEqual(new Uint8Array([9]));
    expect((await retry.read()).done).toBe(true);
  });

  test('assembles only payload views, in order, with exact completion size', async () => {
    const { rtc, chunk, control } = directPeer();
    const result = rtc.openFileDownloadDirect('test', 65538).getReader();
    await Promise.resolve();
    chunk(0, new Uint8Array(65536).fill(7));
    chunk(65536, new Uint8Array([5, 8]));
    control({ kind: 'download_done', size: 65538 });
    const part = (await result.read()).value;
    expect(part?.length).toBe(65536);
    expect(part?.at(-1)).toBe(7);
    expect((await result.read()).value).toEqual(new Uint8Array([5, 8]));
    expect((await result.read()).done).toBe(true);
    const empty = rtc.openFileDownloadDirect('test', 0).getReader();
    await Promise.resolve();
    control({ kind: 'download_done' });
    expect((await empty.read()).done).toBe(true);
  });

  test('rejects malformed frames and inconsistent completion sizes', async () => {
    for (const [size, offset, len, done] of [
      [4, 0, 2, 2],
      [4, 0, 5, 5],
      [4, 0, 4, 3],
      [4, 0, 4, undefined],
      [4, 1, 4, 4],
      [4, 0, 0, 0],
      [65537, 0, 65537, 65537],
    ] as const) {
      const { rtc, chunk, control } = directPeer();
      const result = rtc.openFileDownloadDirect('test', size);
      await Promise.resolve();
      chunk(offset, new Uint8Array(len));
      control({ kind: 'download_done', size: done });
      await expect(result.pipeTo(new WritableStream())).rejects.toThrow('interrupted');
    }
  });

  test('rejects invalid sizes and releases active streams on disconnect', async () => {
    const { rtc, dc, peer } = directPeer();
    for (const size of [NaN, -1, 1.5, Number.MAX_SAFE_INTEGER + 1]) {
      await expect(rtc.openFileDownloadDirect('test', size).getReader().read()).rejects.toThrow(
        'interrupted',
      );
    }
    expect(dc.send).not.toHaveBeenCalled();
    const large = rtc.openFileDownloadDirect('large', 4 * 1024 ** 3);
    await Promise.resolve();
    expect(dc.send).toHaveBeenCalledTimes(1);
    peer.abortActiveFileDataTransfers();
    await expect(large.getReader().read()).rejects.toThrow('interrupted');
  });

  test('limits concurrent requests and extends one idle timer as data arrives', async () => {
    const { rtc, dc, peer, chunk } = directPeer();
    const schedule = spyOn(window, 'setTimeout').mockReturnValue(1);
    const clock = spyOn(performance, 'now').mockReturnValue(0);
    try {
      const pending = ['test', 'b', 'c', 'd'].map((id) => rtc.openFileDownloadDirect(id, 2));
      await expect(rtc.openFileDownloadDirect('e', 2).getReader().read()).rejects.toThrow(
        'interrupted',
      );
      expect(dc.send).toHaveBeenCalledTimes(4);
      const checkIdle = schedule.mock.calls[0][0] as () => void;
      clock.mockReturnValue(10_000);
      chunk(0, new Uint8Array([42]));
      expect(schedule).toHaveBeenCalledTimes(4);
      clock.mockReturnValue(20_000);
      checkIdle();
      expect(schedule.mock.calls[4][1]).toEqual(10_000);
      clock.mockReturnValue(30_000);
      checkIdle();
      await expect(pending[0].pipeTo(new WritableStream())).rejects.toThrow('interrupted');
      expect(JSON.parse(String(dc.send.mock.calls[4][0])).kind).toBe('download_cancel');
    } finally {
      peer.abortActiveFileDataTransfers();
      schedule.mockRestore();
      clock.mockRestore();
    }
  });
});

describe('direct WebRTC file uploads', () => {
  test('reuses one frame and sends exact offsets and final partial payload', async () => {
    const { rtc, dc, control } = directPeer();
    const buffers = new Set<ArrayBuffer>();
    const frames: Uint8Array[] = [];
    dc.send.mockImplementation((raw) => {
      const frame = raw as Uint8Array<ArrayBuffer>;
      buffers.add(frame.buffer);
      frames.push(frame.slice());
      if (frames.length === 2)
        queueMicrotask(() => control({ kind: 'ack', status: 'completed', bytes: 65538 }));
    });
    const file = new File([new Uint8Array(65537), new Uint8Array([99])], 'test');
    expect((await rtc.uploadFileDirect('test', file, 1)).completed).toBe(true);
    expect(buffers.size).toBe(1);
    expect(frames.map((f) => new DataView(f.buffer).getBigUint64(6))).toEqual([1n, 65537n]);
    expect(frames[1].slice(14)).toEqual(new Uint8Array([99]));
  });

  test('requires valid, monotonic, sent byte counts and a full completion ack', async () => {
    for (const bytes of [-1, 0.5, 2, 3, 5, undefined]) {
      const { rtc, dc, control } = directPeer();
      dc.send.mockImplementation(() =>
        queueMicrotask(() => {
          control({ kind: 'ack', status: 'in_progress', bytes: 3 });
          control({ kind: 'ack', status: 'completed', bytes });
        }),
      );
      const result = await rtc.uploadFileDirect('test', new File(['data'], 'test'), 0);
      expect(result).toMatchObject({ completed: false, bytes: 3, checkServerOffset: true });
    }
    const { rtc, dc, control } = directPeer();
    dc.send.mockImplementation(() =>
      queueMicrotask(() => control({ kind: 'ack', status: 'completed' })),
    );
    expect((await rtc.uploadFileDirect('test', new File([], 'test'), 0)).completed).toBe(true);
  });

  test('server storage limits do not trigger another upload over HTTP', async () => {
    for (const code of ['staging_quota', 'transfer_limit']) {
      const { rtc, dc, control } = directPeer();
      dc.send.mockImplementation(() =>
        queueMicrotask(() => control({ kind: 'err', code, error: 'Storage full' })),
      );
      expect(await rtc.uploadFileDirect('test', new File(['data'], 'test'), 0)).toMatchObject({
        completed: false,
        error: 'Storage full',
        fallbackToHttp: false,
      });
    }
  });

  test('a stalled queue stays bounded until the idle timeout triggers fallback', async () => {
    const { rtc, peer, dc } = directPeer();
    const clock = spyOn(performance, 'now').mockReturnValue(0);
    try {
      dc.bufferedAmount = 4 * 1024 * 1024;
      const result = rtc.uploadFileDirect('test', new File(['data'], 'test'), 0);
      await Bun.sleep(0);
      peer.wakeFileDataWaiters();
      await Bun.sleep(0);
      expect(dc.send).not.toHaveBeenCalled();
      clock.mockReturnValue(30_001);
      peer.wakeFileDataWaiters();
      expect(await result).toMatchObject({ completed: false, bytes: 0, fallbackToHttp: true });
      expect(dc.send).not.toHaveBeenCalled();
    } finally {
      clock.mockRestore();
    }
  });
});

function setup() {
  const client = new TailConnectWebRTC({
    roomId: 'meeting',
    participantId: 'viewer',
    token: 'token',
    onSnapshot: () => {},
  });
  const peer = client as unknown as {
    handleControlMessage(raw: string): void;
    pendingQualityOverride: string | null;
    meetRemoteCount(): number;
  };
  return { client, peer };
}

test('reconnecting leaves a newer choice by another participant intact', () => {
  const { client, peer } = setup();
  client.requestQualityOverride('auto');
  expect(peer.pendingQualityOverride).toBe('auto');
  client.sendControl = () => true;
  client.requestQualityOverride('ultra');
  peer.handleControlMessage(JSON.stringify({ kind: 'quality_override', quality_override: 'auto' }));
  expect(peer.pendingQualityOverride).toBeNull();
});

test('silent viewers count toward camera scaling', () => {
  const { peer } = setup();
  peer.handleControlMessage(
    JSON.stringify({
      kind: 'room_state',
      room_state: { members: Array.from({ length: 6 }, (_, id) => ({ id: String(id) })) },
    }),
  );
  expect(peer.meetRemoteCount()).toBe(5);
});

test('a failed room ICE lookup never adds an unrelated public server', async () => {
  const { api } = await import('./api');
  const lookup = spyOn(api, 'getICEServers').mockRejectedValue(new Error('offline'));
  try {
    expect(await resolveICEServers('private', 'token')).toEqual([]);
  } finally {
    lookup.mockRestore();
  }
});

describe('meeting negotiation recovery', () => {
  function setup() {
    const rtc = new TailConnectWebRTC({
      roomId: 'room',
      participantId: 'viewer',
      token: 'token',
      onSnapshot: () => {},
    });
    const sent: string[] = [];
    const pc = {
      signalingState: 'have-local-offer',
      connectionState: 'connected',
      setLocalDescription: mock(async () => {}),
      setRemoteDescription: mock(async () => {}),
      createAnswer: async () => ({ type: 'answer', sdp: 'answer' }),
      createOffer: async () => ({ type: 'offer', sdp: 'offer' }),
      addIceCandidate: mock(async () => {}).mockRejectedValueOnce(new Error('stale')),
      close: () => {},
    };
    const peer = rtc as unknown as {
      handleSignal(env: { type: string; payload: { sdp: string } }): Promise<void>;
      sigChain: Promise<void>;
      pendingICE: RTCIceCandidateInit[];
      channels: Map<string, unknown>;
      renegotiateLocalOffer(): Promise<void>;
      schedulePeerRebuild(ms: number): void;
      rebuildTimer: number | null;
    };
    Object.assign(peer, {
      pc,
      socket: { send: ({ type }: { type: string }) => sent.push(type), close: () => {} },
    });
    return { rtc, peer, pc, sent };
  }

  test('a colliding host offer is answered before retrying local media changes', async () => {
    const { rtc, peer, pc, sent } = setup();
    try {
      peer.pendingICE.push({ candidate: 'stale' }, { candidate: 'valid' });
      await peer.handleSignal({ type: 'sdp_offer', payload: { sdp: 'remote' } });
      await peer.sigChain;
      expect(pc.setLocalDescription).toHaveBeenCalledWith({ type: 'rollback' });
      expect(pc.addIceCandidate).toHaveBeenCalledTimes(2);
      expect(sent).toEqual(['sdp_answer', 'sdp_offer']);
    } finally {
      rtc.disconnect();
    }
  });

  test('concurrent local changes wait for the outstanding answer and coalesce', async () => {
    const { rtc, peer, sent } = setup();
    try {
      await Promise.all([peer.renegotiateLocalOffer(), peer.renegotiateLocalOffer()]);
      expect(sent).toEqual([]);
      await peer.handleSignal({ type: 'sdp_answer', payload: { sdp: 'answer' } });
      await peer.sigChain;
      expect(sent).toEqual(['sdp_offer']);
    } finally {
      rtc.disconnect();
    }
  });

  test('a rejected answer schedules recovery and disconnect cancels it', async () => {
    const { rtc, peer, pc } = setup();
    pc.setRemoteDescription.mockRejectedValueOnce(new Error('bad answer'));
    await peer.handleSignal({ type: 'sdp_answer', payload: { sdp: 'bad' } });
    await peer.sigChain;
    expect(peer.rebuildTimer).not.toBeNull();
    rtc.disconnect();
    expect(peer.rebuildTimer).toBeNull();
  });

  test('key releases are never put on an unreliable channel when control closes', () => {
    const { rtc, peer } = setup();
    const send = mock(() => {});
    peer.channels.set('input', { readyState: 'open', send });
    expect(rtc.sendInput({ kind: 'key', down: false } as Parameters<typeof rtc.sendInput>[0])).toBe(
      false,
    );
    expect(send).not.toHaveBeenCalled();
  });
});

test('permission, missing-device and busy-device failures have distinct recovery messages', async () => {
  const { mediaDeviceError } = await import('./webrtc');
  const messages = ['NotAllowedError', 'NotFoundError', 'NotReadableError'].map((name) =>
    mediaDeviceError(new DOMException('', name), 'unknown'),
  );
  expect(new Set(messages).size).toBe(3);
  expect(messages).not.toContain('unknown');
});

test('a queued mic change never restarts capture after leaving', async () => {
  const rtc = new TailConnectWebRTC({
    roomId: 'room',
    participantId: 'viewer',
    token: 'token',
    onSnapshot: () => {},
  });
  const { promise, resolve } = Promise.withResolvers<void>();
  const change = mock(async () => {
    await promise;
  });
  Object.assign(rtc, { toggleMeetMicNow: change });
  const first = rtc.toggleMeetMic();
  const second = rtc.toggleMeetMic();
  await Promise.resolve();
  expect(change).toHaveBeenCalledTimes(1);
  await rtc.leaveMeetMedia();
  resolve();
  await Promise.all([first, second]);
  expect(change).toHaveBeenCalledTimes(1);
});

test('only foreground screen viewers ask for a fresh frame', () => {
  const original = Object.getOwnPropertyDescriptor(globalThis, 'document');
  try {
    for (const recvScreen of [false, true]) {
      const rtc = new TailConnectWebRTC({
        roomId: 'room',
        participantId: 'viewer',
        token: 'token',
        recvScreen,
        onSnapshot: () => {},
      });
      const control = spyOn(rtc, 'sendControl');
      const peer = rtc as unknown as { resumeScreen(): void };
      const doc = { visibilityState: 'hidden' };
      Object.defineProperty(globalThis, 'document', { value: doc, configurable: true });
      peer.resumeScreen();
      expect(control).not.toHaveBeenCalled();
      doc.visibilityState = 'visible';
      peer.resumeScreen();
      expect(control).toHaveBeenCalledTimes(recvScreen ? 1 : 0);
      if (recvScreen) expect(control).toHaveBeenCalledWith({ kind: 'keyframe_request' });
    }
  } finally {
    if (original) Object.defineProperty(globalThis, 'document', original);
    else Reflect.deleteProperty(globalThis, 'document');
  }
});

test('an unanswered offer times out and retries within a bounded recovery window', () => {
  const { client } = setup();
  const peer = client as unknown as {
    watchNegotiation(): void;
    rebuildEpisodeStartedAt: number;
    snap: import('./webrtc').WebRTCSessionSnapshot;
    rebuildTimer: number | null;
  };
  const timers: Array<() => void> = [];
  window.setTimeout = ((fn: () => void) => timers.push(fn)) as typeof window.setTimeout;
  window.clearTimeout = () => {};
  peer.watchNegotiation();
  timers[0]();
  expect(peer.rebuildTimer).not.toBeNull();
  timers[1]();
  peer.rebuildEpisodeStartedAt = Date.now() - 130_000;
  peer.watchNegotiation();
  timers[2]();
  expect(peer.snap.connectionState).toBe('failed');
  expect(peer.snap.error).toBeTruthy();
  client.disconnect();
});
