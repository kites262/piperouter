/**
 * Hand-written TypeScript mirrors of the PipeRouter Admin API contract.
 *
 * Source of truth: api/openapi.yaml (the Admin API contract) and
 * internal/config/types.go (JSON tags). All field names are snake_case,
 * exactly as the Go backend emits them. Do not rename fields.
 */

/** Go `config.Duration` marshals to a Go duration string, e.g. "10s", "1m30s". */
export type DurationString = string

/** RFC 3339 timestamp string as emitted by Go's time.Time JSON marshalling. */
export type TimeString = string

export type TransportType = 'direct' | 'http' | 'socks5'

export type LogLevel = 'debug' | 'info' | 'warn' | 'error'

/** Streaming classification of a proxied request. */
export type StreamKind = '' | 'sse' | 'websocket'

/** Log filter: status class or "error" (entries with a non-empty error code). */
export type StatusClass = '2xx' | '3xx' | '4xx' | '5xx' | 'error'

/** Diagnostics failure stage ("" = no error). */
export type DiagnosticStage = '' | 'resolve' | 'connect' | 'tls' | 'response'

// ---------------------------------------------------------------------------
// Configuration (internal/config/types.go)
// ---------------------------------------------------------------------------

export interface TLSConfig {
  enabled: boolean
  cert_file: string
  key_file: string
}

export interface ProxyServerConfig {
  listen: string
  tls: TLSConfig
}

export interface AdminServerConfig {
  enabled: boolean
  listen: string
}

export interface WebConfig {
  enabled: boolean
}

export interface ServerConfig {
  proxy: ProxyServerConfig
  admin: AdminServerConfig
  web: WebConfig
}

export interface RuntimeConfig {
  log_level: LogLevel
  recent_logs: number
  request_details: RequestDetailsConfig
}

export interface RequestDetailsConfig {
  max_bytes: number
  max_entry_bytes: number
  body_bytes: number
}

export interface NetworkConfig {
  dial_timeout: DurationString
  tls_handshake_timeout: DurationString
  response_header_timeout: DurationString
  idle_connection_timeout: DurationString
}

/** Outbound proxy link. The built-in `direct` transport is synthetic: {name:"direct",type:"direct",url:""}. */
export interface TransportConfig {
  name: string
  type: TransportType
  url: string
}

/** Route handler mode. */
export type RouteType = 'proxy' | 'static'

/** Route prefix comparison mode. */
export type RouteMatch = 'prefix' | 'exact'

/** Options block of a proxy route (type "proxy"). */
export interface ProxyRouteOptions {
  /** Absolute http(s) URL — no userinfo, query or fragment. */
  target: string
  transport: string
  strip_prefix: boolean
  /** Remove Forwarded/Via/X-Forwarded-* before forwarding (default true). */
  strip_forward_headers: boolean
  /** Names of reusable JSON replacement rules. */
  overwrites?: string[]
}

export interface OverwriteCondition {
  phase: 'req'
  path: string
  op: 'eq'
  value: string
}

export interface OverwriteAction {
  phase: 'req'
  path: string
  op: 'set'
  value: string
}

export interface OverwriteRule {
  name: string
  enabled: boolean
  condition: OverwriteCondition
  action: OverwriteAction
  /** Legacy properties accepted when reading earlier configurations. */
  phase?: 'req'
  path?: string
  field?: string
  from?: string
  to?: string
}

export interface OverwriteConfig {
  enabled: boolean
  rules: OverwriteRule[]
}

/** Options block of a static route (type "static"). */
export interface StaticRouteOptions {
  /** Filesystem path to a regular file (absolute, or relative to the config file's directory on the server). */
  file: string
}

/** Fields shared by every route: identity + matching. */
export interface RouteConfigBase {
  name: string
  enabled: boolean
  /** Required: "*" (match every inbound Host) or specific host / host:port. */
  listen: string
  prefix: string
  /** "prefix" (default longest-prefix on segment boundaries) or "exact" (only a path equal to prefix). */
  match: RouteMatch
}

/**
 * One prefix → handler mapping (schema v0.3 tagged union): `type` selects
 * the shape of `options`. The API always returns the normalized form, so
 * `type` is never absent.
 */
