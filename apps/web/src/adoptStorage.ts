import { adoptLegacyStorage } from './lib/storageMigration';

function storageOf(name: 'localStorage' | 'sessionStorage'): Storage | undefined {
  try {
    return window[name];
  } catch {
    return undefined;
  }
}

adoptLegacyStorage(storageOf('localStorage'));
adoptLegacyStorage(storageOf('sessionStorage'));

try {
  window.indexedDB?.deleteDatabase('tailassist-last-seen');
  void window.caches?.delete('tailassist-audio-models-v1').catch(() => undefined);
} catch {
  void 0;
}
