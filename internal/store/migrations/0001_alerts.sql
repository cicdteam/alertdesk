CREATE TABLE alerts (
  id              BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  source          TEXT        NOT NULL,
  cluster         TEXT        NOT NULL,
  fingerprint     TEXT        NOT NULL,
  alertname       TEXT        NOT NULL DEFAULT '',
  severity        TEXT        NOT NULL DEFAULT '',  -- raw value, '' when the label is missing
  app             TEXT        NOT NULL DEFAULT '',  -- guess from labels, refined by plan 2
  status          TEXT        NOT NULL CHECK (status IN ('firing', 'resolved')),
  state           TEXT        NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'suppressed', 'unprocessed')),
  silenced_by     TEXT[]      NOT NULL DEFAULT '{}',
  inhibited_by    TEXT[]      NOT NULL DEFAULT '{}',
  starts_at       TIMESTAMPTZ NOT NULL,
  ends_at         TIMESTAMPTZ,
  last_seen_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  resolved_by     TEXT CHECK (resolved_by IN ('am', 'poll', 'superseded', 'source_removed')),
  labels          JSONB       NOT NULL,
  annotations     JSONB       NOT NULL,
  generator_url   TEXT        NOT NULL DEFAULT '',
  snapshot_status TEXT        NOT NULL,
  received_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (source, fingerprint, starts_at)
);
CREATE UNIQUE INDEX alerts_one_open_idx ON alerts (source, fingerprint) WHERE status = 'firing';
CREATE INDEX alerts_starts_at_idx ON alerts (starts_at DESC, id DESC);
CREATE INDEX alerts_cluster_starts_idx ON alerts (cluster, starts_at DESC);
CREATE INDEX alerts_resolved_ends_idx ON alerts (ends_at) WHERE status = 'resolved';
CREATE TABLE source_status (
  source             TEXT PRIMARY KEY,
  last_webhook_at    TIMESTAMPTZ,
  last_poll_ok_at    TIMESTAMPTZ,
  last_poll_error_at TIMESTAMPTZ,
  last_poll_error    TEXT NOT NULL DEFAULT '',
  last_heartbeat_at  TIMESTAMPTZ
);
