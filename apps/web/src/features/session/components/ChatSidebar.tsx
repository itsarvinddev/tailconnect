import type { TransferRecord } from '@tailassist/protocol';
import { FileText, FileUp, Plus, Send, X } from 'lucide-react';
import type React from 'react';
import type { RefObject } from 'react';
import {
  formatSize,
  formatTime,
  type PendingChatAttachment,
  type UnifiedActivityItem,
} from '../sessionHelpers';
import { TransferItemCard } from './TransferItemCard';

export interface ChatSidebarProps {
  filesOnly: boolean;
  isHost: boolean;
  viewerRoomId: string;
  viewerParticipantId: string;
  viewerToken: string;
  autoClipboardActive: boolean;
  unifiedFeed: UnifiedActivityItem[];
  chatDraft: string;
  pendingAttachments: PendingChatAttachment[];
  chatSending: boolean;
  uploadingName: string | null;
  downloadingTransferIds: ReadonlySet<string>;
  fileInputRef: RefObject<HTMLInputElement | null>;
  chatInputRef: RefObject<HTMLTextAreaElement | null>;
  chatEndRef: RefObject<HTMLDivElement | null>;
  onDragOver: (e: React.DragEvent) => void;
  onDragLeave: (e: React.DragEvent) => void;
  onDrop: (e: React.DragEvent) => void;
  onAddPendingFiles: (files: FileList | File[]) => void;
  onRemovePendingAttachment: (id: string) => void;
  onKeepConvertedPasteAsInlineText: (att: PendingChatAttachment) => void;
  onChatDraftChange: (value: string, target: HTMLTextAreaElement) => void;
  onChatPaste: (e: React.ClipboardEvent<HTMLTextAreaElement>) => void;
  onSendChat: (e?: React.FormEvent) => void;
  onHostDownloadNotice: (fileName: string) => void;
  onDownloadRoomTransfer: (tr: TransferRecord) => void;
  onCancelTransfer: (transferId: string) => void;
  onHostTransferDecision: (transferId: string, accept: boolean) => void;
}

/**
 * Unified Chat & Files inspector panel with chronological message/transfer feed,
 * inline image previews, drag-and-drop, and WhatsApp-style multi-line composer.
 */
