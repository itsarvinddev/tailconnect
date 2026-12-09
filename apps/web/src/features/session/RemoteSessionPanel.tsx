import {
  ClipboardCheck,
  Monitor,
  MousePointer2,
  OctagonAlert,
  Volume2,
  VolumeX,
} from 'lucide-react';
import { useState } from 'react';

export function RemoteSessionPanel() {
  const [inputGranted, setInputGranted] = useState(false);
  const [excludeMeetAudio, setExcludeMeetAudio] = useState(true);
  const [clipboardSync, setClipboardSync] = useState(true);

  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-slate-800/80 bg-slate-900/70 px-5 py-3.5">
        <div className="flex items-center gap-3">
          <Monitor className="h-5 w-5 text-sky-400" />
          <div>
            <h2 className="text-sm font-semibold text-white">Remote Desktop Viewport</h2>
            <p className="text-xs text-slate-400">
              Hardware WebRTC stream placeholder (ScreenCaptureKit / PipeWire / DXGI — Milestone 2)
            </p>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            onClick={() => setExcludeMeetAudio((v) => !v)}
            className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition ${
              excludeMeetAudio
                ? 'border-emerald-500/40 bg-emerald-500/10 text-emerald-300'
                : 'border-slate-700 bg-slate-800 text-slate-300'
            }`}
          >
            {excludeMeetAudio ? (
              <VolumeX className="h-3.5 w-3.5" />
            ) : (
              <Volume2 className="h-3.5 w-3.5" />
            )}
            Echo Exclusion: {excludeMeetAudio ? 'ON' : 'OFF'}
          </button>

          <button
            type="button"
            onClick={() => setClipboardSync((v) => !v)}
            className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition ${
              clipboardSync
                ? 'border-sky-500/40 bg-sky-500/10 text-sky-300'
                : 'border-slate-700 bg-slate-800 text-slate-300'
            }`}
          >
            <ClipboardCheck className="h-3.5 w-3.5" />
            Clipboard Guard: {clipboardSync ? 'ON' : 'OFF'}
          </button>

          <button
            type="button"
            onClick={() => setInputGranted((v) => !v)}
            className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition ${
              inputGranted
                ? 'border-amber-500/40 bg-amber-500/15 text-amber-200'
                : 'border-slate-700 bg-slate-800 text-slate-300'
            }`}
          >
            <MousePointer2 className="h-3.5 w-3.5" />
            {inputGranted ? 'Input: Granted' : 'Input: View-Only'}
          </button>

          <button
            type="button"
            onClick={() => setInputGranted(false)}
            className="inline-flex items-center gap-1.5 rounded-lg bg-rose-600 px-3 py-1.5 text-xs font-semibold text-white transition hover:bg-rose-500"
          >
            <OctagonAlert className="h-3.5 w-3.5" />
            Panic Cut
          </button>
        </div>
      </div>

      <div className="flex aspect-video w-full flex-col items-center justify-center rounded-2xl border border-slate-800 bg-gradient-to-br from-slate-950 via-slate-900 to-slate-950 p-8 text-center">
        <div className="rounded-2xl border border-slate-800 bg-slate-900/90 p-4">
          <Monitor className="h-10 w-10 text-sky-400" />
        </div>
        <h3 className="mt-4 text-base font-semibold text-slate-100">
          Waiting for WebRTC Screen Track
        </h3>
        <p className="mt-1.5 max-w-md text-xs text-slate-400">
          When a peer connects via Pion WebRTC, normalized pointer coordinates and USB HID scancodes
          flow over the <span className="font-mono text-sky-300">input</span> DataChannel guarded by{' '}
          <span className="font-mono text-sky-300">internal/input.PermissionGuard</span>.
        </p>
      </div>
    </section>
  );
}
