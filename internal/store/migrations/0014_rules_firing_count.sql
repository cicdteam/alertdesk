-- How many of the active alerts fire: their label sets come first in active,
-- the pending ones after them. NULL is unknown, until the rules are read again.
ALTER TABLE rules ADD COLUMN firing_count INT;
