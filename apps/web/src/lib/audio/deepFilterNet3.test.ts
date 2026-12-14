import { afterEach, describe, expect, test } from 'bun:test';
import {
  AUDIO_MODEL_CACHE_NAME,
  createDeepFilterNet3UltraFactory,
  ensureGzippedTarBytes,
  fetchCachedAsset,
} from './deepFilterNet3';

class FakePort {
  private listeners = new Map<string, Set<(ev: MessageEvent) => void>>();
  posted: unknown[] = [];

  addEventListener(type: string, fn: (ev: MessageEvent) => void) {
    let set = this.listeners.get(type);
    if (!set) {
      set = new Set();
      this.listeners.set(type, set);
    }
    set.add(fn);
  }

  removeEventListener(type: string, fn: (ev: MessageEvent) => void) {
    this.listeners.get(type)?.delete(fn);
  }

  start() {}

  postMessage(msg: unknown) {
    this.posted.push(msg);
  }

  emit(data: unknown) {
    for (const fn of this.listeners.get('message') ?? []) {
      fn({ data } as MessageEvent);
    }
  }
}

class FakeWorkletNode {
  port = new FakePort();
  disconnected = 0;
  options: Record<string, unknown>;

  constructor(_ctx: unknown, _name: string, options: Record<string, unknown>) {
    this.options = options;
    queueMicrotask(() => this.port.emit({ type: 'ready', frameSize: 480 }));
  }

  addEventListener() {}
  removeEventListener() {}
  disconnect() {
    this.disconnected += 1;
  }
}

const origWindow = (globalThis as { window?: unknown }).window;
const origFetch = globalThis.fetch;
const origWebAssemblyCompile = WebAssembly.compile;
const origAudioWorkletNode = (globalThis as { AudioWorkletNode?: unknown }).AudioWorkletNode;

afterEach(() => {
  Object.defineProperty(globalThis, 'window', {
    configurable: true,
    writable: true,
    value: origWindow,
  });
  globalThis.fetch = origFetch;
  WebAssembly.compile = origWebAssemblyCompile;
  (globalThis as { AudioWorkletNode?: unknown }).AudioWorkletNode = origAudioWorkletNode;
});

describe('DeepFilterNet3 Ultra lazy loader', () => {
  test('ensureGzippedTarBytes preserves already-gzipped archives untouched', async () => {
    const raw = new Uint8Array([0x1f, 0x8b, 0x08, 0x00, 0xaa, 0xbb]).buffer;
    const out = await ensureGzippedTarBytes(raw);
    expect(out).toBe(raw);
  });

  test('fetchCachedAsset serves hits from Browser Cache Storage and populates misses once', async () => {
    const cacheMap = new Map<string, Response>();
    let openedName = '';
    let fetchCount = 0;

    Object.defineProperty(globalThis, 'window', {
      configurable: true,
      writable: true,
      value: {
        caches: {
          open: async (name: string) => {
            openedName = name;
            return {
              match: async (url: string) => cacheMap.get(url)?.clone(),
              put: async (url: string, resp: Response) => {
                cacheMap.set(url, resp);
              },
            };
          },
        },
      },
    });

    globalThis.fetch = (async () => {
      fetchCount += 1;
      return new Response(new Uint8Array([1, 2, 3, 4]), { status: 200 });
    }) as unknown as typeof fetch;

    const first = await fetchCachedAsset('/api/audio/models/deepfilternet3/assets/df_bg.wasm');
    expect(await first.arrayBuffer()).toEqual(new Uint8Array([1, 2, 3, 4]).buffer);
    expect(openedName).toBe(AUDIO_MODEL_CACHE_NAME);
    expect(fetchCount).toBe(1);

    const second = await fetchCachedAsset('/api/audio/models/deepfilternet3/assets/df_bg.wasm');
    expect(await second.arrayBuffer()).toEqual(new Uint8Array([1, 2, 3, 4]).buffer);
    expect(fetchCount).toBe(1);
  });

  test('createDeepFilterNet3UltraFactory validates 48 kHz, wires overload callback, and disposes cleanly', async () => {
    const wasmPayload = new Uint8Array([0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00]);
    const modelPayload = new Uint8Array([0x1f, 0x8b, 0x08, 0x00, 0xde, 0xad]);
    const workletSrc = 'registerProcessor("workadventure-deepfilternet", class {});';

    Object.defineProperty(globalThis, 'window', { configurable: true, writable: true, value: {} });
    globalThis.fetch = (async (url: string) => {
      if (url.endsWith('.js')) return new Response(workletSrc, { status: 200 });
      if (url.endsWith('.wasm')) return new Response(wasmPayload, { status: 200 });
      return new Response(modelPayload, { status: 200 });
    }) as unknown as typeof fetch;
    WebAssembly.compile = (async () => ({
      __mockModule: true,
    })) as unknown as typeof WebAssembly.compile;

    let createdNode: FakeWorkletNode | null = null;
    (globalThis as { AudioWorkletNode?: unknown }).AudioWorkletNode = class extends (
      FakeWorkletNode
    ) {
      constructor(ctx: unknown, name: string, opts: Record<string, unknown>) {
        super(ctx, name, opts);
        createdNode = this;
      }
    };

    const overloads: number[] = [];
    const factory = createDeepFilterNet3UltraFactory({
      assetUrls: {
        worklet: '/test-unique-1/worklet.js',
        wasm: '/test-unique-1/df_bg.wasm',
        model: '/test-unique-1/DeepFilterNet3_onnx.tar.gz',
      },
      onOverload: (load) => overloads.push(load),
    });

    // Must reject non-48kHz AudioContexts cleanly.
    const badCtx = { sampleRate: 16_000 } as unknown as AudioContext;
    await expect(factory.createNode(badCtx)).rejects.toThrow('48000 Hz');

    const goodCtx = {
      sampleRate: 48_000,
      audioWorklet: { addModule: async () => {} },
    } as unknown as AudioContext;

    const handle = await factory.createNode(goodCtx);
    expect(createdNode).not.toBeNull();
    const nodeRef = createdNode as unknown as FakeWorkletNode;
    nodeRef.port.emit({ type: 'overload', load: 0.86 });
    expect(overloads).toEqual([0.86]);

    handle.dispose();
    expect(nodeRef.port.posted).toContainEqual({ type: 'dispose' });
    expect(nodeRef.disconnected).toBe(1);
  });
});
