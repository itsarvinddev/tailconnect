import { expect, test } from 'bun:test';
import { playSharedMedia } from './useSharedPlayback';

function playback() {
  const attempts: boolean[] = [];
  const video = {
    muted: true,
    async play() {
      attempts.push(video.muted);
      if (!video.muted && attempts.length === 1)
        throw new DOMException('gesture required', 'NotAllowedError');
    },
  };
  return { video: video as HTMLVideoElement, attempts };
}
test('tries sound first, preserves the picture on blocked autoplay and supports retry', async () => {
  const { video, attempts } = playback();
  expect(await playSharedMedia(video, false, () => true)).toBe(true);
  expect(attempts).toEqual([false, true]);
  expect(await playSharedMedia(video, false, () => true)).toBe(false);
  expect(video.muted).toBeFalse();
});
test('honors deliberate mute and does not silence a replacement stream on a late rejection', async () => {
  const muted = playback();
  expect(await playSharedMedia(muted.video, true, () => true)).toBe(false);
  expect(muted.attempts).toEqual([true]);
  const stale = playback();
  expect(await playSharedMedia(stale.video, false, () => false)).toBe(false);
  expect(stale.attempts).toEqual([false]);
});
