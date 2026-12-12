import { afterEach, beforeEach, describe, expect, test } from 'bun:test';
import {
  loadSavedTailcatHosts,
  removeSavedTailcatHost,
  upsertSavedTailcatHost,
} from './savedTailcat';

class MemoryStorage {
  private map = new Map<string, string>();
  getItem(k: string) {
    return this.map.get(k) ?? null;
  }
  setItem(k: string, v: string) {
    this.map.set(k, v);
  }
  removeItem(k: string) {
    this.map.delete(k);
  }
  clear() {
    this.map.clear();
  }
}

describe('savedTailcat hosts storage', () => {
  const originalWindow = (globalThis as { window?: unknown }).window;

  beforeEach(() => {
    (globalThis as { window?: unknown }).window = { localStorage: new MemoryStorage() };
  });

  afterEach(() => {
    (globalThis as { window?: unknown }).window = originalWindow;
  });

  test('saves, deduplicates, updates, and removes saved Tailcat computers', () => {
    const addrA = 'tcHostAlpha12345678901234567890';
    const addrB = 'tcHostBeta123456789012345678901';

    expect(loadSavedTailcatHosts()).toEqual([]);

    upsertSavedTailcatHost({
      address: addrA,
      label: 'Home Desktop',
      hostOS: 'windows/amd64',
      unattended: true,
    });
    upsertSavedTailcatHost({
      address: addrB,
      label: 'Office Mac',
      hostOS: 'darwin/arm64',
      unattended: false,
    });

    const list = loadSavedTailcatHosts();
    expect(list.map((h) => h.label)).toEqual(['Office Mac', 'Home Desktop']);

    // Re-upserting moves it to top and updates label without duplicates
    upsertSavedTailcatHost({
      address: addrA,
      label: 'Home Workstation',
      hostOS: 'windows/amd64',
      unattended: true,
    });
    const updated = loadSavedTailcatHosts();
    expect(updated).toHaveLength(2);
    expect(updated[0].label).toBe('Home Workstation');

    const afterRemove = removeSavedTailcatHost(addrA);
    expect(afterRemove).toHaveLength(1);
    expect(afterRemove[0].address).toBe(addrB);
  });
});
