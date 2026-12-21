CREATE TABLE snapshots (
  id         BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  cluster    TEXT        NOT NULL,
  target_key TEXT        NOT NULL,
  status     TEXT        NOT NULL CHECK (status IN ('ok', 'partial', 'failed', 'no_target', 'skipped')),
  app        TEXT        NOT NULL DEFAULT '',
  taken_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  data       JSONB
);
CREATE INDEX snapshots_target_idx ON snapshots (cluster, target_key, taken_at DESC);

ALTER TABLE alerts ADD COLUMN snapshot_id BIGINT REFERENCES snapshots (id) ON DELETE SET NULL;
CREATE INDEX alerts_snapshot_id_idx ON alerts (snapshot_id) WHERE snapshot_id IS NOT NULL;

CREATE TABLE snapshot_jobs (
  id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  alert_id     BIGINT      NOT NULL UNIQUE REFERENCES alerts (id) ON DELETE CASCADE,
  cluster      TEXT        NOT NULL,
  priority     INT         NOT NULL,
  not_before   TIMESTAMPTZ NOT NULL DEFAULT now(),
  deadline     TIMESTAMPTZ NOT NULL DEFAULT now() + interval '15 minutes',
  locked_until TIMESTAMPTZ,
  attempts     INT         NOT NULL DEFAULT 0,
  last_error   TEXT        NOT NULL DEFAULT ''
);
CREATE INDEX snapshot_jobs_order_idx ON snapshot_jobs (priority, id);

CREATE TABLE cluster_status (
  cluster       TEXT PRIMARY KEY,
  failures      INT  NOT NULL DEFAULT 0,
  open_until    TIMESTAMPTZ,
  last_ok_at    TIMESTAMPTZ,
  last_error_at TIMESTAMPTZ,
  last_error    TEXT NOT NULL DEFAULT ''
);
CREATE INDEX snapshot_jobs_locked_idx ON snapshot_jobs (cluster) WHERE locked_until IS NOT NULL;
