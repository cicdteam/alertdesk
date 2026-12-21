CREATE INDEX alerts_info_idx ON alerts (cluster, (labels->>'namespace'), starts_at) WHERE severity = 'info';
