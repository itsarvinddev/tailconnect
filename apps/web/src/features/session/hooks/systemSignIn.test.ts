import { describe, expect, test } from 'bun:test';
import { systemSignIn, watchSignInFrames } from './systemSignIn';

describe('native sign-in state', () => {
  for (const os of ['linux', 'windows']) {
    test(`${os} only accepts an active lease reporting ready`, () => {
      expect(systemSignIn(`${os}-locked-full`, true)).toBe('ready');
      expect(systemSignIn(`${os}-locked-full`, false)).toBe('waiting');
      expect(systemSignIn(`${os}-locked-full`)).toBe('waiting');
      expect(systemSignIn(`${os}-control-unavailable`, true)).toBe('unavailable');
    });
  }
  test('failed or incomplete health while locked never enables ordinary input', () => {
    expect(systemSignIn(undefined, undefined, 'ready')).toBe('unavailable');
    expect(systemSignIn('other', true, 'waiting')).toBe('unavailable');
    expect(systemSignIn('linux-uinput', true, 'waiting')).toBeUndefined();
    expect(systemSignIn('windows-sendinput', true, 'ready')).toBeUndefined();
    expect(systemSignIn('darwin-locked-full', true)).toBeUndefined();
    expect(systemSignIn()).toBeUndefined();
  });
});

function screen(callbacks = true) {
  let time = 100;
  let displayed = 25;
  let tick = () => {};
  let frame = (_: number, _data: { presentationTime: number }) => {};
  const track = { enabled: true, muted: false, readyState: 'live' };
  const stream = { getVideoTracks: () => [track] };
  const doc = Object.assign(new EventTarget(), {
    hidden: false,
    defaultView: {
      performance: { now: () => time },
      setInterval: (fn: () => void) => {
        tick = fn;
        return 1;
      },
      clearInterval: () => {},
    },
  });
  const video = {
    ownerDocument: doc,
    srcObject: stream,
    readyState: 4,
    HAVE_CURRENT_DATA: 2,
    paused: false,
    videoWidth: 1920,
    getVideoPlaybackQuality: () => ({ totalVideoFrames: displayed, droppedVideoFrames: 0 }),
    requestVideoFrameCallback: callbacks
      ? (fn: typeof frame) => {
          frame = fn;
          return 1;
        }
      : undefined,
    cancelVideoFrameCallback: () => {},
  };
  const changes: boolean[] = [];
  const watch = watchSignInFrames(
    video as unknown as HTMLVideoElement,
    stream as unknown as MediaStream,
    (live) => changes.push(live),
  );
  return {
    track,
    video,
    doc,
    watch,
    changes,
    tick,
    present(at = time) {
      displayed++;
      frame(time, { presentationTime: at });
    },
    advance(ms: number) {
      time += ms;
    },
  };
}

test('only fresh post-lock presentations count, including between timer ticks', () => {
  const s = screen();
  s.present(99);
  expect(s.watch.fresh()).toBeFalse();
  s.present();
  s.present();
  expect(s.watch.fresh()).toBeTrue();
  s.advance(2100);
  expect(s.watch.fresh()).toBeFalse();
  s.tick();
  s.present();
  expect(s.changes).toEqual([true, false, true]);
  s.watch.stop();
  s.present();
  expect(s.watch.fresh()).toBeFalse();
});

test('a hidden viewer, replaced stream or muted track cannot accept sign-in input', () => {
  const s = screen();
  s.present();
  s.doc.hidden = true;
  s.doc.dispatchEvent(new Event('visibilitychange'));
  s.doc.hidden = false;
  expect(s.watch.fresh()).toBeFalse();
  s.present();
  expect(s.watch.fresh()).toBeTrue();
  s.track.muted = true;
  expect(s.watch.fresh()).toBeFalse();
  s.track.muted = false;
  s.video.srcObject = { getVideoTracks: () => [s.track] };
  expect(s.watch.fresh()).toBeFalse();
  s.watch.stop();
});

test('older WebViews require an increase in displayed frame count', () => {
  const s = screen(false);
  s.tick();
  expect(s.watch.fresh()).toBeFalse();
  s.present();
  s.tick();
  expect(s.watch.fresh()).toBeTrue();
  s.advance(2100);
  s.tick();
  expect(s.watch.fresh()).toBeFalse();
  s.watch.stop();
});
