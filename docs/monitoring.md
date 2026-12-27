# Monitoring alertdesk

alertdesk serves its metrics on `metrics_listen` (default `:9090`, no authentication; empty turns the metrics server off; the chart sets it from `metrics.enabled`). Recommended alerts on them:

    groups:
      - name: alertdesk
        rules:
          - alert: AlertdeskNoLeader
            expr: max(alertdesk_leader) < 1 or absent(alertdesk_leader)
            for: 5m
            annotations:
              summary: No alertdesk replica is the leader, so nothing polls Alertmanager, rules or retention.
          - alert: AlertdeskPollStale
            expr: time() - max by (source) (alertdesk_poll_last_success_timestamp_seconds) > 300
            for: 1m
            annotations:
              summary: alertdesk has not read every peer of source {{ $labels.source }} for over 5 minutes; alerts arrive only by webhook, if the source has one, and the poll closes none.
          - alert: AlertdeskSnapshotQueue
            expr: max(alertdesk_snapshot_queue_length) > 100
            for: 15m
            annotations:
              summary: Snapshots are queued faster than they are taken.
          - alert: AlertdeskCleanupStale
            expr: time() - max(alertdesk_cleanup_last_success_timestamp_seconds) > 3 * 3600
            for: 2h
            annotations:
              summary: The database cleanup of alertdesk has not completed for hours, so the database grows; the log of the leader names the step that fails.
          - alert: AlertdeskDatabaseLarge
            expr: max(max_over_time(alertdesk_database_size_bytes[2h])) > 6e9
            for: 1h
            annotations:
              summary: The alertdesk database takes {{ $value | humanize1024 }}B.

`max` and `max by (source)` take the freshest value across replicas: only the leader polls, and a replica that led before keeps its last value. A poll counts only when every peer of the source answers, since closing an alert takes the word of every peer: one unreachable peer of an HA group fires `AlertdeskPollStale`. Adjust 300 if `poll_interval` is not the default minute.

`AlertdeskNoLeader` also fires when the database cannot be prepared: a leader checks its tables first, and until that works `alertdesk_leader` stays 0 and the log says `preparing database` with the reason.

A leader that reaches no source in three polls in a row leaves the lead to another replica (see [Connecting Alertmanager](alertmanager.md)). While no Alertmanager can be reached `alertdesk_leader` therefore moves between the replicas, with a few seconds without a leader each time; `AlertdeskPollStale` tells of the outage.

The leader cleans the database up every hour (see [Database](database.md#what-is-kept-and-for-how-long)); one failed run does not fire `AlertdeskCleanupStale`. After `retention` was lowered on a large database it can fire while the cleanup is still catching up: the log line `cleanup step failed` then has `deleted` above 0 and a deadline error, and the next run goes on from there. `alertdesk_cleanup_deleted_total` counts the deleted rows by `kind`.

The 6e9 bytes of `AlertdeskDatabaseLarge` suit the 8 GiB volume of the chart. For another volume take its size less 2.5 GB, or 70% of it if that is lower: the WAL comes on top of the measured size, and in the Postgres of the chart it takes 1 to 1.7 GB. Lowering `retention` stops the growth but does not make the files smaller, so the alert keeps firing: do not lower it again for that, see [Database](database.md#give-disk-space-back) for how to give the space back. `max_over_time` bridges a change of the leader, whose first measurement comes after its first cleanup.
