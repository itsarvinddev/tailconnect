import type {
  AnnotationEvent,
  ApproveParticipantRequest,
  AudioModelPackStatus,
  AuditLogsResponse,
  CaptureStatusResponse,
  ChatMessage,
  ClipboardStatusResponse,
  ClipboardSyncRequest,
  ClipboardSyncResponse,
  CreateDeviceInviteRequest,
  CreateRoomRequest,
  CreateRoomResponse,
  CreateTransferRequest,
  DeviceInvite,
  DeviceInvitesResponse,
  DirectConnectRequest,
  DisplayInfo,
  ErrorResponse,
  HealthResponse,
  ICEServersResponse,
  JoinByPINRequest,
  JoinRoomRequest,
  JoinRoomResponse,
  ListPeersResponse,
  ListRoomsResponse,
  ListTransfersResponse,
  MeetStatusResponse,
  PanicRevokeResponse,
  PeerTrustEntry,
  RemoteCursorEvent,
  RevokeParticipantRequest,
  Room,
  RoomChatResponse,
  RoomInfoResponse,
  RoomStatsResponse,
  SendChatRequest,
  StartCaptureRequest,
  SystemReadinessResponse,
  TailnetFunnelRequest,
  TailnetLoginResponse,
  TailnetPeersResponse,
  TailnetStatusResponse,
  TelemetryStatus,
  TransferDestinationsResponse,
  TransferRecord,
  UpdateCheckResponse,
  UpdatePeerTrustRequest,
  UpdatePermissionRequest,
  UpdateRoomSettingsRequest,
  UpdateTelemetryRequest,
  UpsertTrustedPeerRequest,
  WindowDropRequest,
  WindowDropResponse,
  WindowProbeRequest,
  WindowProbeResponse,
} from '@tailassist/protocol';
import type { ViewerJoinWire } from './joinWindow';
import {
  participantSession,
  participantSessionHeaders,
  rememberParticipantSession,
} from './participantSession';
import { getApiBasePath, resolveApiPath } from './remoteTarget';
import { readTransferPreview } from './transferPreview';

/** What a one-time viewer window ticket opens; `join` is validated by the caller. */
export interface ViewerTicketExchange {
  target: string;
  room_id?: string;
  auto_share?: boolean;
  join?: unknown;
  label: string;
}

export interface RemoteProbeResponse {
  reachable: boolean;
  scheme?: 'http' | 'https';
  target: string;
  proxy_prefix?: string;
  health?: HealthResponse;
  error?: string;
}

export interface LocalShareStatusResponse {
  quality_adaptive?: boolean;
  quality_pending?: boolean;
  quality_error?: string;
  quality_profile?: string;
  quality_override?: string;
  quality_bounded?: boolean;
  target_fps?: number;
  bitrate_kbps?: number;
  relayed?: boolean;
  rtt_ms?: number;
  active: boolean;
  display_server?: string;
  room_id?: string;
  participant_id?: string;
  display_id?: string;
  codec?: string;
  frames_sent: number;
  ice_state?: string;
  error?: string;
  input_ready: boolean;
  input_backend?: string;
  input_hint?: string;
  capture_ready: boolean;
  displays?: DisplayInfo[];
}

export interface LocalShareStartRequest {
  quality?: string;
  proxy_prefix?: string;
  room_id: string;
  participant_id: string;
  token: string;
  display_id?: string;
  target_fps?: number;
  bitrate_kbps?: number;
  audio_enabled?: boolean;
}

export interface PrivacyScreenStatus {
  supported: boolean;
  enabled: boolean;
  backend: string;
  hint?: string;
}

export interface PrivacyScreenRoomAuth {
  roomId: string;
  participantId: string;
  token: string;
}

export interface DirectNetworkStatus {
  enabled: boolean;
  address?: string;
  urls: string[];
  certificate_sha256?: string;
  has_passphrase?: boolean;
  revoke_on_disable?: boolean;
}

export interface UpdateDirectNetworkRequest {
  enabled?: boolean;
  rotate_token?: boolean;
  revoke_sessions?: boolean;
  revoke_on_disable?: boolean;
  passphrase?: string;
  clear_passphrase?: boolean;
}

export interface TailcatPeerStatus {
  node_key: string;
  path: 'direct' | 'relay' | 'connecting' | string;
  direct_addr?: string;
  relay?: string;
}

export interface TailcatHostStatus {
  enabled: boolean;
  address?: string;
  derp_map_url?: string;
  derp_region?: string;
  require_approval: boolean;
  persist_key: boolean;
  connected_peers: number;
  peers: TailcatPeerStatus[];
  turn_active: boolean;
  cli_command?: string;
}

