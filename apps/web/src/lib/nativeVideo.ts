import type { FastStreamSessionResponse } from '@tailconnect/protocol';
import { participantSessionHeaders } from './participantSession';
import { getApiBasePath, resolveApiPath } from './remoteTarget';

export interface NativeVideoPlaneState {
  active: boolean;
  codec?: string;
  hdr?: boolean;
  chroma444?: boolean;
  width?: number;
  height?: number;
  decodeUs?: number;
  transport?: 'udp-fec' | 'tailcat-udp' | 'tsnet-udp';
}

export const INITIAL_NATIVE_VIDEO_STATE: NativeVideoPlaneState = {
  active: false,
};

export const NATIVE_VIDEO_EVENT = 'tailconnect:native-video';

declare global {
  interface Window {
    __tailconnectNativeVideo?: Partial<NativeVideoPlaneState>;
    __tailconnectSetNativeVideo?: (state: Partial<NativeVideoPlaneState> | null) => void;
  }
}

export function normalizeNativeVideoState(input: unknown): NativeVideoPlaneState {
  if (!input || typeof input !== 'object') {
    return INITIAL_NATIVE_VIDEO_STATE;
  }
  const raw = input as Partial<NativeVideoPlaneState>;
  if (raw.active !== true) {
    return INITIAL_NATIVE_VIDEO_STATE;
  }
  const state: NativeVideoPlaneState = { active: true };
  if (typeof raw.codec === 'string' && raw.codec.length > 0) state.codec = raw.codec;
  if (typeof raw.hdr === 'boolean') state.hdr = raw.hdr;
  if (typeof raw.chroma444 === 'boolean') state.chroma444 = raw.chroma444;
  if (typeof raw.width === 'number' && Number.isFinite(raw.width) && raw.width > 0) {
    state.width = Math.round(raw.width);
  }
  if (typeof raw.height === 'number' && Number.isFinite(raw.height) && raw.height > 0) {
    state.height = Math.round(raw.height);
  }
  if (typeof raw.decodeUs === 'number' && Number.isFinite(raw.decodeUs) && raw.decodeUs >= 0) {
    state.decodeUs = raw.decodeUs;
  }
  if (
    raw.transport === 'udp-fec' ||
    raw.transport === 'tailcat-udp' ||
    raw.transport === 'tsnet-udp'
  ) {
    state.transport = raw.transport;
  }
  return state;
}

export function readInitialNativeVideoState(): NativeVideoPlaneState {
  if (typeof window === 'undefined') return INITIAL_NATIVE_VIDEO_STATE;
  return normalizeNativeVideoState(window.__tailconnectNativeVideo);
}

export function dispatchNativeVideoState(input: unknown): NativeVideoPlaneState {
  const next = normalizeNativeVideoState(input);
  if (typeof window !== 'undefined') {
    window.__tailconnectNativeVideo = next;
    try {
      window.dispatchEvent(new CustomEvent(NATIVE_VIDEO_EVENT, { detail: next }));
    } catch {}
  }
  return next;
}

export function subscribeNativeVideoPlane(
  onChange: (state: NativeVideoPlaneState) => void,
): () => void {
  if (typeof window === 'undefined') return () => {};
  window.__tailconnectSetNativeVideo = (raw) => {
    dispatchNativeVideoState(raw);
  };
  const handler = (event: Event) => {
    const detail = (event as CustomEvent<unknown>).detail;
    onChange(normalizeNativeVideoState(detail));
  };
  window.addEventListener(NATIVE_VIDEO_EVENT, handler);
  return () => window.removeEventListener(NATIVE_VIDEO_EVENT, handler);
}

export function resolveFastStreamHost(apiBasePath: string, currentHost = ''): string {
  const trimmed = apiBasePath.trim();
  const remoteMatch = trimmed.match(/^\/api\/remote\/https?\/([^/]+)/i);
  if (remoteMatch?.[1]) {
    const rawHost = remoteMatch[1];
    if (rawHost.startsWith('[')) {
      const end = rawHost.indexOf(']');
      return end > 1 ? rawHost.slice(1, end) : rawHost;
    }
    const colon = rawHost.lastIndexOf(':');
    return colon > 0 ? rawHost.slice(0, colon) : rawHost;
  }
  if (trimmed.startsWith('/api/tailcat/proxy')) {
    return '';
  }
  return currentHost;
}

function isLoopbackDesktopOrigin(): boolean {
  if (typeof window === 'undefined') return false;
  const host = window.location.hostname.toLowerCase();
  return host === '127.0.0.1' || host === 'localhost' || host === '::1';
}

interface LocalNativeViewerStatus {
  available?: boolean;
  active?: boolean;
  codec?: string;
  hdr?: boolean;
  chroma_444?: boolean;
  transport?: string;
}

export function attachDesktopNativeViewer(params: {
  roomId: string;
  participantId: string;
  roomToken: string;
}): () => void {
  if (!isLoopbackDesktopOrigin() || !params.roomId || !params.participantId) {
    return () => {};
  }
  const controller = new AbortController();
  let started = false;

  void (async () => {
    try {
      const statusRes = await fetch('/api/local/native-viewer/status', {
        signal: controller.signal,
      });
      if (!statusRes.ok) return;
      const localStatus = (await statusRes.json()) as LocalNativeViewerStatus;
      if (!localStatus.available) return;

      const qs = new URLSearchParams({
        participant_id: params.participantId,
        token: params.roomToken,
      });
      const negRes = await fetch(
        resolveApiPath(
          `/api/rooms/${encodeURIComponent(params.roomId)}/faststream?${qs.toString()}`,
        ),
        {
          method: 'POST',
          headers: {
            'Content-Type': 'application/json',
            ...participantSessionHeaders(params.roomId, params.participantId),
          },
          body: '{}',
          signal: controller.signal,
        },
      );
      if (!negRes.ok) return;
      const session = (await negRes.json()) as FastStreamSessionResponse;
      if (!session.enabled || !session.session_token) return;

      const udpHost = resolveFastStreamHost(getApiBasePath(), window.location.hostname);
      const startRes = await fetch('/api/local/native-viewer/start', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          host: udpHost,
          udp_port: session.udp_port,
          transport: session.transport,
          session_token: session.session_token,
          aead_key: session.aead_key,
        }),
        signal: controller.signal,
      });
      if (!startRes.ok) return;
      started = true;
    } catch {}
  })();

  return () => {
    controller.abort();
    if (started) {
      dispatchNativeVideoState({ active: false });
      void fetch('/api/local/native-viewer/stop', { method: 'POST' }).catch(() => {});
    }
  };
}
