import { describe, expect, test } from 'bun:test';
import type { ChatMessage, CursorShapeEvent, TransferRecord } from '@tailconnect/protocol';
import { ApiError } from '../../lib/api';
import { formatDropDestinationLabel } from './components/StageDragOverlay';
import {
  buildClipboardIdentity,
  CLIPBOARD_4XX_BACKOFF_MS,
  CLIPBOARD_DEFAULT_BACKOFF_MS,
  CLIPBOARD_ECHO_WINDOW_MS,
  computeClipboardErrorBackoffMs,
  evaluateRecentBrowserWriteEcho,
  isClipboardIdentityBackedOff,
  isPasteShortcutKeyEvent,
  shouldAcceptIncomingClipboard,
  shouldTrackBrowserWriteEcho,
} from './hooks/useClipboardSync';
import {
  buildUnifiedFeed,
  canCancelTransfer,
  computeTransferProgressPct,
  formatElapsedClock,
  formatPinCode,
  formatSize,
  ICE_UDP_HINT_DELAY_MS,
  isInlineImageTransfer,
  isViewerWebRTCStalledState,
  LONG_PASTE_CHAR_THRESHOLD,
  LONG_PASTE_LINE_THRESHOLD,
  looksLikeMarkdown,
  normalizeDroppedFiles,
  resolveActiveCodecLabel,
  resolveDynamicCursorCSS,
  resolveEffectiveDropDestination,
  shouldClearDragOver,
  shouldConvertLongPaste,
  upsertChat,
  upsertTransfer,
} from './sessionHelpers';

function makeTransfer(overrides: Partial<TransferRecord> = {}): TransferRecord {
  return {
    id: 'tr_1',
    room_id: 'room_1',
    sender_peer_id: 'p_guest',
    sender_name: 'Guest',
    file_name: 'report.pdf',
    safe_file_name: 'report.pdf',
    size_bytes: 1000,
    bytes_transferred: 0,
    mime_type: 'application/pdf',
    status: 'offered',
    created_at: '2026-01-01T10:00:00.000Z',
    updated_at: '2026-01-01T10:00:00.000Z',
    ...overrides,
  };
}

function makeChat(overrides: Partial<ChatMessage> = {}): ChatMessage {
  return {
    message_id: 'msg_1',
    room_id: 'room_1',
    sender_id: 'p_host',
    sender_name: 'Host',
    body: 'hello',
    sent_at: '2026-01-01T10:00:00.000Z',
    ...overrides,
  };
}

