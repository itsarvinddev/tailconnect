import {
  type Dispatch,
  type RefObject,
  type SetStateAction,
  useCallback,
  useEffect,
  useRef,
  useState,
} from 'react';
import type { I18n } from '../../../lib/i18n';
import {
  isSessionRecordingSupported,
  type RecordingResult,
  SessionRecorder,
  triggerRecordingDownload,
} from '../../../lib/recorder';
import { captureVideoScreenshot } from '../../../lib/screenshot';
import type { MeetPeerStream } from '../../../lib/webrtc';
import { formatSize } from '../sessionHelpers';

export interface UseSessionRecordingOptions {
  isHost: boolean;
  isSomeoneElseSharing: boolean;
  incomingScreenStream: MediaStream | null;
  localSharePreviewStream: MediaStream | null;
  hostRoomTitle?: string;
  meetLocalStream: MediaStream | null;
  meetPeers: MeetPeerStream[];
  remoteVideoRef: RefObject<HTMLVideoElement | null>;
  hostVideoRef: RefObject<HTMLVideoElement | null>;
  setNotice: Dispatch<SetStateAction<string | null>>;
  t: I18n['t'];
}

/**
 * Manages zero-upload local WebM session recording and full-resolution PNG screenshots.
 */
export function useSessionRecording({
  isHost,
  isSomeoneElseSharing,
  incomingScreenStream,
  localSharePreviewStream,
  hostRoomTitle,
  meetLocalStream,
  meetPeers,
  remoteVideoRef,
  hostVideoRef,
  setNotice,
  t,
}: UseSessionRecordingOptions) {
  const recorderRef = useRef<SessionRecorder | null>(null);
  const [isRecording, setIsRecording] = useState(false);
  const [recordingSec, setRecordingSec] = useState(0);

  const finishRecordingDownload = useCallback(
    (result: RecordingResult | null) => {
      setIsRecording(false);
      setRecordingSec(0);
      if (!result || result.sizeBytes === 0) return;
      triggerRecordingDownload(result);
      setNotice(
        t('record.saved', {
          filename: result.filename,
          size: formatSize(result.sizeBytes),
        }),
      );
    },
    [t, setNotice],
  );

  const handleToggleRecording = useCallback(async () => {
    if (isRecording && recorderRef.current) {
      const result = await recorderRef.current.stop();
      recorderRef.current = null;
      finishRecordingDownload(result);
      return;
    }

    if (!isSessionRecordingSupported()) {
      setNotice(t('record.unsupported'));
      return;
    }

    const screenStream = isSomeoneElseSharing ? incomingScreenStream : localSharePreviewStream;
    if (!screenStream || screenStream.getVideoTracks().length === 0) {
      setNotice(t('record.noVideo'));
      return;
    }

    const recorder = new SessionRecorder();
    recorderRef.current = recorder;
    try {
      recorder.start({
        videoStream: screenStream,
        extraAudioStreams: [meetLocalStream, ...meetPeers.map((p) => p.stream)],
        roomTitle: isHost ? hostRoomTitle : 'remote-session',
        onTick: setRecordingSec,
        onAutoStop: (res) => {
          recorderRef.current = null;
          finishRecordingDownload(res);
        },
      });
      setIsRecording(true);
      setNotice(null);
    } catch (err) {
      recorderRef.current = null;
      setNotice(err instanceof Error ? err.message : t('record.unsupported'));
    }
  }, [
    isRecording,
    isHost,
    isSomeoneElseSharing,
    incomingScreenStream,
    localSharePreviewStream,
    hostRoomTitle,
    meetLocalStream,
    meetPeers,
    finishRecordingDownload,
    setNotice,
    t,
  ]);

  useEffect(() => {
    return () => {
      if (recorderRef.current?.isRecording()) {
        void recorderRef.current.stop();
        recorderRef.current = null;
      }
    };
  }, []);

  const handleTakeScreenshot = useCallback(async () => {
    const videoEl = isSomeoneElseSharing ? remoteVideoRef.current : hostVideoRef.current;
    try {
      const res = await captureVideoScreenshot(videoEl, isHost ? hostRoomTitle : 'remote-session');
      setNotice(
        t(res.copiedToClipboard ? 'shot.savedCopied' : 'shot.saved', {
          width: String(res.width),
          height: String(res.height),
        }),
      );
    } catch {
      setNotice(t('shot.noVideo'));
    }
  }, [isHost, isSomeoneElseSharing, hostRoomTitle, remoteVideoRef, hostVideoRef, setNotice, t]);

  return {
    isRecording,
    recordingSec,
    handleToggleRecording,
    handleTakeScreenshot,
  };
}
