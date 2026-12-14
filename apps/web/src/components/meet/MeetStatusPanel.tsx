import type { AudioModelPackStatus, MeetStatusResponse } from '@tailassist/protocol';
import {
  Activity,
  ChevronDown,
  Download,
  Headphones,
  Mic,
  MicOff,
  PhoneOff,
  SlidersHorizontal,
  Users,
  Video,
  VideoOff,
} from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { api, type RoomAuthParams } from '../../lib/api';
import {
  applyAudioSinkId,
  enumerateMediaDevices,
  loadPreferredDevices,
  type MediaDeviceSnapshot,
  savePreferredDevice,
} from '../../lib/audio/devices';
import { MicLoopbackTester } from '../../lib/audio/micTester';
import {
  IncomingAudioDenoiser,
  isNoiseSuppressionSupported,
  type NoiseSuppressionMode,
} from '../../lib/audio/noiseSuppression';
import { useSpeakingIndicator } from '../../lib/audio/speakingMonitor';
import { t } from '../../lib/i18n';
import { participantInitials, resolveParticipantLabel } from '../../lib/meet';
import type { MeetLocalState, MeetPeerStream } from '../../lib/webrtc';
import { Button } from '../ui/Button';

export interface MeetStatusPanelProps {
  roomId: string;
  auth?: RoomAuthParams;
  selfLabel: string;
  localMeet: MeetLocalState;
  remotePeers: MeetPeerStream[];
  onToggleMic: () => void;
  onToggleCam: () => void;
  onLeaveMeet: () => void;
  /** Current AI noise-suppression mode; omit to hide the control. */
  noiseMode?: NoiseSuppressionMode;
  onNoiseModeChange?: (mode: NoiseSuppressionMode) => void;
  /** False when AudioWorklet/WASM suppression is unavailable in this context. */
  noiseSupported?: boolean;
  /** Discord-style local denoising of incoming remote peer voice streams. */
  cleanIncoming?: boolean;
  onToggleCleanIncoming?: () => void;
  /** Host may install the optional DeepFilterNet3 Ultra model pack on demand. */
  isHost?: boolean;
  /** Hardware device callbacks for live mid-call switching. */
  onMicDeviceChange?: (deviceId: string) => void;
  onCamDeviceChange?: (deviceId: string) => void;
  speakerDeviceId?: string;
  onSpeakerDeviceChange?: (deviceId: string) => void;
  /** Push-to-Talk (Spacebar hold) controls. */
  pttEnabled?: boolean;
  pttActive?: boolean;
  onTogglePtt?: () => void;
  onPttPressChange?: (pressed: boolean) => void;
}

/**
 * Keeps remote Meet audio streams playing cleanly even when the Meet side
 * drawer is collapsed so voice calls never cut out while working on the screen.
 */
export function MeetAudioRenderer({
  peers,
  cleanIncoming = false,
  speakerDeviceId = '',
}: {
  peers: MeetPeerStream[];
  cleanIncoming?: boolean;
  speakerDeviceId?: string;
}) {
  return (
    <div className="sr-only" aria-hidden="true">
      {peers
        .filter((p) => p.hasAudio)
        .map((peer) => (
          <HiddenPeerAudio
            key={peer.peerId}
            stream={peer.stream}
            cleanIncoming={cleanIncoming}
            speakerDeviceId={speakerDeviceId}
          />
        ))}
    </div>
  );
}

function HiddenPeerAudio({
  stream,
  cleanIncoming,
  speakerDeviceId,
}: {
  stream: MediaStream;
  cleanIncoming: boolean;
  speakerDeviceId: string;
}) {
  const playbackRef = useRef<HTMLAudioElement | null>(null);
  const sinkRef = useRef<HTMLAudioElement | null>(null);

  useEffect(() => {
    void applyAudioSinkId(playbackRef.current, speakerDeviceId);
  }, [speakerDeviceId]);

  useEffect(() => {
    const el = playbackRef.current;
    if (!el) return;

    if (!cleanIncoming || !isNoiseSuppressionSupported()) {
      el.srcObject = stream;
      void applyAudioSinkId(el, speakerDeviceId);
      void el.play().catch(() => {});
      return;
    }

    // Chromium requires a muted <audio> sink bound to a remote WebRTC stream
    // so packets pump into AudioContext.createMediaStreamSource().
    const sink = sinkRef.current;
    if (sink) {
      sink.srcObject = stream;
      void sink.play().catch(() => {});
    }

    let cancelled = false;
    const denoiser = new IncomingAudioDenoiser();

    void denoiser.attach(stream).then((cleanedStream) => {
      if (cancelled) {
        void denoiser.dispose();
        return;
      }
      el.srcObject = cleanedStream;
      void applyAudioSinkId(el, speakerDeviceId);
      void el.play().catch(() => {});
    });

    return () => {
      cancelled = true;
      void denoiser.dispose();
      if (sink) {
        sink.srcObject = null;
      }
    };
  }, [stream, cleanIncoming, speakerDeviceId]);

  return (
    <>
      {cleanIncoming && <audio ref={sinkRef} autoPlay playsInline muted />}
      {/* biome-ignore lint/a11y/useMediaCaption: live peer-to-peer voice stream */}
      <audio ref={playbackRef} autoPlay playsInline />
    </>
  );
}

