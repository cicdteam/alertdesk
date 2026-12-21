-- rules: closed after a clean poll that did not list the alert, its rule idle
-- in every rules origin of the cluster.
ALTER TABLE alerts DROP CONSTRAINT alerts_resolved_by_check,
  ADD CONSTRAINT alerts_resolved_by_check CHECK (resolved_by IN ('am', 'poll', 'superseded', 'source_removed', 'rules'));
