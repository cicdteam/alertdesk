CREATE TABLE rules (
  cluster TEXT NOT NULL, origin INT NOT NULL,
  group_name TEXT NOT NULL, group_file TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL, expr TEXT NOT NULL, for_ms BIGINT NOT NULL DEFAULT 0,
  labels JSONB NOT NULL, annotations JSONB NOT NULL,
  state TEXT NOT NULL DEFAULT '', health TEXT NOT NULL DEFAULT '', last_error TEXT NOT NULL DEFAULT '',
  last_evaluation TIMESTAMPTZ, active_count INT NOT NULL DEFAULT 0, active JSONB NOT NULL DEFAULT '[]'
);
CREATE INDEX rules_name_idx ON rules (cluster, name);
CREATE INDEX rules_origin_idx ON rules (cluster, origin);
CREATE TABLE rule_sources (
  cluster TEXT NOT NULL, origin INT NOT NULL,
  last_ok_at TIMESTAMPTZ, last_error_at TIMESTAMPTZ, last_error TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (cluster, origin)
);
CREATE TABLE alert_metrics (
  alert_id   BIGINT PRIMARY KEY REFERENCES alerts (id) ON DELETE CASCADE,
  status     TEXT NOT NULL CHECK (status IN ('pending', 'ok', 'no_rule', 'no_series', 'failed')),
  rule JSONB, fire JSONB, tail JSONB,
  reason     TEXT NOT NULL DEFAULT '',
  attempts   INT NOT NULL DEFAULT 0,
  next_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  tail_done  BOOLEAN NOT NULL DEFAULT false,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX alert_metrics_due_idx ON alert_metrics (next_at)
  WHERE status = 'pending' OR (status IN ('ok', 'no_series', 'failed') AND NOT tail_done);
