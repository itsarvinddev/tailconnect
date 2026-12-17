import { describe, expect, test } from 'bun:test';
import type { PeerQualityStats } from '@tailassist/protocol';
import {
  cameraCaptureConstraints,
  cameraSendPlan,
  cameraSimulcastEncodings,
  captureCameraWithFallback,
  linkCondition,
  SCREEN_CAPTURE_CONSTRAINTS,
  SCREEN_SHARE_INITIAL_RUNG,
  sameCameraSendPlan,
  sameCameraSimulcastEncodings,
  screenShareEncoding,
} from './mediaQuality';

function stats(over: Partial<PeerQualityStats>): PeerQualityStats {
  return {
    peer_id: 'p_viewer',
    rtt_ms: 10,
    packet_loss_ratio: 0,
    bitrate_kbps: 0,
    relayed_via_derp: false,
    ...over,
  };
}

function namedError(name: string): Error {
  const err = new Error(name);
  err.name = name;
  return err;
}

const stream = {} as MediaStream;

describe('camera capture', () => {
  test('uses ideal rather than mandatory dimensions for 1080p30, as an ideal the camera may answer below', () => {
    const constraints = cameraCaptureConstraints({ width: 1920, height: 1080 }, 'cam-1');
    expect(constraints.width).toEqual({ ideal: 1920 });
    expect(constraints.height).toEqual({ ideal: 1080 });
    expect(constraints.aspectRatio).toEqual({ ideal: 16 / 9 });
    expect(constraints.frameRate).toEqual({ ideal: 30, max: 30 });
    expect(constraints.deviceId).toEqual({ exact: 'cam-1' });
  });

  test('steps down when a device will not start at a size', async () => {
    const heights: unknown[] = [];
    const result = await captureCameraWithFallback(async (c) => {
      const video = c.video as MediaTrackConstraints;
      heights.push((video.height as ConstrainULongRange).ideal);
      if (heights.length < 3) throw namedError('NotReadableError');
      return stream;
    });
    expect(result).toBe(stream);
    expect(heights).toEqual([1080, 720, 360]);
  });

  test('falls back to the default camera when the saved one is gone', async () => {
    const devices: unknown[] = [];
    await captureCameraWithFallback(async (c) => {
      const video = c.video as MediaTrackConstraints;
      devices.push(video.deviceId);
      if (video.deviceId) throw namedError('OverconstrainedError');
      return stream;
    }, 'unplugged');
    expect(devices).toEqual([{ exact: 'unplugged' }, undefined]);
  });

  test('never retries a refused permission', async () => {
    let calls = 0;
    const attempt = captureCameraWithFallback(async () => {
      calls += 1;
      throw namedError('NotAllowedError');
    }, 'cam-1');
    await expect(attempt).rejects.toThrow('NotAllowedError');
    expect(calls).toBe(1);
  });
});

describe('link condition', () => {
  test('classifies the path from the host report', () => {
    expect(linkCondition(null)).toBe('limited');
    expect(linkCondition(stats({}))).toBe('good');
    expect(linkCondition(stats({ relayed_via_derp: true }))).toBe('limited');
    expect(linkCondition(stats({ rtt_ms: 130 }))).toBe('limited');
    expect(linkCondition(stats({ packet_loss_ratio: 0.03 }))).toBe('limited');
    expect(linkCondition(stats({ packet_loss_ratio: 0.06 }))).toBe('poor');
    expect(linkCondition(stats({ rtt_ms: 300, relayed_via_derp: true }))).toBe('poor');
  });
});

test('a host webcam follows its viewers, even on a perfect loopback upload', () => {
  expect(linkCondition(stats({ camera_audience: 'limited' }))).toBe('limited');
  expect(linkCondition(stats({ camera_audience: 'poor' }))).toBe('poor');
});

describe('camera send plan', () => {
  const hd = { width: 1920, height: 1080 };

  test('sends 1080p with a WAN-safe bitrate ceiling on a good direct path', () => {
    expect(cameraSendPlan(hd, 'good')).toEqual({
      maxBitrate: 2_500_000,
      maxFramerate: 30,
      scaleResolutionDownBy: 1,
      degradationPreference: 'balanced',
    });
    expect(cameraSendPlan({ width: 1280, height: 720 }, 'good').maxBitrate).toBe(1_500_000);
  });

  test('scales down in the encoder on a relay or a lossy path', () => {
    const limited = cameraSendPlan(hd, 'limited');
    expect(limited.scaleResolutionDownBy).toBe(1.5);
    expect(limited.maxBitrate).toBe(1_500_000);
    const poor = cameraSendPlan(hd, 'poor');
    expect(poor.scaleResolutionDownBy).toBe(3);
    expect(poor.maxBitrate).toBe(550_000);
  });

  test('bounds oversize 4K or square 1920x1920 FaceTime sensors to 1080p max so WAN never bufferbloats', () => {
    const squareFaceTime = { width: 1920, height: 1920 };
    expect(cameraSendPlan(squareFaceTime, 'good', 1)).toEqual({
      maxBitrate: 2_500_000,
      maxFramerate: 30,
      scaleResolutionDownBy: 1.78,
      degradationPreference: 'balanced',
    });
    const source4k = { width: 3840, height: 2160 };
    expect(cameraSendPlan(source4k, 'good', 1).scaleResolutionDownBy).toBe(2);
    expect(cameraSendPlan(source4k, 'good', 1).maxBitrate).toBe(2_500_000);
    expect(cameraSendPlan(source4k, 'limited', 1).scaleResolutionDownBy).toBe(3);
  });

  test('never upscales a camera that only does 360p', () => {
    const plan = cameraSendPlan({ width: 640, height: 360 }, 'good');
    expect(plan.scaleResolutionDownBy).toBe(1);
    expect(plan.maxBitrate).toBe(550_000);
  });

  test('caps a large call at 720p and bounds portrait by the short side', () => {
    expect(cameraSendPlan(hd, 'good', 5).scaleResolutionDownBy).toBe(1.5);
    expect(cameraSendPlan({ width: 1080, height: 1920 }, 'limited').scaleResolutionDownBy).toBe(
      1.5,
    );
  });

  test('unknown track size falls back to a small, safe plan', () => {
    const plan = cameraSendPlan({}, 'good');
    expect(plan.scaleResolutionDownBy).toBe(1);
    expect(plan.maxBitrate).toBe(550_000);
  });

  test('plans compare by value', () => {
    expect(sameCameraSendPlan(null, cameraSendPlan(hd, 'good'))).toBe(false);
    expect(sameCameraSendPlan(cameraSendPlan(hd, 'good'), cameraSendPlan(hd, 'good'))).toBe(true);
    expect(sameCameraSendPlan(cameraSendPlan(hd, 'good'), cameraSendPlan(hd, 'poor'))).toBe(false);
  });
});

