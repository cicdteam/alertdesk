-- reclaims counts claims of a job whose previous lease ran out: its worker died
-- without completing or retrying it.
ALTER TABLE snapshot_jobs ADD COLUMN reclaims INT NOT NULL DEFAULT 0;
