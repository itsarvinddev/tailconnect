import {
  ArrowLeft,
  Check,
  Clipboard,
  Copy,
  Download,
  FileUp,
  Globe,
  Link2,
  MessageSquare,
  Mic,
  MicOff,
  MonitorOff,
  MonitorUp,
  Send,
  Sparkles,
  UserCheck,
  UserX,
  Video,
  VideoOff,
  X,
} from 'lucide-react';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { TailAssistLogo } from '../../components/BrandLogo';
import { ThemeSwitcher } from '../../components/ThemeSwitcher';
import {
  type B2BChatMessage,
  type B2BClipboardItem,
  type B2BFileProgress,
  type B2BLaserPoint,
  type B2BRoomInfo,
  type B2BSignalEnvelope,
  type B2PTelemetry,
  BrowserP2PSession,
  buildB2BWebSocketURL,
  createB2BRoom,
  decodeP2PCode,
  encodeP2PCode,
  joinB2BRoom,
  resolveB2BICEServers,
  resolveSignalBaseURL,
} from '../../lib/browserP2P';

export type BrowserP2PInitialConfig =
  | { role: 'host'; hostName?: string; signalBaseURL?: string }
  | {
      role: 'guest';
      roomId: string;
      token: string;
      signalBaseURL?: string;
      initialPin?: string;
    }
  | {
      role: 'guest_code';
      offerCode: string;
    };

interface BrowserP2PWorkspaceProps {
  config: BrowserP2PInitialConfig;
  onExit: () => void;
}

interface PendingKnock {
  peerId: string;
  displayName: string;
}

type DrawerTab = 'chat' | 'files' | 'clipboard' | null;

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
}

