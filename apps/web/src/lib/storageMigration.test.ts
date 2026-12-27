import { expect, test } from 'bun:test';
import { adoptLegacyStorage } from './storageMigration';

function memoryStorage(initial: Record<string, string>): Storage {
  const data = new Map(Object.entries(initial));
  return {
    get length() {
      return data.size;
    },
    clear: () => data.clear(),
    getItem: (key) => data.get(key) ?? null,
    key: (index) => [...data.keys()][index] ?? null,
    removeItem: (key) => {
      data.delete(key);
    },
    setItem: (key, value) => {
      data.set(key, value);
    },
  };
}

test('settings saved under the old name are kept under the new name', () => {
  const storage = memoryStorage({
    'tailassist.theme': 'dark',
    'tailassist.locale': 'hi',
    'tailconnect.locale': 'en',
    'other.key': 'x',
  });
  adoptLegacyStorage(storage);
  expect(storage.getItem('tailconnect.theme')).toBe('dark');
  expect(storage.getItem('tailconnect.locale')).toBe('en');
  expect(storage.getItem('tailassist.theme')).toBeNull();
  expect(storage.getItem('tailassist.locale')).toBeNull();
  expect(storage.getItem('other.key')).toBe('x');
});

test('a browser that blocks storage does not stop the app', () => {
  const blocked = {
    get length(): number {
      throw new Error('blocked');
    },
  } as Storage;
  expect(() => adoptLegacyStorage(blocked)).not.toThrow();
  expect(() => adoptLegacyStorage(undefined)).not.toThrow();
});