function ParticipantTile({
  label,
  stream,
  hasVideo,
  hasAudio,
  isSelf = false,
}: {
  label: string;
  stream: MediaStream | null;
  hasVideo: boolean;
  hasAudio: boolean;
  isSelf?: boolean;
}) {
  const videoRef = useRef<HTMLVideoElement | null>(null);
  const speaking = useSpeakingIndicator(stream, hasAudio);

  useEffect(() => {
    const el = videoRef.current;
    if (!el) return;
    el.srcObject = hasVideo ? stream : null;
    if (hasVideo && stream) {
      void el.play().catch(() => {});
    }
  }, [stream, hasVideo]);

  return (
    <div
      className={`relative flex aspect-video items-center justify-center overflow-hidden rounded-media bg-inset ${
        speaking ? 'ring-2 ring-accent' : ''
      }`}
    >
      {hasVideo ? (
        <video
          ref={videoRef}
          autoPlay
          playsInline
          muted
          className={`h-full w-full object-cover ${isSelf ? '-scale-x-100' : ''}`}
        />
      ) : (
        <div
          className={`flex h-10 w-10 items-center justify-center rounded-full text-sm font-semibold ${
            speaking
              ? 'bg-accent-soft text-accent-text ring-1 ring-accent'
              : 'bg-surface-active text-ink'
          }`}
        >
          {participantInitials(label)}
        </div>
      )}

      <div className="ta-chip-glass absolute bottom-3 left-3 flex max-w-[calc(100%-1.5rem)] items-center gap-2 rounded-full px-3 py-2 text-sm">
        {hasAudio ? (
          <Mic size={16} className="shrink-0" />
        ) : (
          <MicOff size={16} className="shrink-0" />
        )}
        <span className="truncate font-medium" title={label}>
          {label}
          {isSelf ? ` (${t('call.you')})` : ''}
        </span>
      </div>
    </div>
  );
}

/**
 * Interactive Host & Viewer Meet Voice/Video Panel backed by the embedded
 * zero-transcode Pion HostMiniSFU (up to 6 participants).
 */
