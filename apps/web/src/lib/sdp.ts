import type { PreferredVideoCodec } from '@tailassist/protocol';

/**
 * Upgrades conservative default H.264 SDP profile-level-id levels (e.g. 3.1 / 0x1f,
 * which caps 1080p streams to ~13-17 fps in Safari/WKWebView) to Level 5.2 (0x34,
 * supporting 1080p@120fps and 4K@60fps) while preserving profile_idc and constraints.
 */
export function upgradeOfferH264Level(sdp: string, targetLevelHex = '34'): string {
  const targetLevel = Number.parseInt(targetLevelHex, 16);
  if (!Number.isFinite(targetLevel) || targetLevel <= 0) return sdp;
  const normalizedTarget = targetLevel.toString(16).padStart(2, '0');
  return sdp.replace(
    /profile-level-id=((?:42e0|4200|4d00|640c|6400))([0-9a-f]{2})\b/gi,
    (full, prefix: string, levelHex: string) => {
      const current = Number.parseInt(levelHex, 16);
      if (!Number.isFinite(current) || current >= targetLevel) return full;
      return `profile-level-id=${prefix}${normalizedTarget}`;
    },
  );
}

/**
 * Upgrades conservative H.265/HEVC SDP level-id values (e.g. Chrome's default
 * level-id=93 = Level 3.1 720p30) to Level 5.2 (156, supporting 4K@120fps) in
 * addition to upgrading H.264 profiles to Level 5.2.
 */
export function upgradeOfferVideoLevels(sdp: string, targetH265Level = 156): string {
  const withH264 = upgradeOfferH264Level(sdp);
  if (!Number.isFinite(targetH265Level) || targetH265Level <= 0) return withH264;
  return withH264.replace(/\blevel-id=(\d+)\b/gi, (full, numStr: string) => {
    const current = Number.parseInt(numStr, 10);
    if (!Number.isFinite(current) || current >= targetH265Level) return full;
    return `level-id=${targetH265Level}`;
  });
}

export interface ViewerVideoCapabilities {
  supportsHEVC: boolean;
  supportsHEVCMain10: boolean;
  supportsAV1: boolean;
  supportsDisplayHDR: boolean;
}

/**
 * Inspects browser WebRTC receiver codecs and display dynamic range so the host
 * can negotiate hardware AV1, HEVC, and 10-bit HDR (or automatic HDR->SDR tone-mapping).
 */
export function detectViewerVideoCapabilities(): ViewerVideoCapabilities {
  let supportsHEVC = false;
  let supportsHEVCMain10 = false;
  let supportsAV1 = false;
  let supportsDisplayHDR = false;

  try {
    const caps =
      typeof RTCRtpReceiver !== 'undefined' && typeof RTCRtpReceiver.getCapabilities === 'function'
        ? RTCRtpReceiver.getCapabilities('video')
        : null;
    for (const codec of caps?.codecs ?? []) {
      const mime = (codec.mimeType || '').toLowerCase();
      if (mime === 'video/h265' || mime === 'video/hevc') {
        supportsHEVC = true;
        const fmtp = (codec.sdpFmtpLine || '').toLowerCase();
        if (fmtp.includes('profile-id=2')) {
          supportsHEVCMain10 = true;
        }
      } else if (mime === 'video/av1') {
        supportsAV1 = true;
      }
    }
  } catch {
    // Ignore restricted environments without RTCRtpReceiver.
  }

  try {
    if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
      supportsDisplayHDR = window.matchMedia('(dynamic-range: high)').matches;
    }
  } catch {
    // Ignore non-browser test environments.
  }

  return { supportsHEVC, supportsHEVCMain10, supportsAV1, supportsDisplayHDR };
}

/**
 * Ranks RTCRtpReceiver video codecs for transceiver.setCodecPreferences()
 * according to the viewer's preferred codec and HDR setting, keeping RTX/FEC
 * codecs attached in relative order.
 */
