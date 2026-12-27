import type { InputEvent, WindowProbeResponse } from '@tailconnect/protocol';
import type React from 'react';
import { type RefObject, useCallback, useEffect, useRef, useState } from 'react';
import { api } from '../../../lib/api';
import { normalizePointerInViewport } from '../../../lib/hid';
import {
  createDragTracker,
  decideWindowDrop,
  PROBE_TIMEOUT_MS,
  recordProbe,
  takeMoveSlot,
  takeProbeSlot,
  type WindowDropChoice,
} from '../../../lib/windowDrop';

export interface UseWindowDropOptions {
  enabled: boolean;
  roomId: string;
  participantId: string;
  token: string;
  fitMode: 'fit' | 'native';
  stageRef: RefObject<HTMLDivElement | null>;
  remoteVideoRef: RefObject<HTMLVideoElement | null>;
  sendHID: (ev: InputEvent) => boolean;
}

export interface WindowDropBadge {
  left: number;
  top: number;
  kind: 'app' | 'desktop';
  label: string;
}

export function useWindowDrop({
  enabled,
  roomId,
  participantId,
  token,
  fitMode,
  stageRef,
  remoteVideoRef,
  sendHID,
}: UseWindowDropOptions) {
  const trackerRef = useRef(createDragTracker());
  const pointRef = useRef<{ x: number; y: number } | null>(null);
  const posRef = useRef({ left: 0, top: 0 });
  const abortRef = useRef<AbortController | null>(null);
  const [badge, setBadge] = useState<WindowDropBadge | null>(null);

  const reset = useCallback(() => {
    abortRef.current?.abort();
    abortRef.current = null;
    trackerRef.current = createDragTracker();
    pointRef.current = null;
    setBadge(null);
  }, []);

  useEffect(() => {
    if (!enabled) reset();
  }, [enabled, reset]);
  useEffect(() => reset, [reset]);

  const hostPoint = useCallback(
    (clientX: number, clientY: number) => {
      const el = remoteVideoRef.current ?? stageRef.current;
      if (!el) return null;
      const vid = remoteVideoRef.current;
      return normalizePointerInViewport(
        clientX,
        clientY,
        el.getBoundingClientRect(),
        fitMode === 'fit' ? (vid?.videoWidth ?? 0) : 0,
        fitMode === 'fit' ? (vid?.videoHeight ?? 0) : 0,
      );
    },
    [remoteVideoRef, stageRef, fitMode],
  );

  const runProbe = useCallback(
    async (point: { x: number; y: number }, timeoutMs?: number) => {
      const tracker = trackerRef.current;
      const controller = new AbortController();
      abortRef.current?.abort();
      abortRef.current = controller;
      const timer =
        timeoutMs === undefined
          ? undefined
          : window.setTimeout(() => controller.abort(), timeoutMs);
      let result: WindowProbeResponse | null = null;
      try {
        result = await api.probeRoomWindow(
          roomId,
          { participantId, token },
          { x: point.x, y: point.y, display_id: 'display-0' },
          controller.signal,
        );
      } catch {
        result = null;
      } finally {
        if (timer !== undefined) window.clearTimeout(timer);
      }
      if (abortRef.current === controller) abortRef.current = null;
      if (controller.signal.aborted && timeoutMs === undefined) {
        tracker.probing = false;
        return;
      }
      recordProbe(tracker, result, performance.now());
    },
    [roomId, participantId, token],
  );

  const onDragOver = useCallback(
    (e: React.DragEvent) => {
      if (!enabled || !e.dataTransfer.types.includes('Files')) return;
      const point = hostPoint(e.clientX, e.clientY);
      if (!point) return;
      pointRef.current = point;
      const tracker = trackerRef.current;
      const now = performance.now();
      if (takeMoveSlot(tracker, now)) {
        sendHID({ kind: 'mouse_move', display_id: 'display-0', x: point.x, y: point.y });
        const surface = e.currentTarget.getBoundingClientRect();
        const pos = { left: e.clientX - surface.left, top: e.clientY - surface.top };
        posRef.current = pos;
        setBadge((prev) => (prev ? { ...prev, ...pos } : prev));
      }
      if (takeProbeSlot(tracker, now, e.clientX, e.clientY)) {
        void runProbe(point).then(() => {
          if (trackerRef.current !== tracker || tracker.probing) return;
          const result = tracker.result;
          setBadge(
            result && result.kind !== 'none'
              ? { ...posRef.current, kind: result.kind, label: result.label }
              : null,
          );
        });
      }
    },
    [enabled, hostPoint, sendHID, runProbe],
  );

  const resolveDrop = useCallback(
    async (clientX: number, clientY: number): Promise<WindowDropChoice> => {
      const point = hostPoint(clientX, clientY) ?? pointRef.current ?? { x: 0, y: 0 };
      const tracker = trackerRef.current;
      let decision = enabled ? decideWindowDrop(tracker, performance.now(), true) : 'default';
      if (decision === 'reprobe') {
        await runProbe(point, PROBE_TIMEOUT_MS);
        decision = decideWindowDrop(tracker, performance.now(), false);
      }
      const label = tracker.result?.label ?? '';
      reset();
      return {
        decision: decision === 'reprobe' ? 'default' : decision,
        x: point.x,
        y: point.y,
        label,
      };
    },
    [enabled, hostPoint, runProbe, reset],
  );

  return { badge, onDragOver, resolveDrop, reset };
}
