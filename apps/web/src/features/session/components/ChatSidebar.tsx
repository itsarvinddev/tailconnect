import type { TransferRecord } from '@tailassist/protocol';
import { FileText, FileUp, Plus, Send, X } from 'lucide-react';
import type React from 'react';
import type { RefObject } from 'react';
import { Button } from '../../../components/ui/Button';
import { t } from '../../../lib/i18n';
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
  filesOnly,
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
      aria-label={t(filesOnly ? 'call.files' : 'call.activity')}
      onDragOver={onDragOver}
      onDragLeave={onDragLeave}
      onDrop={onDrop}
      className="flex min-h-0 flex-1 flex-col overflow-hidden"
    >
      {autoClipboardActive && (
        <p className="mx-5 mb-2 text-[13px] text-live-text">{t('call.sync')}</p>
      )}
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
      <div className="min-h-0 flex-1 space-y-5 overflow-y-auto px-5 py-3">
        {unifiedFeed.length === 0 ? (
          <p className="px-4 py-10 text-center text-sm text-ink-2">
            {t(filesOnly ? 'call.emptyFiles' : 'call.emptyChat')}
          </p>
        ) : (
          unifiedFeed.map((item) => {
            if (item.kind === 'chat') {
              const m = item.msg;
              const isSelf = isHost
                ? m.sender_id === 'p_host'
                : m.sender_id === viewerParticipantId;
              return (
                <div data-selectable key={item.id} className="space-y-0.5 text-sm">
                  <div className="flex items-baseline justify-between gap-2">
                    <span className={`font-semibold ${isSelf ? 'text-accent-text' : 'text-ink'}`}>
                      {m.sender_name}
                      {isSelf ? ` (${t('call.you')})` : ''}
                    </span>
                    <span className="tabular-nums text-[13px] text-ink-3">
                      {formatTime(m.sent_at)}
                    </span>
                  </div>
                  <p className="whitespace-pre-wrap [overflow-wrap:anywhere] leading-relaxed text-ink-2">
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
        className="max-h-[48%] shrink-0 space-y-2 overflow-y-auto px-4 pt-2 pb-4"
      >
        {pendingAttachments.length > 0 && (
          <div className="flex flex-col gap-1.5">
            {pendingAttachments.map((att) => (
              <div
                key={att.id}
                className="flex items-center justify-between gap-2 rounded-media bg-inset p-2 text-[13px]"
              >
                <div className="flex min-w-0 items-center gap-2">
                  {att.previewUrl ? (
                    <img
                      src={att.previewUrl}
                      alt={att.file.name}
                      className="h-9 w-9 shrink-0 rounded-media border border-line object-cover"
                    />
                  ) : att.convertedFromPaste ? (
                    <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-media border border-accent-border/60 bg-accent-soft text-accent-text">
                      <FileText className="h-4 w-4" />
                    </div>
                  ) : (
                    <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-media border border-line bg-inset text-accent-text">
                      <FileUp className="h-4 w-4" />
                    </div>
                  )}
                  <div className="min-w-0">
                    <p
                      data-selectable
                      title={att.file.name}
                      className="truncate tabular-nums text-[13px] font-semibold text-ink"
                    >
                      {att.file.name}
                    </p>
                    <p className="text-[13px] text-ink-3">
                      {formatSize(att.file.size)}
                      {att.convertedFromPaste && att.lineCount
                        ? ` · ${t('call.lines', { count: att.lineCount })}`
                        : ''}
                    </p>
                  </div>
                </div>
                <div className="flex shrink-0 items-center gap-1">
                  {att.convertedFromPaste && att.rawText && (
                    <Button onClick={() => onKeepConvertedPasteAsInlineText(att)} size="sm">
                      {t('call.asText')}
                    </Button>
                  )}
                  <Button
                    aria-label={`${t('call.remove')} ${att.file.name}`}
                    onClick={() => onRemovePendingAttachment(att.id)}
                    variant="ghost"
                    iconOnly
                    size="sm"
                  >
                    <X className="size-4" />
                  </Button>
                </div>
              </div>
            ))}
          </div>
        )}

        {uploadingName && (
          <p className="truncate px-1 tabular-nums text-[13px] text-accent-text">
            {t('call.sending', { name: uploadingName })}
          </p>
        )}

        <div className="flex items-end gap-1 rounded-card bg-inset p-1.5 focus-within:ring-2 focus-within:ring-accent">
          <Button
            disabled={Boolean(uploadingName)}
            onClick={() => fileInputRef.current?.click()}
            aria-label={t('call.attach')}
            title={t('call.attach')}
            variant="ghost"
            iconOnly
          >
            <Plus className="h-4 w-4" />
          </Button>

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
            aria-label={t('call.message')}
            placeholder={t('call.message')}
            className="max-h-32 min-h-10 min-w-0 flex-1 resize-none bg-transparent py-2 text-sm leading-snug text-ink placeholder:text-ink-3 focus:outline-none"
          />

          <Button
            type="submit"
            disabled={
              chatSending ||
              Boolean(uploadingName) ||
              (!chatDraft.trim() && pendingAttachments.length === 0)
            }
            aria-label={t('call.send')}
            title={t('call.send')}
            variant="primary"
            iconOnly
          >
            <Send className="size-4" />
          </Button>
        </div>
      </form>
    </section>
  );
}
