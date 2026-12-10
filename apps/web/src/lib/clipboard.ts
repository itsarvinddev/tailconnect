import type { ClipboardEvent } from '@tailassist/protocol';

export const MAX_CLIPBOARD_BYTES = 2 * 1024 * 1024;
export type ClipboardMIME = 'text/plain' | 'text/html' | 'image/png';
export interface ClipboardPayload {
  mimeType: ClipboardMIME;
  data: Uint8Array;
}

export function clipboardMIME(value: string): ClipboardMIME {
  const type = value.split(';', 1)[0].trim().toLowerCase();
  if (type !== 'text/plain' && type !== 'text/html' && type !== 'image/png') {
    throw new Error('Unsupported clipboard type');
  }
  return type;
}

export function encodeClipboardBase64(data: Uint8Array): string {
  if (data.byteLength > MAX_CLIPBOARD_BYTES) throw new Error('Clipboard payload is too large');
  let binary = '';
  for (let start = 0; start < data.length; start += 8192) {
    binary += String.fromCharCode(...data.subarray(start, start + 8192));
  }
  return btoa(binary);
}

export function decodeClipboardBase64(value: string): Uint8Array {
  if (value.length > Math.ceil(MAX_CLIPBOARD_BYTES / 3) * 4) {
    throw new Error('Clipboard payload is too large');
  }
  const binary = atob(value);
  if (binary.length > MAX_CLIPBOARD_BYTES) throw new Error('Clipboard payload is too large');
  return Uint8Array.from(binary, (character) => character.charCodeAt(0));
}

export async function clipboardSHA256(data: Uint8Array): Promise<string> {
  const hash = await crypto.subtle.digest('SHA-256', data as Uint8Array<ArrayBuffer>);
  return Array.from(new Uint8Array(hash), (value) => value.toString(16).padStart(2, '0')).join('');
}

export async function createClipboardEvent(
  payload: ClipboardPayload,
  originPeerID: string,
): Promise<ClipboardEvent> {
  return {
    event_id: `cb_${crypto.randomUUID()}`,
    origin_peer_id: originPeerID,
    mime_type: clipboardMIME(payload.mimeType),
    content_base64: encodeClipboardBase64(payload.data),
    byte_size: payload.data.byteLength,
    sha256: await clipboardSHA256(payload.data),
    sensitive: false,
    sent_at: new Date().toISOString(),
  };
}

export async function decodeClipboardEvent(event: ClipboardEvent): Promise<ClipboardPayload> {
  if (event.sensitive) throw new Error('Sensitive clipboard content is blocked');
  const mimeType = clipboardMIME(event.mime_type);
  const data = decodeClipboardBase64(event.content_base64);
  if (data.byteLength !== event.byte_size || (await clipboardSHA256(data)) !== event.sha256) {
    throw new Error('Clipboard integrity check failed');
  }
  return { mimeType, data };
}

// Read only when the caller has focus or a user gesture; permission errors are
// intentionally returned so the UI can retain its existing permission flow.
export async function readBrowserClipboard(
  clipboard: Pick<Clipboard, 'read' | 'readText'> = navigator.clipboard,
): Promise<ClipboardPayload | null> {
  if (clipboard.read) {
    const entries = await clipboard.read();
    for (const type of ['image/png', 'text/html', 'text/plain'] as const) {
      const entry = entries.find((candidate) => candidate.types.includes(type));
      if (!entry) continue;
      const blob = await entry.getType(type);
      if (blob.size > MAX_CLIPBOARD_BYTES) throw new Error('Clipboard payload is too large');
      return { mimeType: type, data: new Uint8Array(await blob.arrayBuffer()) };
    }
    return null;
  }
  if (!clipboard.readText) return null;
  const data = new TextEncoder().encode(await clipboard.readText());
  if (data.byteLength > MAX_CLIPBOARD_BYTES) throw new Error('Clipboard payload is too large');
  return { mimeType: 'text/plain', data };
}

// Rich content is installed as typed clipboard bytes, never inserted into the
// page DOM. This keeps remote HTML inert inside the viewer.
export async function writeBrowserClipboard(
  payload: ClipboardPayload,
  clipboard: Pick<Clipboard, 'write' | 'writeText'> = navigator.clipboard,
): Promise<void> {
  const mimeType = clipboardMIME(payload.mimeType);
  if (payload.data.byteLength > MAX_CLIPBOARD_BYTES)
    throw new Error('Clipboard payload is too large');
  if (mimeType === 'text/plain') {
    await clipboard.writeText(new TextDecoder('utf-8', { fatal: true }).decode(payload.data));
    return;
  }
  if (!clipboard.write || typeof ClipboardItem === 'undefined') {
    throw new Error('This browser does not support rich clipboard writes');
  }
  await clipboard.write([
    new ClipboardItem({
      [mimeType]: new Blob([payload.data as Uint8Array<ArrayBuffer>], { type: mimeType }),
    }),
  ]);
}
