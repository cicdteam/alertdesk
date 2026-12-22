-- The deployment of snapshots taken before their summary named it.
UPDATE snapshots
SET summary = summary || jsonb_build_object('deployment', data #>> '{owner,data,workload,name}')
WHERE jsonb_typeof(summary) = 'object'
  AND data #>> '{owner,data,workload,kind}' = 'Deployment'
  AND data #>> '{owner,data,workload,name}' <> '';
