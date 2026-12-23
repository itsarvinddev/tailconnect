import { expect, mock, test } from 'bun:test';
import { playMeetingAudio } from './meetingPlayback';

test('a gesture retries blocked meeting audio synchronously and clears the prompt', async () => {
  const play = mock(async () => {}).mockRejectedValueOnce(new DOMException('', 'NotAllowedError'));
  const audio = { srcObject: {}, play } as unknown as HTMLAudioElement;
  const report = mock(() => {});
  await playMeetingAudio(audio, report);
  expect(report).toHaveBeenCalledWith(audio, true);
  const retry = playMeetingAudio(audio, report);
  expect(play).toHaveBeenCalledTimes(2);
  await retry;
  expect(report).toHaveBeenCalledWith(audio, false);
});

test('a removed participant cannot leave an audio prompt behind', async () => {
  const audio = {
    srcObject: {},
    play: async () => {
      throw new DOMException('', 'NotAllowedError');
    },
  } as unknown as HTMLAudioElement;
  const report = mock(() => {});
  const attempt = playMeetingAudio(audio, report);
  audio.srcObject = null;
  await attempt;
  expect(report).not.toHaveBeenCalled();
});