export function MeetStatusPanel({
  roomId,
  auth,
  selfLabel,
  localMeet,
  remotePeers,
  onToggleMic,
  onToggleCam,
  onLeaveMeet,
  noiseMode,
  onNoiseModeChange,
  noiseSupported = true,
  cleanIncoming = false,
  onToggleCleanIncoming,
  isHost = false,
  onMicDeviceChange,
  onCamDeviceChange,
  speakerDeviceId: controlledSpeakerId,
  onSpeakerDeviceChange,
  pttEnabled = false,
  pttActive = false,
  onTogglePtt,
  onPttPressChange,
}: MeetStatusPanelProps) {
  const [status, setStatus] = useState<MeetStatusResponse | null>(null);
  const [df3Status, setDf3Status] = useState<AudioModelPackStatus | null>(null);
  const [df3Busy, setDf3Busy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // Hardware device pickers + live AI-filtered mic self-test harness
  const [devicesOpen, setDevicesOpen] = useState(false);
  const [devices, setDevices] = useState<MediaDeviceSnapshot>({
    mics: [],
    cams: [],
    speakers: [],
    sinkIdSupported: false,
  });
  const [micDeviceId, setMicDeviceId] = useState<string>(() => loadPreferredDevices().micDeviceId);
  const [camDeviceId, setCamDeviceId] = useState<string>(() => loadPreferredDevices().camDeviceId);
  const [localSpeakerId, setLocalSpeakerId] = useState<string>(
    () => loadPreferredDevices().speakerDeviceId,
  );
  const activeSpeakerId = controlledSpeakerId ?? localSpeakerId;

  const testerRef = useRef<MicLoopbackTester | null>(null);
  const [testingMic, setTestingMic] = useState(false);
  const [hearSelf, setHearSelf] = useState(true);
  const [micLevel, setMicLevel] = useState(0);

  const refreshDevices = useCallback(async () => {
    setDevices(await enumerateMediaDevices());
  }, []);

  useEffect(() => {
    void refreshDevices();
    const md = navigator.mediaDevices;
    if (!md?.addEventListener) return;
    const onChange = () => void refreshDevices();
    md.addEventListener('devicechange', onChange);
    return () => md.removeEventListener('devicechange', onChange);
  }, [refreshDevices]);

  // Re-enumerate once permissions unlock hardware labels.
  useEffect(() => {
    if (localMeet.micOn || localMeet.camOn || testingMic) {
      void refreshDevices();
    }
  }, [localMeet.micOn, localMeet.camOn, testingMic, refreshDevices]);

  const stopMicTest = useCallback(async () => {
    const tester = testerRef.current;
    testerRef.current = null;
    setTestingMic(false);
    setMicLevel(0);
    if (tester) {
      await tester.dispose().catch(() => {});
    }
  }, []);

  // Automatically stop self-test if live Meet mic turns on to avoid contention/echo.
  useEffect(() => {
    if (localMeet.micOn && testerRef.current) {
      void stopMicTest();
    }
  }, [localMeet.micOn, stopMicTest]);

  // Cleanup test harness on unmount.
  useEffect(() => {
    return () => {
      void testerRef.current?.dispose().catch(() => {});
      testerRef.current = null;
    };
  }, []);

  // Sync live noise-suppression mode changes into active mic test harness.
  useEffect(() => {
    if (!testingMic || !testerRef.current || !noiseMode) return;
    void testerRef.current.setMode(noiseMode);
  }, [testingMic, noiseMode]);

  const handleToggleMicTest = async () => {
    if (testingMic) {
      await stopMicTest();
      return;
    }
    setError(null);
    const tester = new MicLoopbackTester();
    testerRef.current = tester;
    try {
      await tester.start({
        mode: noiseMode ?? 'rnnoise',
        deviceId: micDeviceId || undefined,
        speakerDeviceId: activeSpeakerId || undefined,
        monitorAudio: hearSelf,
        onLevel: setMicLevel,
        onOverload: () => {
          onNoiseModeChange?.('rnnoise');
        },
      });
      setTestingMic(true);
    } catch (err) {
      await tester.dispose().catch(() => {});
      testerRef.current = null;
      setError(err instanceof Error ? err.message : t('call.testError'));
    }
  };

  const handleSelectMic = (nextId: string) => {
    setMicDeviceId(nextId);
    savePreferredDevice('mic', nextId);
    onMicDeviceChange?.(nextId);
    if (testingMic) {
      void stopMicTest().then(() => {
        const tester = new MicLoopbackTester();
        testerRef.current = tester;
        return tester
          .start({
            mode: noiseMode ?? 'rnnoise',
            deviceId: nextId || undefined,
            speakerDeviceId: activeSpeakerId || undefined,
            monitorAudio: hearSelf,
            onLevel: setMicLevel,
          })
          .then(() => setTestingMic(true))
          .catch(() => {
            testerRef.current = null;
          });
      });
    }
  };

  const handleSelectCam = (nextId: string) => {
    setCamDeviceId(nextId);
    savePreferredDevice('cam', nextId);
    onCamDeviceChange?.(nextId);
  };

  const handleSelectSpeaker = (nextId: string) => {
    setLocalSpeakerId(nextId);
    savePreferredDevice('speaker', nextId);
    onSpeakerDeviceChange?.(nextId);
    if (testerRef.current) {
      void testerRef.current.setSpeakerDevice(nextId);
    }
  };

  const authParticipantId = auth?.participantId ?? '';
  const authToken = auth?.token ?? '';

  const refresh = useCallback(async () => {
    if (!roomId) return;
    try {
      const reqAuth =
        authParticipantId && authToken
          ? { participantId: authParticipantId, token: authToken }
          : undefined;
      setStatus(await api.getMeetStatus(roomId, reqAuth));
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : t('call.meetError'));
    }
  }, [roomId, authParticipantId, authToken]);

  const refreshDf3 = useCallback(async () => {
    try {
      setDf3Status(await api.getDeepFilterNet3Status());
    } catch {
      // Older hosts without audio model pack routes stay gracefully on RNNoise/GTCRN.
    }
  }, []);

  useEffect(() => {
    void refresh();
    void refreshDf3();
    const timer = window.setInterval(() => void refresh(), 3000);
    return () => window.clearInterval(timer);
  }, [refresh, refreshDf3]);

  useEffect(() => {
    if (!df3Busy && !df3Status?.installing) return;
    const poll = window.setInterval(() => void refreshDf3(), 600);
    return () => window.clearInterval(poll);
  }, [df3Busy, df3Status?.installing, refreshDf3]);

  const handleInstallUltra = async () => {
    if (df3Busy || !isHost) return;
    setDf3Busy(true);
    setError(null);
    try {
      const next = await api.installDeepFilterNet3();
      setDf3Status(next);
      if (next.installed) {
        onNoiseModeChange?.('ultra');
      } else if (next.error) {
        setError(next.error);
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : t('call.installError'));
    } finally {
      setDf3Busy(false);
    }
  };

  const inCall = localMeet.joined || localMeet.micOn || localMeet.camOn;
  const df3Pct =
    df3Status && df3Status.total_bytes > 0
      ? Math.min(100, Math.round((df3Status.downloaded_bytes / df3Status.total_bytes) * 100))
      : 0;

  return (
    <div className="space-y-3.5">
      {/* Voice / Video Call Controls */}
      <div className="flex flex-wrap items-center gap-1.5">
        <Button
          onClick={onToggleMic}
          aria-pressed={localMeet.micOn}
          title={t(localMeet.micOn ? 'call.mute' : 'call.unmute')}
          className={`flex-1 ${localMeet.micOn ? 'bg-accent-soft! text-accent-text!' : ''}`}
        >
          {localMeet.micOn ? <Mic className="size-4" /> : <MicOff className="size-4" />}
          {t('meet.mic')}
        </Button>

        <Button
          onClick={onToggleCam}
          aria-pressed={localMeet.camOn}
          title={t(localMeet.camOn ? 'call.camOff' : 'call.camOn')}
          className={`flex-1 ${localMeet.camOn ? 'bg-accent-soft! text-accent-text!' : ''}`}
        >
          {localMeet.camOn ? <Video className="size-4" /> : <VideoOff className="size-4" />}
          {t('meet.cam')}
        </Button>

        {inCall && (
          <Button
            aria-label={t('call.leaveMedia')}
            title={t('call.leaveMedia')}
            onClick={onLeaveMeet}
            iconOnly
            variant="ghost"
          >
            <PhoneOff className="size-4" />
          </Button>
        )}
      </div>

      {pttEnabled && onPttPressChange && (
        <Button
          onPointerDown={() => onPttPressChange(true)}
          onPointerUp={() => onPttPressChange(false)}
          onPointerLeave={() => onPttPressChange(false)}
          onPointerCancel={() => onPttPressChange(false)}
          block
          variant={pttActive || localMeet.micOn ? 'primary' : 'quiet'}
        >
          <Mic className="size-4" />
          {pttActive || localMeet.micOn ? t('meet.pttLive') : t('meet.pttHold')}
        </Button>
      )}

      {onNoiseModeChange && noiseMode && (
        <div className="space-y-2">
          <label className="flex flex-wrap items-center justify-between gap-2 text-[13px] text-ink-3">
            <span>{t('meet.noiseSuppression')}</span>
            <select
              value={noiseMode}
              disabled={!noiseSupported}
              onChange={(event) => {
                const chosen = event.target.value as NoiseSuppressionMode;
                if (chosen === 'ultra' && !df3Status?.installed) {
                  if (isHost) {
                    void handleInstallUltra();
                  }
                  return;
                }
                onNoiseModeChange(chosen);
              }}
              className="min-h-10 rounded-full bg-inset px-3 py-1 text-[13px] text-ink  disabled:opacity-50"
            >
              <option value="off">{t('meet.noise.off')}</option>
              <option value="rnnoise">{t('meet.noise.rnnoise')}</option>
              <option value="rnnoise_gate">{t('meet.noise.rnnoise_gate')}</option>
              <option value="gtcrn">{t('meet.noise.gtcrn')}</option>
              <option value="ultra" disabled={!isHost && !df3Status?.installed}>
                {t('meet.noise.ultra')}
                {!df3Status?.installed ? (isHost ? ' (+22 MB)' : ` (${t('call.host')})`) : ''}
              </option>
            </select>
          </label>

          {isHost && df3Status && !df3Status.installed && (
            <div className="space-y-1.5 border-t border-line pt-2 text-[13px]">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-ink-3">DeepFilterNet3 Ultra · SHA-256</span>
                <Button
                  disabled={df3Busy || df3Status.installing}
                  onClick={() => void handleInstallUltra()}
                  variant="quiet"
                >
                  <Download className="size-4 text-accent-text" />
                  {df3Busy || df3Status.installing ? `${df3Pct}%` : t('meet.noise.ultraInstall')}
                </Button>
              </div>
              {(df3Busy || df3Status.installing) && (
                <div className="h-1 w-full overflow-hidden rounded-full bg-surface-active">
                  <div className="h-full bg-accent " style={{ width: `${Math.max(4, df3Pct)}%` }} />
                </div>
              )}
            </div>
          )}
        </div>
      )}

      {onNoiseModeChange && noiseMode && noiseMode !== 'off' && (
        <p className="text-[13px] text-ink-3">
          {noiseSupported ? t('meet.noise.hint') : t('meet.noise.unsupported')}
        </p>
      )}

      {onToggleCleanIncoming && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-line pt-2.5 text-[13px]">
          <span className="text-ink-2">{t('meet.cleanIncoming')}</span>
          <Button
            role="switch"
            aria-checked={cleanIncoming}
            aria-label={t('meet.cleanIncoming')}
            disabled={!noiseSupported}
            onClick={onToggleCleanIncoming}
            variant={cleanIncoming ? 'primary' : 'quiet'}
          >
            {t(cleanIncoming ? 'common.on' : 'common.off')}
          </Button>
        </div>
      )}

      {onTogglePtt && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-line pt-2.5 text-[13px]">
          <span className="text-ink-2">{t('meet.ptt')}</span>
          <Button
            role="switch"
            aria-checked={pttEnabled}
            aria-label={t('meet.ptt')}
            onClick={onTogglePtt}
            variant={pttEnabled ? 'primary' : 'quiet'}
          >
            {t(pttEnabled ? 'common.on' : 'common.off')}
          </Button>
        </div>
      )}

      {/* Collapsible Audio & Video Hardware Devices + Live AI Voice Test */}
      <div className="border-t border-line pt-2.5">
        <Button
          onClick={() => {
            setDevicesOpen((v) => !v);
            void refreshDevices();
          }}
          aria-expanded={devicesOpen}
          block
          variant="ghost"
          className="justify-between!"
        >
          <span className="inline-flex items-center gap-1.5">
            <SlidersHorizontal className="size-4 text-ink-3" />
            {t('meet.devices')}
          </span>
          <ChevronDown
            className={`size-4 text-ink-3 transition-transform ${devicesOpen ? 'rotate-180' : ''}`}
          />
        </Button>

        {devicesOpen && (
          <div className="mt-2.5 space-y-2.5 text-[13px]">
            <label className="block space-y-1">
              <span className="text-ink-3">{t('meet.mic')}</span>
              <select
                value={micDeviceId}
                onChange={(e) => handleSelectMic(e.target.value)}
                className="w-full min-h-10 rounded-full bg-inset px-3 py-1 text-[13px] text-ink "
              >
                <option value="">{t('meet.deviceDefault')}</option>
                {devices.mics.map((d) => (
                  <option key={d.deviceId} value={d.deviceId}>
                    {d.label}
                  </option>
                ))}
              </select>
            </label>

            <label className="block space-y-1">
              <span className="text-ink-3">{t('meet.cam')}</span>
              <select
                value={camDeviceId}
                onChange={(e) => handleSelectCam(e.target.value)}
                className="w-full min-h-10 rounded-full bg-inset px-3 py-1 text-[13px] text-ink "
              >
                <option value="">{t('meet.deviceDefault')}</option>
                {devices.cams.map((d) => (
                  <option key={d.deviceId} value={d.deviceId}>
                    {d.label}
                  </option>
                ))}
              </select>
            </label>

            {devices.sinkIdSupported && (
              <label className="block space-y-1">
                <span className="text-ink-3">{t('meet.speaker')}</span>
                <select
                  value={activeSpeakerId}
                  onChange={(e) => handleSelectSpeaker(e.target.value)}
                  className="w-full min-h-10 rounded-full bg-inset px-3 py-1 text-[13px] text-ink "
                >
                  <option value="">{t('meet.deviceDefault')}</option>
                  {devices.speakers.map((d) => (
                    <option key={d.deviceId} value={d.deviceId}>
                      {d.label}
                    </option>
                  ))}
                </select>
              </label>
            )}

            {/* Self-test mic with live AI noise-suppression loopback + RMS level bar */}
            {!localMeet.micOn && (
              <div className="space-y-1.5 border-t border-line pt-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <Button
                    onClick={() => void handleToggleMicTest()}
                    variant={testingMic ? 'primary' : 'quiet'}
                  >
                    <Headphones className="size-4" />
                    {testingMic ? t('meet.stopTest') : t('meet.testMic')}
                  </Button>

                  <label className="inline-flex min-h-11 cursor-pointer items-center gap-1.5 text-[13px] text-ink-3">
                    <input
                      type="checkbox"
                      checked={hearSelf}
                      onChange={(e) => {
                        const checked = e.target.checked;
                        setHearSelf(checked);
                        if (testerRef.current) {
                          void testerRef.current.setMonitorAudio(checked);
                        }
                      }}
                      className="size-4 accent-accent"
                    />
                    {t('meet.hearSelf')}
                  </label>
                </div>

                {testingMic && (
                  <div
                    title={t('call.micLevel')}
                    className="h-1.5 w-full overflow-hidden rounded-full bg-surface-active"
                  >
                    <div
                      className="h-full bg-live "
                      style={{ width: `${Math.max(3, Math.round(micLevel * 100))}%` }}
                    />
                  </div>
                )}
              </div>
            )}
          </div>
        )}
      </div>

      {localMeet.error && (
        <p
          data-selectable
          className="rounded-media bg-warn-soft px-3 py-2 text-[13px] text-warn-text"
        >
          {localMeet.error}
        </p>
      )}

      {/* Participant Grid */}
      <div className="grid grid-cols-1 gap-2">
        {inCall && (
          <ParticipantTile
            label={selfLabel}
            stream={localMeet.localStream}
            hasVideo={localMeet.camOn}
            hasAudio={localMeet.micOn}
            isSelf
          />
        )}

        {remotePeers.map((peer) => (
          <ParticipantTile
            key={peer.peerId}
            label={resolveParticipantLabel(peer.peerId, status?.participants)}
            stream={peer.stream}
            hasVideo={peer.hasVideo}
            hasAudio={peer.hasAudio}
          />
        ))}

        {!inCall && remotePeers.length === 0 && (
          <div className="px-3 py-6 text-center">
            <Users className="mx-auto h-4.5 w-4.5 text-ink-3" />
            <p className="mt-2 text-sm font-medium text-ink">{t('stage.meetEmptyTitle')}</p>
            <p className="mt-1 text-[13px] text-ink-3">{t('stage.meetEmptyHint')}</p>
          </div>
        )}
      </div>

      {/* Hairline Mini-SFU Telemetry */}
      <div className="divide-y divide-line border-t border-line text-[13px]">
        <div className="flex flex-wrap items-center justify-between py-1.5">
          <span className="text-ink-3">{t('call.people')} · Mini-SFU</span>
          <span className="tabular-nums text-ink">
            {status?.peer_count ?? 0} / {status?.max_peers ?? 6}
          </span>
        </div>
        <div className="flex flex-wrap items-center justify-between py-1.5">
          <span className="text-ink-3">{t('call.tracks')}</span>
          <span className="tabular-nums text-ink">{status?.active_track_count ?? 0}</span>
        </div>
        <div className="flex flex-wrap items-center justify-between py-1.5">
          <span className="text-ink-3">{t('call.packets')}</span>
          <span className="tabular-nums text-ink">
            {(status?.forwarded_packets ?? 0).toLocaleString()}
          </span>
        </div>
      </div>

      {error && (
        <p data-selectable className="flex items-center gap-1.5 text-[13px] text-warn-text">
          <Activity className="size-4" />
          {error}
        </p>
      )}
    </div>
  );
}
