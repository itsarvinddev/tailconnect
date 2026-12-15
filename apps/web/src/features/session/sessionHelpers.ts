import type {
  ChatMessage,
  CursorShapeEvent,
  HealthResponse,
  Room,
  SignalEnvelope,
  TailnetStatusResponse,
  TransferRecord,
} from '@tailassist/protocol';
import type { DroppedFile } from '../../lib/dropEntries';
import { isPreviewImage } from '../../lib/transferPreview';
import type { WebRTCSessionSnapshot } from '../../lib/webrtc';

export type DrawerTab =
  | 'activity'
  | 'people'
  | 'files'
  | 'capture'
  | 'displays'
  | 'services'
  | 'meet'
  | 'stats'
  | 'more'
  | null;

export type UnifiedActivityItem =
  | { kind: 'chat'; id: string; sortTs: number; msg: ChatMessage }
  | { kind: 'file'; id: string; sortTs: number; tr: TransferRecord };

export interface PendingChatAttachment {
  id: string;
  file: File;
  previewUrl?: string;
  convertedFromPaste?: boolean;
  rawText?: string;
  lineCount?: number;
}

export interface ControlRequest {
  participantId: string;
  displayName: string;
}

export interface RoomClosedState {
  reason: string;
  secondsLeft: number;
}

// Use the same access state in the stage and people drawer. A control grant
// can survive a dropped connection or a switch to annotation mode.
export function sessionStatus(state: {
  waiting: boolean;
  reconnecting: boolean;
  connecting: boolean;
  sharing: boolean;
  controlling: boolean;
  canControl: boolean;
  viewing: boolean;
  waitingForShare: boolean;
  people: number;
}) {
  if (state.waiting) return 'call.requested';
  if (state.reconnecting) return 'call.reconnecting';
  if (state.connecting) return 'call.connecting';
  if (state.sharing) return 'call.sharing';
  if (state.controlling) return 'session.controlOn';
  if (state.canControl) return 'session.controlPaused';
  if (state.viewing) return 'session.viewOnly';
  if (state.waitingForShare) return 'session.waitingForHost';
  return state.people <= 1 ? 'call.waiting' : 'call.inCall';
}

export type SessionStatus = ReturnType<typeof sessionStatus>;

export interface ViewerSessionInfo {
  roomId: string;
  title?: string;
  participantId: string;
  token: string;
  displayName?: string;
  directRemote?: boolean;
  remoteHostLabel?: string;
  remoteHostOS?: string;
}

export interface SessionWorkspaceProps {
  /** Host mode: live Room from Host state */
  hostRoom?: Room | null;
  hostHealth?: HealthResponse | null;
  hostSignal?: { seq: number; env: SignalEnvelope } | null;
  tailnetStatus?: TailnetStatusResponse | null;
  autoStartShare?: boolean;
  onAutoShareHandled?: () => void;
  onBackHome?: () => void;
  onRoomsChanged?: () => Promise<void>;

  /** Viewer / Guest / Direct Remote Access mode */
  viewerSession?: ViewerSessionInfo | null;
  onLeaveViewer?: () => void;
}

export const INITIAL_RTC: WebRTCSessionSnapshot = {
  wsState: 'closed',
  connectionState: 'idle',
  iceState: 'new',
  openChannels: [],
  inputGranted: false,
  recentLockedPointerMove: false,
  inputSentCount: 0,
  inputDeniedCount: 0,
  qualityOverride: 'auto',
  hostStats: null,
  localRttMs: null,
  localCandidateType: '',
  relayed: false,
  lastControlNotice: null,
  error: null,
};

export const CHUNK_SIZE = 8 * 1024 * 1024; // 8 MiB chunks (minimal round-trips, well inside 16 MiB server cap)
export const INLINE_SHA256_MAX_BYTES = 16 * 1024 * 1024;
export const LONG_PASTE_CHAR_THRESHOLD = 1500;
export const LONG_PASTE_LINE_THRESHOLD = 25;
export const ICE_UDP_HINT_DELAY_MS = 6000;

