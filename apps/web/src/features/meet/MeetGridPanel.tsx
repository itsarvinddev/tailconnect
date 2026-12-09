import { Mic, MicOff, Users, Video, VideoOff } from 'lucide-react';
import { useState } from 'react';

const PLACEHOLDER_PEERS = [
  { id: 'host', name: 'Host Workstation', tag: 'Mini-SFU Host', speaking: true },
  { id: 'peer-2', name: 'Tailnet Peer (Waiting)', tag: 'WhoIs Verified', speaking: false },
  { id: 'guest-3', name: 'Browser Guest Slot', tag: 'Funnel WebRTC', speaking: false },
];

export function MeetGridPanel() {
  const [micOn, setMicOn] = useState(true);
  const [camOn, setCamOn] = useState(false);

  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-slate-800/80 bg-slate-900/70 px-5 py-3.5">
        <div className="flex items-center gap-3">
          <Users className="h-5 w-5 text-sky-400" />
          <div>
            <h2 className="text-sm font-semibold text-white">Integrated Meet (Host Mini-SFU)</h2>
            <p className="text-xs text-slate-400">
              Zero-server 3–6 participant voice/video forwarding powered by Pion WebRTC (Milestone
              3)
            </p>
          </div>
        </div>

        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={() => setMicOn((v) => !v)}
            className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium ${
              micOn
                ? 'border-slate-700 bg-slate-800 text-slate-100'
                : 'border-rose-500/40 bg-rose-500/15 text-rose-200'
            }`}
          >
            {micOn ? <Mic className="h-3.5 w-3.5" /> : <MicOff className="h-3.5 w-3.5" />}
            {micOn ? 'Mic Live' : 'Muted'}
          </button>

          <button
            type="button"
            onClick={() => setCamOn((v) => !v)}
            className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium ${
              camOn
                ? 'border-sky-500/40 bg-sky-500/15 text-sky-200'
                : 'border-slate-700 bg-slate-800 text-slate-300'
            }`}
          >
            {camOn ? <Video className="h-3.5 w-3.5" /> : <VideoOff className="h-3.5 w-3.5" />}
            {camOn ? 'Camera On' : 'Camera Off'}
          </button>
        </div>
      </div>

      <div className="grid gap-4 md:grid-cols-3">
        {PLACEHOLDER_PEERS.map((peer) => (
          <div
            key={peer.id}
            className={`flex aspect-video flex-col justify-between rounded-2xl border p-4 ${
              peer.speaking
                ? 'border-sky-500/50 bg-slate-900/90'
                : 'border-slate-800 bg-slate-950/70'
            }`}
          >
            <div className="flex items-center justify-between">
              <span className="rounded-md bg-slate-800/90 px-2 py-0.5 text-[11px] font-medium text-slate-300">
                {peer.tag}
              </span>
              {peer.speaking && (
                <span className="rounded-full bg-emerald-500/20 px-2 py-0.5 text-[11px] font-medium text-emerald-300">
                  Active
                </span>
              )}
            </div>
            <div>
              <p className="text-sm font-semibold text-white">{peer.name}</p>
              <p className="text-xs text-slate-500">RTP track ready on session connect</p>
            </div>
          </div>
        ))}
      </div>
    </section>
  );
}
