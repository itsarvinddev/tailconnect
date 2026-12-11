import { describe, expect, test } from 'bun:test';
import {
  clipboardMIME,
  createClipboardEvent,
  decodeClipboardBase64,
  decodeClipboardEvent,
  encodeClipboardBase64,
  MAX_CLIPBOARD_BYTES,
  readBrowserClipboard,
  writeBrowserClipboard,
} from './clipboard';

describe('typed clipboard payloads', () => {
  test('roundtrips arbitrary binary and sliced buffers without UTF-8 corruption', () => {
    const bytes = new Uint8Array([9, 0, 128, 255, 13, 10, 42]);
    expect(decodeClipboardBase64(encodeClipboardBase64(bytes.subarray(1, 6)))).toEqual(
      new Uint8Array([0, 128, 255, 13, 10]),
    );
  });

  test('verifies event digest, size, MIME and sensitive flags before writing', async () => {
    const payload = {
      mimeType: 'text/html' as const,
      data: new TextEncoder().encode('<b>café 🐈</b>'),
    };
    const event = await createClipboardEvent(payload, 'p_controller');
    expect(await decodeClipboardEvent(event)).toEqual(payload);
    await expect(decodeClipboardEvent({ ...event, sha256: '0'.repeat(64) })).rejects.toThrow(
      'integrity',
    );
    await expect(
      decodeClipboardEvent({ ...event, byte_size: event.byte_size + 1 }),
    ).rejects.toThrow('integrity');
    await expect(decodeClipboardEvent({ ...event, sensitive: true })).rejects.toThrow('Sensitive');
    await expect(decodeClipboardEvent({ ...event, mime_type: 'text/uri-list' })).rejects.toThrow(
      'Unsupported',
    );
  });

  test('caps encoded and decoded allocations and normalizes safe MIME parameters', () => {
    expect(clipboardMIME('Text/HTML; charset=utf-8')).toBe('text/html');
    expect(() => encodeClipboardBase64(new Uint8Array(MAX_CLIPBOARD_BYTES + 1))).toThrow('large');
    expect(() =>
      decodeClipboardBase64('A'.repeat(Math.ceil(MAX_CLIPBOARD_BYTES / 3) * 4 + 1)),
    ).toThrow('large');
    expect(() => decodeClipboardBase64('invalid!')).toThrow();
  });

  test('prefers typed PNG then HTML over plain text on browser read', async () => {
    const png = new Uint8Array([137, 80, 78, 71]);
    const clipboard = {
      read: async () => [
        {
          types: ['text/plain', 'image/png'],
          getType: async (type: string) =>
            new Blob([type === 'image/png' ? png : 'text'], { type }),
        },
      ],
    } as unknown as Clipboard;
    expect(await readBrowserClipboard(clipboard)).toEqual({ mimeType: 'image/png', data: png });
  });

  test('preserves UTF-8 text fallback and rejects invalid text on browser write', async () => {
    let written = '';
    const clipboard = {
      readText: async () => '日本語 🐈',
      writeText: async (value: string) => {
        written = value;
      },
    } as unknown as Clipboard;
    const payload = await readBrowserClipboard(clipboard);
    expect(payload?.mimeType).toBe('text/plain');
    if (!payload) throw new Error('Expected clipboard text');
    await writeBrowserClipboard(payload, clipboard);
    expect(written).toBe('日本語 🐈');
    await expect(
      writeBrowserClipboard({ mimeType: 'text/plain', data: new Uint8Array([255]) }, clipboard),
    ).rejects.toThrow();
  });

  test('retains plain text reads when the browser partially implements rich reads', async () => {
    const clipboard = {
      read: async () => {
        throw new Error('Rich read unsupported');
      },
      readText: async () => 'plain fallback',
    } as unknown as Clipboard;
    expect(await readBrowserClipboard(clipboard)).toEqual({
      mimeType: 'text/plain',
      data: new TextEncoder().encode('plain fallback'),
    });
  });

  test('returns null without calling readText when clipboard.read succeeds with no supported type', async () => {
    let readTextCalled = false;
    const clipboard = {
      read: async () => [
        {
          types: ['text/uri-list'],
          getType: async () => new Blob(['file:///tmp/a']),
        },
      ],
      readText: async () => {
        readTextCalled = true;
        return 'should not be read';
      },
    } as unknown as Clipboard;
    expect(await readBrowserClipboard(clipboard)).toBeNull();
    expect(readTextCalled).toBe(false);
  });

  test('includes a stripped text/plain fallback when writing text/html', async () => {
    const originalClipboardItem = (globalThis as { ClipboardItem?: unknown }).ClipboardItem;
    let writtenItems: Array<Record<string, Blob>> = [];
    class FakeClipboardItem {
      readonly items: Record<string, Blob>;
      constructor(items: Record<string, Blob>) {
        this.items = items;
      }
    }
    (globalThis as { ClipboardItem?: unknown }).ClipboardItem = FakeClipboardItem;
    try {
      const clipboard = {
        write: async (items: unknown[]) => {
          writtenItems = items.map((item) => (item as FakeClipboardItem).items);
        },
      } as unknown as Clipboard;
      const html =
        '<style>.x{color:red}</style><p>Hello <b>world</b> &amp; &lt;friends&gt;</p><p>Line 2</p>';
      await writeBrowserClipboard(
        { mimeType: 'text/html', data: new TextEncoder().encode(html) },
        clipboard,
      );
      expect(writtenItems).toHaveLength(1);
      expect(await writtenItems[0]['text/html'].text()).toBe(html);
      expect(await writtenItems[0]['text/plain'].text()).toBe('Hello world & <friends>\nLine 2');
    } finally {
      (globalThis as { ClipboardItem?: unknown }).ClipboardItem = originalClipboardItem;
    }
  });
});