/**
 * Returns true when a viewer WebRTC PeerConnection is actively negotiating or
 * degraded without having reached `connected`, used to trigger the 6-second
 * UDP firewall / Tailscale ACL grants diagnostic banner.
 */
export function isViewerWebRTCStalledState(connectionState: string, iceState: string): boolean {
  if (connectionState === 'connected') {
    return false;
  }
  return (
    connectionState === 'connecting' ||
    connectionState === 'failed' ||
    connectionState === 'disconnected' ||
    iceState === 'checking' ||
    iceState === 'failed' ||
    iceState === 'disconnected'
  );
}

export function looksLikeMarkdown(text: string): boolean {
  return (
    /^#{1,6}\s+\S/m.test(text) ||
    /```[\s\S]*```/.test(text) ||
    /^\s*[-*+]\s+\S/m.test(text) ||
    /^\s*\d+\.\s+\S/m.test(text) ||
    /\[[^\]]+\]\(https?:\/\/[^)]+\)/.test(text) ||
    /^\|.+\|\s*$/m.test(text)
  );
}

export function shouldConvertLongPaste(text: string): {
  convert: boolean;
  lineCount: number;
  isMarkdown: boolean;
} {
  if (!text) return { convert: false, lineCount: 0, isMarkdown: false };
  const lineCount = text.split(/\r?\n/).length;
  const convert =
    text.length >= LONG_PASTE_CHAR_THRESHOLD || lineCount >= LONG_PASTE_LINE_THRESHOLD;
  return {
    convert,
    lineCount,
    isMarkdown: convert ? looksLikeMarkdown(text) : false,
  };
}

export function isEditableKeyboardTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable || target.closest('[data-touch-ui] button:focus-visible'))
    return true;
  const tag = target.tagName;
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT';
}

export function formatElapsedClock(totalSeconds: number): string {
  const s = Math.max(0, Math.floor(totalSeconds));
  const m = Math.floor(s / 60);
  const rem = s % 60;
  return `${String(m).padStart(2, '0')}:${String(rem).padStart(2, '0')}`;
}

export const VALID_CSS_CURSORS = new Set([
  'default',
  'auto',
  'text',
  'vertical-text',
  'pointer',
  'crosshair',
  'move',
  'all-scroll',
  'grab',
  'grabbing',
  'ew-resize',
  'ns-resize',
  'nwse-resize',
  'nesw-resize',
  'col-resize',
  'row-resize',
  'wait',
  'progress',
  'not-allowed',
  'no-drop',
  'copy',
  'alias',
  'context-menu',
  'help',
  'zoom-in',
  'zoom-out',
  'cell',
]);

export function resolveDynamicCursorCSS(shape: CursorShapeEvent | null): string {
  if (!shape) return 'default';
  const fallback = VALID_CSS_CURSORS.has(shape.shape) ? shape.shape : 'default';
  if (shape.image_png && /^[A-Za-z0-9+/=]+$/.test(shape.image_png)) {
    const maxX = shape.width && shape.width > 0 ? Math.min(63, shape.width - 1) : 63;
    const maxY = shape.height && shape.height > 0 ? Math.min(63, shape.height - 1) : 63;
    const hx = Math.max(0, Math.min(maxX, Math.round(shape.hotspot_x ?? 0)));
    const hy = Math.max(0, Math.min(maxY, Math.round(shape.hotspot_y ?? 0)));
    return `url("data:image/png;base64,${shape.image_png}") ${hx} ${hy}, ${fallback}`;
  }
  return fallback;
}

export function formatSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

export function formatTime(iso?: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
}

export async function computeSHA256(file: File): Promise<string | undefined> {
  if (!window.crypto?.subtle || file.size > INLINE_SHA256_MAX_BYTES) return undefined;
  const buf = await file.arrayBuffer();
  const digest = await window.crypto.subtle.digest('SHA-256', buf);
  return Array.from(new Uint8Array(digest))
    .map((b) => b.toString(16).padStart(2, '0'))
    .join('');
}