describe('useClipboardSync pure decision helpers', () => {
  test('filters incoming clipboard events by active state, origin peer, and sensitivity', () => {
    expect(
      shouldAcceptIncomingClipboard(
        true,
        { origin_peer_id: 'p_host', sensitive: false },
        'p_guest',
      ),
    ).toBe(true);
    expect(
      shouldAcceptIncomingClipboard(
        false,
        { origin_peer_id: 'p_host', sensitive: false },
        'p_guest',
      ),
    ).toBe(false);
    expect(
      shouldAcceptIncomingClipboard(
        true,
        { origin_peer_id: 'p_guest', sensitive: false },
        'p_guest',
      ),
    ).toBe(false);
    expect(
      shouldAcceptIncomingClipboard(true, { origin_peer_id: 'p_host', sensitive: true }, 'p_guest'),
    ).toBe(false);
  });

  test('applies 30s backoff for 4xx ApiError and 10s backoff for 5xx or non-ApiError', () => {
    expect(CLIPBOARD_4XX_BACKOFF_MS).toBe(30_000);
    expect(CLIPBOARD_DEFAULT_BACKOFF_MS).toBe(10_000);
    expect(computeClipboardErrorBackoffMs(new ApiError('bad request', 400))).toBe(30_000);
    expect(computeClipboardErrorBackoffMs(new ApiError('forbidden', 403))).toBe(30_000);
    expect(computeClipboardErrorBackoffMs(new ApiError('too large', 413))).toBe(30_000);
    expect(computeClipboardErrorBackoffMs(new ApiError('unprocessable', 422))).toBe(30_000);
    expect(computeClipboardErrorBackoffMs(new ApiError('server error', 500))).toBe(10_000);
    expect(computeClipboardErrorBackoffMs(new ApiError('unavailable', 503))).toBe(10_000);
    expect(computeClipboardErrorBackoffMs(new Error('network down'))).toBe(10_000);
    expect(computeClipboardErrorBackoffMs('unexpected')).toBe(10_000);
  });

  test('suppresses Chromium re-encode echo only for matching MIME inside the 2.5s window', () => {
    const start = 10_000;
    const recent = { mimeType: 'image/png' as const, until: start + CLIPBOARD_ECHO_WINDOW_MS };

    expect(evaluateRecentBrowserWriteEcho(null, 'image/png', start)).toEqual({
      suppressed: false,
      expired: false,
    });
    expect(evaluateRecentBrowserWriteEcho(recent, 'image/png', start + 1000)).toEqual({
      suppressed: true,
      expired: false,
    });
    expect(evaluateRecentBrowserWriteEcho(recent, 'text/plain', start + 1000)).toEqual({
      suppressed: false,
      expired: false,
    });
    expect(evaluateRecentBrowserWriteEcho(recent, 'image/png', start + 2500)).toEqual({
      suppressed: false,
      expired: true,
    });
    expect(shouldTrackBrowserWriteEcho('text/plain')).toBe(false);
    expect(shouldTrackBrowserWriteEcho('image/png')).toBe(true);
    expect(shouldTrackBrowserWriteEcho('text/html')).toBe(true);
  });

  test('enforces per-identity error backoff without blocking newly copied payloads', () => {
    const failedId = buildClipboardIdentity('image/png', 'abc123');
    const freshId = buildClipboardIdentity('text/plain', 'def456');

    expect(isClipboardIdentityBackedOff(failedId, failedId, 50_000, 49_999)).toBe(true);
    expect(isClipboardIdentityBackedOff(failedId, failedId, 50_000, 50_000)).toBe(false);
    expect(isClipboardIdentityBackedOff(freshId, failedId, 50_000, 40_000)).toBe(false);
  });

  test('detects Ctrl+V and Cmd+V paste shortcuts accurately', () => {
    expect(isPasteShortcutKeyEvent({ ctrlKey: true, metaKey: false, key: 'v' })).toBe(true);
    expect(isPasteShortcutKeyEvent({ ctrlKey: false, metaKey: true, key: 'V' })).toBe(true);
    expect(isPasteShortcutKeyEvent({ ctrlKey: false, metaKey: false, key: 'v' })).toBe(false);
    expect(isPasteShortcutKeyEvent({ ctrlKey: true, metaKey: false, key: 'c' })).toBe(false);
  });
});

describe('drag-and-drop containment and destination helpers', () => {
  test('keeps dragOver active when relatedTarget moves into a child node, clears on exit', () => {
    const child = {} as Node;
    const outside = {} as Node;
    const container = {
      contains: (node: Node | null) => node === child,
    };

    expect(shouldClearDragOver(container, child as unknown as EventTarget)).toBe(false);
    expect(shouldClearDragOver(container, outside as unknown as EventTarget)).toBe(true);
    expect(shouldClearDragOver(container, null)).toBe(true);
  });

  test('resolves host vs viewer drop destinations against advertised host destinations', () => {
    const advertised = ['downloads', 'desktop', 'clipboard'];
    expect(resolveEffectiveDropDestination(true, 'downloads', advertised)).toBeUndefined();
    expect(resolveEffectiveDropDestination(false, 'desktop', advertised)).toBe('desktop');
    expect(resolveEffectiveDropDestination(false, 'clipboard', advertised)).toBe('clipboard');
    expect(resolveEffectiveDropDestination(false, 'unknown', advertised)).toBeUndefined();
    expect(resolveEffectiveDropDestination(false, undefined, advertised)).toBeUndefined();
    expect(resolveEffectiveDropDestination(false, 'downloads', [])).toBeUndefined();
  });

  test('formats 3-zone drop destination pill labels', () => {
    expect(formatDropDestinationLabel('downloads')).toBe('Downloads');
    expect(formatDropDestinationLabel('desktop')).toBe('Desktop');
    expect(formatDropDestinationLabel('clipboard')).toBe('Clipboard');
  });

  test('normalizes File[] and DroppedFile[] inputs while preserving folder paths', () => {
    const a = new File(['a'], 'a.txt');
    const b = new File(['b'], 'b.txt');
    expect(normalizeDroppedFiles([a])).toEqual([{ file: a, relativePath: '' }]);
    expect(normalizeDroppedFiles([{ file: b, relativePath: 'docs/b.txt' }])).toEqual([
      { file: b, relativePath: 'docs/b.txt' },
    ]);
  });
});

