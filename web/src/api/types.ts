// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Mirrors of the API's JSON. Field names are the Go json tags; times are
// RFC 3339 strings; Go durations are numbers of nanoseconds. A field the Go
// side omits when empty (omitempty, omitzero) is optional here.

type Labels = Record<string, string>;

// GET /api/v1/auth/me
export type Me = {
  login: string;
  name: string;
  auth_mode: 'ldap' | 'none';
  can_silence: boolean; // may create, extend and remove silences
};

// GET /api/v1/settings; unstored_alertnames are the alertnames ingest drops
// (ignored ones and the heartbeat), reporter_containers ("container" or
// "namespace/container") the exporters, whose alerts are not about their pod,
// app_labels the labels that name an app, the first that is set, max_silence
// the longest silence a user may make ("168h").
export type Settings = {
  severity_order: string[];
  app_labels?: string[];
  unstored_alertnames?: string[];
  reporter_containers?: string[];
  max_silence?: string;
  version?: string; // of the server: "0.3.1", or "v0.3.1-4-g6cd2f50" between releases
};

// internal/snapshot/summary.go: the snapshot hint of an alert or a row.
export type Summary = {
  pods?: number;
  more_pods?: boolean; // the API server had more pods: the rest went unseen
  restarts?: number;
  reasons?: Record<string, number>;
  exit_code?: number;
  limit?: string;
  waiting?: { reason: string; image?: string };
  rollout_at?: string;
  images?: string[];
  endpoints?: { ready: number; total: number };
  node_conditions?: string[];
  no_target?: string;
};

export type SnapshotStatus =
  | 'pending'
  | 'received_resolved'
  | 'suppressed'
  | 'ok'
  | 'partial'
  | 'failed'
  | 'no_target'
  | 'skipped';

// internal/store/alerts.go
export type Alert = {
  id: number;
  source: string;
  cluster: string;
  fingerprint: string;
  alertname: string;
  severity: string;
  app: string;
  node: string;
  status: 'firing' | 'resolved';
  state: string; // active | suppressed | unprocessed
  silenced_by: string[];
  inhibited_by: string[];
  starts_at: string;
  ends_at?: string; // absent while firing
  last_seen_at: string;
  resolved_by?: string;
  labels: Labels;
  annotations: Labels;
  generator_url: string;
  snapshot_status: SnapshotStatus;
  snapshot_id?: number;
  hint?: Summary;
  deployment?: string; // whose silence mutes the alert, in the feed only
  received_at: string;
  updated_at: string;
  starts_24h: number; // how many times it started in the last 24 h
};

// GET /api/v1/alerts
export type Page = {
  items: Alert[];
  next_cursor: string; // "" when no more resolved rows
  truncated: boolean; // the firing rows hit the cap
  silenced_hidden: number; // firing silenced rows left out without silenced=include
  // How many alerts match, on the first page only: 0 on later ones.
  firing: number;
  resolved: number;
};

// internal/store
export type NoisyRow = {
  cluster: string;
  namespace?: string; // of the app: the same name elsewhere is another app
  app: string; // "" for an alertname row
  alertname: string; // "" for an app row
  count: number;
};

// GET /api/v1/sources (an array of these)
export type SourceStatus = {
  source: string;
  clusters?: string[]; // of its alerts
  stale?: boolean; // not heard from: its clusters have no data
  silent?: string[]; // its clusters whose heartbeat stopped
  last_webhook_at?: string;
  last_poll_ok_at?: string;
  last_poll_error_at?: string;
  last_poll_error?: string;
  heartbeats?: Record<string, string>; // cluster -> last heartbeat
};

export type Rule = {
  cluster: string;
  origin: number;
  group: string;
  file?: string;
  name: string;
  expr: string;
  for: number; // nanoseconds
  labels: Labels | null;
  annotations: Labels | null;
  state: string;
  health: string;
  last_error?: string;
  last_evaluation?: string;
  active_count: number;
};

export type RuleSource = {
  cluster: string;
  origin: number;
  last_ok_at?: string;
  last_error_at?: string;
  last_error?: string;
  url?: string; // dashboard only: the configured address without credentials and query
};