export function rankReceiveVideoCodecs<T extends { mimeType: string; sdpFmtpLine?: string }>(
  codecs: readonly T[],
  prefs: { preferredCodec: PreferredVideoCodec; hdrEnabled: boolean },
): T[] {
  const rank = (c: T): number => {
    const mime = (c.mimeType || '').toLowerCase();
    const fmtp = (c.sdpFmtpLine || '').toLowerCase();
    const isH265 = mime === 'video/h265' || mime === 'video/hevc';
    const isH265Main10 = isH265 && fmtp.includes('profile-id=2');
    const isH264 = mime === 'video/h264';
    const isH264High =
      isH264 && (fmtp.includes('profile-level-id=6400') || fmtp.includes('profile-level-id=640c'));
    const isH264CB = isH264 && fmtp.includes('profile-level-id=42e0');

    if (mime === 'video/rtx' || mime === 'video/red' || mime === 'video/ulpfec') {
      return 90;
    }
    if (prefs.preferredCodec === 'av1') {
      if (mime === 'video/av1') return 5;
      if (isH265 && !isH265Main10) return 15;
      if (isH265Main10) return 20;
      if (isH264High) return 25;
      if (isH264CB) return 35;
      if (isH264) return 40;
      if (mime === 'video/vp8') return 50;
      return 60;
    }
    if (prefs.preferredCodec === 'h264') {
      if (isH264High) return 10;
      if (isH264CB) return 20;
      if (isH264) return 30;
      if (isH265 && !isH265Main10) return 40;
      if (isH265Main10) return 45;
      if (mime === 'video/vp8') return 50;
      return 60;
    }
    if (prefs.hdrEnabled) {
      if (isH265Main10) return 5;
      if (isH265) return 10;
      if (isH264High) return 20;
      if (isH264CB) return 30;
      if (isH264) return 35;
      if (mime === 'video/vp8') return 50;
      return 60;
    }
    // Auto / H265 SDR: HEVC Main first, then HEVC Main10, then H.264 High -> CB -> VP8.
    if (isH265 && !isH265Main10) return 10;
    if (isH265Main10) return 15;
    if (isH264High) return 20;
    if (isH264CB) return 30;
    if (isH264) return 35;
    if (mime === 'video/vp8') return 50;
    return 60;
  };

  return [...codecs].sort((a, b) => rank(a) - rank(b));
}

/**
 * Ranks video codecs for Meet webcam tracks to prefer fast, universally
 * hardware-accelerated codecs across macOS WKWebView/Safari and Linux/Windows
 * Chromium (H.264 Constrained Baseline -> VP8 -> other H.264), avoiding slow
 * CPU-only AV1/VP9 encoding or cross-browser H.265 profile mismatches.
 */
export function rankMeetCameraCodecs<T extends { mimeType: string; sdpFmtpLine?: string }>(
  codecs: readonly T[],
): T[] {
  const rank = (c: T): number => {
    const mime = (c.mimeType || '').toLowerCase();
    const fmtp = (c.sdpFmtpLine || '').toLowerCase();
    if (mime === 'video/rtx' || mime === 'video/red' || mime === 'video/ulpfec') {
      return 90;
    }
    if (mime === 'video/h264') {
      if (fmtp.includes('profile-level-id=42e0') && !fmtp.includes('packetization-mode=0')) {
        return 10;
      }
      if (fmtp.includes('profile-level-id=4200') && !fmtp.includes('packetization-mode=0')) {
        return 15;
      }
      return 30;
    }
    if (mime === 'video/vp8') {
      return 20;
    }
    return 60;
  };
  return [...codecs].sort((a, b) => rank(a) - rank(b));
}

/**
 * Reports whether the user agent is Safari / macOS WKWebView (WebKit engine,
 * excluding Chromium and Firefox).
 */
export function isWebKitBrowser(userAgent: string): boolean {
  const ua = userAgent || '';
  return /AppleWebKit/i.test(ua) && !/Chrome|Chromium|Edg|Firefox/i.test(ua);
}

/**
 * Picks a safe low-latency WebRTC receiver jitter-buffer hint (in seconds).
 * Setting 0 on Safari/WKWebView causes libwebrtc to drop multi-packet H.264
 * frames (crashing framerate to ~15-20 fps with macroblock corruption).
 */
export function recommendedPlayoutDelaySec(userAgent: string): number {
  return isWebKitBrowser(userAgent) ? 0.025 : 0.012;
}

/**
 * Whether this browser should ask the host for zero playout delay on a shared
 * screen, so each frame shows as soon as it is decoded. Chromium renders such
 * frames straight away. WebKit drops multi-packet H.264 frames at zero delay,
 * and Firefox does not read the extension.
 */
export function prefersZeroPlayoutDelay(userAgent: string): boolean {
  const ua = userAgent || '';
  return /Chrome|Chromium|Edg\//i.test(ua) && !/Firefox/i.test(ua);
}

/**
 * Jitter-buffer hint (in seconds) for a shared screen. With zero playout
 * delay it must be 0: any minimum keeps Chromium out of immediate rendering.
 */
export function screenPlayoutDelaySec(userAgent: string): number {
  return prefersZeroPlayoutDelay(userAgent) ? 0 : recommendedPlayoutDelaySec(userAgent);
}
