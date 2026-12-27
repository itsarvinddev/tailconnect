import type { UltraNodeFactory } from './noiseSuppression';

export const AUDIO_MODEL_CACHE_NAME = 'tailconnect-audio-models-v1';
export const DEEPFILTERNET3_WORKLET_NAME = 'workadventure-deepfilternet';
export const DEEPFILTERNET3_SAMPLE_RATE = 48_000;
const GZIP_MAGIC_BYTE_0 = 0x1f;
const GZIP_MAGIC_BYTE_1 = 0x8b;

export interface DeepFilterNet3AssetUrls {
  worklet: string;
  wasm: string;
  model: string;
}

export const DEFAULT_DEEPFILTERNET3_ASSETS: DeepFilterNet3AssetUrls = {
  worklet: '/api/audio/models/deepfilternet3/assets/deepfilternet-worklet-processor.js',
  wasm: '/api/audio/models/deepfilternet3/assets/df_bg.wasm',
  model: '/api/audio/models/deepfilternet3/assets/DeepFilterNet3_onnx.tar.gz',
};

export interface DeepFilterNet3FactoryOptions {
  assetUrls?: Partial<DeepFilterNet3AssetUrls>;
  onOverload?: (load: number) => void;
  onProgress?: (percent: number) => void;
  maxLoad?: number;
  readyTimeoutMs?: number;
}

const compiledWasmCache = new Map<string, Promise<WebAssembly.Module>>();
const gzippedModelCache = new Map<string, Promise<ArrayBuffer>>();
const loadedWorkletModules = new WeakMap<BaseAudioContext, Map<string, Promise<void>>>();

function memoize<T>(cache: Map<string, Promise<T>>, key: string, load: () => Promise<T>) {
  let pending = cache.get(key);
  if (!pending) {
    pending = load().catch((err) => {
      cache.delete(key);
      throw err;
    });
    cache.set(key, pending);
  }
  return pending;
}

export async function fetchCachedAsset(url: string): Promise<Response> {
  const cachesApi = typeof window !== 'undefined' ? window.caches : undefined;
  if (cachesApi) {
    try {
      const cache = await cachesApi.open(AUDIO_MODEL_CACHE_NAME);
      const hit = await cache.match(url);
      if (hit?.ok) {
        return hit;
      }
      const fresh = await fetch(url);
      if (!fresh.ok) {
        throw new Error(`Failed to load ${url}: HTTP ${fresh.status}`);
      }
      try {
        await cache.put(url, fresh.clone());
      } catch {}
      return fresh;
    } catch (err) {
      if (err instanceof Error && err.message.startsWith('Failed to load ')) {
        throw err;
      }
    }
  }

  const resp = await fetch(url);
  if (!resp.ok) {
    throw new Error(`Failed to load ${url}: HTTP ${resp.status}`);
  }
  return resp;
}

async function fetchArrayBufferWithProgress(
  url: string,
  onBytes?: (loaded: number, total: number) => void,
): Promise<ArrayBuffer> {
  const resp = await fetchCachedAsset(url);
  const total = Number(resp.headers.get('content-length') ?? 0);
  if (!resp.body || !onBytes) {
    const buf = await resp.arrayBuffer();
    onBytes?.(buf.byteLength, total || buf.byteLength);
    return buf;
  }

  const reader = resp.body.getReader();
  const chunks: Uint8Array[] = [];
  let loaded = 0;

  while (true) {
    const { done, value } = await reader.read();
    if (done) break;
    if (value) {
      chunks.push(value);
      loaded += value.byteLength;
      onBytes(loaded, total);
    }
  }

  const merged = new Uint8Array(loaded);
  let offset = 0;
  for (const chunk of chunks) {
    merged.set(chunk, offset);
    offset += chunk.byteLength;
  }
  return merged.buffer;
}

export async function ensureGzippedTarBytes(buffer: ArrayBuffer): Promise<ArrayBuffer> {
  const header = new Uint8Array(buffer, 0, Math.min(2, buffer.byteLength));
  if (header.length >= 2 && header[0] === GZIP_MAGIC_BYTE_0 && header[1] === GZIP_MAGIC_BYTE_1) {
    return buffer;
  }
  if (typeof CompressionStream === 'undefined') {
    return buffer;
  }
  // libDF expects raw .tar.gz bytes, so re-gzip if Fetch or a proxy inflated the response.
  const stream = new Blob([buffer]).stream().pipeThrough(new CompressionStream('gzip'));
  return new Response(stream).arrayBuffer();
}

async function ensureWorkletModuleLoaded(ctx: AudioContext, workletUrl: string): Promise<void> {
  let byUrl = loadedWorkletModules.get(ctx);
  if (!byUrl) {
    byUrl = new Map();
    loadedWorkletModules.set(ctx, byUrl);
  }
  let pending = byUrl.get(workletUrl);
  if (!pending) {
    pending = (async () => {
      const resp = await fetchCachedAsset(workletUrl);
      const source = await resp.text();
      const blobUrl = URL.createObjectURL(new Blob([source], { type: 'text/javascript' }));
      try {
        await ctx.audioWorklet.addModule(blobUrl);
      } finally {
        URL.revokeObjectURL(blobUrl);
      }
    })().catch((err) => {
      byUrl?.delete(workletUrl);
      throw err;
    });
    byUrl.set(workletUrl, pending);
  }
  return pending;
}

