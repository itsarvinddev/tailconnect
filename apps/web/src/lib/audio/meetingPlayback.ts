export async function playMeetingAudio(
  audio: HTMLAudioElement,
  report: (audio: HTMLAudioElement, blocked: boolean) => void,
) {
  const stream = audio.srcObject;
  try {
    await audio.play();
    if (audio.srcObject === stream) report(audio, false);
  } catch (error) {
    if (audio.srcObject === stream && (error as { name?: string })?.name === 'NotAllowedError') {
      report(audio, true);
    }
  }
}
