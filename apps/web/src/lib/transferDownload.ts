import { sha256 } from '@noble/hashes/sha2.js';
import { bytesToHex } from '@noble/hashes/utils.js';
import type { TransferRecord } from '@tailconnect/protocol';
import { api } from './api';
import { getApiBasePath } from './remoteTarget';
import type { TailConnectWebRTC } from './webrtc';

interface SaveWindow extends Window {
  showSaveFilePicker?: (options: { suggestedName: string }) => Promise<FileSystemFileHandle>;
}

interface DownloadOptions {
  transfer: TransferRecord;
  roomId: string;
  participantId: string;
  token: string;
  signal: AbortSignal;
  rtc: Pick<TailConnectWebRTC, 'openFileDownloadDirect'> | null;
  onProgress?: (bytes: number, direct: boolean) => void;
}

const HTTP_OK = 200;
const HTTP_PARTIAL_CONTENT = 206;
const DOWNLOAD_IFRAME_CLEANUP_MS = 60_000;

function submitBrowserDownload(action: string, ticket: string) {
  if (!/^[A-Za-z0-9_-]{43}$/.test(ticket)) throw new Error('Invalid download ticket');
  const target = document.createElement('iframe');
  target.hidden = true;
  target.name = `file-${crypto.getRandomValues(new Uint32Array(4)).join('-')}`;
  target.sandbox.add('allow-downloads');
  target.referrerPolicy = 'no-referrer';
  const form = document.createElement('form');
  form.hidden = true;
  form.method = 'post';
  form.action = action;
  form.target = target.name;
  const input = document.createElement('input');
  input.type = 'hidden';
  input.name = 'ticket';
  input.value = ticket;
  form.appendChild(input);
  document.body.append(target, form);
  try {
    form.submit();
    // Browsers do not fire iframe load events for Content-Disposition: attachment downloads, so clean up after a grace timeout.
    window.setTimeout(() => target.remove(), DOWNLOAD_IFRAME_CLEANUP_MS);
  } catch (err) {
    target.remove();
    throw err;
  } finally {
    form.remove();
  }
}

export async function downloadRoomTransfer({
  transfer: tr,
  roomId,
  participantId,
  token,
  signal,
  rtc,
  onProgress,
}: DownloadOptions): Promise<'saved' | 'browser'> {
  const size = tr.size_bytes;
  let expected = (tr.computed_sha256 || tr.expected_sha256)?.toLowerCase();
  if (
    tr.status !== 'completed' ||
    (tr.room_id && tr.room_id !== roomId) ||
    !Number.isSafeInteger(size) ||
    size < 0 ||
    tr.bytes_transferred !== size ||
    (expected && !/^[a-f0-9]{64}$/.test(expected)) ||
    (tr.expected_sha256 && tr.expected_sha256.toLowerCase() !== expected)
  ) {
    throw new Error('Invalid file transfer metadata');
  }

  signal.throwIfAborted();
  const scope = getApiBasePath();
  let hash = sha256.create();
  const verify = () => {
    if (expected && bytesToHex(hash.digest()) !== expected) {
      throw new Error('File SHA-256 mismatch');
    }
  };
  const fetchRemaining = async (offset: number) => {
    signal.throwIfAborted();
    if (getApiBasePath() !== scope) throw new Error('Download target changed');
    const res = await api.fetchRoomTransfer(roomId, tr.id, token, participantId, signal, offset);
    const start = res.status === HTTP_OK ? 0 : offset;
    const length = res.headers.get('Content-Length');
    const range = res.headers.get('Content-Range');
    const digest = res.headers.get('X-TailAssist-SHA256')?.toLowerCase();
    if (
      (res.status !== HTTP_OK && res.status !== HTTP_PARTIAL_CONTENT) ||
      (res.status === HTTP_PARTIAL_CONTENT
        ? range !== `bytes ${offset}-${size - 1}/${size}`
        : range !== null) ||
      (length !== null && length !== String(size - start)) ||
      (digest && (!/^[a-f0-9]{64}$/.test(digest) || (expected && expected !== digest)))
    ) {
      await res.body?.cancel().catch(() => {});
      throw new Error('Download response does not match this file');
    }
    expected ||= digest;
    return { res, start };
  };

  // showSaveFilePicker() requires active user activation and fails with SecurityError if any async call runs first.
  const picker = (window as SaveWindow).showSaveFilePicker;
  if (typeof picker !== 'function') {
    const action = `${scope}/api/rooms/${encodeURIComponent(roomId)}/transfers/${encodeURIComponent(tr.id)}/download`;
    if (!action.startsWith('/') || action.startsWith('//') || action.includes('\\')) {
      throw new Error('Invalid download target');
    }
    const { ticket } = await api.requestDownloadTicket(
      roomId,
      tr.id,
      token,
      participantId,
      size,
      expected,
      signal,
    );
    signal.throwIfAborted();
    if (getApiBasePath() !== scope) throw new Error('Download target changed');
    submitBrowserDownload(action, ticket);
    return 'browser';
  }

  const handle = await picker.call(window, { suggestedName: tr.safe_file_name });
  signal.throwIfAborted();
  if (getApiBasePath() !== scope) throw new Error('Download target changed');
  const file = await handle.createWritable();
  let written = 0;
  let lastProgressAt = 0;
  const consume = async (stream: ReadableStream<Uint8Array<ArrayBuffer>>, direct: boolean) => {
    const reader = stream.getReader();
    let finalByte: number | undefined;
    const cancel = () => void reader.cancel().catch(() => {});
    signal.addEventListener('abort', cancel, { once: true });
    try {
      while (true) {
        signal.throwIfAborted();
        let part: ReadableStreamReadResult<Uint8Array<ArrayBuffer>>;
        try {
          part = await reader.read();
        } catch (err) {
          signal.throwIfAborted();
          if (direct) return false;
          throw err;
        }
        signal.throwIfAborted();
        if (part.done) {
          if (finalByte !== undefined) hash.update(Uint8Array.of(finalByte));
          return true;
        }
        if (!part.value.byteLength) continue;
        if (part.value.byteLength > size - written) throw new Error('File exceeds advertised size');
        await file.write(part.value);
        written += part.value.byteLength;
        if (direct && written === size) {
          hash.update(part.value.subarray(0, -1));
          finalByte = part.value[part.value.byteLength - 1];
        } else {
          hash.update(part.value);
        }
        const now = performance.now();
        if (now - lastProgressAt >= 120 || written === size) {
          lastProgressAt = now;
          onProgress?.(written, direct);
        }
      }
    } finally {
      signal.removeEventListener('abort', cancel);
      cancel();
      reader.releaseLock();
    }
  };

  try {
    signal.throwIfAborted();
    const complete = rtc && (await consume(rtc.openFileDownloadDirect(tr.id, size), true));
    if (!complete) {
      const { res, start } = await fetchRemaining(Math.min(written, Math.max(0, size - 1)));
      if (written !== start) {
        try {
          await file.seek(start);
        } catch (err) {
          await res.body?.cancel().catch(() => {});
          throw err;
        }
        written = start;
        if (start === 0) hash = sha256.create();
      }
      if (res.body) await consume(res.body, false);
    }
    signal.throwIfAborted();
    if (written !== size) throw new Error('Incomplete file download');
    verify();
    await file.close();
    return 'saved';
  } catch (err) {
    await file.abort().catch(() => {});
    throw err;
  }
}
