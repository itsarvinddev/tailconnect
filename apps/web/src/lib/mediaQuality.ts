import type { PeerQualityStats, QualityOverridePayload } from '@tailconnect/protocol';

// Cap capture at 1080p 16:9 so FaceTime and Apple Continuity Camera sensors do not pick their raw 1920x1920 square mode.
export const CAMERA_CAPTURE_TIERS = [
  { width: 1920, height: 1080 },
  { width: 1280, height: 720 },
  { width: 640, height: 360 },
] as const;

export const CAMERA_FRAME_RATE = 30;

export function cameraCaptureConstraints(
  tier: { width: number; height: number },
  deviceId?: string,
): MediaTrackConstraints {
  return {
    width: { ideal: tier.width },
    height: { ideal: tier.height },
    aspectRatio: { ideal: 16 / 9 },
    frameRate: { ideal: CAMERA_FRAME_RATE, max: CAMERA_FRAME_RATE },
    ...(deviceId ? { deviceId: { exact: deviceId } } : {}),
  };
}

type GetUserMedia = (constraints: MediaStreamConstraints) => Promise<MediaStream>;

function errorConstraint(err: unknown) {
  return (err as { constraint?: string } | null)?.constraint;
}

function isPermissionError(err: unknown): boolean {
  const name = (err as { name?: string } | null)?.name;
  return name === 'NotAllowedError' || name === 'SecurityError';
}

export async function captureCameraWithFallback(
  getUserMedia: GetUserMedia,
  deviceId?: string,
): Promise<MediaStream> {
  const devices = deviceId ? [deviceId, undefined] : [undefined];
  let lastError: unknown = new Error('Unable to access camera');
  for (const device of devices) {
    for (const tier of CAMERA_CAPTURE_TIERS) {
      try {
        return await getUserMedia({ video: cameraCaptureConstraints(tier, device), audio: false });
      } catch (err) {
        if (isPermissionError(err)) throw err;
        lastError = err;
        const name = (err as { name?: string } | null)?.name;
        if (
          name === 'NotFoundError' ||
          (name === 'OverconstrainedError' &&
            device &&
            (!errorConstraint(err) || errorConstraint(err) === 'deviceId'))
        )
          break;
      }
    }
  }
  throw lastError;
}

export type LinkCondition = 'good' | 'limited' | 'poor';

export function linkCondition(stats: PeerQualityStats | null | undefined): LinkCondition {
  if (!stats) return 'limited';
  if (stats.camera_audience === 'poor' || stats.packet_loss_ratio >= 0.05 || stats.rtt_ms >= 250)
    return 'poor';
  if (
    stats.camera_audience === 'limited' ||
    stats.relayed_via_derp ||
    stats.candidate_type === 'relay' ||
    stats.packet_loss_ratio >= 0.02 ||
    stats.rtt_ms >= 120
  ) {
    return 'limited';
  }
  return 'good';
}

export interface CameraSendPlan {
  maxBitrate: number;
  maxFramerate: number;
  scaleResolutionDownBy: number;
  degradationPreference: RTCDegradationPreference;
}

const CAMERA_HEIGHT_CAP: Record<LinkCondition, number> = { good: 1080, limited: 720, poor: 360 };

function cameraBitrateForHeight(height: number): number {
  if (height >= 1080) return 2_500_000;
  if (height >= 720) return 1_500_000;
  if (height >= 480) return 900_000;
  return 550_000;
}

export function cameraSendPlan(
  captured: { width?: number; height?: number },
  link: LinkCondition,
  remoteParticipants = 1,
): CameraSendPlan {
  const width = captured.width && captured.width > 0 ? captured.width : 640;
  const height = captured.height && captured.height > 0 ? captured.height : 360;
  const shortSide = Math.min(width, height);
  let cap = CAMERA_HEIGHT_CAP[link];
  if (remoteParticipants > 1) cap = Math.min(cap, 1080);
  if (remoteParticipants > 3) cap = Math.min(cap, 720);
  const scale = Math.max(1, shortSide / cap);
  const sentShortSide = shortSide / scale;
  return {
    maxBitrate: cameraBitrateForHeight(sentShortSide),
    maxFramerate: CAMERA_FRAME_RATE,
    scaleResolutionDownBy: Math.round(scale * 100) / 100,
    degradationPreference: 'balanced',
  };
}

