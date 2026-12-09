export interface AuditLogEntry {
  id: number;
  session_id?: string;
  actor_id: string;
  action: string;
  detail_json: string;
  created_at: string;
}

export interface AuditLogsResponse {
  logs: AuditLogEntry[];
}