export function upsertTransfer(list: TransferRecord[], item: TransferRecord): TransferRecord[] {
  const idx = list.findIndex((t) => t.id === item.id);
  if (idx === -1) return [item, ...list];
  const next = [...list];
  next[idx] = item;
  return next;
}

export function upsertChat(list: ChatMessage[], msg: ChatMessage): ChatMessage[] {
  if (list.some((m) => m.message_id === msg.message_id)) return list;
  return [...list, msg];
}

export function buildUnifiedFeed(
  messages: ChatMessage[],
  transfers: TransferRecord[],
): UnifiedActivityItem[] {
  const toTs = (iso?: string) => {
    if (!iso) return 0;
    const ms = Date.parse(iso);
    return Number.isNaN(ms) ? 0 : ms;
  };
  const items: UnifiedActivityItem[] = [
    ...messages.map((msg) => ({
      kind: 'chat' as const,
      id: `chat:${msg.message_id}`,
      sortTs: toTs(msg.sent_at),
      msg,
    })),
    ...transfers.map((tr) => ({
      kind: 'file' as const,
      id: `file:${tr.id}`,
      sortTs: toTs(tr.created_at || tr.updated_at),
      tr,
    })),
  ];
  items.sort((a, b) => a.sortTs - b.sortTs);
  return items;
}

export function computeTransferProgressPct(
  tr: Pick<TransferRecord, 'size_bytes' | 'bytes_transferred' | 'status'>,
): number {
  if (tr.size_bytes > 0) {
    return Math.min(100, Math.round((tr.bytes_transferred / tr.size_bytes) * 100));
  }
  return tr.status === 'completed' ? 100 : 0;
}

// The thumbnail path materializes a Blob even in streaming-capable browsers.
// Large images should only be fetched after the user explicitly chooses Save.
export function isInlineImageTransfer(
  tr: Pick<TransferRecord, 'status' | 'mime_type'> & { size_bytes?: number },
): boolean {
  return tr.status === 'completed' && isPreviewImage(tr.mime_type || '', tr.size_bytes);
}

export function canCancelTransfer(
  tr: Pick<TransferRecord, 'status' | 'sender_peer_id'>,
  isHost: boolean,
  viewerParticipantId: string,
): boolean {
  return (
    (tr.status === 'offered' || tr.status === 'approved' || tr.status === 'in_progress') &&
    (isHost || tr.sender_peer_id === viewerParticipantId)
  );
}

export function shouldClearDragOver(
  currentTarget: { contains: (node: Node | null) => boolean },
  relatedTarget: EventTarget | null,
): boolean {
  const nextTarget = relatedTarget as Node | null;
  return !nextTarget || !currentTarget.contains(nextTarget);
}

export function resolveEffectiveDropDestination(
  isHost: boolean,
  destination: string | undefined,
  transferDestinations: readonly string[],
): string | undefined {
  return !isHost && destination && transferDestinations.includes(destination)
    ? destination
    : undefined;
}

export function normalizeDroppedFiles(input: FileList | File[] | DroppedFile[]): DroppedFile[] {
  return Array.from(input as ArrayLike<File | DroppedFile>).map((entry) =>
    entry instanceof File ? { file: entry, relativePath: '' } : entry,
  );
}

export function formatPinCode(pin?: string | null): string {
  if (pin && pin.length === 6) {
    return `${pin.slice(0, 3)}-${pin.slice(3)}`;
  }
  return pin ?? '';
}

export function resolveActiveCodecLabel(
  activeCodec?: string,
  activeHDR?: boolean,
  hostStatsCodec?: string,
  hostStatsHDR?: boolean,
): string {
  const c = (activeCodec || hostStatsCodec || '').toLowerCase();
  if (c === 'h265_hdr' || activeHDR || hostStatsHDR) {
    return 'HEVC HDR';
  }
  if (c === 'h265' || c === 'hevc') return 'HEVC';
  if (c === 'h264') return 'H.264';
  if (c === 'vp8') return 'VP8';
  return '';
}
