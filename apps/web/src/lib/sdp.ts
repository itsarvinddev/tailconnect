import type { PreferredVideoCodec } from '@tailconnect/protocol';

const H264_LEVEL_5_2_HEX = '34';
const H265_LEVEL_5_2 = 156;
const HEVC_MAIN10_FMTP = 'profile-id=2';
const H264_HIGH_FMTP_A = 'profile-level-id=6400';
const H264_HIGH_FMTP_B = 'profile-level-id=640c';
const H264_CONSTRAINED_BASELINE_FMTP = 'profile-level-id=42e0';
const H264_BASELINE_FMTP = 'profile-level-id=4200';

export function upgradeOfferH264Level(sdp: string, targetLevelHex = H264_LEVEL_5_2_HEX): string {
  // Safari and WKWebView WebRTC default to H.264 Level 3.1 (0x1f), capping 1080p to ~13-17 fps; raise offers to Level 5.2 (0x34).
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

export function upgradeOfferVideoLevels(sdp: string, targetH265Level = H265_LEVEL_5_2): string {
  const sections = sdp.split(/(?=^m=)/m);
  const index = sections.findIndex(
    (section) => /^m=video (?!0 )/.test(section) && !/^a=(sendonly|inactive)\s*$/m.test(section),
  );
  if (index < 0) return sdp;
  const screen = sections[index];
  const codecs = new Map(
    Array.from(screen.matchAll(/^a=rtpmap:(\d+)\s+(H26[45])\/90000\s*$/gim), (match) => [
      match[1],
      match[2].toLowerCase(),
    ]),
  );
  sections[index] = screen.replace(/^a=fmtp:(\d+) .+$/gim, (line, pt: string) => {
    if (codecs.get(pt) === 'h264') {
      return /\bpacketization-mode=1\b/i.test(line) ? upgradeOfferH264Level(line) : line;
    }
    if (codecs.get(pt) !== 'h265' || !Number.isFinite(targetH265Level)) return line;
    return line.replace(/\blevel-id=(\d+)\b/gi, (full, level: string) =>
      Number(level) < targetH265Level ? `level-id=${targetH265Level}` : full,
    );
  });
  return sections.join('');
}

export interface ViewerVideoCapabilities {
  supportsHEVC: boolean;
  supportsHEVCMain10: boolean;
  supportsAV1: boolean;
  supportsDisplayHDR: boolean;
}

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
        if (fmtp.includes(HEVC_MAIN10_FMTP)) {
          supportsHEVCMain10 = true;
        }
      } else if (mime === 'video/av1') {
        supportsAV1 = true;
      }
    }
  } catch {}

  try {
    if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
      supportsDisplayHDR = window.matchMedia('(dynamic-range: high)').matches;
    }
  } catch {}

  return { supportsHEVC, supportsHEVCMain10, supportsAV1, supportsDisplayHDR };
}

export function rankReceiveVideoCodecs<T extends { mimeType: string; sdpFmtpLine?: string }>(
  codecs: readonly T[],
  prefs: { preferredCodec: PreferredVideoCodec; hdrEnabled: boolean },
): T[] {
  const rank = (c: T): number => {
    const mime = (c.mimeType || '').toLowerCase();
    const fmtp = (c.sdpFmtpLine || '').toLowerCase();
    const isH265 = mime === 'video/h265' || mime === 'video/hevc';
    const isH265Main10 = isH265 && fmtp.includes(HEVC_MAIN10_FMTP);
    const isH264 = mime === 'video/h264';
    const isH264High =
      isH264 && (fmtp.includes(H264_HIGH_FMTP_A) || fmtp.includes(H264_HIGH_FMTP_B));
    const isH264CB = isH264 && fmtp.includes(H264_CONSTRAINED_BASELINE_FMTP);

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
      if (fmtp.includes(H264_CONSTRAINED_BASELINE_FMTP) && !fmtp.includes('packetization-mode=0')) {
        return 10;
      }
      if (fmtp.includes(H264_BASELINE_FMTP) && !fmtp.includes('packetization-mode=0')) {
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

export function isWebKitBrowser(userAgent: string): boolean {
  const ua = userAgent || '';
  return /AppleWebKit/i.test(ua) && !/Chrome|Chromium|Edg|Firefox/i.test(ua);
}

export function recommendedPlayoutDelaySec(userAgent: string): number {
  // WebKit drops multi-packet H.264 frames when jitterBufferTarget is 0.
  return isWebKitBrowser(userAgent) ? 0.025 : 0.012;
}

export function prefersZeroPlayoutDelay(userAgent: string): boolean {
  // Only Chromium renders playout-delay 0 immediately; WebKit drops multi-packet H.264 frames and Firefox ignores the RTP extension.
  const ua = userAgent || '';
  return /Chrome|Chromium|Edg\//i.test(ua) && !/Firefox/i.test(ua);
}

export function screenPlayoutDelaySec(userAgent: string): number {
  return prefersZeroPlayoutDelay(userAgent) ? 0 : recommendedPlayoutDelaySec(userAgent);
}
