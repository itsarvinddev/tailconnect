import type { ChatMessage, Room } from '@tailassist/protocol';
import type React from 'react';
import {
  type Dispatch,
  type SetStateAction,
  useCallback,
  useEffect,
  useRef,
  useState,
} from 'react';
import { api } from '../../../lib/api';
import { type PendingChatAttachment, shouldConvertLongPaste, upsertChat } from '../sessionHelpers';

export interface UseChatComposerOptions {
  isHost: boolean;
  activeRoomId: string;
  hostRoom: Room | null;
  viewerRoomId: string;
  viewerParticipantId: string;
  viewerToken: string;
  setMessages: Dispatch<SetStateAction<ChatMessage[]>>;
  setNotice: Dispatch<SetStateAction<string | null>>;
  onUploadFiles: (files: File[]) => Promise<void>;
}

/**
 * Manages the multi-line chat composer state (draft text, pending file/image
 * attachments, clipboard image/long-text auto-conversion, textarea auto-resize,
 * and message+attachment submission). Persists draft state across inspector tab switches.
 */
export function useChatComposer({
  isHost,
  activeRoomId,
  hostRoom,
  viewerRoomId,
  viewerParticipantId,
  viewerToken,
  setMessages,
  setNotice,
  onUploadFiles,
}: UseChatComposerOptions) {
  const [chatDraft, setChatDraft] = useState('');
  const [pendingAttachments, setPendingAttachments] = useState<PendingChatAttachment[]>([]);
  const [chatSending, setChatSending] = useState(false);

  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const chatInputRef = useRef<HTMLTextAreaElement | null>(null);
  const chatEndRef = useRef<HTMLDivElement | null>(null);

  // Pending attachments for multi-line chat composer (via Attach button, clipboard paste, or drag-and-drop)
  const pendingAttachmentsRef = useRef<PendingChatAttachment[]>([]);
  pendingAttachmentsRef.current = pendingAttachments;

  useEffect(() => {
    return () => {
      for (const att of pendingAttachmentsRef.current) {
        if (att.previewUrl) URL.revokeObjectURL(att.previewUrl);
      }
    };
  }, []);

  const addPendingFiles = useCallback((files: FileList | File[]) => {
    const arr = Array.from(files);
    if (arr.length === 0) return;
    const stamped: PendingChatAttachment[] = arr.map((rawFile, idx) => {
      let file = rawFile;
      if (!file.name || file.name === 'image.png' || file.name === 'blob') {
        const ext = file.type?.split('/')[1]?.replace(/[^a-z0-9]/gi, '') || 'png';
        const stamp = new Date().toTimeString().slice(0, 8).replace(/:/g, '');
        file = new File([file], `pasted-media-${stamp}-${idx + 1}.${ext}`, {
          type: file.type || 'application/octet-stream',
        });
      }
      const isImage = /^image\/(png|jpe?g|gif|webp|avif)$/i.test(file.type);
      return {
        id: `att_${Date.now()}_${idx}_${Math.random().toString(36).slice(2, 7)}`,
        file,
        previewUrl: isImage ? URL.createObjectURL(file) : undefined,
      };
    });
    setPendingAttachments((prev) => [...prev, ...stamped]);
  }, []);

  const removePendingAttachment = useCallback((id: string) => {
    setPendingAttachments((prev) => {
      const target = prev.find((a) => a.id === id);
      if (target?.previewUrl) URL.revokeObjectURL(target.previewUrl);
      return prev.filter((a) => a.id !== id);
    });
  }, []);

  const handleChatPaste = useCallback(
    (e: React.ClipboardEvent<HTMLTextAreaElement>) => {
      const dt = e.clipboardData;
      if (!dt) return;
      const pastedFiles: File[] = [];
      if (dt.files && dt.files.length > 0) {
        for (const f of Array.from(dt.files)) {
          pastedFiles.push(f);
        }
      } else if (dt.items && dt.items.length > 0) {
        for (const item of Array.from(dt.items)) {
          if (item.kind === 'file') {
            const f = item.getAsFile();
            if (f) pastedFiles.push(f);
          }
        }
      }
      if (pastedFiles.length > 0) {
        e.preventDefault();
        addPendingFiles(pastedFiles);
        return;
      }

      // Auto-convert very long pasted text into a clean .md or .txt attachment (Slack/Discord/WhatsApp style)
      const pastedText = dt.getData('text/plain');
      if (pastedText) {
        const pasteCheck = shouldConvertLongPaste(pastedText);
        if (pasteCheck.convert) {
          e.preventDefault();
          const stamp = new Date().toTimeString().slice(0, 8).replace(/:/g, '');
          const fileName = pasteCheck.isMarkdown
            ? `pasted-note-${stamp}.md`
            : `pasted-text-${stamp}.txt`;
          const mime = pasteCheck.isMarkdown ? 'text/markdown' : 'text/plain';
          const file = new File([pastedText], fileName, { type: mime });
          setPendingAttachments((prev) => [
            ...prev,
            {
              id: `att_txt_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`,
              file,
              convertedFromPaste: true,
              rawText: pastedText,
              lineCount: pasteCheck.lineCount,
            },
          ]);
        }
      }
    },
    [addPendingFiles],
  );

  // Auto-resize multi-line chat textarea cleanly up to 128px (5 lines) without overflowing the window.
  const resizeChatInput = useCallback((el: HTMLTextAreaElement | null) => {
    if (!el) return;
    el.style.height = 'auto';
    el.style.height = `${Math.min(128, Math.max(36, el.scrollHeight))}px`;
  }, []);

  const keepConvertedPasteAsInlineText = useCallback(
    (att: PendingChatAttachment) => {
      if (!att.rawText) return;
      const snippet = att.rawText.slice(0, 3900);
      setChatDraft((prev) => (prev ? `${prev}\n${snippet}` : snippet));
      removePendingAttachment(att.id);
      window.requestAnimationFrame(() => {
        if (chatInputRef.current) {
          resizeChatInput(chatInputRef.current);
          chatInputRef.current.focus();
        }
      });
    },
    [removePendingAttachment, resizeChatInput],
  );

  // Reliable bidirectional Chat + inline pasted/attached media submit
  const handleSendChat = useCallback(
    async (e?: React.FormEvent) => {
      e?.preventDefault();
      const trimmed = chatDraft.trim();
      const attachments = pendingAttachmentsRef.current;
      if ((!trimmed && attachments.length === 0) || !activeRoomId || chatSending) return;
      setChatSending(true);
      try {
        if (trimmed) {
          if (isHost && hostRoom) {
            const sent = await api.sendRoomChat(hostRoom.id, {
              sender_id: 'p_host',
              sender_name: hostRoom.host_name,
              body: trimmed,
            });
            setMessages((prev) => upsertChat(prev, sent));
          } else if (viewerRoomId && viewerParticipantId && viewerToken) {
            const sent = await api.sendRoomChat(
              viewerRoomId,
              { body: trimmed },
              { participantId: viewerParticipantId, token: viewerToken },
            );
            setMessages((prev) => upsertChat(prev, sent));
          }
          setChatDraft('');
          if (chatInputRef.current) {
            chatInputRef.current.style.height = '36px';
          }
        }

        if (attachments.length > 0) {
          const filesToSend = attachments.map((a) => a.file);
          for (const att of attachments) {
            if (att.previewUrl) URL.revokeObjectURL(att.previewUrl);
          }
          setPendingAttachments([]);
          await onUploadFiles(filesToSend);
        }
      } catch (err) {
        setNotice(err instanceof Error ? err.message : 'Unable to send message');
      } finally {
        setChatSending(false);
      }
    },
    [
      chatDraft,
      activeRoomId,
      chatSending,
      isHost,
      hostRoom,
      viewerRoomId,
      viewerParticipantId,
      viewerToken,
      setMessages,
      onUploadFiles,
      setNotice,
    ],
  );

  return {
    chatDraft,
    setChatDraft,
    pendingAttachments,
    chatSending,
    fileInputRef,
    chatInputRef,
    chatEndRef,
    addPendingFiles,
    removePendingAttachment,
    handleChatPaste,
    resizeChatInput,
    keepConvertedPasteAsInlineText,
    handleSendChat,
  };
}