export interface UpdateTailcatRequest {
  enabled?: boolean;
  rotate_address?: boolean;
  derp_map_url?: string;
  require_approval?: boolean;
  persist_key?: boolean;
}

export interface TailcatClientStatus {
  active: boolean;
  target_address?: string;
  local_url?: string;
  proxy_prefix?: string;
  turn_port?: number;
  path?: 'direct' | 'relay' | 'connecting' | string;
  direct_addr?: string;
  relay?: string;
  latency_ms?: number;
}

export interface ConnectTailcatRequest {
  address?: string;
  derp_map_url?: string;
  disconnect?: boolean;
}

export class ApiError extends Error {
  status: number;
  code?: string;

  constructor(message: string, status: number, code?: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
  }
}

async function requestJSON<T>(
  path: string,
  init?: RequestInit,
  options?: { localOnly?: boolean },
): Promise<T> {
  const scope = options?.localOnly ? '' : getApiBasePath();
  const url = scope ? `${scope}${path}` : path;
  const authHeaders = options?.localOnly ? {} : participantSessionHeaders(path, scope);
  const res = await fetch(url, {
    ...init,
    headers: {
      'Content-Type': 'application/json',
      ...authHeaders,
      ...(init?.headers ?? {}),
    },
  });

  if (!res.ok) {
    let errMsg = `HTTP ${res.status}`;
    let errCode: string | undefined;
    try {
      const body = (await res.json()) as ErrorResponse;
      if (body.error) errMsg = body.error;
      errCode = body.code;
    } catch {
      // Non-JSON error body
    }
    throw new ApiError(errMsg, res.status, errCode);
  }

  const result = await res.json();
  rememberParticipantSession(result, scope);
  return result as T;
}

export interface RoomAuthParams {
  participantId: string;
  token: string;
}

function withRoomAuth(path: string, auth?: RoomAuthParams): string {
  if (!auth) return path;
  const qs = new URLSearchParams({
    participant_id: auth.participantId,
    token: auth.token,
  });
  return `${path}?${qs.toString()}`;
}

function roomCredentialHeaders(auth?: PrivacyScreenRoomAuth): Record<string, string> {
  if (!auth) return {};
  const scope = getApiBasePath();
  const headers: Record<string, string> = {
    'X-Room-ID': auth.roomId,
    'X-Room-Token': auth.token,
    'X-Participant-ID': auth.participantId,
  };
  const sessionToken = participantSession(auth.roomId, auth.participantId, scope);
  if (sessionToken) {
    headers['X-Participant-Session'] = sessionToken;
  }
  return headers;
}

export interface MacUnlockDevices {
  devices: Array<{ id: string; name: string; ip: string }>;
  viewer_available: boolean;
}

export interface MacViewerLaunch {
  launched: boolean;
  viewer_origin: string;
  ticket: string;
}

