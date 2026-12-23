-- When the poll that last wrote the alert began, by the database clock: polls
-- of one source overlap, and an earlier one must not undo a later one.
ALTER TABLE alerts ADD COLUMN polled_at TIMESTAMPTZ;
