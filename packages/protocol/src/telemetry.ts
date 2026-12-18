export type TelemetryEventType = 'heartbeat' | 'session_end';

export type TelemetrySessionMode = 'own_device' | 'meet_guest' | 'group_meet';

export type TelemetryConnectionType = 'p2p_direct' | 'derp_relay' | 'funnel_fallback';

export type TelemetryParticipantsBucket = '2' | '3_4' | '5_6' | '7_plus';

export type TelemetryDurationBucket = 'lt_5m' | '5m_30m' | '30m_2h' | 'gt_2h';

export interface TelemetryEvent {
  schema_version: number;
  type: TelemetryEventType;
  install_hash: string;
  os: 'darwin' | 'windows' | 'linux';
  arch: 'amd64' | 'arm64' | '386' | 'arm';
  app_version: string;
  day: string;
  mode?: TelemetrySessionMode;
  connection?: TelemetryConnectionType;
  participants_bucket?: TelemetryParticipantsBucket;
  duration_bucket?: TelemetryDurationBucket;
  component?: 'agent' | 'desktop' | 'web';
  kind?: 'panic' | 'fatal' | 'js_error' | 'js_rejection';
  error_class?: string;
  fingerprint?: string;
  frames?: string[];
}

export interface TelemetryStatus {
  enabled: boolean;
  locked_by_env: boolean;
  lock_reason?: string;
  backend: string;
  endpoint?: string;
  install_hash_preview: string;
  current_month: string;
  last_heartbeat_day?: string;
  sample_heartbeat: TelemetryEvent;
  sample_session_end: TelemetryEvent;
  sample_crash?: TelemetryEvent;
}

export interface UpdateTelemetryRequest {
  enabled: boolean;
}
