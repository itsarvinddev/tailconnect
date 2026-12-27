const legacyPrefix = 'tailassist.';
const prefix = 'tailconnect.';

export function adoptLegacyStorage(storage: Storage | undefined): void {
  if (!storage) return;
  try {
    const legacy: string[] = [];
    for (let i = 0; i < storage.length; i++) {
      const key = storage.key(i);
      if (key?.startsWith(legacyPrefix)) legacy.push(key);
    }
    for (const key of legacy) {
      const next = prefix + key.slice(legacyPrefix.length);
      const value = storage.getItem(key);
      if (value !== null && storage.getItem(next) === null) storage.setItem(next, value);
      storage.removeItem(key);
    }
  } catch {
    return;
  }
}
