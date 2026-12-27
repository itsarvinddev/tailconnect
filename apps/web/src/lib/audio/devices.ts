export type MediaDeviceKindKey = 'mic' | 'cam' | 'speaker';

export interface MediaDeviceOption {
  deviceId: string;
  label: string;
  kind: 'audioinput' | 'videoinput' | 'audiooutput';
}

export interface MediaDeviceSnapshot {
  mics: MediaDeviceOption[];
  cams: MediaDeviceOption[];
  speakers: MediaDeviceOption[];
  sinkIdSupported: boolean;
}

export interface PreferredMediaDevices {
  micDeviceId: string;
  camDeviceId: string;
  speakerDeviceId: string;
}

const STORAGE_KEYS: Record<MediaDeviceKindKey, string> = {
  mic: 'tailconnect.media.micDeviceId',
  cam: 'tailconnect.media.camDeviceId',
  speaker: 'tailconnect.media.speakerDeviceId',
};

export function isAudioSinkSupported(): boolean {
  if (typeof HTMLMediaElement === 'undefined') return false;
  return (
    typeof (HTMLMediaElement.prototype as HTMLMediaElement & { setSinkId?: unknown }).setSinkId ===
    'function'
  );
}

export function loadPreferredDevices(): PreferredMediaDevices {
  try {
    return {
      micDeviceId: window.localStorage.getItem(STORAGE_KEYS.mic) ?? '',
      camDeviceId: window.localStorage.getItem(STORAGE_KEYS.cam) ?? '',
      speakerDeviceId: window.localStorage.getItem(STORAGE_KEYS.speaker) ?? '',
    };
  } catch {
    return { micDeviceId: '', camDeviceId: '', speakerDeviceId: '' };
  }
}

export function savePreferredDevice(kind: MediaDeviceKindKey, deviceId: string): void {
  try {
    const clean = deviceId.trim();
    if (!clean) {
      window.localStorage.removeItem(STORAGE_KEYS[kind]);
    } else {
      window.localStorage.setItem(STORAGE_KEYS[kind], clean);
    }
  } catch {}
}

export async function enumerateMediaDevices(): Promise<MediaDeviceSnapshot> {
  const sinkIdSupported = isAudioSinkSupported();
  if (typeof navigator === 'undefined' || !navigator.mediaDevices?.enumerateDevices) {
    return { mics: [], cams: [], speakers: [], sinkIdSupported };
  }

  try {
    const raw = await navigator.mediaDevices.enumerateDevices();
    const mics: MediaDeviceOption[] = [];
    const cams: MediaDeviceOption[] = [];
    const speakers: MediaDeviceOption[] = [];

    for (const d of raw) {
      if (!d.deviceId) continue;
      if (d.kind === 'audioinput') {
        mics.push({
          deviceId: d.deviceId,
          label: d.label.trim() || `Microphone ${mics.length + 1}`,
          kind: 'audioinput',
        });
      } else if (d.kind === 'videoinput') {
        cams.push({
          deviceId: d.deviceId,
          label: d.label.trim() || `Camera ${cams.length + 1}`,
          kind: 'videoinput',
        });
      } else if (d.kind === 'audiooutput') {
        speakers.push({
          deviceId: d.deviceId,
          label: d.label.trim() || `Speaker ${speakers.length + 1}`,
          kind: 'audiooutput',
        });
      }
    }

    return { mics, cams, speakers, sinkIdSupported };
  } catch {
    return { mics: [], cams: [], speakers: [], sinkIdSupported };
  }
}

type SinkCapableElement = HTMLMediaElement & {
  setSinkId?: (sinkId: string) => Promise<void>;
};

export async function applyAudioSinkId(
  el: HTMLMediaElement | null,
  sinkId: string,
): Promise<boolean> {
  if (!el) return false;
  const target = el as SinkCapableElement;
  if (typeof target.setSinkId !== 'function') return false;
  try {
    await target.setSinkId(sinkId || 'default');
    return true;
  } catch {
    return false;
  }
}
