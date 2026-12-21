ALTER TABLE alerts ADD COLUMN node TEXT NOT NULL DEFAULT '';
CREATE INDEX alerts_node_idx ON alerts (node, starts_at DESC) WHERE node <> '';
CREATE INDEX alerts_alertname_idx ON alerts (cluster, alertname, starts_at DESC);

ALTER TABLE snapshots ADD COLUMN summary JSONB;
