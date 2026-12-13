import { sha256 } from '@noble/hashes/sha2.js';
import { bytesToHex } from '@noble/hashes/utils.js';
import type { TransferRecord } from '@tailassist/protocol';
import { api } from './api';
import { getApiBasePath } from './remoteTarget';
import type { TailAssistWebRTC } from './webrtc';

interface SaveWindow extends Window {
  showSaveFilePicker?: (options: { suggestedName: string }) => Promise<FileSystemFileHandle>;
}

interface DownloadOptions {
  transfer: TransferRecord;
  roomId: string;
  participantId: string;
  token: string;
  signal: AbortSignal;
  rtc: Pick<TailAssistWebRTC, 'openFileDownloadDirect'> | null;
  onProgress?: (bytes: number, direct: boolean) => void;
}

// The native download manager streams the response to disk. A navigation
// cannot set custom headers, so send only a one-use ticket in the form body.
// A sandboxed target prevents an HTTP error page from replacing the session.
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
    // Attachment navigations do not fire load. The browser owns the HTTP
    // transfer once it receives headers, even when the iframe is removed.
    window.setTimeout(() => target.remove(), 60_000);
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
    // A proxy ignoring Range can supply the full file. Never append that
    // response to a prefix or accept a partial response for another offset.
    const start = res.status === 200 ? 0 : offset;
    const length = res.headers.get('Content-Length');
    const range = res.headers.get('Content-Range');
    const digest = res.headers.get('X-TailAssist-SHA256')?.toLowerCase();
    if (
      (res.status !== 200 && res.status !== 206) ||
      (res.status === 206 ? range !== `bytes ${offset}-${size - 1}/${size}` : range !== null) ||
      (length !== null && length !== String(size - start)) ||
      (digest && (!/^[a-f0-9]{64}$/.test(digest) || (expected && expected !== digest)))
    ) {
      await res.body?.cancel().catch(() => {});
      throw new Error('Download response does not match this file');
    }
    expected ||= digest;
    return { res, start };
  };

  // Call the picker synchronously in the click handler before checking ICE,
  // fetching data or awaiting any other promise. Never retry a cancelled pick.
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
  // Only one disk write is outstanding. Read failures on the direct channel
  // allow HTTP resume. A disk failure must abort both transports immediately.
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
          // A lost completion replays the last byte over HTTP. Only hash it
          // here once the direct stream confirms completion.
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
      // If only the completion message was lost, request the final byte again
      // to confirm access and size without re-downloading the whole file.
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