export function sameCameraSendPlan(a: CameraSendPlan | null, b: CameraSendPlan): boolean {
  return (
    a !== null &&
    a.maxBitrate === b.maxBitrate &&
    a.maxFramerate === b.maxFramerate &&
    a.scaleResolutionDownBy === b.scaleResolutionDownBy &&
    a.degradationPreference === b.degradationPreference
  );
}

export interface CameraSimulcastEncoding {
  rid: 'q' | 'h' | 'f';
  active: boolean;
  maxBitrate: number;
  maxFramerate: number;
  scaleResolutionDownBy: number;
}

export function cameraSimulcastEncodings(
  captured: { width?: number; height?: number },
  link: LinkCondition,
  remoteParticipants = 1,
): CameraSimulcastEncoding[] {
  const plan = cameraSendPlan(captured, link, remoteParticipants);
  const width = captured.width && captured.width > 0 ? captured.width : 640;
  const height = captured.height && captured.height > 0 ? captured.height : 360;
  const shortSide = Math.min(width, height);
  const multiPeer = remoteParticipants > 1;

  const fullScale = plan.scaleResolutionDownBy;
  const halfScale = Math.max(
    fullScale,
    Math.min(4, Math.max(2, Math.round((shortSide / 360) * 100) / 100)),
  );
  const quarterScale = Math.max(
    halfScale,
    Math.min(4, Math.max(2, Math.round((shortSide / 180) * 100) / 100)),
  );

  return [
    {
      rid: 'q',
      active: multiPeer && shortSide >= 360,
      maxBitrate: 300_000,
      maxFramerate: 15,
      scaleResolutionDownBy: quarterScale,
    },
    {
      rid: 'h',
      active: multiPeer && shortSide >= 720,
      maxBitrate: Math.min(1_000_000, plan.maxBitrate),
      maxFramerate: CAMERA_FRAME_RATE,
      scaleResolutionDownBy: halfScale,
    },
    {
      rid: 'f',
      active: true,
      maxBitrate: plan.maxBitrate,
      maxFramerate: plan.maxFramerate,
      scaleResolutionDownBy: fullScale,
    },
  ];
}

export function sameCameraSimulcastEncodings(
  a: CameraSimulcastEncoding[] | null,
  b: CameraSimulcastEncoding[],
): boolean {
  if (!a || a.length !== b.length) return false;
  for (let i = 0; i < a.length; i += 1) {
    if (
      a[i].rid !== b[i].rid ||
      a[i].active !== b[i].active ||
      a[i].maxBitrate !== b[i].maxBitrate ||
      a[i].maxFramerate !== b[i].maxFramerate ||
      a[i].scaleResolutionDownBy !== b[i].scaleResolutionDownBy
    ) {
      return false;
    }
  }
  return true;
}

export const SCREEN_CAPTURE_CONSTRAINTS: MediaTrackConstraints = {
  width: { ideal: 3840, max: 3840 },
  height: { ideal: 2160, max: 2160 },
  frameRate: { ideal: 60, max: 60 },
};

export const SCREEN_SHARE_INITIAL_RUNG: QualityOverridePayload = {
  profile: '1080p_30',
  bitrate_kbps: 6000,
  max_width: 1920,
  max_height: 1080,
  target_fps: 30,
};

export interface ScreenShareEncoding {
  maxBitrate: number;
  maxFramerate?: number;
  scaleResolutionDownBy?: number;
}

export function screenShareEncoding(
  rung: QualityOverridePayload,
  sourceWidth: number,
  sourceHeight: number,
): ScreenShareEncoding {
  const encoding: ScreenShareEncoding = {
    maxBitrate: Math.min(40_000_000, Math.max(100_000, Math.round(rung.bitrate_kbps * 1000))),
  };
  if (rung.target_fps && rung.target_fps > 0) {
    encoding.maxFramerate = Math.min(120, Math.max(1, Math.round(rung.target_fps)));
  }
  if (rung.max_width && rung.max_height && sourceWidth > 0 && sourceHeight > 0) {
    // RTCRtpSender.setParameters() rejects scaleResolutionDownBy < 1 with RangeError.
    const divisor = Math.max(1, sourceWidth / rung.max_width, sourceHeight / rung.max_height);
    encoding.scaleResolutionDownBy = Math.min(8, Math.round(divisor * 100) / 100);
  }
  return encoding;
}
