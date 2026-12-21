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

`max` and `max by (source)` take the freshest value across replicas: only the leader polls, and a replica that led before keeps its last value. A poll counts only when every peer of the source answers, since closing an alert takes the word of every peer: one unreachable peer of an HA group fires `AlertdeskPollStale`. Adjust 300 if `poll_interval` is not the default minute.