describe('camera simulcast encodings', () => {
  const hd = { width: 1920, height: 1080 };

  test('keeps low/mid layers inactive in 1:1 calls for zero extra encoder overhead', () => {
    const layers = cameraSimulcastEncodings(hd, 'good', 1);
    expect(layers.map((l) => l.rid)).toEqual(['q', 'h', 'f']);
    expect(layers[0].active).toBe(false);
    expect(layers[1].active).toBe(false);
    expect(layers[2].active).toBe(true);
    expect(layers[2].maxBitrate).toBe(2_500_000);
    expect(layers[2].scaleResolutionDownBy).toBe(1);
  });

  test('activates 3 spatial layers in multi-participant meetings with monotonic scaling', () => {
    const layers = cameraSimulcastEncodings(hd, 'good', 3);
    expect(layers.every((l) => l.active)).toBe(true);
    expect(layers[0].scaleResolutionDownBy).toBeGreaterThanOrEqual(layers[1].scaleResolutionDownBy);
    expect(layers[1].scaleResolutionDownBy).toBeGreaterThanOrEqual(layers[2].scaleResolutionDownBy);
    expect(layers[0].maxBitrate).toBe(300_000);
    expect(layers[1].maxBitrate).toBe(1_000_000);
    expect(layers[2].maxBitrate).toBe(2_500_000);
  });

  test('skips redundant mid layer on 360p cameras and compares by value', () => {
    const small = cameraSimulcastEncodings({ width: 640, height: 360 }, 'good', 3);
    expect(small[0].active).toBe(true);
    expect(small[1].active).toBe(false);
    expect(small[2].active).toBe(true);
    expect(sameCameraSimulcastEncodings(null, small)).toBe(false);
    expect(
      sameCameraSimulcastEncodings(
        small,
        cameraSimulcastEncodings({ width: 640, height: 360 }, 'good', 3),
      ),
    ).toBe(true);
    expect(sameCameraSimulcastEncodings(small, cameraSimulcastEncodings(hd, 'good', 3))).toBe(
      false,
    );
  });
});

describe('screen share encoding', () => {
  test('capture is no longer capped at 1440p30', () => {
    expect(SCREEN_CAPTURE_CONSTRAINTS.frameRate).toEqual({ ideal: 60, max: 60 });
    expect(SCREEN_CAPTURE_CONSTRAINTS.width).toEqual({ ideal: 3840, max: 3840 });
  });

  test('a lower rung yields a divisor of at least 1', () => {
    // 2560x1440 source on the 720p15 rung. The old code produced 0.5 here,
    // which browsers reject together with the bitrate and frame-rate change.
    const encoding = screenShareEncoding(
      { profile: '720p_15', bitrate_kbps: 1500, max_width: 1280, max_height: 720, target_fps: 15 },
      2560,
      1440,
    );
    expect(encoding).toEqual({ maxBitrate: 1_500_000, maxFramerate: 15, scaleResolutionDownBy: 2 });
  });

  test('a source inside the rung is sent unscaled', () => {
    const encoding = screenShareEncoding(
      { profile: '4k_60', bitrate_kbps: 20000, max_width: 3840, max_height: 2160, target_fps: 60 },
      1920,
      1080,
    );
    expect(encoding).toEqual({
      maxBitrate: 20_000_000,
      maxFramerate: 60,
      scaleResolutionDownBy: 1,
    });
  });

  test('an ultrawide source is bounded by its tighter side', () => {
    const encoding = screenShareEncoding(SCREEN_SHARE_INITIAL_RUNG, 3440, 1440);
    expect(encoding.scaleResolutionDownBy).toBe(1.79);
    expect(encoding.maxBitrate).toBe(6_000_000);
    expect(encoding.maxFramerate).toBe(30);
  });

  test('out-of-range values are clamped and unknown sizes leave scaling alone', () => {
    const encoding = screenShareEncoding(
      { profile: 'x', bitrate_kbps: 1, max_width: 1280, max_height: 720, target_fps: 1000 },
      0,
      0,
    );
    expect(encoding).toEqual({ maxBitrate: 100_000, maxFramerate: 120 });
    expect(screenShareEncoding({ profile: 'x', bitrate_kbps: 9_000_000 }, 1920, 1080)).toEqual({
      maxBitrate: 40_000_000,
    });
  });
});
