import { useEffect, useState } from 'react';

export const LAST_SEEN_PREF_KEY = 'tailconnect.last_seen_pictures';
export const LAST_SEEN_MAX_WIDTH = 640;
export const LAST_SEEN_MAX_PICTURES = 60;

const DB_NAME = 'tailconnect-last-seen';
const STORE = 'pictures';

export interface LastSeenRecord {
  key: string;
  blob: Blob;
  at: number;
  width: number;
  height: number;
}

export interface LastSeenPicture {
  url: string;
  at: number;
}

export function lastSeenKey(name: string | undefined | null): string {
  const first = (name ?? '').trim().toLowerCase().split('.')[0] ?? '';
  return first
    .replace(/[^\p{L}\p{N}]+/gu, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 80);
}

export function fitLastSeenSize(
  width: number,
  height: number,
  maxWidth = LAST_SEEN_MAX_WIDTH,
): { width: number; height: number } | null {
  if (!Number.isFinite(width) || !Number.isFinite(height) || width < 2 || height < 2) return null;
  const scale = Math.min(1, maxWidth / width);
  return {
    width: Math.max(1, Math.round(width * scale)),
    height: Math.max(1, Math.round(height * scale)),
  };
}

export function parseLastSeenPref(raw: string | null): boolean {
  return raw !== 'false';
}

export function lastSeenOverflow(records: Array<Pick<LastSeenRecord, 'key' | 'at'>>, max: number) {
  return [...records]
    .sort((a, b) => b.at - a.at)
    .slice(Math.max(0, max))
    .map((r) => r.key);
}

const listeners = new Set<() => void>();

function notify(): void {
  for (const listener of listeners) listener();
}

export function isLastSeenEnabled(): boolean {
  try {
    return parseLastSeenPref(window.localStorage.getItem(LAST_SEEN_PREF_KEY));
  } catch {
    return false;
  }
}

export async function setLastSeenEnabled(enabled: boolean): Promise<void> {
  try {
    window.localStorage.setItem(LAST_SEEN_PREF_KEY, enabled ? 'true' : 'false');
  } catch {}
  if (!enabled) await clearLastSeen();
  notify();
}

function openDb(): Promise<IDBDatabase | null> {
  return new Promise((resolve) => {
    if (typeof indexedDB === 'undefined') {
      resolve(null);
      return;
    }
    let request: IDBOpenDBRequest;
    try {
      request = indexedDB.open(DB_NAME, 1);
    } catch {
      resolve(null);
      return;
    }
    request.onupgradeneeded = () => {
      if (!request.result.objectStoreNames.contains(STORE)) {
        request.result.createObjectStore(STORE, { keyPath: 'key' });
      }
    };
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => resolve(null);
    request.onblocked = () => resolve(null);
  });
}

function run<T>(
  mode: IDBTransactionMode,
  work: (store: IDBObjectStore) => IDBRequest<T> | null,
): Promise<T | null> {
  return openDb().then(
    (db) =>
      new Promise<T | null>((resolve) => {
        if (!db) {
          resolve(null);
          return;
        }
        try {
          const tx = db.transaction(STORE, mode);
          const request = work(tx.objectStore(STORE));
          let value: T | null = null;
          if (request) {
            request.onsuccess = () => {
              value = request.result;
            };
          }
          tx.oncomplete = () => {
            db.close();
            resolve(value);
          };
          tx.onerror = tx.onabort = () => {
            db.close();
            resolve(null);
          };
        } catch {
          db.close();
          resolve(null);
        }
      }),
  );
}

export async function listLastSeen(): Promise<LastSeenRecord[]> {
  if (!isLastSeenEnabled()) return [];
  return (await run<LastSeenRecord[]>('readonly', (store) => store.getAll())) ?? [];
}

export async function clearLastSeen(): Promise<void> {
  await run('readwrite', (store) => store.clear());
  notify();
}

export async function forgetLastSeen(name: string): Promise<void> {
  const key = lastSeenKey(name);
  if (!key) return;
  await run('readwrite', (store) => store.delete(key));
  notify();
}

type FrameSource = HTMLVideoElement | HTMLCanvasElement;

function sourceSize(source: FrameSource): { width: number; height: number } {
  if (typeof HTMLVideoElement !== 'undefined' && source instanceof HTMLVideoElement) {
    return { width: source.videoWidth, height: source.videoHeight };
  }
  return { width: source.width, height: source.height };
}

export async function saveLastSeenFrame(name: string, source: FrameSource): Promise<boolean> {
  const key = lastSeenKey(name);
  if (!key || !isLastSeenEnabled() || typeof document === 'undefined') return false;
  const natural = sourceSize(source);
  const size = fitLastSeenSize(natural.width, natural.height);
  if (!size) return false;
  let blob: Blob | null = null;
  try {
    const canvas = document.createElement('canvas');
    canvas.width = size.width;
    canvas.height = size.height;
    const ctx = canvas.getContext('2d');
    if (!ctx) return false;
    ctx.drawImage(source, 0, 0, size.width, size.height);
    blob = await new Promise<Blob | null>((resolve) =>
      canvas.toBlob((b) => resolve(b), 'image/jpeg', 0.72),
    );
  } catch {
    return false;
  }
  if (!blob) return false;
  if (!isLastSeenEnabled()) return false;
  const record: LastSeenRecord = { key, blob, at: Date.now(), ...size };
  await run('readwrite', (store) => store.put(record));
  const all = (await run<LastSeenRecord[]>('readonly', (store) => store.getAll())) ?? [];
  const extra = lastSeenOverflow(all, LAST_SEEN_MAX_PICTURES);
  if (extra.length > 0) {
    await run('readwrite', (store) => {
      for (const stale of extra) store.delete(stale);
      return null;
    });
  }
  notify();
  return true;
}

export function useLastSeenPictures(): Map<string, LastSeenPicture> {
  const [pictures, setPictures] = useState<Map<string, LastSeenPicture>>(() => new Map());

  useEffect(() => {
    let disposed = false;
    let urls: string[] = [];
    const release = () => {
      for (const url of urls) URL.revokeObjectURL(url);
      urls = [];
    };
    const load = () => {
      void listLastSeen().then((records) => {
        if (disposed) return;
        release();
        const next = new Map<string, LastSeenPicture>();
        for (const record of records) {
          const url = URL.createObjectURL(record.blob);
          urls.push(url);
          next.set(record.key, { url, at: record.at });
        }
        setPictures(next);
      });
    };
    load();
    listeners.add(load);
    return () => {
      disposed = true;
      listeners.delete(load);
      release();
    };
  }, []);

  return pictures;
}

export function useLastSeenEnabled(): boolean {
  const [enabled, setEnabled] = useState<boolean>(() => isLastSeenEnabled());
  useEffect(() => {
    const update = () => setEnabled(isLastSeenEnabled());
    listeners.add(update);
    return () => {
      listeners.delete(update);
    };
  }, []);
  return enabled;
}
