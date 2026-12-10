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
 * Picks a safe low-latency WebRTC receiver jitter-buffer hint (in seconds).
 * Setting 0 on Safari/WKWebView causes libwebrtc to drop multi-packet H.264
 * frames (crashing framerate to ~15-20 fps with macroblock corruption).
 */
export function recommendedPlayoutDelaySec(userAgent: string): number {
  const ua = userAgent || '';
  const isWebKit = /AppleWebKit/i.test(ua) && !/Chrome|Chromium|Edg|Firefox/i.test(ua);
  return isWebKit ? 0.025 : 0.012;
}