export function BrowserP2PWorkspace({ config, onExit }: BrowserP2PWorkspaceProps) {
  const isHost = config.role === 'host';
  const [selfName, setSelfName] = useState(
    config.role === 'host' ? config.hostName || 'Browser Host' : '',
  );
  const [pinInput, setPinInput] = useState(
    config.role === 'guest' ? (config.initialPin ?? '') : '',
  );
  const [signalingMode, setSignalingMode] = useState<'relay' | 'code'>(
    config.role === 'guest_code' ? 'code' : 'relay',
  );

  const signalBase = useMemo(
    () =>
      resolveSignalBaseURL(
        config.role === 'host' || config.role === 'guest' ? config.signalBaseURL : undefined,
      ),
    [config],
  );

  // Relay signaling room state
  const [roomInfo, setRoomInfo] = useState<B2BRoomInfo | null>(null);
  const [knocks, setKnocks] = useState<PendingKnock[]>([]);
  const [activePeerName, setActivePeerName] = useState<string>('');
  const [guestStage, setGuestStage] = useState<'join' | 'waiting' | 'connected'>(
    isHost || config.role === 'guest_code' ? 'connected' : 'join',
  );
  const [statusError, setStatusError] = useState<string | null>(null);

  // Zero-server SDP exchange code state
  const [localCode, setLocalCode] = useState('');
  const [remoteCodeInput, setRemoteCodeInput] = useState(
    config.role === 'guest_code' ? config.offerCode : '',
  );
  const [codeBusy, setCodeBusy] = useState(false);

  // Live P2P media & DataChannel state
  const [telemetry, setTelemetry] = useState<B2PTelemetry>({
    connectionState: 'idle',
    iceState: 'new',
    rttMs: null,
    fps: null,
    resolution: null,
    relayed: false,
    openChannels: [],
  });
  const [screenSharing, setScreenSharing] = useState(false);
  const [micOn, setMicOn] = useState(false);
  const [camOn, setCamOn] = useState(false);
  const [laserOn, setLaserOn] = useState(false);
  const [remoteLaser, setRemoteLaser] = useState<B2BLaserPoint | null>(null);
  const [hasRemoteStream, setHasRemoteStream] = useState(false);

  // Drawer state
  const [drawer, setDrawer] = useState<DrawerTab>('chat');
  const [messages, setMessages] = useState<B2BChatMessage[]>([]);
  const [chatDraft, setChatDraft] = useState('');
  const [files, setFiles] = useState<B2BFileProgress[]>([]);
  const [clipItems, setClipItems] = useState<B2BClipboardItem[]>([]);
  const [clipDraft, setClipDraft] = useState('');
  const [copiedKey, setCopiedKey] = useState<string | null>(null);

  const sessionRef = useRef<BrowserP2PSession | null>(null);
  const iceServersRef = useRef<RTCIceServer[] | undefined>(undefined);
  const wsRef = useRef<WebSocket | null>(null);
  const activeGuestPeerIdRef = useRef<string | null>(null);
  const earlyRemoteIceRef = useRef<RTCIceCandidateInit[]>([]);
  const screenStreamRef = useRef<MediaStream | null>(null);
  const meetStreamRef = useRef<MediaStream | null>(null);
  const videoRef = useRef<HTMLVideoElement | null>(null);
  const localPreviewRef = useRef<HTMLVideoElement | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);

  const createPeerSession = useCallback(
    (
      name: string,
      onSignalOut?: (sig: { type: 'offer' | 'answer' | 'ice'; payload: unknown }) => void,
      options?: { attachExistingMedia?: boolean },
    ) => {
      sessionRef.current?.close();
      const s = new BrowserP2PSession(
        name || 'Peer',
        {
          onRemoteStream: (stream) => {
            setHasRemoteStream(stream.getTracks().length > 0);
            const el = videoRef.current;
            if (el) {
              el.srcObject = stream;
              void el.play().catch(() => {});
            }
          },
          onChatMessage: (msg) => {
            setMessages((prev) => [...prev, msg]);
          },
          onFileProgress: (prog) => {
            setFiles((prev) => {
              const idx = prev.findIndex((f) => f.id === prog.id);
              if (idx === -1) return [prog, ...prev];
              const next = [...prev];
              next[idx] = prog;
              return next;
            });
          },
          onClipboard: (item) => {
            setClipItems((prev) => [item, ...prev.slice(0, 19)]);
          },
          onLaser: (pt) => {
            setRemoteLaser(pt);
          },
          onTelemetry: (t) => setTelemetry(t),
          onSignalOut,
        },
        iceServersRef.current,
      );
      sessionRef.current = s;
      if (options?.attachExistingMedia) {
        if (screenStreamRef.current) {
          void s.setScreenStream(screenStreamRef.current);
        }
        if (meetStreamRef.current) {
          void s.setMeetStream(meetStreamRef.current);
        }
      }
      return s;
    },
    [],
  );

  // Fade out remote laser dot cleanly after 1.5s of stillness.
  useEffect(() => {
    if (!remoteLaser) return;
    const timer = window.setTimeout(() => setRemoteLaser(null), 1500);
    return () => window.clearTimeout(timer);
  }, [remoteLaser]);

  // Preload operator STUN/TURN ICE servers from signaling origin when available.
  useEffect(() => {
    void resolveB2BICEServers(signalBase).then((servers) => {
      iceServersRef.current = servers;
    });
  }, [signalBase]);

  // Teardown all streams, sockets, and PeerConnections on unmount.
  useEffect(() => {
    return () => {
      wsRef.current?.close();
      sessionRef.current?.close();
      for (const t of screenStreamRef.current?.getTracks() ?? []) t.stop();
      for (const t of meetStreamRef.current?.getTracks() ?? []) t.stop();
    };
  }, []);

  // Host auto-initialization: try /api/b2b/rooms relay first, fall back cleanly to Zero-Server Code mode.
  useEffect(() => {
    if (!isHost) return;
    let cancelled = false;
    const initHost = async () => {
      try {
        const created = await createB2BRoom(signalBase, selfName || 'Browser Host');
        if (cancelled) return;
        setRoomInfo(created);
        const wsURL = buildB2BWebSocketURL(signalBase, created.room_id, {
          role: 'host',
          token: created.host_token,
        });
        const ws = new WebSocket(wsURL);
        wsRef.current = ws;

        ws.onmessage = async (ev) => {
          if (typeof ev.data !== 'string') return;
          const msg = JSON.parse(ev.data) as B2BSignalEnvelope;
          if (msg.type === 'b2b_knock' && msg.from) {
            const peerId = msg.from;
            const displayName = msg.display_name || 'Browser Guest';
            setKnocks((prev) =>
              prev.some((k) => k.peerId === peerId) ? prev : [...prev, { peerId, displayName }],
            );
          } else if (msg.type === 'b2b_sdp_offer' && msg.from) {
            const payload = msg.payload as { sdp?: string } | undefined;
            if (!payload?.sdp) return;
            activeGuestPeerIdRef.current = msg.from;
            const bufferedOutIce: unknown[] = [];
            let answerSent = false;
            const sendIce = (cand: unknown) => {
              if (ws.readyState === WebSocket.OPEN && activeGuestPeerIdRef.current) {
                ws.send(
                  JSON.stringify({
                    type: 'b2b_ice_candidate',
                    to: activeGuestPeerIdRef.current,
                    payload: cand,
                  }),
                );
              }
            };
            const sess = createPeerSession(selfName || 'Browser Host', (sig) => {
              if (sig.type !== 'ice') return;
              if (!answerSent) {
                bufferedOutIce.push(sig.payload);
              } else {
                sendIce(sig.payload);
              }
            });
            const answerSdp = await sess.acceptRemoteOffer(payload.sdp, {
              screenStream: screenStreamRef.current,
              meetStream: meetStreamRef.current,
            });
            for (const early of earlyRemoteIceRef.current.splice(0)) {
              await sess.addIceCandidate(early);
            }
            ws.send(
              JSON.stringify({
                type: 'b2b_sdp_answer',
                to: msg.from,
                payload: { sdp: answerSdp },
              }),
            );
            answerSent = true;
            for (const cand of bufferedOutIce.splice(0)) {
              sendIce(cand);
            }
          } else if (msg.type === 'b2b_ice_candidate' && msg.payload) {
            if (sessionRef.current) {
              await sessionRef.current.addIceCandidate(msg.payload as RTCIceCandidateInit);
            } else {
              earlyRemoteIceRef.current.push(msg.payload as RTCIceCandidateInit);
            }
          } else if (msg.type === 'b2b_peer_left' && msg.from === activeGuestPeerIdRef.current) {
            setActivePeerName('');
            setHasRemoteStream(false);
          }
        };
      } catch {
        if (!cancelled) {
          // No signaling relay available on static hosting -> switch smoothly to Zero-Server Code mode.
          setSignalingMode('code');
        }
      }
    };
    void initHost();
    return () => {
      cancelled = true;
    };
  }, [isHost, signalBase, selfName, createPeerSession]);

  // Auto-generate Answer Code when opened via a pasted Zero-Server Offer Code.
  useEffect(() => {
    if (config.role !== 'guest_code') return;
    const run = async () => {
      const decoded = decodeP2PCode(config.offerCode);
      if (decoded?.role !== 'offer') {
        setStatusError('Invalid TA-P2P-OFFER code.');
        return;
      }
      setCodeBusy(true);
      try {
        setActivePeerName(decoded.name || 'Remote Browser');
        const sess = createPeerSession(selfName || 'Browser Guest');
        const answerSdp = await sess.acceptRemoteOffer(decoded.sdp, {
          waitForIceComplete: true,
          screenStream: screenStreamRef.current,
          meetStream: meetStreamRef.current,
        });
        setLocalCode(encodeP2PCode('answer', answerSdp, selfName || 'Browser Guest'));
      } catch (err) {
        setStatusError(err instanceof Error ? err.message : 'Failed to create P2P answer');
      } finally {
        setCodeBusy(false);
      }
    };
    void run();
  }, [config, createPeerSession, selfName]);

  const handleCopy = async (key: string, value: string) => {
    try {
      await navigator.clipboard.writeText(value);
      setCopiedKey(key);
      window.setTimeout(() => setCopiedKey((c) => (c === key ? null : c)), 1600);
    } catch {}
  };

  const handleApproveKnock = (knock: PendingKnock) => {
    setKnocks((prev) => prev.filter((k) => k.peerId !== knock.peerId));
    setActivePeerName(knock.displayName);
    activeGuestPeerIdRef.current = knock.peerId;
    wsRef.current?.send(JSON.stringify({ type: 'b2b_approved', to: knock.peerId }));
  };

  const handleRejectKnock = (knock: PendingKnock) => {
    setKnocks((prev) => prev.filter((k) => k.peerId !== knock.peerId));
    wsRef.current?.send(JSON.stringify({ type: 'b2b_rejected', to: knock.peerId }));
  };

  const handleGuestRelayJoin = async (e: React.FormEvent) => {
    e.preventDefault();
    if (config.role !== 'guest') return;
    setStatusError(null);
    const cleanPin = pinInput.replace(/\D/g, '');
    if (cleanPin.length !== 6) {
      setStatusError('Enter the 6-digit session PIN.');
      return;
    }
    try {
      const displayName = selfName.trim() || 'Browser Guest';
      const joined = await joinB2BRoom(
        signalBase,
        config.roomId,
        config.token,
        cleanPin,
        displayName,
      );
      setActivePeerName(joined.host_name);
      setGuestStage('waiting');

      const wsURL = buildB2BWebSocketURL(signalBase, config.roomId, {
        role: 'guest',
        token: config.token,
        peerId: joined.peer_id,
      });
      const ws = new WebSocket(wsURL);
      wsRef.current = ws;

      ws.onmessage = async (ev) => {
        if (typeof ev.data !== 'string') return;
        const msg = JSON.parse(ev.data) as B2BSignalEnvelope;
        if (msg.type === 'b2b_approved') {
          setGuestStage('connected');
          const bufferedOutIce: unknown[] = [];
          let offerSent = false;
          const sendIce = (cand: unknown) => {
            if (ws.readyState === WebSocket.OPEN) {
              ws.send(JSON.stringify({ type: 'b2b_ice_candidate', payload: cand }));
            }
          };
          const sess = createPeerSession(displayName, (sig) => {
            if (sig.type !== 'ice') return;
            if (!offerSent) {
              bufferedOutIce.push(sig.payload);
            } else {
              sendIce(sig.payload);
            }
          });
          const offerSdp = await sess.createOffer({ addRecvTransceivers: true });
          ws.send(JSON.stringify({ type: 'b2b_sdp_offer', payload: { sdp: offerSdp } }));
          offerSent = true;
          for (const cand of bufferedOutIce.splice(0)) {
            sendIce(cand);
          }
        } else if (msg.type === 'b2b_rejected') {
          setStatusError('Host declined your join request.');
          setGuestStage('join');
        } else if (msg.type === 'b2b_sdp_answer') {
          const payload = msg.payload as { sdp?: string } | undefined;
          if (payload?.sdp) {
            await sessionRef.current?.acceptRemoteAnswer(payload.sdp);
          }
        } else if (msg.type === 'b2b_ice_candidate' && msg.payload) {
          await sessionRef.current?.addIceCandidate(msg.payload as RTCIceCandidateInit);
        } else if (msg.type === 'b2b_room_closed') {
          setStatusError('Host ended the Browser P2P session.');
        }
      };
    } catch (err) {
      setStatusError(err instanceof Error ? err.message : 'Unable to join Browser P2P session');
    }
  };

  // Zero-Server Direct Code Exchange handlers
  const handleGenerateOfferCode = async () => {
    setCodeBusy(true);
    setStatusError(null);
    try {
      const sess = createPeerSession(selfName || 'Browser Host', undefined, {
        attachExistingMedia: true,
      });
      const offerSdp = await sess.createOffer({
        waitForIceComplete: true,
        addRecvTransceivers: true,
      });
      setLocalCode(encodeP2PCode('offer', offerSdp, selfName || 'Browser Host'));
    } catch (err) {
      setStatusError(err instanceof Error ? err.message : 'Unable to generate offer code');
    } finally {
      setCodeBusy(false);
    }
  };

  const handleApplyRemoteCode = async () => {
    setStatusError(null);
    const decoded = decodeP2PCode(remoteCodeInput);
    if (!decoded) {
      setStatusError('Paste a valid TA-P2P-OFFER or TA-P2P-ANSWER code.');
      return;
    }
    setCodeBusy(true);
    try {
      setActivePeerName(decoded.name || 'Remote Browser');
      if (decoded.role === 'answer') {
        if (!sessionRef.current) {
          setStatusError('Generate an Offer Code first before applying an Answer Code.');
          return;
        }
        await sessionRef.current.acceptRemoteAnswer(decoded.sdp);
        setRemoteCodeInput('');
      } else {
        const sess = createPeerSession(selfName || 'Browser Guest');
        const answerSdp = await sess.acceptRemoteOffer(decoded.sdp, {
          waitForIceComplete: true,
          screenStream: screenStreamRef.current,
          meetStream: meetStreamRef.current,
        });
        setLocalCode(encodeP2PCode('answer', answerSdp, selfName || 'Browser Guest'));
      }
    } catch (err) {
      setStatusError(err instanceof Error ? err.message : 'Failed to apply P2P code');
    } finally {
      setCodeBusy(false);
    }
  };

  const handleToggleScreenShare = async () => {
    setStatusError(null);
    if (screenSharing) {
      for (const t of screenStreamRef.current?.getTracks() ?? []) t.stop();
      screenStreamRef.current = null;
      setScreenSharing(false);
      if (localPreviewRef.current) localPreviewRef.current.srcObject = null;
      await sessionRef.current?.setScreenStream(null);
      return;
    }
    if (!navigator.mediaDevices?.getDisplayMedia) {
      setStatusError('Screen sharing requires a secure HTTPS or localhost browser context.');
      return;
    }
    try {
      const stream = await navigator.mediaDevices.getDisplayMedia({
        video: { frameRate: { ideal: 30, max: 60 } },
        audio: true,
      });
      screenStreamRef.current = stream;
      setScreenSharing(true);
      if (localPreviewRef.current) {
        localPreviewRef.current.srcObject = stream;
        void localPreviewRef.current.play().catch(() => {});
      }
      const vTrack = stream.getVideoTracks()[0];
      if (vTrack) {
        vTrack.onended = () => {
          screenStreamRef.current = null;
          setScreenSharing(false);
          void sessionRef.current?.setScreenStream(null);
        };
      }
      await sessionRef.current?.setScreenStream(stream);
    } catch (err) {
      if (!(err instanceof DOMException && err.name === 'NotAllowedError')) {
        setStatusError(err instanceof Error ? err.message : 'Screen share failed');
      }
    }
  };

  const handleToggleMeetMedia = async (nextMic: boolean, nextCam: boolean) => {
    setStatusError(null);
    for (const t of meetStreamRef.current?.getTracks() ?? []) t.stop();
    meetStreamRef.current = null;
    if (!nextMic && !nextCam) {
      setMicOn(false);
      setCamOn(false);
      await sessionRef.current?.setMeetStream(null);
      return;
    }
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: nextMic, video: nextCam });
      meetStreamRef.current = stream;
      setMicOn(nextMic);
      setCamOn(nextCam);
      await sessionRef.current?.setMeetStream(stream);
    } catch (err) {
      setStatusError(err instanceof Error ? err.message : 'Microphone/camera access denied');
    }
  };

  const handleSendChat = (e: React.FormEvent) => {
    e.preventDefault();
    const sent = sessionRef.current?.sendChat(chatDraft);
    if (sent) {
      setMessages((prev) => [...prev, sent]);
      setChatDraft('');
    }
  };

  const handleSendFile = async (file: File | null) => {
    if (!file || !sessionRef.current) return;
    setStatusError(null);
    try {
      await sessionRef.current.sendFile(file);
    } catch (err) {
      setStatusError(err instanceof Error ? err.message : 'File transfer failed');
    }
  };

  const handleSendClipboard = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!clipDraft.trim() || !sessionRef.current) return;
    const ok = await sessionRef.current.sendClipboard(clipDraft.trim());
    if (ok) {
      setClipItems((prev) => [
        {
          text: clipDraft.trim(),
          sha256: '',
          senderName: `${selfName || 'You'} (You)`,
          sentAt: new Date().toISOString(),
        },
        ...prev.slice(0, 19),
      ]);
      setClipDraft('');
    }
  };

  const inviteURL = useMemo(() => {
    if (!roomInfo || typeof window === 'undefined') return '';
    const u = new URL(window.location.href);
    u.search = '';
    u.searchParams.set('b2b', roomInfo.room_id);
    u.searchParams.set('token', roomInfo.guest_token);
    if (signalBase && signalBase !== window.location.origin) {
      u.searchParams.set('signal', signalBase);
    }
    return u.toString();
  }, [roomInfo, signalBase]);

  const isConnected = telemetry.connectionState === 'connected';

  // Guest pre-join / waiting-for-approval screen
  if (config.role === 'guest' && guestStage !== 'connected') {
    return (
      <div className="flex min-h-screen flex-col bg-canvas text-ink">
        <header className="flex h-12 items-center justify-between border-b border-line bg-rail px-4">
          <div className="flex items-center gap-2.5">
            <TailAssistLogo size={22} />
            <span className="text-[13px] font-semibold tracking-tight">TailAssist</span>
            <span className="rounded border border-line bg-surface px-2 py-0.5 font-mono text-[10.5px] text-ink-2">
              Browser P2P
            </span>
          </div>
          <div className="flex items-center gap-2">
            <ThemeSwitcher />
            <button
              type="button"
              onClick={onExit}
              className="inline-flex h-7 items-center gap-1 rounded-md border border-line-strong bg-surface px-2.5 text-xs text-ink-2 transition hover:bg-surface-hover hover:text-ink"
            >
              <ArrowLeft className="h-3.5 w-3.5" />
              Back
            </button>
          </div>
        </header>

        <main className="flex flex-1 items-center justify-center p-6">
          <div className="w-full max-w-md rounded-xl border border-line bg-surface p-6">
            <div className="flex items-center gap-2 text-xs font-medium text-accent-text">
              <Globe className="h-4 w-4" />
              Direct Browser-to-Browser Session
            </div>
            <h1 className="mt-2 text-lg font-semibold tracking-tight text-ink">
              {guestStage === 'waiting' ? 'Waiting for host approval…' : 'Join Browser P2P Session'}
            </h1>
            <p className="mt-1 text-xs text-ink-2">
              {guestStage === 'waiting'
                ? `Knocked on ${activePeerName || 'Browser Host'}. Your browser will connect directly peer-to-peer once approved.`
                : 'Enter your name and the 6-digit PIN shared by the host. All media and files stay end-to-end encrypted P2P.'}
            </p>

            {statusError && (
              <div className="mt-4 rounded-md border border-danger/30 bg-danger-soft px-3 py-2 text-xs text-danger-text">
                {statusError}
              </div>
            )}

            {guestStage === 'join' ? (
              <form onSubmit={(e) => void handleGuestRelayJoin(e)} className="mt-5 space-y-3.5">
                <div>
                  <label htmlFor="b2b-guest-name" className="block text-xs font-medium text-ink-2">
                    Your name
                  </label>
                  <input
                    id="b2b-guest-name"
                    type="text"
                    value={selfName}
                    onChange={(e) => setSelfName(e.target.value)}
                    placeholder="e.g. Arvind on Safari"
                    className="mt-1 h-9 w-full rounded-md border border-line-strong bg-inset px-3 text-sm text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
                  />
                </div>
                <div>
                  <label htmlFor="b2b-guest-pin" className="block text-xs font-medium text-ink-2">
                    6-digit PIN
                  </label>
                  <input
                    id="b2b-guest-pin"
                    type="text"
                    inputMode="numeric"
                    maxLength={6}
                    value={pinInput}
                    onChange={(e) => setPinInput(e.target.value.replace(/\D/g, '').slice(0, 6))}
                    placeholder="123456"
                    className="mt-1 h-10 w-full rounded-md border border-line-strong bg-inset px-3 font-mono text-base tracking-[0.35em] text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
                  />
                </div>
                <button
                  type="submit"
                  className="ta-primary-shadow inline-flex h-9 w-full items-center justify-center rounded-md bg-accent px-4 text-xs font-semibold text-accent-ink transition hover:bg-accent-hover"
                >
                  Request to Join
                </button>
              </form>
            ) : (
              <div className="mt-5 flex items-center gap-2.5 rounded-md border border-line bg-inset px-3.5 py-3 text-xs text-ink-2">
                <span className="h-2 w-2 animate-pulse rounded-full bg-accent" />
                Listening for direct P2P WebRTC handshake…
              </div>
            )}
          </div>
        </main>
      </div>
    );
  }

  return (
    <div className="flex h-screen flex-col overflow-hidden bg-canvas text-ink">
      {/* Top Studio Bar */}
      <header className="flex h-12 shrink-0 items-center justify-between gap-3 border-b border-line bg-rail px-4">
        <div className="flex min-w-0 items-center gap-2.5">
          <button
            type="button"
            onClick={onExit}
            title="Exit Browser P2P"
            className="inline-flex h-7 w-7 items-center justify-center rounded-md border border-line-strong bg-surface text-ink-2 transition hover:bg-surface-hover hover:text-ink"
          >
            <ArrowLeft className="h-3.5 w-3.5" />
          </button>
          <TailAssistLogo size={20} />
          <div className="min-w-0">
            <div className="flex items-center gap-2">
              <span className="truncate text-[13px] font-semibold text-ink">
                Browser-to-Browser P2P
              </span>
              <span
                className={`inline-flex items-center gap-1 rounded-full px-2 py-0.5 font-mono text-[10.5px] font-medium ${
                  isConnected
                    ? 'bg-live-soft text-live-text'
                    : 'border border-line bg-surface text-ink-2'
                }`}
              >
                <span
                  className={`h-1.5 w-1.5 rounded-full ${isConnected ? 'bg-live' : 'bg-warn'}`}
                />
                {isConnected
                  ? `Direct P2P${telemetry.rttMs !== null ? ` · ${telemetry.rttMs}ms` : ''}${telemetry.resolution ? ` · ${telemetry.resolution}` : ''}`
                  : 'Waiting for peer'}
              </span>
            </div>
          </div>
        </div>

        {/* Invite & Mode Strip */}
        <div className="flex shrink-0 items-center gap-1.5">
          {isHost && roomInfo && signalingMode === 'relay' && (
            <>
              <button
                type="button"
                onClick={() => void handleCopy('invite', inviteURL)}
                className="inline-flex h-7 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-2.5 font-mono text-[11px] font-semibold text-ink transition hover:border-accent hover:bg-surface-hover"
              >
                {copiedKey === 'invite' ? (
                  <Check className="h-3 w-3 text-live-text" />
                ) : (
                  <Link2 className="h-3 w-3 text-ink-3" />
                )}
                <span>{copiedKey === 'invite' ? 'Copied Link' : `PIN ${roomInfo.pin}`}</span>
              </button>
              <button
                type="button"
                onClick={() => setSignalingMode('code')}
                title="Switch to Zero-Server Copy/Paste Offer Code"
                className="inline-flex h-7 items-center rounded-md border border-line bg-canvas px-2 text-[11px] text-ink-2 transition hover:bg-surface hover:text-ink"
              >
                Code Mode
              </button>
            </>
          )}
          {isHost && signalingMode === 'code' && roomInfo && (
            <button
              type="button"
              onClick={() => setSignalingMode('relay')}
              className="inline-flex h-7 items-center rounded-md border border-line bg-canvas px-2 text-[11px] text-ink-2 transition hover:bg-surface hover:text-ink"
            >
              Invite Link Mode
            </button>
          )}

          <span className="hidden rounded border border-line bg-surface px-2 py-0.5 text-[10.5px] text-ink-3 md:inline-flex">
            View &amp; Annotate · Install Desktop App for OS Mouse/Keyboard
          </span>
          <ThemeSwitcher />
        </div>
      </header>

      {/* Incoming Guest Knock Approval Banner */}
      {knocks.length > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line bg-accent-soft px-4 py-2 text-xs">
          {knocks.map((k) => (
            <div key={k.peerId} className="flex w-full items-center justify-between gap-3">
              <span className="font-medium text-ink">
                <strong>{k.displayName}</strong> wants to join this Browser P2P session
              </span>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => handleApproveKnock(k)}
                  className="inline-flex h-7 items-center gap-1 rounded-md bg-accent px-2.5 text-xs font-medium text-accent-ink hover:bg-accent-hover"
                >
                  <UserCheck className="h-3.5 w-3.5" />
                  Approve
                </button>
                <button
                  type="button"
                  onClick={() => handleRejectKnock(k)}
                  className="inline-flex h-7 items-center gap-1 rounded-md border border-line-strong bg-surface px-2.5 text-xs font-medium text-ink-2 hover:bg-danger-soft hover:text-danger-text"
                >
                  <UserX className="h-3.5 w-3.5" />
                  Decline
                </button>
              </div>
            </div>
          ))}
        </div>
      )}

      {statusError && (
        <div className="flex items-center justify-between border-b border-line bg-danger-soft px-4 py-2 text-xs text-danger-text">
          <span>{statusError}</span>
          <button type="button" onClick={() => setStatusError(null)} aria-label="Dismiss error">
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      {/* Main Stage + Collaboration Drawer */}
      <div className="flex min-h-0 flex-1">
        <section className="relative flex flex-1 flex-col items-center justify-center overflow-hidden bg-stage p-4">
          {/* Zero-Server Code Exchange Card (when in Code Mode and not yet connected) */}
          {signalingMode === 'code' && !isConnected && (
            <div className="z-10 w-full max-w-lg rounded-xl border border-line-strong bg-surface p-5 shadow-lg">
              <h2 className="text-sm font-semibold text-ink">Zero-Server Direct P2P Exchange</h2>
              <p className="mt-1 text-xs text-ink-2">
                Connect any two browsers on any OS with zero signaling server by exchanging one
                Offer and Answer code.
              </p>

              <div className="mt-4 space-y-3">
                {config.role !== 'guest_code' && (
                  <button
                    type="button"
                    disabled={codeBusy}
                    onClick={() => void handleGenerateOfferCode()}
                    className="ta-primary-shadow inline-flex h-8 items-center gap-1.5 rounded-md bg-accent px-3 text-xs font-medium text-accent-ink hover:bg-accent-hover disabled:opacity-50"
                  >
                    {codeBusy ? 'Gathering ICE candidates…' : '1. Generate Offer Code'}
                  </button>
                )}

                {localCode && (
                  <div>
                    <div className="flex items-center justify-between">
                      <span className="text-[11px] font-medium text-ink-2">
                        {localCode.startsWith('TA-P2P-OFFER-')
                          ? 'Your Offer Code (send to remote browser)'
                          : 'Your Answer Code (send back to host browser)'}
                      </span>
                      <button
                        type="button"
                        onClick={() => void handleCopy('code', localCode)}
                        className="inline-flex items-center gap-1 text-[11px] font-medium text-accent-text hover:underline"
                      >
                        {copiedKey === 'code' ? (
                          <Check className="h-3 w-3" />
                        ) : (
                          <Copy className="h-3 w-3" />
                        )}
                        {copiedKey === 'code' ? 'Copied' : 'Copy Code'}
                      </button>
                    </div>
                    <textarea
                      readOnly
                      rows={2}
                      value={localCode}
                      className="mt-1 w-full rounded-md border border-line bg-inset p-2 font-mono text-[10.5px] text-ink-2"
                    />
                  </div>
                )}

                {config.role !== 'guest_code' && (
                  <div>
                    <label
                      htmlFor="b2b-remote-code"
                      className="block text-[11px] font-medium text-ink-2"
                    >
                      Paste remote Offer or Answer Code
                    </label>
                    <div className="mt-1 flex gap-2">
                      <input
                        id="b2b-remote-code"
                        type="text"
                        value={remoteCodeInput}
                        onChange={(e) => setRemoteCodeInput(e.target.value)}
                        placeholder="TA-P2P-OFFER-... or TA-P2P-ANSWER-..."
                        className="h-8 flex-1 rounded-md border border-line-strong bg-inset px-2.5 font-mono text-[11px] text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
                      />
                      <button
                        type="button"
                        disabled={codeBusy || !remoteCodeInput.trim()}
                        onClick={() => void handleApplyRemoteCode()}
                        className="inline-flex h-8 items-center rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink hover:bg-surface-hover disabled:opacity-50"
                      >
                        Connect
                      </button>
                    </div>
                  </div>
                )}
              </div>
            </div>
          )}

          {/* Remote Video Stage */}
          <div
            onPointerMove={(e) => {
              if (!laserOn || !isConnected) return;
              const rect = e.currentTarget.getBoundingClientRect();
              if (rect.width <= 0 || rect.height <= 0) return;
              sessionRef.current?.sendLaser(
                (e.clientX - rect.left) / rect.width,
                (e.clientY - rect.top) / rect.height,
              );
            }}
            className={`relative flex h-full w-full items-center justify-center ${
              signalingMode === 'code' && !isConnected ? 'hidden' : ''
            }`}
          >
            <video
              ref={videoRef}
              autoPlay
              playsInline
              className={`max-h-full max-w-full rounded-lg object-contain ${
                hasRemoteStream ? 'block' : 'hidden'
              }`}
            >
              <track kind="captions" />
            </video>

            {!hasRemoteStream && (
              <div className="flex max-w-md flex-col items-center text-center">
                <div className="flex h-12 w-12 items-center justify-center rounded-xl border border-white/10 bg-white/5 text-[#B8C8FF]">
                  <Globe className="h-5 w-5" />
                </div>
                <h2 className="mt-4 text-sm font-semibold text-white">
                  {isConnected
                    ? `Connected directly to ${activePeerName || 'remote browser'}`
                    : 'Ready for Browser-to-Browser P2P'}
                </h2>
                <p className="mt-1.5 text-xs leading-relaxed text-[#9EA6B4]">
                  {isConnected
                    ? 'Click Share Screen below to stream any display, window, or browser tab directly P2P — or chat, share files, and sync clipboard in the sidebar.'
                    : roomInfo
                      ? `Share the Invite Link and PIN ${roomInfo.pin} with any browser on macOS, Windows, Linux, iOS, or Android.`
                      : 'Exchange a zero-server code or share the invite link to connect.'}
                </p>
                <div className="mt-4 flex flex-wrap items-center justify-center gap-2">
                  <button
                    type="button"
                    onClick={() => void handleToggleScreenShare()}
                    className="ta-primary-shadow inline-flex h-8 items-center gap-1.5 rounded-md bg-accent px-3.5 text-xs font-medium text-accent-ink hover:bg-accent-hover"
                  >
                    {screenSharing ? (
                      <>
                        <MonitorOff className="h-3.5 w-3.5" />
                        Stop Sharing
                      </>
                    ) : (
                      <>
                        <MonitorUp className="h-3.5 w-3.5" />
                        Share Screen
                      </>
                    )}
                  </button>
                  {roomInfo && (
                    <button
                      type="button"
                      onClick={() => void handleCopy('stage-invite', inviteURL)}
                      className="inline-flex h-8 items-center gap-1.5 rounded-md border border-white/15 bg-white/5 px-3 text-xs font-medium text-white hover:bg-white/10"
                    >
                      {copiedKey === 'stage-invite' ? (
                        <Check className="h-3.5 w-3.5 text-live" />
                      ) : (
                        <Copy className="h-3.5 w-3.5" />
                      )}
                      {copiedKey === 'stage-invite' ? 'Copied Invite Link' : 'Copy Invite Link'}
                    </button>
                  )}
                </div>
              </div>
            )}

            {/* Local screen preview PiP when sharing */}
            <video
              ref={localPreviewRef}
              autoPlay
              muted
              playsInline
              className={`absolute right-4 bottom-16 w-48 rounded-lg border border-white/20 bg-black/80 shadow-lg ${
                screenSharing ? 'block' : 'hidden'
              }`}
            />

            {/* Collaborative Laser Pointer Overlay */}
            {remoteLaser && (
              <div
                style={{
                  left: `${remoteLaser.x * 100}%`,
                  top: `${remoteLaser.y * 100}%`,
                }}
                className="pointer-events-none absolute -translate-x-1/2 -translate-y-1/2"
              >
                <div className="h-4 w-4 rounded-full bg-danger shadow-[0_0_16px_4px_rgba(239,68,68,0.75)]" />
                <span className="mt-1 block whitespace-nowrap rounded bg-black/75 px-1.5 py-0.5 text-[10px] font-medium text-white">
                  {remoteLaser.senderName}
                </span>
              </div>
            )}
          </div>

          {/* Floating Bottom Control Dock */}
          <div className="absolute bottom-3 left-1/2 z-20 flex -translate-x-1/2 items-center gap-1.5 rounded-xl border border-line-strong bg-surface/95 px-2.5 py-1.5 shadow-lg backdrop-blur-md">
            <button
              type="button"
              onClick={() => void handleToggleScreenShare()}
              className={`inline-flex h-8 items-center gap-1.5 rounded-md px-2.5 text-xs font-medium transition ${
                screenSharing
                  ? 'bg-danger text-white'
                  : 'bg-accent text-accent-ink hover:bg-accent-hover'
              }`}
            >
              {screenSharing ? (
                <MonitorOff className="h-3.5 w-3.5" />
              ) : (
                <MonitorUp className="h-3.5 w-3.5" />
              )}
              {screenSharing ? 'Stop' : 'Share'}
            </button>

            <button
              type="button"
              onClick={() => void handleToggleMeetMedia(!micOn, camOn)}
              title={micOn ? 'Mute mic' : 'Unmute mic'}
              className={`inline-flex h-8 w-8 items-center justify-center rounded-md border transition ${
                micOn
                  ? 'border-accent bg-accent-soft text-accent-text'
                  : 'border-line bg-canvas text-ink-2 hover:bg-surface-hover'
              }`}
            >
              {micOn ? <Mic className="h-3.5 w-3.5" /> : <MicOff className="h-3.5 w-3.5" />}
            </button>

            <button
              type="button"
              onClick={() => void handleToggleMeetMedia(micOn, !camOn)}
              title={camOn ? 'Turn off camera' : 'Turn on camera'}
              className={`inline-flex h-8 w-8 items-center justify-center rounded-md border transition ${
                camOn
                  ? 'border-accent bg-accent-soft text-accent-text'
                  : 'border-line bg-canvas text-ink-2 hover:bg-surface-hover'
              }`}
            >
              {camOn ? <Video className="h-3.5 w-3.5" /> : <VideoOff className="h-3.5 w-3.5" />}
            </button>

            <button
              type="button"
              onClick={() => setLaserOn((v) => !v)}
              title="Toggle Laser Pointer"
              className={`inline-flex h-8 w-8 items-center justify-center rounded-md border transition ${
                laserOn
                  ? 'border-danger bg-danger-soft text-danger-text'
                  : 'border-line bg-canvas text-ink-2 hover:bg-surface-hover'
              }`}
            >
              <Sparkles className="h-3.5 w-3.5" />
            </button>

            <span className="mx-0.5 h-4 w-px bg-line-strong" />

            <button
              type="button"
              onClick={() => setDrawer((d) => (d === 'chat' ? null : 'chat'))}
              title="P2P Chat"
              className={`inline-flex h-8 w-8 items-center justify-center rounded-md border transition ${
                drawer === 'chat'
                  ? 'border-accent bg-accent-soft text-accent-text'
                  : 'border-line bg-canvas text-ink-2 hover:bg-surface-hover'
              }`}
            >
              <MessageSquare className="h-3.5 w-3.5" />
            </button>

            <button
              type="button"
              onClick={() => setDrawer((d) => (d === 'files' ? null : 'files'))}
              title="P2P Files (SHA-256)"
              className={`inline-flex h-8 w-8 items-center justify-center rounded-md border transition ${
                drawer === 'files'
                  ? 'border-accent bg-accent-soft text-accent-text'
                  : 'border-line bg-canvas text-ink-2 hover:bg-surface-hover'
              }`}
            >
              <FileUp className="h-3.5 w-3.5" />
            </button>

            <button
              type="button"
              onClick={() => setDrawer((d) => (d === 'clipboard' ? null : 'clipboard'))}
              title="P2P Clipboard"
              className={`inline-flex h-8 w-8 items-center justify-center rounded-md border transition ${
                drawer === 'clipboard'
                  ? 'border-accent bg-accent-soft text-accent-text'
                  : 'border-line bg-canvas text-ink-2 hover:bg-surface-hover'
              }`}
            >
              <Clipboard className="h-3.5 w-3.5" />
            </button>
          </div>
        </section>

        {/* Right Collaboration Drawer (Chat / SHA-256 P2P Files / Clipboard) */}
        {drawer && (
          <aside className="flex w-80 shrink-0 flex-col border-l border-line bg-rail">
            <div className="flex h-10 items-center justify-between border-b border-line px-3">
              <span className="text-xs font-semibold uppercase tracking-wide text-ink-2">
                {drawer === 'chat'
                  ? 'P2P Chat'
                  : drawer === 'files'
                    ? 'P2P Files (SHA-256)'
                    : 'P2P Clipboard'}
              </span>
              <button
                type="button"
                onClick={() => setDrawer(null)}
                className="text-ink-3 hover:text-ink"
                aria-label="Close drawer"
              >
                <X className="h-3.5 w-3.5" />
              </button>
            </div>

            {drawer === 'chat' && (
              <>
                <div className="flex-1 space-y-2 overflow-y-auto p-3">
                  {messages.length === 0 ? (
                    <p className="py-8 text-center text-xs text-ink-3">
                      End-to-end encrypted WebRTC chat.
                    </p>
                  ) : (
                    messages.map((m) => (
                      <div
                        key={m.id}
                        className={`rounded-lg border px-2.5 py-2 text-xs ${
                          m.fromSelf
                            ? 'border-accent/30 bg-accent-soft text-ink'
                            : 'border-line bg-surface text-ink'
                        }`}
                      >
                        <div className="font-medium text-ink-2">{m.senderName}</div>
                        <p className="mt-0.5 break-words text-ink">{m.body}</p>
                      </div>
                    ))
                  )}
                </div>
                <form onSubmit={handleSendChat} className="flex gap-1.5 border-t border-line p-2.5">
                  <input
                    type="text"
                    value={chatDraft}
                    onChange={(e) => setChatDraft(e.target.value)}
                    disabled={!isConnected}
                    placeholder={isConnected ? 'Message peer…' : 'Connect peer to chat…'}
                    className="h-8 flex-1 rounded-md border border-line-strong bg-inset px-2.5 text-xs text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none disabled:opacity-50"
                  />
                  <button
                    type="submit"
                    disabled={!isConnected || !chatDraft.trim()}
                    className="inline-flex h-8 w-8 items-center justify-center rounded-md bg-accent text-accent-ink hover:bg-accent-hover disabled:opacity-50"
                    aria-label="Send message"
                  >
                    <Send className="h-3.5 w-3.5" />
                  </button>
                </form>
              </>
            )}

            {drawer === 'files' && (
              <div className="flex flex-1 flex-col p-3">
                <input
                  ref={fileInputRef}
                  type="file"
                  className="hidden"
                  onChange={(e) => {
                    const f = e.target.files?.[0] ?? null;
                    void handleSendFile(f);
                    e.target.value = '';
                  }}
                />
                <button
                  type="button"
                  disabled={!isConnected}
                  onClick={() => fileInputRef.current?.click()}
                  className="ta-primary-shadow inline-flex h-8 items-center justify-center gap-1.5 rounded-md bg-accent px-3 text-xs font-medium text-accent-ink hover:bg-accent-hover disabled:opacity-50"
                >
                  <FileUp className="h-3.5 w-3.5" />
                  Send File Directly P2P
                </button>
                <div className="mt-3 flex-1 space-y-2 overflow-y-auto">
                  {files.length === 0 ? (
                    <p className="py-8 text-center text-xs text-ink-3">
                      Files stream chunked over SCTP with SHA-256 verification. Zero server storage.
                    </p>
                  ) : (
                    files.map((f) => {
                      const pct =
                        f.size > 0 ? Math.min(100, Math.round((f.bytesDone / f.size) * 100)) : 100;
                      return (
                        <div
                          key={f.id}
                          className="rounded-lg border border-line bg-surface p-2.5 text-xs"
                        >
                          <div className="flex items-center justify-between gap-2">
                            <span className="truncate font-medium text-ink">{f.name}</span>
                            <span className="shrink-0 font-mono text-[10.5px] text-ink-3">
                              {formatBytes(f.size)}
                            </span>
                          </div>
                          <div className="mt-1.5 h-1.5 w-full overflow-hidden rounded-full bg-inset">
                            <div className="h-full bg-accent" style={{ width: `${pct}%` }} />
                          </div>
                          <div className="mt-1.5 flex items-center justify-between text-[11px] text-ink-2">
                            <span>
                              {f.status === 'completed'
                                ? f.verified
                                  ? 'SHA-256 verified'
                                  : 'Completed'
                                : f.status === 'failed'
                                  ? (f.error ?? 'Failed')
                                  : `${f.direction === 'sending' ? 'Sending' : 'Receiving'} ${pct}%`}
                            </span>
                            {f.downloadUrl && (
                              <a
                                href={f.downloadUrl}
                                download={f.name}
                                className="inline-flex items-center gap-1 font-medium text-accent-text hover:underline"
                              >
                                <Download className="h-3 w-3" />
                                Save
                              </a>
                            )}
                          </div>
                        </div>
                      );
                    })
                  )}
                </div>
              </div>
            )}

            {drawer === 'clipboard' && (
              <div className="flex flex-1 flex-col p-3">
                <form onSubmit={(e) => void handleSendClipboard(e)} className="space-y-2">
                  <textarea
                    rows={3}
                    value={clipDraft}
                    onChange={(e) => setClipDraft(e.target.value)}
                    disabled={!isConnected}
                    placeholder={
                      isConnected ? 'Paste text to send to peer clipboard…' : 'Connect peer first…'
                    }
                    className="w-full rounded-md border border-line-strong bg-inset p-2 text-xs text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none disabled:opacity-50"
                  />
                  <button
                    type="submit"
                    disabled={!isConnected || !clipDraft.trim()}
                    className="ta-primary-shadow inline-flex h-8 w-full items-center justify-center gap-1.5 rounded-md bg-accent text-xs font-medium text-accent-ink hover:bg-accent-hover disabled:opacity-50"
                  >
                    <Clipboard className="h-3.5 w-3.5" />
                    Send to Peer
                  </button>
                </form>
                <div className="mt-3 flex-1 space-y-2 overflow-y-auto">
                  {clipItems.map((item) => (
                    <div
                      key={`${item.sentAt}-${item.sha256 || item.text.slice(0, 24)}`}
                      className="rounded-lg border border-line bg-surface p-2.5 text-xs"
                    >
                      <div className="flex items-center justify-between text-[11px] text-ink-3">
                        <span>{item.senderName}</span>
                        <button
                          type="button"
                          onClick={() => void handleCopy(`clip-${item.sentAt}`, item.text)}
                          className="text-accent-text hover:underline"
                        >
                          {copiedKey === `clip-${item.sentAt}` ? 'Copied' : 'Copy'}
                        </button>
                      </div>
                      <p className="mt-1 break-words font-mono text-[11px] text-ink">{item.text}</p>
                    </div>
                  ))}
                </div>
              </div>
            )}
          </aside>
        )}
      </div>
    </div>
  );
}
