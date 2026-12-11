import { describe, expect, test } from 'bun:test';
import { hostServices } from './hostServices';

describe('hostServices request error handling', () => {
  test('produces clean HTTP status errors on non-JSON proxy error responses', async () => {
    const originalFetch = globalThis.fetch;
    try {
      Object.defineProperty(globalThis, 'fetch', {
        configurable: true,
        writable: true,
        value: () =>
          Promise.resolve(
            new Response('<html>502 Bad Gateway</html>', {
              status: 502,
              headers: { 'Content-Type': 'text/html' },
            }),
          ),
      });
      await expect(hostServices.secureStatus()).rejects.toThrow('HTTP 502');
      await expect(hostServices.updateStatus()).rejects.toThrow('HTTP 502');
    } finally {
      globalThis.fetch = originalFetch;
    }
  });

  test('surfaces structured JSON error messages when available', async () => {
    const originalFetch = globalThis.fetch;
    try {
      Object.defineProperty(globalThis, 'fetch', {
        configurable: true,
        writable: true,
        value: () =>
          Promise.resolve(Response.json({ error: 'loopback host required' }, { status: 403 })),
      });
      await expect(hostServices.installUpdate('0.3.0')).rejects.toThrow('loopback host required');
    } finally {
      globalThis.fetch = originalFetch;
    }
  });
});
