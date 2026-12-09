import type { MeetStatusResponse, Room } from '@tailassist/protocol';
import {
  Activity,
  Mic,
  MicOff,
  MonitorUp,
  Radio,
  ShieldCheck,
  Users,
  Video,
  VideoOff,
} from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { api } from '../../lib/api';

interface MeetGridPanelProps {
  rooms: Room[];
  onOpenRemoteDesktop?: () => void;
}

export function MeetGridPanel({ rooms, onOpenRemoteDesktop }: MeetGridPanelProps) {
  const [selectedRoomId, setSelectedRoomId] = useState<string>(rooms[0]?.id ?? '');
  const [meetStatus, setMeetStatus] = useState<MeetStatusResponse | null>(null);
  const [micOn, setMicOn] = useState(false);
  const [camOn, setCamOn] = useState(false);
  const [mediaError, setMediaError] = useState<string | null>(null);
  const [localStream, setLocalStream] = useState<MediaStream | null>(null);
  const localVideoRef = useRef<HTMLVideoElement | null>(null);

  useEffect(() => {
    if (!rooms.some((r) => r.id === selectedRoomId)) {
      setSelectedRoomId(rooms[0]?.id ?? '');
    }
  }, [rooms, selectedRoomId]);

  const selectedRoom = rooms.find((r) => r.id === selectedRoomId) ?? rooms[0] ?? null;

  const refreshMeetStatus = useCallback(async () => {
    if (!selectedRoom) {
      setMeetStatus(null);
      return;
    }
    try {
      const st = await api.getMeetStatus(selectedRoom.id);
      setMeetStatus(st);
    } catch {
      // Room may have closed; next rooms poll will synchronize.
    }
  }, [selectedRoom]);

  useEffect(() => {
    void refreshMeetStatus();
    const timer = window.setInterval(() => {
      void refreshMeetStatus();
    }, 3000);
    return () => window.clearInterval(timer);
  }, [refreshMeetStatus]);

  useEffect(() => {
    if (localVideoRef.current) {
      localVideoRef.current.srcObject = localStream;
    }
  }, [localStream]);

  useEffect(() => {
    return () => {
      if (localStream) {
        for (const t of localStream.getTracks()) {
          t.stop();
        }
      }
    };
  }, [localStream]);

  const updateLocalMedia = async (nextMic: boolean, nextCam: boolean) => {
    setMediaError(null);
    if (localStream) {
      for (const track of localStream.getTracks()) {
        track.stop();
      }
      setLocalStream(null);
    }

    if (!nextMic && !nextCam) {
      setMicOn(false);
      setCamOn(false);
      return;
    }

    if (!navigator.mediaDevices?.getUserMedia) {
      setMediaError(
        'Browser media capture unavailable in this context (requires HTTPS/localhost).',
      );
      setMicOn(false);
      setCamOn(false);
      return;
    }

    try {
      const stream = await navigator.mediaDevices.getUserMedia({
        audio: nextMic ? { echoCancellation: true, noiseSuppression: true } : false,
        video: nextCam ? { width: { ideal: 1280 }, height: { ideal: 720 } } : false,
      });
      setLocalStream(stream);
      setMicOn(nextMic);
      setCamOn(nextCam);
    } catch (err) {
      setMediaError(err instanceof Error ? err.message : 'Unable to access microphone/camera.');
      setMicOn(false);
      setCamOn(false);
    }
  };

  const approvedParticipants =
    selectedRoom?.participants.filter((p) => p.approval_state === 'approved') ?? [];
  const maxPeers = meetStatus?.max_peers ?? 6;
  const openSlots = Math.max(0, Math.min(3, maxPeers - approvedParticipants.length));
  const openSlotNumbers = Array.from(
    { length: openSlots },
    (_, offset) => approvedParticipants.length + offset + 1,
  );

  return (
    <section className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-slate-800/80 bg-slate-900/70 px-5 py-3.5">
        <div className="flex items-center gap-3">
          <Users className="h-5 w-5 text-sky-400" />
          <div>
            <h2 className="text-sm font-semibold text-white">Integrated Meet (Host Mini-SFU)</h2>
            <p className="text-xs text-slate-400">
              Zero-server 3–6 participant RTP forwarding via Pion WebRTC — zero transcoding
            </p>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {rooms.length > 0 && (
            <select
              aria-label="Active Meet room"
              value={selectedRoom?.id ?? ''}
              onChange={(e) => setSelectedRoomId(e.target.value)}
              className="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs text-slate-200 focus:border-sky-500 focus:outline-none"
            >
              {rooms.map((r) => (
                <option key={r.id} value={r.id}>
                  {r.title} ({r.approved_count} online)
                </option>
              ))}
            </select>
          )}

          <button
            type="button"
            onClick={() => void updateLocalMedia(!micOn, camOn)}
            className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition ${
              micOn
                ? 'border-emerald-500/40 bg-emerald-500/15 text-emerald-200'
                : 'border-slate-700 bg-slate-800 text-slate-300 hover:bg-slate-700'
            }`}
          >
            {micOn ? <Mic className="h-3.5 w-3.5" /> : <MicOff className="h-3.5 w-3.5" />}
            {micOn ? 'Mic Live' : 'Mic Muted'}
          </button>

          <button
            type="button"
            onClick={() => void updateLocalMedia(micOn, !camOn)}
            className={`inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition ${
              camOn
                ? 'border-sky-500/40 bg-sky-500/15 text-sky-200'
                : 'border-slate-700 bg-slate-800 text-slate-300 hover:bg-slate-700'
            }`}
          >
            {camOn ? <Video className="h-3.5 w-3.5" /> : <VideoOff className="h-3.5 w-3.5" />}
            {camOn ? 'Camera On' : 'Camera Off'}
          </button>

          {onOpenRemoteDesktop && (
            <button
              type="button"
              onClick={onOpenRemoteDesktop}
              className="inline-flex items-center gap-1.5 rounded-lg border border-sky-500/40 bg-sky-500/10 px-3 py-1.5 text-xs font-medium text-sky-200 transition hover:bg-sky-500/20"
            >
              <MonitorUp className="h-3.5 w-3.5" />
              Screen Share
            </button>
          )}
        </div>
      </div>

      {mediaError && (
        <div className="rounded-xl border border-amber-500/40 bg-amber-500/10 px-4 py-2.5 text-xs text-amber-200">
          Media device notice: {mediaError}
        </div>
      )}

      <div className="grid gap-3 sm:grid-cols-4">
        <div className="rounded-xl border border-slate-800 bg-slate-900/70 px-4 py-3">
          <p className="text-[11px] uppercase tracking-wider text-slate-400">SFU Capacity</p>
          <p className="mt-1 font-mono text-lg font-semibold text-white">
            {approvedParticipants.length} / {maxPeers}
          </p>
        </div>
        <div className="rounded-xl border border-slate-800 bg-slate-900/70 px-4 py-3">
          <p className="text-[11px] uppercase tracking-wider text-slate-400">SFU Peers Attached</p>
          <p className="mt-1 font-mono text-lg font-semibold text-sky-300">
            {meetStatus?.peer_count ?? 0}
          </p>
        </div>
        <div className="rounded-xl border border-slate-800 bg-slate-900/70 px-4 py-3">
          <p className="text-[11px] uppercase tracking-wider text-slate-400">Active RTP Tracks</p>
          <p className="mt-1 font-mono text-lg font-semibold text-emerald-300">
            {meetStatus?.active_track_count ?? 0}
          </p>
        </div>
        <div className="rounded-xl border border-slate-800 bg-slate-900/70 px-4 py-3">
          <p className="text-[11px] uppercase tracking-wider text-slate-400">Forwarded Packets</p>
          <p className="mt-1 flex items-center gap-1.5 font-mono text-lg font-semibold text-white">
            <Activity className="h-4 w-4 text-sky-400" />
            {(meetStatus?.forwarded_packets ?? 0).toLocaleString()}
          </p>
        </div>
      </div>

      {!selectedRoom ? (
        <div className="rounded-2xl border border-dashed border-slate-800 bg-slate-900/40 p-10 text-center">
          <p className="text-sm font-medium text-slate-200">No active Meet room yet</p>
          <p className="mt-1 text-xs text-slate-400">
            Create a Private Tailnet or Guest Funnel room on the Host Dashboard to launch the
            embedded Mini-SFU grid.
          </p>
        </div>
      ) : (
        <div className="grid gap-4 md:grid-cols-3">
          {approvedParticipants.map((peer) => {
            const isHost = peer.role === 'host';
            const isSFUAttached = meetStatus?.peer_ids.includes(peer.id) ?? false;
            return (
              <div
                key={peer.id}
                className={`relative flex aspect-video flex-col justify-between overflow-hidden rounded-2xl border p-4 ${
                  isHost ? 'border-sky-500/50 bg-slate-900/90' : 'border-slate-800 bg-slate-950/80'
                }`}
              >
                {isHost && camOn && localStream && (
                  <video
                    ref={localVideoRef}
                    autoPlay
                    muted
                    playsInline
                    className="absolute inset-0 h-full w-full object-cover opacity-80"
                  />
                )}

                <div className="relative z-10 flex items-center justify-between gap-2">
                  <span className="inline-flex items-center gap-1 rounded-md bg-slate-900/90 px-2 py-0.5 text-[11px] font-medium text-slate-200">
                    {peer.tailnet_login ? (
                      <>
                        <ShieldCheck className="h-3 w-3 text-emerald-400" />
                        WhoIs Verified
                      </>
                    ) : isHost ? (
                      <>
                        <Radio className="h-3 w-3 text-sky-400" />
                        Mini-SFU Host
                      </>
                    ) : (
                      'Guest WebRTC'
                    )}
                  </span>

                  <span
                    className={`rounded-full px-2 py-0.5 text-[11px] font-medium ${
                      isHost || isSFUAttached
                        ? 'bg-emerald-500/20 text-emerald-300'
                        : 'bg-slate-800 text-slate-400'
                    }`}
                  >
                    {isHost ? (micOn ? 'Live Mic' : 'Host') : isSFUAttached ? 'RTP Live' : 'Ready'}
                  </span>
                </div>

                <div className="relative z-10 rounded-lg bg-slate-950/75 px-3 py-2 backdrop-blur-xs">
                  <p className="text-sm font-semibold text-white">{peer.display_name}</p>
                  <p className="font-mono text-[11px] text-slate-400">
                    {peer.tailnet_login || peer.id}
                    {peer.input_granted ? ' · input granted' : ' · view only'}
                  </p>
                </div>
              </div>
            );
          })}

          {openSlotNumbers.map((slotNumber) => (
            <div
              key={`open-slot-${slotNumber}`}
              className="flex aspect-video flex-col items-center justify-center rounded-2xl border border-dashed border-slate-800 bg-slate-950/40 p-4 text-center"
            >
              <p className="text-xs font-medium text-slate-400">Open Mini-SFU Slot #{slotNumber}</p>
              <p className="mt-1 text-[11px] text-slate-500">
                Share the room link + PIN to invite up to {maxPeers} participants
              </p>
            </div>
          ))}
        </div>
      )}
    </section>
  );
}
