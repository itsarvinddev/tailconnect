import type { ChatMessage, ClipboardStatusResponse, Room } from '@tailassist/protocol';
import {
  CheckCircle2,
  ClipboardCheck,
  ClipboardCopy,
  MessageSquare,
  Send,
  ShieldAlert,
  ShieldCheck,
} from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { ApiError, api } from '../../lib/api';

interface ChatPanelProps {
  rooms: Room[];
}

function encodeUTF8Base64(text: string): string {
  const bytes = new TextEncoder().encode(text);
  let binary = '';
  for (const b of bytes) {
    binary += String.fromCharCode(b);
  }
  return btoa(binary);
}

function decodeUTF8Base64(b64: string): string {
  try {
    const binary = atob(b64);
    const bytes = Uint8Array.from(binary, (c) => c.charCodeAt(0));
    return new TextDecoder().decode(bytes);
  } catch {
    return '[binary payload]';
  }
}

export function ChatPanel({ rooms }: ChatPanelProps) {
  const [selectedRoomId, setSelectedRoomId] = useState<string>(rooms[0]?.id ?? '');
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [draft, setDraft] = useState('');
  const [chatError, setChatError] = useState<string | null>(null);
  const [sending, setSending] = useState(false);

  const [clipboardStatus, setClipboardStatus] = useState<ClipboardStatusResponse | null>(null);
  const [clipboardText, setClipboardText] = useState('');
  const [markSensitive, setMarkSensitive] = useState(false);
  const [clipboardNotice, setClipboardNotice] = useState<{
    kind: 'ok' | 'warn';
    text: string;
  } | null>(null);

  useEffect(() => {
    if (!rooms.some((r) => r.id === selectedRoomId)) {
      setSelectedRoomId(rooms[0]?.id ?? '');
    }
  }, [rooms, selectedRoomId]);

  const selectedRoom = rooms.find((r) => r.id === selectedRoomId) ?? rooms[0] ?? null;

  const refreshData = useCallback(async () => {
    try {
      const cb = await api.getClipboardStatus();
      setClipboardStatus(cb);
    } catch {
      // Ignore transient poll errors
    }
    if (!selectedRoom) {
      setMessages([]);
      return;
    }
    try {
      const chat = await api.getRoomChat(selectedRoom.id);
      setMessages(chat.messages ?? []);
      setChatError(null);
    } catch (err) {
      setChatError(err instanceof Error ? err.message : 'Unable to load room chat.');
    }
  }, [selectedRoom]);

  useEffect(() => {
    void refreshData();
    const timer = window.setInterval(() => {
      void refreshData();
    }, 3000);
    return () => window.clearInterval(timer);
  }, [refreshData]);

  const handleSend = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = draft.trim();
    if (!trimmed || !selectedRoom || sending) return;

    setSending(true);
    try {
      const msg = await api.sendRoomChat(selectedRoom.id, {
        sender_id: 'p_host',
        sender_name: `${selectedRoom.host_name} (Host)`,
        body: trimmed,
      });
      setMessages((prev) => [...prev, msg]);
      setDraft('');
      setChatError(null);
    } catch (err) {
      setChatError(err instanceof Error ? err.message : 'Failed to send message.');
    } finally {
      setSending(false);
    }
  };

  const handleClipboardSync = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!clipboardText.trim()) return;
    try {
      const resp = await api.syncClipboard({
        room_id: selectedRoom?.id,
        origin_peer_id: 'p_host',
        mime_type: 'text/plain',
        content_base64: encodeUTF8Base64(clipboardText),
        sensitive: markSensitive,
      });
      if (resp.applied) {
        setClipboardNotice({
          kind: 'ok',
          text: `Synced (SHA-256 ${resp.sha256?.slice(0, 12)}…)`,
        });
      } else {
        setClipboardNotice({
          kind: 'warn',
          text: `Skipped by LoopGuard: ${resp.reason ?? 'duplicate'}`,
        });
      }
      await refreshData();
    } catch (err) {
      if (err instanceof ApiError && err.status === 422) {
        setClipboardNotice({
          kind: 'warn',
          text: 'Blocked: sensitive password-manager clipboard entry is never synced.',
        });
        await refreshData();
        return;
      }
      setClipboardNotice({
        kind: 'warn',
        text: err instanceof Error ? err.message : 'Clipboard sync failed.',
      });
    }
  };

  const handleReadBrowserClipboard = async () => {
    try {
      const text = await navigator.clipboard.readText();
      setClipboardText(text);
      setClipboardNotice({ kind: 'ok', text: 'Loaded text from browser clipboard.' });
    } catch {
      setClipboardNotice({
        kind: 'warn',
        text: 'Browser clipboard read denied — paste directly into the field instead.',
      });
    }
  };

  return (
    <section className="grid gap-4 lg:grid-cols-3">
      <div className="flex flex-col rounded-2xl border border-slate-800/80 bg-slate-900/70 lg:col-span-2">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 px-5 py-4">
          <div className="flex items-center gap-2.5">
            <MessageSquare className="h-4 w-4 text-sky-400" />
            <div>
              <h2 className="text-sm font-semibold text-white">Live Session Chat</h2>
              <p className="text-xs text-slate-400">
                Broadcasts over the reliable <span className="font-mono text-slate-300">chat</span>{' '}
                DataChannel with WhoIs / Approval Gate identities
              </p>
            </div>
          </div>

          {rooms.length > 0 && (
            <select
              aria-label="Chat room"
              value={selectedRoom?.id ?? ''}
              onChange={(e) => setSelectedRoomId(e.target.value)}
              className="rounded-lg border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs text-slate-200 focus:border-sky-500 focus:outline-none"
            >
              {rooms.map((r) => (
                <option key={r.id} value={r.id}>
                  {r.title}
                </option>
              ))}
            </select>
          )}
        </div>

        <div className="min-h-72 flex-1 space-y-3 overflow-y-auto p-5">
          {chatError && (
            <div className="rounded-xl border border-rose-500/30 bg-rose-500/10 px-3 py-2 text-xs text-rose-200">
              {chatError}
            </div>
          )}

          {!selectedRoom ? (
            <div className="rounded-xl border border-dashed border-slate-800 p-6 text-center text-xs text-slate-400">
              Create a room on the Host Dashboard to start live room chat.
            </div>
          ) : messages.length === 0 ? (
            <div className="rounded-xl border border-dashed border-slate-800 p-6 text-center text-xs text-slate-400">
              No messages in{' '}
              <span className="font-semibold text-slate-200">{selectedRoom.title}</span> yet. Send
              the first message below.
            </div>
          ) : (
            messages.map((m) => (
              <div
                key={m.message_id}
                className="rounded-xl border border-slate-800 bg-slate-950/70 p-3"
              >
                <div className="flex items-center justify-between text-xs">
                  <span className="inline-flex items-center gap-1.5 font-semibold text-sky-300">
                    <ShieldCheck className="h-3.5 w-3.5 text-emerald-400" />
                    {m.sender_name}
                  </span>
                  <span className="font-mono text-[11px] text-slate-500">
                    {new Date(m.sent_at).toLocaleTimeString()}
                  </span>
                </div>
                <p className="mt-1 whitespace-pre-wrap text-sm text-slate-200">{m.body}</p>
              </div>
            ))
          )}
        </div>

        <form
          onSubmit={(e) => void handleSend(e)}
          className="flex gap-2 border-t border-slate-800 p-4"
        >
          <input
            type="text"
            disabled={!selectedRoom || sending}
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            placeholder={
              selectedRoom ? `Message ${selectedRoom.title}...` : 'Create a room to chat...'
            }
            className="flex-1 rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2 text-sm text-slate-100 placeholder:text-slate-500 focus:border-sky-500 focus:outline-none disabled:opacity-50"
          />
          <button
            type="submit"
            disabled={!selectedRoom || !draft.trim() || sending}
            className="inline-flex items-center gap-1.5 rounded-xl bg-sky-500 px-4 py-2 text-sm font-semibold text-slate-950 transition hover:bg-sky-400 disabled:opacity-50"
          >
            <Send className="h-4 w-4" />
            Send
          </button>
        </form>
      </div>

      <div className="flex flex-col rounded-2xl border border-slate-800/80 bg-slate-900/70 p-5">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <ClipboardCheck className="h-4 w-4 text-emerald-400" />
            <h3 className="text-sm font-semibold text-white">Safe Clipboard Sync</h3>
          </div>
          <button
            type="button"
            onClick={() => void handleReadBrowserClipboard()}
            className="inline-flex items-center gap-1 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1 text-[11px] text-slate-300 hover:bg-slate-800"
          >
            <ClipboardCopy className="h-3 w-3" />
            Paste Local
          </button>
        </div>

        <p className="mt-1 text-xs text-slate-400">
          SHA-256 loop-guarded sync that automatically skips password-manager secrets.
        </p>

        <div className="mt-3 grid grid-cols-2 gap-2 text-xs">
          <div className="rounded-lg border border-slate-800 bg-slate-950/70 px-3 py-2">
            <p className="text-[10px] uppercase tracking-wider text-slate-500">Loops Prevented</p>
            <p className="mt-0.5 font-mono text-sm font-semibold text-sky-300">
              {clipboardStatus?.suppressed_loops ?? 0}
            </p>
          </div>
          <div className="rounded-lg border border-slate-800 bg-slate-950/70 px-3 py-2">
            <p className="text-[10px] uppercase tracking-wider text-slate-500">Secrets Blocked</p>
            <p className="mt-0.5 font-mono text-sm font-semibold text-amber-300">
              {clipboardStatus?.blocked_sensitive ?? 0}
            </p>
          </div>
        </div>

        <form onSubmit={(e) => void handleClipboardSync(e)} className="mt-3 space-y-2.5">
          <textarea
            rows={3}
            value={clipboardText}
            onChange={(e) => setClipboardText(e.target.value)}
            placeholder="Text to sync across approved peers..."
            className="w-full rounded-xl border border-slate-700 bg-slate-950 p-2.5 text-xs text-slate-100 placeholder:text-slate-500 focus:border-sky-500 focus:outline-none"
          />

          <label className="flex items-center gap-2 text-xs text-slate-300">
            <input
              type="checkbox"
              checked={markSensitive}
              onChange={(e) => setMarkSensitive(e.target.checked)}
              className="rounded border-slate-700 bg-slate-950"
            />
            Simulate sensitive / password-manager hint
          </label>

          <button
            type="submit"
            disabled={!clipboardText.trim()}
            className="w-full rounded-xl bg-emerald-500/90 px-3 py-2 text-xs font-semibold text-slate-950 transition hover:bg-emerald-400 disabled:opacity-50"
          >
            Sync Clipboard to Room
          </button>
        </form>

        {clipboardNotice && (
          <div
            className={`mt-3 flex items-start gap-2 rounded-xl border px-3 py-2 text-xs ${
              clipboardNotice.kind === 'ok'
                ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-200'
                : 'border-amber-500/30 bg-amber-500/10 text-amber-200'
            }`}
          >
            {clipboardNotice.kind === 'ok' ? (
              <CheckCircle2 className="mt-0.5 h-3.5 w-3.5 shrink-0" />
            ) : (
              <ShieldAlert className="mt-0.5 h-3.5 w-3.5 shrink-0" />
            )}
            <span>{clipboardNotice.text}</span>
          </div>
        )}

        <div className="mt-4 flex-1 space-y-2 border-t border-slate-800 pt-3">
          <p className="text-[11px] font-semibold uppercase tracking-wider text-slate-400">
            Recent Synced Entries
          </p>
          {(clipboardStatus?.recent_events ?? []).length === 0 ? (
            <p className="text-xs text-slate-500">No clipboard events synced yet.</p>
          ) : (
            (clipboardStatus?.recent_events ?? []).slice(0, 4).map((ev) => (
              <div
                key={ev.event_id}
                className="rounded-lg border border-slate-800 bg-slate-950/70 p-2.5 text-xs"
              >
                <div className="flex items-center justify-between font-mono text-[10px] text-slate-500">
                  <span>{ev.origin_peer_id}</span>
                  <span>{ev.sha256.slice(0, 10)}…</span>
                </div>
                <p className="mt-1 truncate text-slate-200">
                  {decodeUTF8Base64(ev.content_base64)}
                </p>
              </div>
            ))
          )}
        </div>
      </div>
    </section>
  );
}
