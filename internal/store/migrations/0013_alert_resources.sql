-- The charts of the pod resources, stored when a card is opened. until is how
-- far they are complete. JSON, not JSONB, which stores numbers larger.
CREATE TABLE alert_resources (
  alert_id BIGINT PRIMARY KEY REFERENCES alerts (id) ON DELETE CASCADE,
  until    TIMESTAMPTZ NOT NULL,
  data     JSON NOT NULL
);
