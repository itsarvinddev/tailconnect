import { describe, expect, test } from 'bun:test';
import { buildScreenshotFilename, captureVideoScreenshot } from './screenshot';

describe('full-resolution PNG screenshot capture', () => {
  test('builds sanitized PNG screenshot filenames with timestamps', () => {
    const fixed = new Date(2026, 11, 10, 7, 4, 9);
    expect(buildScreenshotFilename('Prod Server / Debug', fixed)).toBe(
      'tailconnect-shot-prod-server-debug-20261210-070409.png',
    );
    expect(buildScreenshotFilename('', fixed)).toBe('tailconnect-shot-session-20261210-070409.png');
  });

  test('rejects cleanly when no video frame is loaded', async () => {
    await expect(captureVideoScreenshot(null, 'test')).rejects.toThrow(/No active video frame/);
    await expect(
      captureVideoScreenshot({ videoWidth: 0, videoHeight: 0 } as HTMLVideoElement, 'test'),
    ).rejects.toThrow(/No active video frame/);
  });
});
