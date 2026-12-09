import type { MeetStatusResponse } from '@tailassist/protocol';
import { Activity, Users } from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { api } from '../../lib/api';

export interface MeetStatusPanelProps {
  roomId: string;
}

/**
 * Host-side Mini-SFU diagnostics.
 *
 * This is deliberately a status panel and not a video grid: the host forwards
 * participant RTP through the embedded Mini-SFU, but there is no browser Meet
 * client yet, so no remote video is rendered here. The numbers below are live
 * and come straight from `GET /api/rooms/{id}/meet`.
 */
export function MeetStatusPanel({ roomId }: MeetStatusPanelProps) {
  const [status, setStatus] = useState<MeetStatusResponse | null>(null);
  const [error, setError] = useState<string | null>(null);

  const refresh = useCallback(async () => {
    if (!roomId) return;
    try {
      setStatus(await api.getMeetStatus(roomId));
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Unable to read Meet status');
    }
  }, [roomId]);

  useEffect(() => {
    void refresh();
    const timer = window.setInterval(() => void refresh(), 3000);
    return () => window.clearInterval(timer);
  }, [refresh]);

  const rows: Array<{ label: string; value: string }> = [
    { label: 'Peers attached', value: `${status?.peer_count ?? 0} / ${status?.max_peers ?? 6}` },
    { label: 'Active RTP tracks', value: String(status?.active_track_count ?? 0) },
    { label: 'Forwarded packets', value: (status?.forwarded_packets ?? 0).toLocaleString() },
  ];

  return (
    <div className="space-y-3">
      <div className="space-y-1.5 rounded-xl border border-slate-800 bg-slate-950/70 p-3 text-xs">
        {rows.map((row) => (
          <div key={row.label} className="flex items-center justify-between">
            <span className="text-slate-400">{row.label}</span>
            <span className="font-mono text-slate-200">{row.value}</span>
          </div>
        ))}
        {status && status.peer_ids.length > 0 && (
          <div className="pt-1">
            <span className="text-slate-400">Peer ids</span>
            <p className="mt-1 break-all font-mono text-[11px] text-slate-300">
              {status.peer_ids.join(', ')}
            </p>
          </div>
        )}
      </div>

      <p className="flex items-start gap-1.5 rounded-xl border border-slate-800 bg-slate-950/40 px-3 py-2 text-[11px] text-slate-400">
        <Users className="mt-0.5 h-3 w-3 shrink-0" />
        <span>
          The host forwards participant audio/video with zero transcoding. A browser Meet client
          (publish mic/camera, render forwarded tracks) is not implemented yet, so no video grid is
          shown here.
        </span>
      </p>

      {error && (
        <p className="flex items-center gap-1.5 text-[11px] text-amber-300">
          <Activity className="h-3 w-3" />
          {error}
        </p>
      )}
    </div>
  );
}