// internal/api/rules.go
export type RuleView = Rule & {
  for_seconds: number;
  no_severity: boolean;
  no_runbook: boolean;
};

// GET /api/v1/rules
export type RulesResponse = { rules: RuleView[]; sources: RuleSource[] };

// internal/screens/dashboard.go: GET /api/v1/dashboard
export type Dashboard = {
  now: string;
  clusters: ClusterRow[];
  apps: Row[];
  infra: Row[];
  chronic: Row[];
  resolved_12h: Record<string, number>; // bucket -> count
  noisy_24h: NoisyRow[];
  broken_rules: number;
  broken_rule_sources: RuleSource[]; // whose last read failed
  truncated: boolean;
};

export type ClusterRow = {
  name: string;
  state: 'ok' | 'firing' | 'no_data' | 'no_heartbeat';
  since?: string;
  reason?: string;
  counts: Record<string, number>; // bucket -> firing
  silenced: number;
  inhibited: number;
  burst?: Burst;
};

export type Burst = {
  since: string;
  until: string; // start of the burst's last alert
  count: number;
};

export type Row = {
  cluster: string;
  namespace?: string; // of the app: the same name elsewhere is another app
  app?: string;
  node?: string;
  nodes?: number; // > 1: one alertname on this many nodes
  alertnames: NameCount[];
  severity: string; // bucket of the worst alert
  since: string;
  alert_id: number;
  hint?: Summary;
  deployment?: string; // whose silence mutes that alert
  count: number;
};

export type NameCount = { name: string; count: number };

// internal/screens/context.go: GET /api/v1/alerts/{id}/context
export type Context = {
  condition_start: string;
  nearby: Brief[];
  // The window of nearby, and what started in it: in the alert's cluster in
  // any state, in each other one inhibited ones aside.
  nearby_from: string;
  nearby_to: string;
  started_here: number;
  other_clusters: ClusterCount[]; // most first
  daily_at?: string;
  earlier: Earlier;
  links: Links;
};

export type Brief = {
  id: number;
  alertname: string;
  title: string;
  severity: string;
  status: 'firing' | 'resolved';
  state: string;
  silenced: boolean;
  starts_at: string;
  ends_at?: string;
  app: string;
  node: string;
  namespace: string;
  hint?: Summary;
};

export type Earlier = {
  count: number;
  resolved?: number; // of count, those known to have ended; not told by older servers
  median_seconds: number; // how long the resolved ones lasted
  started_to: string; // the alert's start less a microsecond
  last: Brief[];
};

export type ClusterCount = { cluster: string; count: number };

export type Links = { runbook: string; generator: string; grafana: string };

// internal/api/resolve.go: GET /api/v1/resolve
export type Resolution = {
  kind: 'alert' | 'feed' | 'not_yet' | 'expired';
  id?: number;
  more?: number;
  source: string;
};

// internal/api/snapshots.go: GET /api/v1/alerts/{id}/snapshot
export type SnapshotResponse = {
  status: SnapshotStatus;
  queue_position: number;
  snapshot?: {
    id: number;
    status: SnapshotStatus;
    taken_at: string;
    data: Document;
  };
};

// internal/snapshot/document.go: the stored snapshot, version 1.
export type PartStatus = 'ok' | 'error' | 'forbidden' | 'not_found' | 'budget' | 'skipped';

export type Part<T> = { status: PartStatus; error?: string; data?: T };

export type Document = {
  version: number;
  taken_at: string;
  after_resolve: boolean;
  target: TargetView;
  pods: Part<PodsView>;
  node: Part<NodeView>;
  services: Part<ServiceView[]>;
  events: Part<EventGroup[]>;
  owner: Part<OwnerView>;
  logs: Part<LogView[]>;
};

export type TargetView = {
  kind: string;
  namespace?: string;
  name?: string;
  workload_kind?: string;
  route_rule?: number;
  container?: string;
  why?: string;
  no_target?: string;
  node?: string;
  node_via?: string;
  focus?: string;
  original_pod_gone?: boolean;
  reporter?: ReporterView;
};

