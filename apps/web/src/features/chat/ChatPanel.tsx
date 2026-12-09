import type { ChatMessage } from '@tailassist/protocol';
import { MessageSquare, Send } from 'lucide-react';
import { useState } from 'react';

const INITIAL_MESSAGES: ChatMessage[] = [
  {
    message_id: 'msg_welcome',
    room_id: 'local',
    sender_id: 'p_host',
    sender_name: 'TailAssist Host',
    body: 'Session chat ready. Identities are backed by Tailscale WhoIs or Host Approval Gate.',
    sent_at: new Date().toISOString(),
  },
];

export function ChatPanel() {
  const [messages, setMessages] = useState<ChatMessage[]>(INITIAL_MESSAGES);
  const [draft, setDraft] = useState('');

  const handleSend = (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = draft.trim();
    if (!trimmed) return;
    setMessages((prev) => [
      ...prev,
      {
        message_id: `msg_${Date.now()}`,
        room_id: 'local',
        sender_id: 'p_host',
        sender_name: 'You (Host)',
        body: trimmed,
        sent_at: new Date().toISOString(),
      },
    ]);
    setDraft('');
  };

  return (
    <section className="flex flex-col rounded-2xl border border-slate-800/80 bg-slate-900/70">
      <div className="flex items-center gap-2.5 border-b border-slate-800 px-5 py-4">
        <MessageSquare className="h-4 w-4 text-sky-400" />
        <div>
          <h2 className="text-sm font-semibold text-white">Session Chat</h2>
          <p className="text-xs text-slate-400">
            Wired to the reliable <span className="font-mono text-slate-300">chat</span> DataChannel
            in Milestone 3
          </p>
        </div>
      </div>

      <div className="min-h-64 space-y-3 p-5">
        {messages.map((m) => (
          <div
            key={m.message_id}
            className="rounded-xl border border-slate-800 bg-slate-950/70 p-3"
          >
            <div className="flex items-center justify-between text-xs">
              <span className="font-semibold text-sky-300">{m.sender_name}</span>
              <span className="font-mono text-[11px] text-slate-500">
                {new Date(m.sent_at).toLocaleTimeString()}
              </span>
            </div>
            <p className="mt-1 text-sm text-slate-200">{m.body}</p>
          </div>
        ))}
      </div>

      <form onSubmit={handleSend} className="flex gap-2 border-t border-slate-800 p-4">
        <input
          type="text"
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
          placeholder="Write a local preview message..."
          className="flex-1 rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2 text-sm text-slate-100 placeholder:text-slate-500 focus:border-sky-500 focus:outline-none"
        />
        <button
          type="submit"
          className="inline-flex items-center gap-1.5 rounded-xl bg-sky-500 px-4 py-2 text-sm font-semibold text-slate-950 transition hover:bg-sky-400"
        >
          <Send className="h-4 w-4" />
          Send
        </button>
      </form>
    </section>
  );
}