function waitForWorkletReady(node: AudioWorkletNode, timeoutMs: number): Promise<void> {
  return new Promise((resolve, reject) => {
    const cleanup = () => {
      globalThis.clearTimeout(timer);
      node.port.removeEventListener('message', onMessage);
      node.removeEventListener('processorerror', onError);
    };
    const timer = globalThis.setTimeout(() => {
      cleanup();
      reject(new Error('Timed out initializing DeepFilterNet3 worklet'));
    }, timeoutMs);
    const onMessage = (event: MessageEvent) => {
      const data = event.data as { type?: string; message?: string } | null;
      if (data?.type === 'ready') {
        cleanup();
        resolve();
      } else if (data?.type === 'error') {
        cleanup();
        reject(new Error(data.message || 'DeepFilterNet3 processor initialization failed'));
      }
    };
    const onError = () => {
      cleanup();
      reject(new Error('DeepFilterNet3 AudioWorklet processor error'));
    };

    node.port.addEventListener('message', onMessage);
    node.port.start();
    node.addEventListener('processorerror', onError);
  });
}

export function createDeepFilterNet3UltraFactory(
  options: DeepFilterNet3FactoryOptions = {},
): UltraNodeFactory {
  const urls: DeepFilterNet3AssetUrls = {
    worklet: options.assetUrls?.worklet ?? DEFAULT_DEEPFILTERNET3_ASSETS.worklet,
    wasm: options.assetUrls?.wasm ?? DEFAULT_DEEPFILTERNET3_ASSETS.wasm,
    model: options.assetUrls?.model ?? DEFAULT_DEEPFILTERNET3_ASSETS.model,
  };
  const maxLoad = options.maxLoad ?? 0.7;
  const readyTimeoutMs = options.readyTimeoutMs ?? 30_000;

  return {
    async createNode(ctx: AudioContext) {
      if (ctx.sampleRate !== DEEPFILTERNET3_SAMPLE_RATE) {
        throw new Error(
          `DeepFilterNet3 requires ${DEEPFILTERNET3_SAMPLE_RATE} Hz AudioContext (got ${ctx.sampleRate} Hz)`,
        );
      }

      let wasmLoaded = 0;
      let wasmTotal = 14_643_565;
      let modelLoaded = 0;
      let modelTotal = 7_983_136;

      const emitProgress = () => {
        if (!options.onProgress) return;
        const denom = Math.max(1, wasmTotal + modelTotal);
        options.onProgress(Math.min(100, Math.round(((wasmLoaded + modelLoaded) / denom) * 100)));
      };

      const [, wasmModule, modelBytes] = await Promise.all([
        ensureWorkletModuleLoaded(ctx, urls.worklet),
        memoize(compiledWasmCache, urls.wasm, async () => {
          const buf = await fetchArrayBufferWithProgress(urls.wasm, (l, t) => {
            wasmLoaded = l;
            if (t > 0) wasmTotal = t;
            emitProgress();
          });
          return WebAssembly.compile(buf);
        }),
        memoize(gzippedModelCache, urls.model, async () => {
          const buf = await fetchArrayBufferWithProgress(urls.model, (l, t) => {
            modelLoaded = l;
            if (t > 0) modelTotal = t;
            emitProgress();
          });
          return ensureGzippedTarBytes(buf);
        }),
      ]);

      options.onProgress?.(100);

      const node = new AudioWorkletNode(ctx, DEEPFILTERNET3_WORKLET_NAME, {
        channelCount: 1,
        channelCountMode: 'explicit',
        numberOfInputs: 1,
        numberOfOutputs: 1,
        outputChannelCount: [1],
        processorOptions: {
          wasmModule,
          modelBytes: modelBytes.slice(0),
          speechAttenuationDb: 25,
          pauseGate: {
            extraAttenuationDb: 20,
            lookaheadFrames: 1,
            hangoverFrames: 10,
            releaseDbPerFrame: 0.6,
            speechAboveFloorDb: 10,
            maxSpeechAttenuationDb: 15,
            minSpeechFrames: 1,
          },
          bypassUntilReady: true,
          maxLoad,
          loadReportAfterMs: 0,
        },
      });

      const onPortMessage = (event: MessageEvent) => {
        const data = event.data as { type?: string; load?: number } | null;
        if (data?.type === 'overload') {
          options.onOverload?.(typeof data.load === 'number' ? data.load : maxLoad);
        }
      };

      if (options.onOverload) {
        node.port.addEventListener('message', onPortMessage);
        node.port.start();
      }

      try {
        await waitForWorkletReady(node, readyTimeoutMs);
      } catch (err) {
        node.port.removeEventListener('message', onPortMessage);
        try {
          node.port.postMessage({ type: 'dispose' });
          node.disconnect();
        } catch {}
        throw err;
      }

      return {
        node,
        dispose() {
          node.port.removeEventListener('message', onPortMessage);
          try {
            node.port.postMessage({ type: 'dispose' });
            node.disconnect();
          } catch {}
        },
      };
    },
  };
}
