export interface ScreenshotResult {
  blob: Blob;
  filename: string;
  width: number;
  height: number;
  copiedToClipboard: boolean;
}

/** Builds a filesystem-safe local `.png` filename with timestamp. */
export function buildScreenshotFilename(roomTitle?: string, now = new Date()): string {
  const slug = (roomTitle ?? 'session')
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 32);
  const pad = (n: number) => String(n).padStart(2, '0');
  const stamp = [
    now.getFullYear(),
    pad(now.getMonth() + 1),
    pad(now.getDate()),
    '-',
    pad(now.getHours()),
    pad(now.getMinutes()),
    pad(now.getSeconds()),
  ].join('');
  return `tailconnect-shot-${slug || 'session'}-${stamp}.png`;
}

/**
 * Captures the live `<video>` frame at full intrinsic resolution (`videoWidth ×
 * videoHeight` — never downscaled to viewport CSS pixels), saves a local PNG,
 * and copies the PNG onto the system clipboard when supported.
 */
export async function captureVideoScreenshot(
  video: HTMLVideoElement | null,
  roomTitle?: string,
): Promise<ScreenshotResult> {
  if (!video || video.videoWidth <= 0 || video.videoHeight <= 0) {
    throw new Error('No active video frame available to capture.');
  }

  const width = video.videoWidth;
  const height = video.videoHeight;
  const canvas = document.createElement('canvas');
  canvas.width = width;
  canvas.height = height;
  const ctx = canvas.getContext('2d');
  if (!ctx) {
    throw new Error('Unable to initialize canvas for screenshot.');
  }
  ctx.drawImage(video, 0, 0, width, height);

  const blob = await new Promise<Blob>((resolve, reject) => {
    canvas.toBlob((out) => {
      if (out) resolve(out);
      else reject(new Error('Failed to encode PNG screenshot.'));
    }, 'image/png');
  });

  const filename = buildScreenshotFilename(roomTitle);

  // Trigger instant local PNG download.
  if (typeof URL !== 'undefined' && URL.createObjectURL) {
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = filename;
    a.style.display = 'none';
    document.body.appendChild(a);
    a.click();
    a.remove();
    window.setTimeout(() => URL.revokeObjectURL(url), 10_000);
  }

  // Best-effort copy PNG image to clipboard when browser supports ClipboardItem.
  let copiedToClipboard = false;
  try {
    if (
      typeof navigator !== 'undefined' &&
      navigator.clipboard?.write &&
      typeof ClipboardItem !== 'undefined'
    ) {
      await navigator.clipboard.write([new ClipboardItem({ 'image/png': blob })]);
      copiedToClipboard = true;
    }
  } catch {
    copiedToClipboard = false;
  }

  return { blob, filename, width, height, copiedToClipboard };
}
