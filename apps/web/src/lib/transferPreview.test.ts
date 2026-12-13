import { expect, mock, test } from 'bun:test';
import { readTransferPreview } from './transferPreview';

test('previews reject active documents, partial bodies and oversized lengths before reading', async () => {
  for (const [type, size, status] of [
    ['text/html', 4, 200],
    ['image/svg+xml', 4, 200],
    ['image/jpeg', 4, 206],
    ['image/png', 8 * 1024 ** 2 + 1, 200],
  ] as const) {
    const cancel = mock(() => {});
    const response = new Response(new ReadableStream({ cancel }), {
      status,
      headers: { 'Content-Type': type, 'Content-Length': String(size) },
    });
    await expect(readTransferPreview(response)).rejects.toThrow('Invalid image preview');
    expect(cancel).toHaveBeenCalledTimes(1);
  }
});

test('chunked and compressed previews stop at the decoded byte limit', async () => {
  for (const length of [undefined, '1024']) {
    const headers = new Headers({ 'Content-Type': 'image/webp' });
    if (length) headers.set('Content-Length', length);
    const part = new Uint8Array(1024 ** 2);
    let sent = 0;
    const stream = new ReadableStream({
      pull(controller) {
        if (sent++ === 10) controller.close();
        else controller.enqueue(part);
      },
    });
    await expect(readTransferPreview(new Response(stream, { headers }))).rejects.toThrow(
      'exceeds 8 MiB',
    );
  }
});