export type RouteConfig =
  | (RouteConfigBase & { type: 'proxy'; options: ProxyRouteOptions })
  | (RouteConfigBase & { type: 'static'; options: StaticRouteOptions })

/** Canonical route listen value. */
export function routeListen(route: RouteConfig): string {
  return route.listen.trim()
}

/** Display string for the route's destination: proxy target URL or static file path. */
export function routeDestination(route: RouteConfig): string {
  return route.type === 'static' ? route.options.file : route.options.target
}

/** The route's transport name ("" for static routes, which have no egress). */
export function routeTransport(route: RouteConfig): string {
  return route.type === 'static' ? '' : route.options.transport
}

/** Root configuration object (always returned normalized by the API). */
export interface Config {
  /** Schema version — tracks the release series ("v0.3"). */
  version: string
  server: ServerConfig
  runtime: RuntimeConfig
  network: NetworkConfig
  transports: TransportConfig[]
  routes: RouteConfig[]
  overwrite?: OverwriteConfig
}

// ---------------------------------------------------------------------------
// GET /api/v1/status
// ---------------------------------------------------------------------------

export interface StatusConfigInfo {
  valid: boolean
  last_error: string
  revision: string
  loaded_at: TimeString
  path: string
}

export interface StatusResponse {
  version: string
  started_at: TimeString
  uptime_seconds: number
  proxy: {
    listen: string
    tls_enabled: boolean
  }
  admin: {
    listen: string
  }
  config: StatusConfigInfo
}

// ---------------------------------------------------------------------------
// GET/PUT /api/v1/config, POST /api/v1/config/validate
// ---------------------------------------------------------------------------

/** GET /api/v1/config response: full normalized config + its revision. */
export interface ConfigEnvelope {
  revision: string
  config: Config
}

/** PUT /api/v1/config request body. Omit revision to skip the conflict check. */
export interface ConfigUpdateRequest {
  revision?: string
  config: Config
}

/** POST /api/v1/config/validate response (200 even for invalid content). */
export interface ValidateResponse {
  valid: boolean
  issues: string[]
}

// ---------------------------------------------------------------------------
// Routes & transports (mutation envelopes)
// ---------------------------------------------------------------------------

export interface RoutesResponse {
  routes: RouteConfig[]
}

export interface TransportsResponse {
  transports: TransportConfig[]
}

/** POST /api/v1/routes and PUT /api/v1/routes/{name} request body. */
export interface RouteUpsertRequest {
  revision?: string
  route: RouteConfig
}

/** PUT /api/v1/routes-order request body. */
export interface RouteReorderRequest {
  revision?: string
  names: string[]
}

/** PUT /api/v1/routes-order response body. */
export interface RouteReorderResponse {
  revision: string
  routes: RouteConfig[]
}

/** POST /api/v1/transports and PUT /api/v1/transports/{name} request body. */
export interface TransportUpsertRequest {
  revision?: string
  transport: TransportConfig
}

/** DELETE bodies carry an optional revision for optimistic concurrency. */
export interface RevisionRequest {
  revision?: string
}

// ---------------------------------------------------------------------------
// Metrics (internal/metrics Snapshot / RouteSnapshot)
// ---------------------------------------------------------------------------

export interface LatencySummary {
  count: number
  p50_ms: number
  p95_ms: number
  p99_ms: number
}

/** metrics.RouteSnapshot */
export interface RouteMetrics {
  name: string
  total: number
  status_2xx: number
  status_3xx: number
  status_4xx: number
  status_5xx: number
  upstream_errors: number
  active: number
  latency: LatencySummary
  last_request_at: TimeString | null
}

/** GET /api/v1/metrics: metrics.Snapshot merged with {"log_dropped": n}. */
export interface MetricsSnapshot {
  started_at: TimeString
  uptime_seconds: number
  total_requests: number
  error_requests: number
  active_requests: number
  active_websockets: number
  active_sse: number
  route_count: number
  transport_count: number
  latency: LatencySummary
  routes: RouteMetrics[]
  log_dropped: number
}

/** One hourly bucket of the 24h request history. */
export interface MetricsHistoryBucket {
  start: TimeString
  success: number
  errors: number
}

/** Sums over the whole 24h window. */
export interface MetricsHistoryTotals {
  success: number
  errors: number
}