export const api = {
  getHealth: (): Promise<HealthResponse> => requestJSON<HealthResponse>('/api/health'),

  getRoomInputStatus: async (
    auth: PrivacyScreenRoomAuth,
  ): Promise<Pick<HealthResponse, 'input_backend' | 'input_ready'>> => {
    try {
      return await requestJSON<Pick<HealthResponse, 'input_backend' | 'input_ready'>>(
        `/api/rooms/${encodeURIComponent(auth.roomId)}/input-status`,
        { headers: roomCredentialHeaders(auth), cache: 'no-store' },
      );
    } catch (err) {
      // Engines predating this route report the backend on owner health.
      if (
        err instanceof ApiError &&
        (err.status === 404 || err.status === 405 || err.code === 'funnel_forbidden')
      ) {
        return requestJSON<HealthResponse>('/api/health', { cache: 'no-store' });
      }
      throw err;
    }
  },

  /** Probes a remote TailConnect host via the local Desktop App's tsnet-aware proxy. */
  probeRemoteHost: (target: string): Promise<RemoteProbeResponse> =>
    requestJSON<RemoteProbeResponse>(
      `/api/remote/probe?target=${encodeURIComponent(target)}`,
      undefined,
      { localOnly: true },
    ),

  /** Local Desktop App bridge (always hits 127.0.0.1 even when connected to a remote room). */
  getMacUnlockDevices: (signal?: AbortSignal) =>
    requestJSON<MacUnlockDevices>(
      '/api/local/mac-unlock',
      { signal, cache: 'no-store', redirect: 'error' },
      { localOnly: true },
    ),

  launchMacViewer: (deviceId: string, signal?: AbortSignal) =>
    requestJSON<MacViewerLaunch>(
      '/api/local/mac-unlock',
      {
        method: 'POST',
        signal,
        cache: 'no-store',
        body: JSON.stringify({ device_id: deviceId, approve: true }),
        redirect: 'error',
      },
      { localOnly: true },
    ),

  getMacViewerSession: (signal?: AbortSignal) =>
    requestJSON<{ active: boolean }>(
      '/api/local/mac-unlock/session',
      { signal, cache: 'no-store', redirect: 'error' },
      { localOnly: true },
    ),

  disconnectMacViewer: (signal?: AbortSignal) =>
    requestJSON<{ active: boolean }>(
      '/api/local/mac-unlock/session',
      { signal, method: 'POST', body: JSON.stringify({ disconnect: true }), redirect: 'error' },
      { localOnly: true },
    ),

  getLocalShareStatus: (): Promise<LocalShareStatusResponse> =>
    requestJSON<LocalShareStatusResponse>('/api/local/share/status', undefined, {
      localOnly: true,
    }),

  startLocalShare: (req: LocalShareStartRequest): Promise<LocalShareStatusResponse> =>
    requestJSON<LocalShareStatusResponse>(
      '/api/local/share/start',
      {
        method: 'POST',
        body: JSON.stringify({
          ...req,
          session_token: participantSession(
            req.room_id,
            req.participant_id,
            req.proxy_prefix ?? getApiBasePath(),
          ),
        }),
      },
      { localOnly: true },
    ),

  setLocalShareQuality: (
    quality: string,
    room_id: string,
    participant_id: string,
  ): Promise<LocalShareStatusResponse> =>
    requestJSON<LocalShareStatusResponse>(
      '/api/local/share/quality',
      { method: 'POST', body: JSON.stringify({ quality, room_id, participant_id }) },
      { localOnly: true },
    ),

  stopLocalShare: (room_id: string, participant_id: string): Promise<LocalShareStatusResponse> =>
    requestJSON<LocalShareStatusResponse>(
      '/api/local/share/stop',
      { method: 'POST', keepalive: true, body: JSON.stringify({ room_id, participant_id }) },
      { localOnly: true },
    ),

  releaseLocalInput: (): Promise<{ released: boolean }> =>
    requestJSON<{ released: boolean }>(
      '/api/local/input/release',
      { method: 'POST' },
      { localOnly: true },
    ),

  localInputWebSocketURL: (): string => {
    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    return `${proto}//${window.location.host}/api/local/input/ws`;
  },

  readLocalClipboard: (): Promise<{
    available: boolean;
    poll_safe?: boolean;
    sensitive?: boolean;
    mime_type?: string;
    text?: string;
    content_base64?: string;
    byte_size?: number;
    sha256?: string;
  }> =>
    requestJSON('/api/local/clipboard/read', undefined, {
      localOnly: true,
    }),

  writeLocalClipboardPayload: (
    contentBase64: string,
    mimeType: string,
  ): Promise<{ written: boolean; poll_safe?: boolean; sha256?: string; error?: string }> =>
    requestJSON(
      '/api/local/clipboard/write',
      {
        method: 'POST',
        body: JSON.stringify({ content_base64: contentBase64, mime_type: mimeType }),
      },
      { localOnly: true },
    ),

  setLocalOverlayHUD: (req: {
    active: boolean;
    controllers?: string[];
    direct_remote?: boolean;
  }): Promise<{ ok: boolean }> =>
    requestJSON(
      '/api/local/overlay/hud',
      {
        method: 'POST',
        body: JSON.stringify(req),
      },
      { localOnly: true },
    ),

  sendLocalOverlayAnnotation: (ev: AnnotationEvent): Promise<{ ok: boolean }> =>
    requestJSON(
      '/api/local/overlay/annotation',
      {
        method: 'POST',
        body: JSON.stringify(ev),
      },
      { localOnly: true },
    ),

  sendLocalOverlayCursor: (ev: RemoteCursorEvent): Promise<{ ok: boolean }> =>
    requestJSON(
      '/api/local/overlay/cursor',
      {
        method: 'POST',
        body: JSON.stringify(ev),
      },
      { localOnly: true },
    ),

  clearLocalOverlay: (): Promise<{ ok: boolean }> =>
    requestJSON('/api/local/overlay/clear', { method: 'POST' }, { localOnly: true }),

  /** STUN/TURN servers for the browser PeerConnection (requires a valid room token). */
  getICEServers: (
    roomId: string,
    token: string,
    participantId?: string,
  ): Promise<ICEServersResponse> => {
    const qs = new URLSearchParams({ room: roomId, token });
    return requestJSON<ICEServersResponse>(`/api/ice?${qs.toString()}`, {
      headers: participantId ? roomCredentialHeaders({ roomId, participantId, token }) : {},
    });
  },

  listRooms: (): Promise<ListRoomsResponse> => requestJSON<ListRoomsResponse>('/api/rooms'),

  createRoom: (req: CreateRoomRequest = {}): Promise<CreateRoomResponse> =>
    requestJSON<CreateRoomResponse>('/api/rooms', {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  closeRoom: (roomId: string): Promise<CreateRoomResponse> =>
    requestJSON<CreateRoomResponse>(`/api/rooms/${encodeURIComponent(roomId)}`, {
      method: 'DELETE',
    }),

  getRoomInfo: (roomId: string, token: string): Promise<RoomInfoResponse> => {
    const qs = new URLSearchParams({ token });
    return requestJSON<RoomInfoResponse>(
      `/api/rooms/${encodeURIComponent(roomId)}/info?${qs.toString()}`,
    );
  },

  updateRoomSettings: (
    roomId: string,
    req: UpdateRoomSettingsRequest,
  ): Promise<CreateRoomResponse> =>
    requestJSON<CreateRoomResponse>(`/api/rooms/${encodeURIComponent(roomId)}/settings`, {
      method: 'PATCH',
      body: JSON.stringify(req),
    }),

  requestJoin: (roomId: string, req: JoinRoomRequest): Promise<JoinRoomResponse> =>
    requestJSON<JoinRoomResponse>(`/api/rooms/${encodeURIComponent(roomId)}/join`, {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  joinByPIN: (req: JoinByPINRequest): Promise<JoinRoomResponse> =>
    requestJSON<JoinRoomResponse>('/api/rooms/join-by-pin', {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  directConnect: (req: DirectConnectRequest): Promise<JoinRoomResponse> =>
    requestJSON<JoinRoomResponse>('/api/connect-request', {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  directRemoteAccess: (req: DirectConnectRequest): Promise<JoinRoomResponse> =>
    requestJSON<JoinRoomResponse>('/api/direct-remote-access', {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  directDisconnect: (roomId: string, auth: RoomAuthParams): Promise<{ disconnected: boolean }> =>
    requestJSON<{ disconnected: boolean }>(
      withRoomAuth(`/api/rooms/${encodeURIComponent(roomId)}/direct-disconnect`, auth),
      { method: 'POST', keepalive: true },
    ),

  leaveRoom: (roomId: string, auth: RoomAuthParams): Promise<{ left: boolean }> =>
    requestJSON<{ left: boolean }>(
      withRoomAuth(`/api/rooms/${encodeURIComponent(roomId)}/leave`, auth),
      { method: 'POST', keepalive: true },
    ),

  approveParticipant: (roomId: string, req: ApproveParticipantRequest): Promise<JoinRoomResponse> =>
    requestJSON<JoinRoomResponse>(`/api/rooms/${encodeURIComponent(roomId)}/approve`, {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  revokeParticipant: (roomId: string, req: RevokeParticipantRequest): Promise<JoinRoomResponse> =>
    requestJSON<JoinRoomResponse>(`/api/rooms/${encodeURIComponent(roomId)}/revoke`, {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  updatePermission: (roomId: string, req: UpdatePermissionRequest): Promise<JoinRoomResponse> =>
    requestJSON<JoinRoomResponse>(`/api/rooms/${encodeURIComponent(roomId)}/permissions`, {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  getRoomStats: (roomId: string): Promise<RoomStatsResponse> =>
    requestJSON<RoomStatsResponse>(`/api/rooms/${encodeURIComponent(roomId)}/stats`),

  panicRevoke: (): Promise<PanicRevokeResponse> =>
    requestJSON<PanicRevokeResponse>('/api/input/panic', {
      method: 'POST',
    }),

  listDeviceInvites: (): Promise<DeviceInvitesResponse> =>
    requestJSON<DeviceInvitesResponse>('/api/tailnet/invites'),

  createDeviceInvite: (req: CreateDeviceInviteRequest): Promise<DeviceInvite> =>
    requestJSON<DeviceInvite>('/api/tailnet/invites', {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  deleteDeviceInvite: (id: string): Promise<{ deleted: boolean; id: string }> =>
    requestJSON<{ deleted: boolean; id: string }>(
      `/api/tailnet/invites/${encodeURIComponent(id)}`,
      { method: 'DELETE' },
    ),

  getCaptureStatus: (): Promise<CaptureStatusResponse> =>
    requestJSON<CaptureStatusResponse>('/api/capture/status'),

  startCapture: (req: StartCaptureRequest = {}): Promise<CaptureStatusResponse> =>
    requestJSON<CaptureStatusResponse>('/api/capture/start', {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  stopCapture: (room_id?: string): Promise<CaptureStatusResponse> =>
    requestJSON<CaptureStatusResponse>('/api/capture/stop', {
      method: 'POST',
      keepalive: true,
      body: room_id ? JSON.stringify({ room_id }) : undefined,
    }),

  getTelemetrySettings: (): Promise<TelemetryStatus> =>
    requestJSON<TelemetryStatus>('/api/settings/telemetry'),

  updateTelemetrySettings: (req: UpdateTelemetryRequest): Promise<TelemetryStatus> =>
    requestJSON<TelemetryStatus>('/api/settings/telemetry', {
      method: 'PATCH',
      body: JSON.stringify(req),
    }),

  getTailnetStatus: (): Promise<TailnetStatusResponse> =>
    requestJSON<TailnetStatusResponse>('/api/tailnet/status'),

  getTailnetPeers: (): Promise<TailnetPeersResponse> =>
    requestJSON<TailnetPeersResponse>('/api/tailnet/peers'),

  startTailnetLogin: (): Promise<TailnetLoginResponse> =>
    requestJSON<TailnetLoginResponse>('/api/tailnet/login', {
      method: 'POST',
    }),

  setTailnetFunnel: (req: TailnetFunnelRequest): Promise<TailnetStatusResponse> =>
    requestJSON<TailnetStatusResponse>('/api/tailnet/funnel', {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  getAuditLogs: (limit = 15): Promise<AuditLogsResponse> =>
    requestJSON<AuditLogsResponse>(`/api/audit?limit=${encodeURIComponent(String(limit))}`),

  getSystemReadiness: (): Promise<SystemReadinessResponse> =>
    requestJSON<SystemReadinessResponse>('/api/system/readiness'),

  getPrivacyScreenStatus: (auth?: PrivacyScreenRoomAuth): Promise<PrivacyScreenStatus> =>
    requestJSON<PrivacyScreenStatus>('/api/system/privacy-screen', {
      headers: roomCredentialHeaders(auth),
    }),

  setPrivacyScreen: (
    enabled: boolean,
    auth?: PrivacyScreenRoomAuth,
  ): Promise<PrivacyScreenStatus> =>
    requestJSON<PrivacyScreenStatus>('/api/system/privacy-screen', {
      method: 'POST',
      headers: roomCredentialHeaders(auth),
      body: JSON.stringify({ enabled }),
    }),

  getDirectNetworkStatus: (): Promise<DirectNetworkStatus> =>
    requestJSON<DirectNetworkStatus>('/api/network/direct'),

  updateDirectNetwork: (req: UpdateDirectNetworkRequest): Promise<DirectNetworkStatus> =>
    requestJSON<DirectNetworkStatus>('/api/network/direct', {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  getTailcatStatus: (): Promise<TailcatHostStatus> =>
    requestJSON<TailcatHostStatus>('/api/network/tailcat'),

  updateTailcat: (req: UpdateTailcatRequest): Promise<TailcatHostStatus> =>
    requestJSON<TailcatHostStatus>('/api/network/tailcat', {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  getTailcatClientStatus: (): Promise<TailcatClientStatus> =>
    requestJSON<TailcatClientStatus>('/api/network/tailcat/connect'),

  connectTailcat: (req: ConnectTailcatRequest): Promise<TailcatClientStatus> =>
    requestJSON<TailcatClientStatus>('/api/network/tailcat/connect', {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  openSystemSettings: (
    pane: 'accessibility' | 'screen_recording' | 'microphone' | 'camera' | 'privacy',
  ): Promise<{ opened: boolean; pane: string; target?: string }> =>
    requestJSON<{ opened: boolean; pane: string; target?: string }>(
      '/api/system/open-settings',
      {
        method: 'POST',
        body: JSON.stringify({ pane }),
      },
      { localOnly: true },
    ),

  openExternalURL: (url: string): Promise<{ opened: boolean; url: string }> =>
    requestJSON<{ opened: boolean; url: string }>(
      '/api/system/open-url',
      {
        method: 'POST',
        body: JSON.stringify({ url }),
      },
      { localOnly: true },
    ),

  /**
   * Asks the local desktop shell to open a dedicated session window: Remote
   * Access to one of this machine's peers (target), one of its own open
   * meeting rooms (room_id, optionally sharing this screen once it opens), or
   * a meeting join the new window performs itself (join). The window URL
   * carries only a one-time ticket; the join's PIN or token stays server-side.
   */
  openViewerWindow: (
    req:
      | { target: string; label: string }
      | { room_id: string; auto_share?: boolean; label: string }
      | { join: ViewerJoinWire; label: string },
  ): Promise<{ opened: boolean; reason?: 'unsupported' | 'failed' }> =>
    requestJSON<{ opened: boolean; reason?: 'unsupported' | 'failed' }>(
      '/api/system/viewer-window',
      {
        method: 'POST',
        body: JSON.stringify(req),
      },
      { localOnly: true },
    ),

  /** Exchanges a one-time viewer window ticket for what it was issued for. */
  exchangeViewerTicket: (ticket: string): Promise<ViewerTicketExchange> =>
    requestJSON<ViewerTicketExchange>(
      '/api/system/viewer-ticket',
      {
        method: 'POST',
        body: JSON.stringify({ ticket }),
      },
      { localOnly: true },
    ),

  checkForUpdates: (force = false): Promise<UpdateCheckResponse> =>
    requestJSON<UpdateCheckResponse>(force ? '/api/system/update?force=1' : '/api/system/update'),

  getDeepFilterNet3Status: (): Promise<AudioModelPackStatus> =>
    requestJSON<AudioModelPackStatus>('/api/audio/models/deepfilternet3'),

  installDeepFilterNet3: (): Promise<AudioModelPackStatus> =>
    requestJSON<AudioModelPackStatus>('/api/audio/models/deepfilternet3/install', {
      method: 'POST',
    }),

  removeDeepFilterNet3: (): Promise<AudioModelPackStatus> =>
    requestJSON<AudioModelPackStatus>('/api/audio/models/deepfilternet3', {
      method: 'DELETE',
    }),

  listTrustedPeers: (): Promise<ListPeersResponse> => requestJSON<ListPeersResponse>('/api/peers'),

  upsertTrustedPeer: (req: UpsertTrustedPeerRequest): Promise<PeerTrustEntry> =>
    requestJSON<PeerTrustEntry>('/api/peers', {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  updatePeerTrust: (peerId: string, req: UpdatePeerTrustRequest): Promise<PeerTrustEntry> =>
    requestJSON<PeerTrustEntry>(`/api/peers/${encodeURIComponent(peerId)}`, {
      method: 'PATCH',
      body: JSON.stringify(req),
    }),

  deleteTrustedPeer: (peerId: string): Promise<{ deleted: boolean; id: string }> =>
    requestJSON<{ deleted: boolean; id: string }>(`/api/peers/${encodeURIComponent(peerId)}`, {
      method: 'DELETE',
    }),

  getMeetStatus: (roomId: string, auth?: RoomAuthParams): Promise<MeetStatusResponse> =>
    requestJSON<MeetStatusResponse>(
      withRoomAuth(`/api/rooms/${encodeURIComponent(roomId)}/meet`, auth),
    ),

  getRoomChat: (roomId: string, auth?: RoomAuthParams): Promise<RoomChatResponse> =>
    requestJSON<RoomChatResponse>(
      withRoomAuth(`/api/rooms/${encodeURIComponent(roomId)}/chat`, auth),
    ),

  sendRoomChat: (
    roomId: string,
    req: SendChatRequest,
    auth?: RoomAuthParams,
  ): Promise<ChatMessage> =>
    requestJSON<ChatMessage>(withRoomAuth(`/api/rooms/${encodeURIComponent(roomId)}/chat`, auth), {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  getClipboardStatus: (): Promise<ClipboardStatusResponse> =>
    requestJSON<ClipboardStatusResponse>('/api/clipboard'),

  syncClipboard: (req: ClipboardSyncRequest): Promise<ClipboardSyncResponse> =>
    requestJSON<ClipboardSyncResponse>('/api/clipboard/sync', {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  getRoomClipboard: (roomId: string, auth?: RoomAuthParams): Promise<ClipboardStatusResponse> =>
    requestJSON<ClipboardStatusResponse>(
      withRoomAuth(`/api/rooms/${encodeURIComponent(roomId)}/clipboard`, auth),
    ),

  syncRoomClipboard: (
    roomId: string,
    req: ClipboardSyncRequest,
    auth?: RoomAuthParams,
  ): Promise<ClipboardSyncResponse> =>
    requestJSON<ClipboardSyncResponse>(
      withRoomAuth(`/api/rooms/${encodeURIComponent(roomId)}/clipboard`, auth),
      {
        method: 'POST',
        body: JSON.stringify(req),
      },
    ),

  listTransfers: (roomId?: string): Promise<ListTransfersResponse> =>
    requestJSON<ListTransfersResponse>(
      roomId ? `/api/transfers?room_id=${encodeURIComponent(roomId)}` : '/api/transfers',
    ),

  getTransferDestinations: (
    roomId?: string,
    auth?: RoomAuthParams,
  ): Promise<TransferDestinationsResponse> =>
    requestJSON<TransferDestinationsResponse>(
      roomId && auth
        ? withRoomAuth(`/api/rooms/${encodeURIComponent(roomId)}/transfers/destinations`, auth)
        : '/api/transfers/destinations',
    ),

  probeRoomWindow: (
    roomId: string,
    auth: RoomAuthParams,
    req: WindowProbeRequest,
    signal?: AbortSignal,
  ): Promise<WindowProbeResponse> =>
    requestJSON<WindowProbeResponse>(
      withRoomAuth(`/api/rooms/${encodeURIComponent(roomId)}/window-drop/probe`, auth),
      { method: 'POST', body: JSON.stringify(req), signal },
    ),

  dropIntoRoomWindow: (
    roomId: string,
    auth: RoomAuthParams,
    req: WindowDropRequest,
  ): Promise<WindowDropResponse> =>
    requestJSON<WindowDropResponse>(
      withRoomAuth(`/api/rooms/${encodeURIComponent(roomId)}/window-drop`, auth),
      { method: 'POST', body: JSON.stringify(req) },
    ),

  createTransfer: (req: CreateTransferRequest): Promise<TransferRecord> =>
    requestJSON<TransferRecord>('/api/transfers', {
      method: 'POST',
      body: JSON.stringify(req),
    }),

  approveTransfer: (transferId: string): Promise<TransferRecord> =>
    requestJSON<TransferRecord>(`/api/transfers/${encodeURIComponent(transferId)}/approve`, {
      method: 'POST',
    }),

  rejectTransfer: (transferId: string): Promise<TransferRecord> =>
    requestJSON<TransferRecord>(`/api/transfers/${encodeURIComponent(transferId)}/reject`, {
      method: 'POST',
    }),

  cancelTransfer: (transferId: string): Promise<TransferRecord> =>
    requestJSON<TransferRecord>(`/api/transfers/${encodeURIComponent(transferId)}/cancel`, {
      method: 'POST',
    }),

  uploadTransferChunk: async (
    transferId: string,
    offset: number,
    chunk: Blob | ArrayBuffer,
  ): Promise<TransferRecord> => {
    const res = await fetch(`/api/transfers/${encodeURIComponent(transferId)}/chunks`, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/octet-stream',
        'X-Chunk-Offset': String(offset),
      },
      body: chunk,
    });
    if (!res.ok) {
      let errMsg = `HTTP ${res.status}`;
      let errCode: string | undefined;
      try {
        const body = (await res.json()) as ErrorResponse;
        if (body.error) errMsg = body.error;
        errCode = body.code;
      } catch {
        // Non-JSON error body
      }
      throw new ApiError(errMsg, res.status, errCode);
    }
    return (await res.json()) as TransferRecord;
  },

  downloadTransferURL: (transferId: string): string =>
    `/api/transfers/${encodeURIComponent(transferId)}/chunks`,

  listRoomTransfers: (
    roomId: string,
    participantId: string,
    token: string,
  ): Promise<ListTransfersResponse> => {
    const qs = new URLSearchParams({
      participant_id: participantId,
      token,
    });
    return requestJSON<ListTransfersResponse>(
      `/api/rooms/${encodeURIComponent(roomId)}/transfers?${qs.toString()}`,
    );
  },

  createRoomTransfer: (
    roomId: string,
    participantId: string,
    token: string,
    req: CreateTransferRequest,
  ): Promise<TransferRecord> => {
    const qs = new URLSearchParams({
      participant_id: participantId,
      token,
    });
    return requestJSON<TransferRecord>(
      `/api/rooms/${encodeURIComponent(roomId)}/transfers?${qs.toString()}`,
      {
        method: 'POST',
        body: JSON.stringify(req),
      },
    );
  },

  uploadRoomTransferChunk: async (
    roomId: string,
    transferId: string,
    participantId: string,
    token: string,
    offset: number,
    chunk: Blob | ArrayBuffer,
  ): Promise<TransferRecord> => {
    const qs = new URLSearchParams({
      participant_id: participantId,
      token,
    });
    const scope = getApiBasePath();
    const path = `/api/rooms/${encodeURIComponent(roomId)}/transfers/${encodeURIComponent(transferId)}/chunks?${qs.toString()}`;
    const res = await fetch(scope ? `${scope}${path}` : path, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/octet-stream',
        'X-Chunk-Offset': String(offset),
        ...participantSessionHeaders(path, scope),
      },
      body: chunk,
    });
    if (!res.ok) {
      let errMsg = `HTTP ${res.status}`;
      let errCode: string | undefined;
      try {
        const body = (await res.json()) as ErrorResponse;
        if (body.error) errMsg = body.error;
        errCode = body.code;
      } catch {
        // Non-JSON error body
      }
      throw new ApiError(errMsg, res.status, errCode);
    }
    return (await res.json()) as TransferRecord;
  },

  requestDownloadTicket: (
    roomId: string,
    transferId: string,
    token: string,
    participantId: string,
    size: number,
    digest: string | undefined,
    signal: AbortSignal,
  ) =>
    requestJSON<{ ticket: string }>(
      `/api/rooms/${encodeURIComponent(roomId)}/transfers/${encodeURIComponent(transferId)}/ticket`,
      {
        method: 'POST',
        headers: roomCredentialHeaders({ roomId, participantId, token }),
        body: JSON.stringify({ size_bytes: size, sha256: digest }),
        signal,
        cache: 'no-store',
        referrerPolicy: 'strict-origin',
        redirect: 'error',
      },
    ),

  fetchRoomTransfer: async (
    roomId: string,
    transferId: string,
    token: string,
    participantId: string,
    signal?: AbortSignal,
    offset = 0,
  ): Promise<Response> => {
    const scope = getApiBasePath();
    const path = `/api/rooms/${encodeURIComponent(roomId)}/transfers/${encodeURIComponent(transferId)}/chunks`;
    const url = scope ? `${scope}${path}` : path;
    const sessionToken = participantSession(roomId, participantId, scope);
    const headers: Record<string, string> = {
      'X-Room-Token': token,
      'X-Participant-ID': participantId,
    };
    if (sessionToken) {
      headers['X-Participant-Session'] = sessionToken;
    }
    if (offset > 0) headers.Range = `bytes=${offset}-`;
    const res = await fetch(url, {
      headers,
      cache: 'no-store',
      redirect: 'error',
      signal,
    });
    if (!res.ok) {
      let errMsg = `HTTP ${res.status}`;
      let errCode: string | undefined;
      try {
        const body = (await res.json()) as ErrorResponse;
        if (body.error) errMsg = body.error;
        errCode = body.code;
      } catch {
        // Non-JSON error body
      }
      throw new ApiError(errMsg, res.status, errCode);
    }
    return res;
  },

  fetchRoomTransferBlob: async (
    roomId: string,
    transferId: string,
    token: string,
    participantId: string,
    signal?: AbortSignal,
  ): Promise<Blob> => {
    const response = await api.fetchRoomTransfer(roomId, transferId, token, participantId, signal);
    return readTransferPreview(response);
  },

  cancelRoomTransfer: (
    roomId: string,
    transferId: string,
    participantId: string,
    token: string,
  ): Promise<TransferRecord> => {
    const qs = new URLSearchParams({
      participant_id: participantId,
      token,
    });
    return requestJSON<TransferRecord>(
      `/api/rooms/${encodeURIComponent(roomId)}/transfers/${encodeURIComponent(transferId)}/cancel?${qs.toString()}`,
      { method: 'POST' },
    );
  },

  roomWebSocketURL: (roomId: string, participantId: string, token: string): string => {
    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const qs = new URLSearchParams({
      participant_id: participantId,
      token,
    });
    const sessionToken = participantSession(roomId, participantId);
    if (sessionToken) {
      qs.set('session_token', sessionToken);
    }
    const path = resolveApiPath(`/api/rooms/${encodeURIComponent(roomId)}/ws?${qs.toString()}`);
    return `${proto}//${window.location.host}${path}`;
  },

  shareURL: (room: Room, tailnetStatus?: TailnetStatusResponse | null): string => {
    if (room.mode === 'guest_funnel' && tailnetStatus?.funnel_active && tailnetStatus.funnel_url) {
      return `${tailnetStatus.funnel_url}${room.share_path}`;
    }
    if (
      room.mode !== 'direct_network' &&
      room.mode !== 'tailcat' &&
      tailnetStatus?.mode === 'tailnet' &&
      tailnetStatus.ready &&
      tailnetStatus.magic_dns_name
    ) {
      const scheme = tailnetStatus.capabilities.https_enabled ? 'https' : 'http';
      return `${scheme}://${tailnetStatus.magic_dns_name}${room.share_path}`;
    }
    return `${window.location.origin}${room.share_path}`;
  },

  shareIPURL: (room: Room, tailnetStatus?: TailnetStatusResponse | null): string | null => {
    if (room.mode === 'direct_network' || room.mode === 'tailcat') {
      return null;
    }
    const ipv4 = tailnetStatus?.tailnet_ips?.find((ip) => !ip.includes(':'));
    if (!ipv4 || tailnetStatus?.mode !== 'tailnet' || !tailnetStatus.ready) {
      return null;
    }
    return `http://${ipv4}${room.share_path}`;
  },
};