describe('transfer state and unified activity feed helpers', () => {
  test('upserts transfers without mutating original array', () => {
    const t1 = makeTransfer({ id: 'tr_1', status: 'offered', bytes_transferred: 0 });
    const t2 = makeTransfer({ id: 'tr_2', status: 'offered', bytes_transferred: 0 });
    const added = upsertTransfer([t1], t2);
    expect(added.map((t) => t.id)).toEqual(['tr_2', 'tr_1']);

    const updatedT1 = { ...t1, status: 'completed' as const, bytes_transferred: 1000 };
    const updated = upsertTransfer(added, updatedT1);
    expect(updated.map((t) => t.id)).toEqual(['tr_2', 'tr_1']);
    expect(updated[1].status).toBe('completed');
    expect(added[1].status).toBe('offered');
  });

  test('upserts chat messages with message_id deduplication', () => {
    const m1 = makeChat({ message_id: 'm1', body: 'first' });
    const m2 = makeChat({ message_id: 'm2', body: 'second' });
    const list = upsertChat([m1], m2);
    expect(list).toHaveLength(2);
    expect(upsertChat(list, m1)).toBe(list);
  });

  test('merges and sorts chat messages and transfers chronologically', () => {
    const m1 = makeChat({ message_id: 'm1', sent_at: '2026-01-01T10:00:01.000Z' });
    const m2 = makeChat({ message_id: 'm2', sent_at: '2026-01-01T10:00:05.000Z' });
    const t1 = makeTransfer({ id: 't1', created_at: '2026-01-01T10:00:03.000Z' });
    const t2 = makeTransfer({ id: 't2', created_at: '', updated_at: '2026-01-01T10:00:02.000Z' });

    const feed = buildUnifiedFeed([m2, m1], [t1, t2]);
    expect(feed.map((i) => i.id)).toEqual(['chat:m1', 'file:t2', 'file:t1', 'chat:m2']);
  });

  test('computes transfer progress percentage accurately including 0-byte edge cases', () => {
    expect(
      computeTransferProgressPct({
        size_bytes: 1000,
        bytes_transferred: 250,
        status: 'in_progress',
      }),
    ).toBe(25);
    expect(
      computeTransferProgressPct({
        size_bytes: 1000,
        bytes_transferred: 1200,
        status: 'in_progress',
      }),
    ).toBe(100);
    expect(
      computeTransferProgressPct({ size_bytes: 0, bytes_transferred: 0, status: 'completed' }),
    ).toBe(100);
    expect(
      computeTransferProgressPct({ size_bytes: 0, bytes_transferred: 0, status: 'offered' }),
    ).toBe(0);
  });

  test('identifies inline image previews and cancellable transfers accurately', () => {
    expect(isInlineImageTransfer({ status: 'completed', mime_type: 'image/png' })).toBe(true);
    expect(isInlineImageTransfer({ status: 'completed', mime_type: 'image/WEBP' })).toBe(true);
    expect(
      isInlineImageTransfer({
        status: 'completed',
        mime_type: 'image/png',
        size_bytes: 8 * 1024 * 1024 + 1,
      }),
    ).toBe(false);
    expect(isInlineImageTransfer({ status: 'in_progress', mime_type: 'image/png' })).toBe(false);
    expect(isInlineImageTransfer({ status: 'completed', mime_type: 'image/svg+xml' })).toBe(false);
    expect(isInlineImageTransfer({ status: 'completed', mime_type: 'application/pdf' })).toBe(
      false,
    );

    expect(canCancelTransfer({ status: 'offered', sender_peer_id: 'p_other' }, true, '')).toBe(
      true,
    );
    expect(
      canCancelTransfer({ status: 'in_progress', sender_peer_id: 'p_me' }, false, 'p_me'),
    ).toBe(true);
    expect(
      canCancelTransfer({ status: 'in_progress', sender_peer_id: 'p_other' }, false, 'p_me'),
    ).toBe(false);
    expect(canCancelTransfer({ status: 'completed', sender_peer_id: 'p_me' }, true, 'p_me')).toBe(
      false,
    );
  });
});