/** GET /api/v1/metrics/history: 25 hourly buckets oldest→newest. */
export interface MetricsHistoryResponse {
  bucket_seconds: number
  buckets: MetricsHistoryBucket[]
  totals: MetricsHistoryTotals
}

// ---------------------------------------------------------------------------
// Logs (internal/logging AccessEntry)
// ---------------------------------------------------------------------------

/** One captured forward header (proxy metadata — never credentials). */
export interface ForwardHeader {
  name: string
  value: string
}

export interface AccessLogEntry {
  time: TimeString
  route: string
  listen: string
  method: string
  path: string
  status: number
  duration_ms: number
  transport: string
  streaming: StreamKind
  error: string
  /** Forward headers the client sent (Forwarded/Via/X-Forwarded-*); omitted when none. */
  forward_headers?: ForwardHeader[]
  details_id?: string
  details_available?: boolean
}

/** GET /api/v1/logs response. */
export interface LogsResponse {
  entries: AccessLogEntry[]
  dropped: number
  capacity: number
}

export interface DetailsCaptureStatus {
  enabled: boolean
  max_bytes: number
  max_entry_bytes: number
  body_bytes: number
}

export interface LogDetails {
  id: string
  started_at: TimeString
  finished_at: TimeString
  method: string
  request_url: string
  host: string
  remote_addr: string
  proto: string
  request_headers: Record<string, string[]>
  request_body?: unknown
  request_body_bytes: number
  request_body_truncated: boolean
  route: string
  transport: string
  outbound_url: string
  outbound_headers?: Record<string, string[]>
  status: number
  response_headers?: Record<string, string[]>
  response_body?: unknown
  response_body_bytes: number
  response_body_truncated: boolean
  streaming: StreamKind
  error: string
}

export interface LongStringPreview {
  type: 'long_string'
  length: number
  prefix: string
  suffix: string
  value_ref: string
}

/** GET /api/v1/logs query parameters. */
export interface LogsQuery {
  limit?: number
  route?: string
  status_class?: StatusClass
}

// ---------------------------------------------------------------------------
// Diagnostics (internal/diagnostics)
// ---------------------------------------------------------------------------

/** POST /api/v1/diagnostics/request request body. Method defaults to GET. */
export interface RequestTestRequest {
  /** Required inbound Host[:port] or "*". */
  listen: string
  /** Full inbound path (must start with `/`; empty → `/`). */
  path?: string
  method?: string
  body?: string
  headers?: Record<string, string>
}

/** POST /api/v1/diagnostics/route request body. Method defaults to GET. */
export interface RouteTestRequest {
  route: string
  path: string
  method?: string
}

/** POST /api/v1/diagnostics/transport request body. Method defaults to GET. */
export interface TransportTestRequest {
  transport: string
  url: string
  method?: string
}

/** diagnostics.Result */
export interface DiagnosticsResult {
  ok: boolean
  /** Matched/named route; empty when N/A (transport tests or no match). */
  route: string
  /** Computed canonical inbound host[:port] (or "*") evaluated for matching. */
  listen?: string
  target_url: string
  transport: string
  status: number
  error_stage: DiagnosticStage
  error: string
  header_duration_ms: number
  total_duration_ms: number
  request_body?: string
  body_changed?: boolean
}

// ---------------------------------------------------------------------------
// Errors
// ---------------------------------------------------------------------------

/** Client-visible error-code vocabulary (api/openapi.yaml → ApiError.error). */
export type ApiErrorCode =
  | 'route_not_found'
  | 'upstream_connection_failed'
  | 'upstream_timeout'
  | 'internal_error'
  | 'validation_failed'
  | 'revision_conflict'
  | 'not_found'
  | 'builtin_transport'
  | 'transport_in_use'
  | 'unauthorized'
  | 'origin_not_allowed'
  | 'invalid_request'
  | 'method_not_allowed'
  | 'admin_disabled'
  | 'websocket_upgrade_failed'
  | (string & {})

/** Error response body: {"error":"<code>","detail":"...","issues":["..."]}. */
export interface ApiErrorBody {
  error: ApiErrorCode
  detail?: string
  /** Present only for validation_failed. */
  issues?: string[]
}
