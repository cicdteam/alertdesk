CREATE TABLE heartbeats (
  source  TEXT NOT NULL,
  cluster TEXT NOT NULL,
  last_at TIMESTAMPTZ NOT NULL,
  PRIMARY KEY (source, cluster)
);
ALTER TABLE source_status DROP COLUMN last_heartbeat_at;
