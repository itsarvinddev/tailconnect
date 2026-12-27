import { afterEach, beforeEach, describe, expect, mock, test } from 'bun:test';
import { createHash } from 'node:crypto';
import type { TransferRecord } from '@tailconnect/protocol';
import { clearRoomParticipantSessions, rememberParticipantSession } from './participantSession';
import { getApiBasePath, setApiBasePath } from './remoteTarget';
import { downloadRoomTransfer } from './transferDownload';

const originalWindow = (globalThis as { window?: unknown }).window;
const originalFetch = globalThis.fetch;
const scope = '/api/remote/https/test-peer';
const digest = (data: string | Uint8Array) => createHash('sha256').update(data).digest('hex');
const checksum = digest(Uint8Array.of(1, 2, 3, 4));
const transfer: TransferRecord = {
  id: 'tr_disk',
  room_id: 'rm_disk',
  status: 'completed',
  sender_peer_id: 'p_host',
  safe_file_name: 'data.bin',
  mime_type: 'application/octet-stream',
  size_bytes: 4,
  bytes_transferred: 4,
  computed_sha256: checksum,
  created_at: '',
  updated_at: '',
};
const originalScope = getApiBasePath();
let controller: AbortController;

function save(source?: ReadableStream<Uint8Array> | Blob, tr = transfer) {
  return downloadRoomTransfer({
    transfer: tr,
    roomId: 'rm_disk',
    participantId: 'viewer',
    token: 'room-token',
    rtc: source
      ? {
          openFileDownloadDirect: () => (source instanceof Blob ? source.stream() : source),
        }
      : null,
    signal: controller.signal,
  });
}

function disk(beforeWrite?: () => Promise<void>) {
  let position = 0;
  const bytes: number[] = [];
  const writer = {
    write: mock(async (chunk: Uint8Array) => {
      if (beforeWrite) await beforeWrite();
      for (const byte of chunk) bytes[position++] = byte;
    }),
    seek: mock(async (offset: number) => {
      position = offset;
    }),
    close: mock(async () => {}),
    abort: mock(async () => {}),
  };
  const picker = mock(async () => ({ createWritable: async () => writer }));
  Object.assign(window, { showSaveFilePicker: picker });
  return { writer, bytes, picker };
}

function network(response: Response) {
  const fetch = mock(async (_url: string, _init?: RequestInit) => response);
  Object.assign(globalThis, { fetch });
  return fetch;
}

function interruptedAfter(prefix: number[]) {
  return new ReadableStream<Uint8Array>(
    {
      start(stream) {
        stream.enqueue(new Uint8Array(prefix));
      },
      pull(stream) {
        stream.error(new Error('channel lost'));
      },
    },
    { highWaterMark: 0 },
  );
}

beforeEach(() => {
  Object.assign(globalThis, {
    window: {},
    fetch: mock(() => {
      throw new Error('unexpected fetch');
    }),
  });
  setApiBasePath(scope);
  controller = new AbortController();
  rememberParticipantSession({
    room_id: 'rm_disk',
    participant: { id: 'viewer' },
    session_token: 'private',
  });
});
afterEach(() => {
  clearRoomParticipantSessions('rm_disk', scope);
  setApiBasePath(originalScope);
  Object.assign(globalThis, { window: originalWindow, fetch: originalFetch });
});

