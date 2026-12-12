const STORAGE_KEY = 'tailassist.saved_tailcat_hosts';
const MAX_SAVED_HOSTS = 24;

export interface SavedTailcatHost {
  address: string;
  label: string;
  hostOS?: string;
  unattended?: boolean;
  lastConnectedAt: string;
}

export function loadSavedTailcatHosts(): SavedTailcatHost[] {
  try {
    const raw = window.localStorage.getItem(STORAGE_KEY);
    if (!raw) return [];
    const parsed = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed
      .filter(
        (item): item is SavedTailcatHost =>
          typeof item === 'object' &&
          item !== null &&
          typeof (item as SavedTailcatHost).address === 'string' &&
          typeof (item as SavedTailcatHost).label === 'string' &&
          (item as SavedTailcatHost).address.startsWith('tc'),
      )
      .slice(0, MAX_SAVED_HOSTS);
  } catch {
    return [];
  }
}

export function upsertSavedTailcatHost(
  entry: Omit<SavedTailcatHost, 'lastConnectedAt'> & { lastConnectedAt?: string },
): SavedTailcatHost[] {
  const cleanAddr = entry.address.trim();
  if (!cleanAddr.startsWith('tc')) return loadSavedTailcatHosts();
  const next: SavedTailcatHost = {
    address: cleanAddr,
    label: entry.label.trim() || 'Tailcat Computer',
    hostOS: entry.hostOS,
    unattended: entry.unattended,
    lastConnectedAt: entry.lastConnectedAt ?? new Date().toISOString(),
  };
  const existing = loadSavedTailcatHosts().filter((h) => h.address !== cleanAddr);
  const updated = [next, ...existing].slice(0, MAX_SAVED_HOSTS);
  try {
    window.localStorage.setItem(STORAGE_KEY, JSON.stringify(updated));
  } catch {
    // Ignore storage quota errors
  }
  return updated;
}

export function removeSavedTailcatHost(address: string): SavedTailcatHost[] {
  const cleanAddr = address.trim();
  const updated = loadSavedTailcatHosts().filter((h) => h.address !== cleanAddr);
  try {
    window.localStorage.setItem(STORAGE_KEY, JSON.stringify(updated));
  } catch {
    // Ignore storage quota errors
  }
  return updated;
}