export function ChatSidebar({
  isHost,
  viewerRoomId,
  viewerParticipantId,
  viewerToken,
  autoClipboardActive,
  unifiedFeed,
  chatDraft,
  pendingAttachments,
  chatSending,
  uploadingName,
  downloadingTransferIds,
  fileInputRef,
  chatInputRef,
  chatEndRef,
  onDragOver,
  onDragLeave,
  onDrop,
  onAddPendingFiles,
  onRemovePendingAttachment,
  onKeepConvertedPasteAsInlineText,
  onChatDraftChange,
  onChatPaste,
  onSendChat,
  onHostDownloadNotice,
  onDownloadRoomTransfer,
  onCancelTransfer,
  onHostTransferDecision,
}: ChatSidebarProps) {
  return (
    <section
      aria-label="Chat and files panel"
      onDragOver={onDragOver}
      onDragLeave={onDragLeave}
      onDrop={onDrop}
      className="flex min-h-0 flex-1 flex-col overflow-hidden"
    >
      <div className="flex shrink-0 items-center justify-between border-b border-line px-3.5 py-2.5">
        <h3 className="text-xs font-semibold text-ink">Chat &amp; Files</h3>
        {autoClipboardActive ? (
          <span
            title="OS clipboard automatically syncs both ways while remote control is active"
            className="inline-flex items-center gap-1 rounded-full border border-live/30 bg-live-soft px-2 py-0.5 font-mono text-[9.5px] font-medium text-live-text"
          >
            <span className="h-1.5 w-1.5 rounded-full bg-live" />
            Auto-Clipboard
          </span>
        ) : (
          <span className="font-mono text-[10px] text-ink-3">E2EE · SHA-256</span>
        )}
      </div>

      <input
        ref={fileInputRef}
        type="file"
        multiple
        className="hidden"
        onChange={(e) => {
          if (e.target.files && e.target.files.length > 0) {
            onAddPendingFiles(e.target.files);
          }
          e.target.value = '';
          chatInputRef.current?.focus();
        }}
      />

      {/* Unified Chronological Feed: Chat Messages + Shared Files & Inline Media */}
      <div className="min-h-0 flex-1 space-y-2.5 overflow-y-auto px-3.5 py-3">
        {unifiedFeed.length === 0 ? (
          <div className="rounded-lg border border-dashed border-line-strong bg-inset/60 px-4 py-6 text-center text-xs text-ink-3">
            <p className="font-medium text-ink-2">Chat, paste images/text, or drop files here</p>
            <p className="mt-1 text-[11px]">
              Press Ctrl+V / Cmd+V in the box below to send copied text or screenshots.
            </p>
          </div>
        ) : (
          unifiedFeed.map((item) => {
            if (item.kind === 'chat') {
              const m = item.msg;
              const isSelf = isHost
                ? m.sender_id === 'p_host'
                : m.sender_id === viewerParticipantId;
              return (
                <div key={item.id} className="space-y-0.5 text-xs">
                  <div className="flex items-baseline justify-between gap-2">
                    <span className={`font-semibold ${isSelf ? 'text-accent-text' : 'text-ink'}`}>
                      {m.sender_name}
                      {isSelf ? ' (You)' : ''}
                    </span>
                    <span className="font-mono text-[10px] text-ink-3">
                      {formatTime(m.sent_at)}
                    </span>
                  </div>
                  <p className="whitespace-pre-wrap break-words leading-relaxed text-ink-2">
                    {m.body}
                  </p>
                </div>
              );
            }

            return (
              <TransferItemCard
                key={item.id}
                transfer={item.tr}
                isHost={isHost}
                viewerRoomId={viewerRoomId}
                viewerParticipantId={viewerParticipantId}
                viewerToken={viewerToken}
                isDownloading={downloadingTransferIds.has(item.tr.id)}
                onHostDownloadNotice={onHostDownloadNotice}
                onDownloadRoomTransfer={onDownloadRoomTransfer}
                onCancelTransfer={onCancelTransfer}
                onHostTransferDecision={onHostTransferDecision}
              />
            );
          })
        )}
        <div ref={chatEndRef} />
      </div>

      {/* WhatsApp-Style Multi-Line Chat Composer with Built-In Media Attach & Long-Text File Auto-Conversion */}
      <form
        onSubmit={(e) => onSendChat(e)}
        className="shrink-0 space-y-2 border-t border-line bg-rail/95 px-2.5 pt-2 pb-2.5"
      >
        {pendingAttachments.length > 0 && (
          <div className="flex flex-col gap-1.5">
            {pendingAttachments.map((att) => (
              <div
                key={att.id}
                className="flex items-center justify-between gap-2 rounded-xl border border-line-strong bg-surface px-2.5 py-1.5 text-[11px] shadow-xs"
              >
                <div className="flex min-w-0 items-center gap-2">
                  {att.previewUrl ? (
                    <img
                      src={att.previewUrl}
                      alt={att.file.name}
                      className="h-9 w-9 shrink-0 rounded-lg border border-line object-cover"
                    />
                  ) : att.convertedFromPaste ? (
                    <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-accent-border/60 bg-accent-soft text-accent-text">
                      <FileText className="h-4 w-4" />
                    </div>
                  ) : (
                    <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-lg border border-line bg-inset text-accent-text">
                      <FileUp className="h-4 w-4" />
                    </div>
                  )}
                  <div className="min-w-0">
                    <p className="truncate font-mono text-[11px] font-semibold text-ink">
                      {att.file.name}
                    </p>
                    <p className="text-[10px] text-ink-3">
                      {formatSize(att.file.size)}
                      {att.convertedFromPaste && att.lineCount
                        ? ` · ${att.lineCount} lines (auto-converted)`
                        : ''}
                    </p>
                  </div>
                </div>
                <div className="flex shrink-0 items-center gap-1">
                  {att.convertedFromPaste && att.rawText && (
                    <button
                      type="button"
                      onClick={() => onKeepConvertedPasteAsInlineText(att)}
                      className="rounded-md border border-line-strong bg-canvas px-1.5 py-0.5 text-[10px] font-medium text-ink-2 transition hover:bg-surface-hover hover:text-ink"
                    >
                      As text
                    </button>
                  )}
                  <button
                    type="button"
                    aria-label={`Remove ${att.file.name}`}
                    onClick={() => onRemovePendingAttachment(att.id)}
                    className="rounded-full p-1 text-ink-3 transition hover:bg-danger-soft hover:text-danger-text"
                  >
                    <X className="h-3.5 w-3.5" />
                  </button>
                </div>
              </div>
            ))}
          </div>
        )}

        {uploadingName && (
          <p className="truncate px-1 font-mono text-[10.5px] text-accent-text">
            Sending {uploadingName}…
          </p>
        )}

        <div className="flex items-end gap-1.5 rounded-2xl border border-line-strong bg-surface px-2 py-1.5 shadow-xs transition focus-within:border-accent/80 focus-within:ring-2 focus-within:ring-accent/15">
          <button
            type="button"
            disabled={Boolean(uploadingName)}
            onClick={() => fileInputRef.current?.click()}
            aria-label="Attach photos, videos, or files"
            title="Attach photos, videos, or files"
            className="inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-full text-ink-2 transition hover:bg-surface-hover hover:text-ink disabled:opacity-45"
          >
            <Plus className="h-4 w-4" />
          </button>

          <textarea
            ref={chatInputRef}
            rows={1}
            value={chatDraft}
            onChange={(e) => onChatDraftChange(e.target.value, e.target)}
            onPaste={onChatPaste}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey) {
                e.preventDefault();
                onSendChat();
              }
            }}
            placeholder="Type a message…"
            className="max-h-32 min-h-[34px] flex-1 resize-none bg-transparent py-1.5 text-[12.5px] leading-snug text-ink placeholder:text-ink-3 focus:outline-none"
          />

          <button
            type="submit"
            disabled={
              chatSending ||
              Boolean(uploadingName) ||
              (!chatDraft.trim() && pendingAttachments.length === 0)
            }
            aria-label="Send message"
            title="Send (Enter)"
            className="ta-primary-shadow inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-accent text-accent-ink transition hover:scale-[1.03] hover:bg-accent-hover disabled:scale-100 disabled:opacity-40"
          >
            <Send className="h-3.5 w-3.5" />
          </button>
        </div>
      </form>
    </section>
  );
}