export type ReporterView = {
  namespace: string;
  pod: string;
  container?: string;
  node?: string;
  ready: boolean;
  restarts: number;
};

export type ServiceView = {
  namespace: string;
  name: string;
  endpoints: Endpoints;
  reason?: string; // set when the service was not read
};

// more: the API server had further pods than it listed, so total is a lower bound.
export type PodsView = { total: number; more?: boolean; pods: PodView[] };

export type PodView = Pod & { problem: boolean };

export type Death = {
  namespace: string;
  pod: string;
  container: string;
  reason: string;
  exit_code: number;
  finished_at: string;
};

export type NodeView = {
  node: Node;
  not_ready_pods: number;
  died_near_start: Death[] | null;
};

// internal/snapshot/events.go
export type EventGroup = {
  object: string; // "Pod/api-x2abc"; "*" for a collapsed noisy reason
  type: string;
  reason: string;
  message?: string;
  count: number;
  first?: string;
  last?: string;
  noisy?: boolean;
};

export type OwnerView = {
  workload: Workload;
  revisions?: Revision[]; // newest first
  oldest_pod?: string;
  newest_pod?: string;
};

// internal/snapshot/logs.go
export type LogView = {
  pod: string;
  container: string;
  previous?: boolean;
  text: string;
  truncated?: boolean;
};

// internal/kube/types.go
export type OwnerRef = { kind: string; name: string };

export type Pod = {
  namespace: string;
  name: string;
  uid?: string;
  node?: string;
  phase?: string;
  ip?: string;
  host_network?: boolean;
  created?: string;
  owner?: OwnerRef;
  labels?: Labels;
  annotations?: Labels;
  conditions?: Condition[];
  containers?: Container[];
};

export type Container = {
  name: string;
  image?: string;
  ready: boolean;
  restart_count: number;
  state?: string; // running | waiting | terminated
  state_reason?: string;
  state_message?: string;
  last_terminated?: Terminated;
  requests?: Labels;
  limits?: Labels;
};

export type Terminated = {
  reason?: string;
  exit_code: number;
  started_at?: string;
  finished_at?: string;
};

export type Condition = {
  type: string;
  status: string;
  reason?: string;
  message?: string;
  last_transition?: string;
};

export type Node = {
  name: string;
  uid?: string;
  unschedulable?: boolean;
  taints?: string[];
  internal_ips?: string[];
  conditions?: Condition[];
};

export type Workload = {
  kind: string;
  namespace: string;
  name: string;
  uid?: string;
  generation: number;
  observed_generation: number;
  replicas: number;
  ready_replicas: number;
  selector?: Labels;
  created?: string;
  owner?: OwnerRef;
  labels?: Labels;
  annotations?: Labels;
  scale_target?: OwnerRef;
};

export type Endpoints = {
  ready: number;
  not_ready: number;
  terminating: number;
  not_ready_pods?: string[];
};

export type Revision = {
  name: string;
  uid?: string;
  revision: number;
  created?: string;
  images?: string[];
  replicas: number;
};

// internal/api/graph.go: GET /api/v1/alerts/{id}/graph
export type GraphResponse = {
  status: 'pending' | 'ok' | 'no_rule' | 'no_series' | 'failed';
  reason?: string;
  source?: 'live' | 'snapshot';
  rule?: AlertRule;
  firing?: { start: string; end?: string };
  graph?: Graph;
};

// internal/series
export type AlertRule = {
  group: string;
  file?: string;
  name: string;
  expr: string;
  for: number; // nanoseconds
  labels: Labels | null;
  annotations: Labels | null;
  match_by: string;
  series_labels: Labels;
};

export type Graph = {
  query: string;
  op?: string;
  threshold?: number;
  bound?: string; // the expression that is the threshold instead of a number
  bound_query?: string;
  more?: boolean; // the rule has other conditions too
  windows: WindowData[];
  taken_at: string;
};

export type WindowData = {
  start: string;
  end: string;
  step: number; // nanoseconds
  series: Series[];
  total: number; // series before the cut to 5
  bound?: [number, number][]; // points of the threshold that is an expression
};