describe('chat paste, cursor CSS, and formatting helpers', () => {
  test('auto-converts long pasted text and distinguishes markdown from plain text', () => {
    expect(shouldConvertLongPaste('short message')).toEqual({
      convert: false,
      lineCount: 1,
      isMarkdown: false,
    });

    const longPlain = 'x'.repeat(LONG_PASTE_CHAR_THRESHOLD);
    expect(shouldConvertLongPaste(longPlain)).toEqual({
      convert: true,
      lineCount: 1,
      isMarkdown: false,
    });

    const manyLinesMd = [
      '# Meeting Notes',
      ...Array.from({ length: LONG_PASTE_LINE_THRESHOLD }, (_, i) => `- item ${i}`),
    ].join('\n');
    expect(looksLikeMarkdown(manyLinesMd)).toBe(true);
    expect(shouldConvertLongPaste(manyLinesMd).convert).toBe(true);
    expect(shouldConvertLongPaste(manyLinesMd).isMarkdown).toBe(true);
  });

  test('resolves dynamic cursor CSS safely with base64 validation and hotspot clamping', () => {
    expect(resolveDynamicCursorCSS(null)).toBe('default');
    expect(resolveDynamicCursorCSS({ shape: 'pointer' } as CursorShapeEvent)).toBe('pointer');
    expect(resolveDynamicCursorCSS({ shape: 'evil;url(x)' } as CursorShapeEvent)).toBe('default');

    const withPng = resolveDynamicCursorCSS({
      shape: 'crosshair',
      image_png: 'iVBORw0KGgo=',
      width: 32,
      height: 32,
      hotspot_x: 99,
      hotspot_y: -5,
    });
    expect(withPng).toBe('url("data:image/png;base64,iVBORw0KGgo=") 31 0, crosshair');

    const badBase64 = resolveDynamicCursorCSS({
      shape: 'text',
      image_png: 'not valid"base64!',
    });
    expect(badBase64).toBe('text');
  });

  test('formats sizes, elapsed clock, PIN codes, and codec labels', () => {
    expect(formatSize(512)).toBe('512 B');
    expect(formatSize(2048)).toBe('2.0 KB');
    expect(formatSize(3 * 1024 * 1024)).toBe('3.0 MB');

    expect(formatElapsedClock(-5)).toBe('00:00');
    expect(formatElapsedClock(65)).toBe('01:05');

    expect(formatPinCode('123456')).toBe('123-456');
    expect(formatPinCode('1234')).toBe('1234');
    expect(formatPinCode(undefined)).toBe('');

    expect(resolveActiveCodecLabel('h265_hdr', false)).toBe('HEVC HDR');
    expect(resolveActiveCodecLabel('h265', true)).toBe('HEVC HDR');
    expect(resolveActiveCodecLabel('hevc', false)).toBe('HEVC');
    expect(resolveActiveCodecLabel('h264', false)).toBe('H.264');
    expect(resolveActiveCodecLabel(undefined, false, 'vp8', false)).toBe('VP8');
    expect(resolveActiveCodecLabel('', false)).toBe('');
  });

  test('detects stalled WebRTC ICE/connection states for the 6s UDP firewall hint', () => {
    expect(ICE_UDP_HINT_DELAY_MS).toBe(6000);
    expect(isViewerWebRTCStalledState('idle', 'new')).toBe(false);
    expect(isViewerWebRTCStalledState('connected', 'connected')).toBe(false);
    expect(isViewerWebRTCStalledState('connected', 'completed')).toBe(false);
    expect(isViewerWebRTCStalledState('connected', 'checking')).toBe(false);

    expect(isViewerWebRTCStalledState('connecting', 'new')).toBe(true);
    expect(isViewerWebRTCStalledState('connecting', 'checking')).toBe(true);
    expect(isViewerWebRTCStalledState('new', 'checking')).toBe(true);
    expect(isViewerWebRTCStalledState('failed', 'failed')).toBe(true);
    expect(isViewerWebRTCStalledState('disconnected', 'disconnected')).toBe(true);
  });
});