describe('room file saves', () => {
  test('opens the picker during the click, streams direct data, and closes only at exact completion', async () => {
    let release!: () => void;
    const diskBusy = new Promise<void>((resolve) => {
      release = resolve;
    });
    let writing!: () => void;
    const firstWrite = new Promise<void>((resolve) => {
      writing = resolve;
    });
    const { picker, writer, bytes } = disk(async () => {
      writing();
      await diskBusy;
    });
    const source = new ReadableStream<Uint8Array>({
      start(stream) {
        stream.enqueue(new Uint8Array([1, 2]));
        stream.enqueue(new Uint8Array([3, 4]));
        stream.close();
      },
    });
    const result = save(source);
    expect(picker).toHaveBeenCalledWith({ suggestedName: 'data.bin' });
    await firstWrite;
    expect(writer.write).toHaveBeenCalledTimes(1);
    expect(writer.close).not.toHaveBeenCalled();
    release();
    expect(await result).toBe('saved');
    expect(writer.write).toHaveBeenCalledTimes(2);
    expect(bytes).toEqual([1, 2, 3, 4]);
    expect(writer.close).toHaveBeenCalledTimes(1);
    expect(writer.abort).not.toHaveBeenCalled();
    expect(globalThis.fetch).not.toHaveBeenCalled();
  });

  test('resumes from the written prefix over the original authenticated proxy, without a Blob', async () => {
    const { bytes, writer } = disk();
    const response = new Response(new Uint8Array([3, 4]), {
      status: 206,
      headers: { 'Content-Range': 'bytes 2-3/4', 'Content-Length': '2' },
    });
    const fetch = network(response);
    expect(await save(interruptedAfter([1, 2]))).toBe('saved');
    expect(bytes).toEqual([1, 2, 3, 4]);
    const [url, init] = fetch.mock.calls[0];
    expect(url).toBe(`${scope}/api/rooms/rm_disk/transfers/tr_disk/chunks`);
    expect(init?.headers).toEqual({
      Range: 'bytes=2-',
      'X-Room-Token': 'room-token',
      'X-Participant-ID': 'viewer',
      'X-Participant-Session': 'private',
    });
    expect(init?.redirect).toBe('error');
    expect(init?.signal).toBe(controller.signal);
    expect(writer.seek).not.toHaveBeenCalled();
    expect(writer.close).toHaveBeenCalledTimes(1);
  });

  test('a proxy that ignores Range overwrites the prefix instead of appending', async () => {
    const { bytes, writer } = disk();
    network(new Response(new Uint8Array([1, 2, 3, 4])));
    expect(await save(interruptedAfter([9, 9]))).toBe('saved');
    expect(writer.seek).toHaveBeenCalledWith(0);
    expect(bytes).toEqual([1, 2, 3, 4]);
  });

  test('a lost final acknowledgment requires a fresh one-byte confirmation', async () => {
    const { bytes, writer } = disk();
    network(
      new Response(new Uint8Array([4]), {
        status: 206,
        headers: { 'Content-Range': 'bytes 3-3/4' },
      }),
    );
    expect(await save(interruptedAfter([1, 2, 3, 9]))).toBe('saved');
    expect(writer.seek).toHaveBeenCalledWith(3);
    expect(bytes).toEqual([1, 2, 3, 4]);
  });

  test('rejects same-size corruption even with matching response headers', async () => {
    const { writer } = disk();
    network(
      new Response(Uint8Array.of(1, 2, 3, 5), { headers: { 'X-TailAssist-SHA256': checksum } }),
    );
    await expect(save()).rejects.toThrow('SHA-256 mismatch');
    await expect(save(new Blob([Uint8Array.of(9, 2, 3, 4)]))).rejects.toThrow('SHA-256 mismatch');
    expect(writer.abort).toHaveBeenCalledTimes(2);
    expect(writer.close).not.toHaveBeenCalled();
  });

  test('hashes the entire resumed file, including its direct prefix', async () => {
    for (const [prefix, suffix] of [
      [
        [9, 2],
        [3, 4],
      ],
      [
        [1, 2],
        [9, 4],
      ],
      [[1, 2, 9, 4], [4]],
    ]) {
      const { writer } = disk();
      network(
        new Response(new Uint8Array(suffix), {
          status: 206,
          headers: {
            'Content-Range': `bytes ${4 - suffix.length}-3/4`,
            'X-TailAssist-SHA256': checksum,
          },
        }),
      );
      await expect(save(interruptedAfter(prefix))).rejects.toThrow('SHA-256 mismatch');
      expect(writer.abort).toHaveBeenCalledTimes(1);
      expect(writer.close).not.toHaveBeenCalled();
    }
  });

  test('uses an HTTP-only digest on a resumed file and supports a zero final byte', async () => {
    disk();
    network(
      new Response(Uint8Array.of(3, 4), {
        status: 206,
        headers: { 'Content-Range': 'bytes 2-3/4', 'X-TailAssist-SHA256': checksum.toUpperCase() },
      }),
    );
    await expect(
      save(interruptedAfter([9, 2]), { ...transfer, computed_sha256: undefined }),
    ).rejects.toThrow('SHA-256 mismatch');
    const zero = Uint8Array.of(0);
    expect(
      await save(new Blob([zero]), {
        ...transfer,
        size_bytes: 1,
        bytes_transferred: 1,
        computed_sha256: digest(zero),
      }),
    ).toBe('saved');
  });

  test('never commits truncation, overrun, wrong ranges, revoked access or digest changes', async () => {
    for (const response of [
      new Response('abc'),
      new Response('abcde'),
      new Response('abcd', { status: 206, headers: { 'Content-Range': 'bytes 1-4/5' } }),
      new Response('abcd', { headers: { 'Content-Length': '8' } }),
      new Response('abcd', { headers: { 'X-TailAssist-SHA256': 'b'.repeat(64) } }),
      new Response('denied', { status: 403 }),
    ]) {
      const { writer } = disk();
      network(response);
      await expect(save()).rejects.toThrow();
      expect(writer.close).not.toHaveBeenCalled();
      expect(writer.abort).toHaveBeenCalledTimes(1);
    }
  });

  test('zero-byte files still require a successful request', async () => {
    const { writer } = disk();
    network(new Response(null));
    expect(
      await save(undefined, {
        ...transfer,
        size_bytes: 0,
        bytes_transferred: 0,
        computed_sha256: digest(''),
      }),
    ).toBe('saved');
    expect(writer.write).not.toHaveBeenCalled();
    expect(writer.close).toHaveBeenCalledTimes(1);
  });

  test('cancelling the picker never silently retries or downloads', async () => {
    const { picker } = disk();
    picker.mockRejectedValueOnce(new DOMException('Cancelled', 'AbortError'));
    await expect(save()).rejects.toThrow('Cancelled');
    expect(globalThis.fetch).not.toHaveBeenCalled();
  });

  test('local disk errors stop the direct source and do not retry over HTTP', async () => {
    const { writer } = disk();
    writer.write.mockRejectedValueOnce(new Error('Disk full'));
    const cancel = mock(() => {});
    const source = new ReadableStream<Uint8Array>({
      start(stream) {
        stream.enqueue(new Uint8Array([1]));
      },
      cancel,
    });
    await expect(save(source)).rejects.toThrow('Disk full');
    expect(cancel).toHaveBeenCalledTimes(1);
    expect(writer.abort).toHaveBeenCalledTimes(1);
    expect(writer.close).not.toHaveBeenCalled();
    expect(globalThis.fetch).not.toHaveBeenCalled();
  });

  test('cancellation interrupts a blocked read and aborts the local file without HTTP fallback', async () => {
    const { writer } = disk();
    const cancel = mock(() => {});
    const source = new ReadableStream<Uint8Array>(
      {
        pull() {
          controller.abort();
        },
        cancel,
      },
      { highWaterMark: 0 },
    );
    await expect(save(source)).rejects.toThrow();
    expect(cancel).toHaveBeenCalledTimes(1);
    expect(writer.abort).toHaveBeenCalledTimes(1);
    expect(writer.close).not.toHaveBeenCalled();
    expect(globalThis.fetch).not.toHaveBeenCalled();
  });

  test('a target change during the save prompt cannot send credentials to a new host', async () => {
    disk();
    const result = save();
    setApiBasePath('/api/remote/https/another-peer');
    await expect(result).rejects.toThrow('target changed');
    expect(globalThis.fetch).not.toHaveBeenCalled();
  });

  test('a large file without a picker sends one ticket to the native download manager', async () => {
    const ticket = 'a'.repeat(43);
    const original = Object.getOwnPropertyDescriptor(globalThis, 'document');
    const frame = { name: '', sandbox: { add: mock(() => {}) }, remove: mock(() => {}) };
    const form = {
      method: '',
      action: '',
      target: '',
      appendChild: mock(() => {}),
      submit: mock(() => {}),
      remove: mock(() => {}),
    };
    const input = { type: '', name: '', value: '' };
    const timeout = mock((_fn: () => void, _ms: number) => 1);
    Object.assign(window, { setTimeout: timeout });
    Object.defineProperty(globalThis, 'document', {
      configurable: true,
      value: {
        createElement: (type: string) =>
          ({ iframe: frame, form, input })[type as 'iframe' | 'form' | 'input'],
        body: { append: mock(() => {}) },
      },
    });
    try {
      const size = 4 * 1024 ** 3;
      const fetch = network(Response.json({ ticket }, { status: 201 }));
      expect(
        await save(undefined, { ...transfer, size_bytes: size, bytes_transferred: size }),
      ).toBe('browser');
      expect(fetch).toHaveBeenCalledTimes(1);
      const [url, init] = fetch.mock.calls[0];
      expect(url).toBe(`${scope}/api/rooms/rm_disk/transfers/tr_disk/ticket`);
      expect(init?.headers).toMatchObject({
        'X-Participant-Session': 'private',
        'X-Room-Token': 'room-token',
        'X-Participant-ID': 'viewer',
      });
      expect(init?.redirect).toBe('error');
      expect(init?.cache).toBe('no-store');
      expect(JSON.parse(String(init?.body))).toEqual({ size_bytes: size, sha256: checksum });
      expect(form.action).toBe(`${scope}/api/rooms/rm_disk/transfers/tr_disk/download`);
      expect(form.target).toBe(frame.name);
      expect(form.method).toBe('post');
      expect(input).toEqual({ type: 'hidden', name: 'ticket', value: ticket });
      expect(form.appendChild).toHaveBeenCalledTimes(1);
      expect(form.submit).toHaveBeenCalledTimes(1);
      expect(form.remove).toHaveBeenCalledTimes(1);
      timeout.mock.calls[0][0]();
      expect(frame.remove).toHaveBeenCalledTimes(1);
    } finally {
      if (original) Object.defineProperty(globalThis, 'document', original);
      else Reflect.deleteProperty(globalThis, 'document');
    }
  });

  test('rejects invalid, revoked and aborted native download tickets before navigation', async () => {
    network(Response.json({ ticket: 'invalid' }));
    await expect(save()).rejects.toThrow('Invalid download ticket');
    network(Response.json({ error: 'Revoked' }, { status: 403 }));
    await expect(save()).rejects.toThrow('Revoked');
    network(Response.json({ ticket: 'a'.repeat(43) }));
    const pending = save();
    controller.abort();
    await expect(pending).rejects.toThrow();
  });

  test('a target change cannot forward a download ticket to the new host', async () => {
    network(Response.json({ ticket: 'a'.repeat(43) }));
    const pending = save();
    setApiBasePath('/api/remote/https/other-host');
    await expect(pending).rejects.toThrow('target changed');
  });
});