// internal/prom/client.go
export type Series = {
  labels: Labels;
  points: [number, number][]; // [unix seconds, value]
};

// internal/api/resources.go: GET /api/v1/alerts/{id}/resources
export type ResourcesResponse = {
  status: 'ok' | 'pending' | 'no_target' | 'not_configured' | 'no_data' | 'error';
  reason?: string; // with stored: why the TSDB was of no use
  source?: 'live' | 'stored';
  until?: string; // of stored: complete up to here
  firing?: { start: string; end?: string };
  limits?: { memory?: number; cpu?: number }[]; // by the index of lines; bytes, cores
  lines?: { pod: string; container: string }[];
  total?: number; // lines before the cut to 5, those without data too
  failed?: ('memory' | 'cpu' | 'throttling')[];
  windows?: ResourceWindow[];
};

// internal/series/resources.go: a value per line at start, start + step, ...
export type ResourceWindow = {
  start: number; // unix seconds
  end: number;
  step: number; // seconds
  memory: (number | null)[][]; // bytes
  cpu: (number | null)[][]; // cores
  throttling: (number | null)[][]; // 0-1
};

// internal/api/logs.go: GET /api/v1/alerts/{id}/logs
export type LogsResponse = {
  status: 'ok' | 'pending' | 'no_target' | 'not_configured' | 'error';
  reason?: string;
  window?: { from: string; to: string };
  target?: {
    namespace: string;
    pods: string[];
    container?: string;
    from: 'snapshot' | 'labels';
  };
  logs?: LogsResult;
  logs_error?: string;
  access?: AccessResult;
  access_error?: string;
};

// internal/logs/elastic.go
export type LogsResult = {
  lines: LogLine[];
  total: number;
  total_exact: boolean;
  level_filtered: boolean;
  partial?: boolean; // Elasticsearch did not search everything
  truncated?: boolean;
  request: unknown; // the query sent, for "show query"
  link?: string;
  last_seen?: string;
};

export type LogLine = {
  time: string;
  level?: string;
  pod?: string;
  container?: string;
  message: string;
};

export type AccessResult = {
  lines: AccessLine[];
  total: number;
  total_exact: boolean;
  partial?: boolean; // Elasticsearch did not search everything
  upstream_statuses?: Record<string, number>;
  request: unknown;
  link?: string;
};

export type AccessLine = {
  time: string;
  status: string;
  upstream_status?: string;
  upstream_addr?: string;
  request?: string;
};

// internal/silence
export type Matcher = {
  name: string;
  value: string;
  is_regex: boolean;
  is_equal: boolean;
};

// GET /api/v1/silences items; rule_disabled marks a silence long enough to
// switch the rule off.
export type Silence = {
  source: string;
  cluster?: string; // absent: it is not limited to one of the clusters of source
  id: string;
  matchers: Matcher[];
  starts_at: string;
  ends_at: string;
  created_by: string;
  comment: string;
  state: string; // active | pending
  rule_disabled?: boolean;
  pair_id?: string; // of the other of the two silences of a deployment
  muted?: number; // firing alerts it mutes now, a pair together; absent: not known
};

export type SilencesResponse = {
  silences: Silence[];
  errors: { source: string; error: string; detail?: string }[];
};

export type Preset = {
  kind: 'alert' | 'app' | 'deployment' | 'node';
  matchers: Matcher[];
  // Of 'alert': labels that matchers lack, so that similar alerts are muted too;
  // alertdesk_labels_trimmed stands for those dropped when the alert came in.
  left_out?: string[];
  pod_matchers?: Matcher[]; // of 'deployment': a second silence, for the alerts of its pods
};

// GET /api/v1/alerts/{id}/silence
export type PresetsResponse = {
  source: string;
  presets: Preset[];
  default_duration: string; // "2h", "1h30m"
  max_duration: string;
};

// POST /api/v1/silences/preview
export type PreviewResponse = {
  matched: number;
  unanswered_peers: number;
  alerts: Labels[]; // the first matched alerts' labels
  confirm_reasons: string[];
};
