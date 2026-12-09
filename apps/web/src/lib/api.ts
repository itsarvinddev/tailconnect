import type {
  ApproveParticipantRequest,
  CreateRoomRequest,
  CreateRoomResponse,
  ErrorResponse,
  HealthResponse,
  JoinRoomRequest,
  JoinRoomResponse,
  ListRoomsResponse,
  RevokeParticipantRequest,
  Room,
  TelemetryStatus,
  UpdateTelemetryRequest,
} from '@tailassist/protocol';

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

async function requestJSON<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    ...init,
    headers: {
      'Content-Type': 'application/json',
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

  return (await res.json()) as T;
}

export const api = {
  getHealth: (): Promise<HealthResponse> => requestJSON<HealthResponse>('/api/health'),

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

  requestJoin: (roomId: string, req: JoinRoomRequest): Promise<JoinRoomResponse> =>
    requestJSON<JoinRoomResponse>(`/api/rooms/${encodeURIComponent(roomId)}/join`, {
      method: 'POST',
      body: JSON.stringify(req),
    }),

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

  getTelemetrySettings: (): Promise<TelemetryStatus> =>
    requestJSON<TelemetryStatus>('/api/settings/telemetry'),

  updateTelemetrySettings: (req: UpdateTelemetryRequest): Promise<TelemetryStatus> =>
    requestJSON<TelemetryStatus>('/api/settings/telemetry', {
      method: 'PATCH',
      body: JSON.stringify(req),
    }),

  roomWebSocketURL: (roomId: string): string => {
    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    return `${proto}//${window.location.host}/api/rooms/${encodeURIComponent(roomId)}/ws`;
  },

  shareURL: (room: Room): string => `${window.location.origin}${room.share_path}`,
};
