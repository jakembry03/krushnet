// Typed client for the krushnet REST API.

export interface Device {
  id: number;
  mac: string;
  ip: string;
  hostname: string;
  name: string;
  group_id: number;
  first_seen: number;
  last_seen: number;
  paused_until: number;
  alert_on_block: boolean;
}

export interface Group {
  id: number;
  name: string;
  alert_on_block: boolean;
}

export interface Schedule {
  id: number;
  name: string;
  days: number; // bit 0 = Sunday
  start_min: number;
  end_min: number;
}

export interface Rule {
  id: number;
  pattern: string;
  action: "block" | "allow";
  scope: "global" | "group" | "device";
  scope_id: number;
  schedule_id: number | null;
  enabled: boolean;
  note: string;
  created: number;
}

export interface QueryEntry {
  id: number;
  ts: number; // unix ms
  device_id: number;
  client_ip: string;
  qname: string;
  qtype: string;
  decision: "allowed" | "blocked" | "cached" | "error";
  reason: string;
  rule_id: number;
  latency_ms: number;
}

export interface DomainCount {
  qname: string;
  total: number;
  blocked: number;
}

export interface Stats {
  total: number;
  blocked: number;
  top_domains: DomainCount[];
  top_blocked: DomainCount[];
  devices: { device_id: number; total: number; blocked: number }[];
  days: { day: string; total: number; blocked: number }[];
}

export interface Alert {
  id: number;
  ts: number;
  type: string;
  device_id: number;
  message: string;
  read: boolean;
}

export interface Lease {
  mac: string;
  ip: string;
  hostname: string;
  expires: number;
  static: boolean;
}

export interface Status {
  version: string;
  uptime_s: number;
  upstreams: { name: string; healthy: boolean; last_error: string; last_ok: string }[];
  cache_entries: number;
  log_dropped: number;
  dhcp_enabled: boolean;
  unread_alerts: number;
  devices: number;
}

export interface Settings {
  retention_days: number;
  bypass_guard: boolean;
  guard_domains: string[];
  timezone: string;
  dhcp_enabled: boolean;
}

export interface NotifierConfig {
  email: {
    enabled: boolean;
    host: string;
    port: number;
    username: string;
    password: string;
    from: string;
    to: string[] | null;
    allow_tls12: boolean;
  };
  ntfy: { enabled: boolean; server: string; topic: string; token: string };
  pushover: { enabled: boolean; app_token: string; user_key: string };
  discord: { enabled: boolean; webhook_url: string };
  routes: Record<string, Record<string, boolean>> | null;
}

export interface NotifiersResponse {
  config: NotifierConfig;
  channels: string[];
  types: string[];
}

export class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message);
  }
}

let csrfToken = "";
let onUnauthorized: () => void = () => {};

export function setCsrf(token: string) {
  csrfToken = token;
}

export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn;
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = {};
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (method !== "GET") headers["X-CSRF-Token"] = csrfToken;
  const res = await fetch("/api" + path, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
    credentials: "same-origin",
  });
  if (res.status === 204) return undefined as T;
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    if (res.status === 401 && !path.startsWith("/login") && !path.startsWith("/session")) onUnauthorized();
    throw new ApiError(res.status, (data as { error?: string }).error ?? res.statusText);
  }
  return data as T;
}

export const api = {
  get: <T>(path: string) => request<T>("GET", path),
  post: <T>(path: string, body?: unknown) => request<T>("POST", path, body ?? {}),
  put: <T>(path: string, body: unknown) => request<T>("PUT", path, body),
  patch: <T>(path: string, body: unknown) => request<T>("PATCH", path, body),
  del: (path: string) => request<void>("DELETE", path),
};

export function deviceName(d: Device | undefined, fallbackIP = ""): string {
  if (!d) return fallbackIP || "unknown";
  return d.name || d.hostname || d.mac || d.ip || `device ${d.id}`;
}

/** deviceName plus the details that tell similar devices apart, for pickers. */
export function deviceLabel(d: Device): string {
  const name = deviceName(d);
  const extra = [d.name && d.hostname && d.hostname !== d.name ? d.hostname : "", d.ip !== name ? d.ip : ""].filter(Boolean);
  return extra.length ? `${name} (${extra.join(", ")})` : name;
}
