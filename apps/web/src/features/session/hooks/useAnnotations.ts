import type { AnnotationEvent, RemoteCursorEvent } from '@tailassist/protocol';
import { type RefObject, useCallback, useEffect, useRef, useState } from 'react';
import type { LiveRemoteCursor } from '../../../components/session/AnnotationCanvas';
import { ANNOTATION_PALETTE, AnnotationStore, type AnnotationTool } from '../../../lib/annotations';
import { api } from '../../../lib/api';
import type { TailAssistWebRTC } from '../../../lib/webrtc';

export interface UseAnnotationsOptions {
  isHost: boolean;
  activeRoomId: string;
  myActorId: string;
  viewerParticipantId: string;
  viewerDisplayName?: string;
  hostMeetRef: RefObject<TailAssistWebRTC | null>;
  rtcRef: RefObject<TailAssistWebRTC | null>;
  isPeerSharingLocalRef: RefObject<boolean>;
}

/**
 * Manages collaborative screen annotations, laser pointer, dual remote cursors,
 * native local overlay forwarding, and imperative canvas redraw notifications.
 */
export function useAnnotations({
  isHost,
  activeRoomId,
  myActorId,
  viewerParticipantId,
  viewerDisplayName,
  hostMeetRef,
  rtcRef,
  isPeerSharingLocalRef,
}: UseAnnotationsOptions) {
  const annotationStoreRef = useRef<AnnotationStore>(new AnnotationStore());
  const remoteCursorsRef = useRef<Map<string, LiveRemoteCursor>>(new Map());
  const canvasRedrawRef = useRef<(() => void) | null>(null);
  const dualCursorTimerRef = useRef<number | null>(null);

  const [annotationRevision, setAnnotationRevision] = useState(0);
  const [annotationTool, setAnnotationTool] = useState<AnnotationTool>('off');
  const [annotationColorIdx, setAnnotationColorIdx] = useState(0);
  const [dualCursorActive, setDualCursorActive] = useState(false);

  const annotationColor = ANNOTATION_PALETTE[annotationColorIdx % ANNOTATION_PALETTE.length];

  useEffect(() => {
    return () => {
      if (dualCursorTimerRef.current !== null) {
        window.clearTimeout(dualCursorTimerRef.current);
        dualCursorTimerRef.current = null;
      }
    };
  }, []);

  // Reset annotations & cursors when switching rooms.
  useEffect(() => {
    if (!activeRoomId) return;
    annotationStoreRef.current.applyEvent({ kind: 'clear' });
    remoteCursorsRef.current.clear();
    setAnnotationRevision((r) => r + 1);
    setAnnotationTool('off');
    setDualCursorActive(false);
  }, [activeRoomId]);

  const applyIncomingAnnotation = useCallback(
    (ev: AnnotationEvent) => {
      annotationStoreRef.current.applyEvent(ev);
      setAnnotationRevision((r) => r + 1);
      if (!isHost && isPeerSharingLocalRef.current) {
        void api.sendLocalOverlayAnnotation(ev).catch(() => {});
      }
    },
    [isHost, isPeerSharingLocalRef],
  );

  const handleEmitAnnotation = useCallback(
    (ev: AnnotationEvent) => {
      if (ev.kind === 'stroke_start' || ev.kind === 'undo' || ev.kind === 'clear') {
        setAnnotationRevision((r) => r + 1);
      }
      if (!isHost && isPeerSharingLocalRef.current) {
        void api
          .sendLocalOverlayAnnotation({
            ...ev,
            actor_id: myActorId || 'member',
            actor_name: viewerDisplayName || 'Member',
            color: ev.color || annotationColor,
          })
          .catch(() => {});
      }
      const target = isHost ? hostMeetRef.current : rtcRef.current;
      target?.sendAnnotation(ev);
    },
    [
      isHost,
      myActorId,
      viewerDisplayName,
      annotationColor,
      hostMeetRef,
      rtcRef,
      isPeerSharingLocalRef,
    ],
  );

  const handleIncomingRemoteCursor = useCallback(
    (ev: RemoteCursorEvent) => {
      if (!ev.actor_id) return;
      if (ev.visible === false || !ev.dual_mode) {
        remoteCursorsRef.current.delete(ev.actor_id);
      } else {
        remoteCursorsRef.current.set(ev.actor_id, {
          ...ev,
          receivedAtMs: Date.now(),
        });
      }
      // Redraw canvas imperatively without re-rendering the full SessionWorkspace tree.
      canvasRedrawRef.current?.();

      if (ev.actor_id === myActorId) {
        if (ev.visible !== false && ev.dual_mode) {
          setDualCursorActive((prev) => (prev ? prev : true));
          if (dualCursorTimerRef.current !== null) {
            window.clearTimeout(dualCursorTimerRef.current);
          }
          dualCursorTimerRef.current = window.setTimeout(() => {
            setDualCursorActive(false);
            dualCursorTimerRef.current = null;
          }, 1500);
        } else {
          if (dualCursorTimerRef.current !== null) {
            window.clearTimeout(dualCursorTimerRef.current);
            dualCursorTimerRef.current = null;
          }
          setDualCursorActive((prev) => (prev ? false : prev));
        }
      }
    },
    [myActorId],
  );

  const handleUndoAnnotation = useCallback(() => {
    const actorId = isHost ? 'p_host' : viewerParticipantId || 'viewer';
    const ev: AnnotationEvent = { kind: 'undo', actor_id: actorId };
    annotationStoreRef.current.applyEvent(ev);
    setAnnotationRevision((r) => r + 1);
    handleEmitAnnotation({ kind: 'undo' });
  }, [isHost, viewerParticipantId, handleEmitAnnotation]);

  const handleClearAnnotations = useCallback(() => {
    const ev: AnnotationEvent = { kind: 'clear' };
    annotationStoreRef.current.applyEvent(ev);
    setAnnotationRevision((r) => r + 1);
    handleEmitAnnotation(ev);
  }, [handleEmitAnnotation]);

  const cycleAnnotationColor = useCallback(() => {
    setAnnotationColorIdx((i) => (i + 1) % ANNOTATION_PALETTE.length);
  }, []);

  return {
    annotationStoreRef,
    remoteCursorsRef,
    canvasRedrawRef,
    annotationRevision,
    annotationTool,
    setAnnotationTool,
    annotationColor,
    dualCursorActive,
    applyIncomingAnnotation,
    handleEmitAnnotation,
    handleIncomingRemoteCursor,
    handleUndoAnnotation,
    handleClearAnnotations,
    cycleAnnotationColor,
  };
}
